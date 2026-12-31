package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/natefinch/atomic"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

var (
	configKeepVersions = 10
)

type JsonFileStore struct {
	Path           string
	mu             sync.Mutex
	lastBackupTime time.Time
}

var _ ConfigStore = &JsonFileStore{}

func (f *JsonFileStore) Get() (*v1.Config, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.get()
}

func (f *JsonFileStore) Update(config *v1.Config) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.update(config)
}

func (f *JsonFileStore) Transform(fn func(cfg *v1.Config) (*v1.Config, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	current, err := f.get()
	if err != nil {
		return err
	}

	cloned := proto.Clone(current).(*v1.Config)
	result, err := fn(cloned)
	if err != nil {
		return err
	}
	if result == nil {
		return nil
	}
	return f.update(result)
}

// get reads the config from disk. Must be called with mu held.
func (f *JsonFileStore) get() (*v1.Config, error) {
	data, err := os.ReadFile(f.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrConfigNotFound
		}
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var config v1.Config
	if err = (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	return &config, nil
}

// update writes the config to disk. Must be called with mu held.
func (f *JsonFileStore) update(config *v1.Config) error {
	marshaled, err := protojson.MarshalOptions{
		Indent:    "  ",
		Multiline: true,
	}.Marshal(config)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	data, err := formatJSON(marshaled)
	if err != nil {
		return fmt.Errorf("format config: %w", err)
	}

	err = os.MkdirAll(filepath.Dir(f.Path), 0755)
	if err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}

	// backup the old config file
	if err := f.makeBackup(); err != nil {
		return fmt.Errorf("backup config file: %w", err)
	}

	err = atomic.WriteFile(f.Path, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("write config file: %w", err)
	}
	// only the user running backrest should be able to read the config.
	if err := os.Chmod(f.Path, 0600); err != nil {
		return fmt.Errorf("chmod(0600) config file: %w", err)
	}

	return nil
}

// formatJSON normalizes whitespace in src because protojson may write
// one or two spaces after "key:" depending on the build.
func formatJSON(src []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := json.Indent(&buf, src, "", "  "); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (f *JsonFileStore) makeBackup() error {
	curConfig, err := os.ReadFile(f.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}

	// Monotonic sub-second timestamps avoid overwrites on rapid updates or coarse clocks.
	now := time.Now().Round(0)
	if !now.After(f.lastBackupTime) {
		now = f.lastBackupTime.Add(time.Nanosecond)
	}
	f.lastBackupTime = now
	backupName := fmt.Sprintf("%s.bak.%s", f.Path, now.Format("2006-01-02-15-04-05.000000000"))
	if err := atomic.WriteFile(backupName, bytes.NewReader(curConfig)); err != nil {
		return err
	}
	if err := os.Chmod(backupName, 0600); err != nil {
		return err
	}

	// Retain configKeepVersions backups; avoid filepath.Glob for paths with metacharacters.
	dir, prefix := filepath.Dir(f.Path), filepath.Base(f.Path)+".bak."
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var backups []string
	for _, entry := range entries {
		if name := entry.Name(); !entry.IsDir() && strings.HasPrefix(name, prefix) && isBackupTimestamp(strings.TrimPrefix(name, prefix)) {
			backups = append(backups, name)
		}
	}
	if len(backups) > configKeepVersions {
		for _, name := range backups[:len(backups)-configKeepVersions] {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				return err
			}
		}
	}

	return nil
}

func isBackupTimestamp(s string) bool {
	_, err := time.Parse("2006-01-02-15-04-05.999999999", s)
	return err == nil
}
