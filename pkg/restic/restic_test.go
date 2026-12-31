package restic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/garethgeorge/backrest/internal/platformutil"
	"github.com/garethgeorge/backrest/test/helpers"
)

func TestResticInit(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()

	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))

	var outBuf bytes.Buffer
	var logBuf bytes.Buffer
	ctx := ContextWithLogger(context.Background(), &logBuf)
	if err := r.Init(ctx, WithOutput(&outBuf)); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}
	if outBuf.Len() != 0 {
		t.Fatalf("expected empty WithOutput for clean restic JSON init, got: %q", outBuf.String())
	}
	if !strings.Contains(logBuf.String(), `"message_type":"initialized"`) {
		t.Fatalf("expected raw initialized JSON in context logger, got: %q", logBuf.String())
	}
}

func TestResticExistsWrongPasswordExtractErrorDetails(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()

	rGood := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=right-pw"))
	if err := rGood.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	rWrong := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=wrong-pw"))
	err := rWrong.Exists(context.Background())
	if err == nil {
		t.Fatal("expected Exists with wrong password to fail")
	}
	code, msg := ExtractErrorDetails(err)
	if code != 12 {
		t.Fatalf("ExtractErrorDetails() code = %d, want 12 (err=%v)", code, err)
	}
	if !strings.Contains(strings.ToLower(msg), "wrong password") {
		t.Fatalf("ExtractErrorDetails() msg = %q, want wrong password", msg)
	}
	if strings.HasPrefix(msg, "Fatal:") {
		t.Fatalf("expected Fatal: prefix stripped from msg, got %q", msg)
	}
}

func TestResticInitJSONOutputAndErrorParsing(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	writeFake := func(t *testing.T, script string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "restic")
		if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("initialized JSON produces empty output writer while unexpected warnings write to output", func(t *testing.T) {
		t.Parallel()
		fake := writeFake(t, `#!/bin/sh
if [ "$1" = "cat" ]; then
  exit 10
fi
if [ "$1" = "init" ]; then
  echo "Warning: unexpected backend notice" >&2
  echo '{"message_type":"initialized","id":"abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789","repository":"/tmp/repo"}'
  exit 0
fi
exit 1
`)
		var outBuf, logBuf bytes.Buffer
		ctx := ContextWithLogger(context.Background(), &logBuf)
		r := NewRepo(fake, "/tmp/repo", WithPrefixCommand("/bin/sh"))
		if err := r.Init(ctx, WithOutput(&outBuf)); err != nil {
			t.Fatalf("Init() failed: %v", err)
		}
		if outBuf.String() != "Warning: unexpected backend notice\n" {
			t.Fatalf("WithOutput = %q, want warning only without JSON", outBuf.String())
		}
		if !strings.Contains(logBuf.String(), `"message_type":"initialized"`) {
			t.Fatalf("expected raw JSON in context logger, got: %q", logBuf.String())
		}
	})

	t.Run("JSON exit_error produces clean error without raw JSON and empty output writer", func(t *testing.T) {
		t.Parallel()
		fake := writeFake(t, `#!/bin/sh
if [ "$1" = "cat" ]; then
  exit 10
fi
if [ "$1" = "init" ]; then
  echo '{"message_type":"exit_error","code":1,"message":"Fatal: Fatal: create repository at /bad failed: mkdir /bad: permission denied"}' >&2
  exit 1
fi
exit 1
`)
		var outBuf, logBuf bytes.Buffer
		ctx := ContextWithLogger(context.Background(), &logBuf)
		r := NewRepo(fake, "/bad", WithPrefixCommand("/bin/sh"))
		err := r.Init(ctx, WithOutput(&outBuf))
		if err == nil {
			t.Fatal("expected Init() error")
		}
		if outBuf.Len() != 0 {
			t.Fatalf("expected empty WithOutput on pure exit_error JSON, got %q", outBuf.String())
		}
		if !strings.Contains(logBuf.String(), `"message_type":"exit_error"`) {
			t.Fatalf("expected raw exit_error JSON in context logger, got %q", logBuf.String())
		}
		if strings.Contains(err.Error(), `"message_type"`) {
			t.Fatalf("expected clean error without raw JSON, got %q", err.Error())
		}
		code, msg := ExtractErrorDetails(err)
		if code != 1 {
			t.Fatalf("ExtractErrorDetails() code = %d, want 1", code)
		}
		wantMsg := "create repository at /bad failed: mkdir /bad: permission denied"
		if msg != wantMsg {
			t.Fatalf("ExtractErrorDetails() msg = %q, want %q", msg, wantMsg)
		}
	})

	t.Run("mixed SSH host-key line and JSON exit_error preserves host-key line and cleans JSON", func(t *testing.T) {
		t.Parallel()
		fake := writeFake(t, `#!/bin/sh
if [ "$1" = "cat" ]; then
  exit 10
fi
if [ "$1" = "init" ]; then
  echo "Host key verification failed." >&2
  echo '{"message_type":"exit_error","code":1,"message":"Fatal: unable to open repository at sftp:nas:/repo: unable to start the sftp session"}' >&2
  exit 1
fi
exit 1
`)
		var outBuf, logBuf bytes.Buffer
		ctx := ContextWithLogger(context.Background(), &logBuf)
		r := NewRepo(fake, "sftp:nas:/repo", WithPrefixCommand("/bin/sh"))
		err := r.Init(ctx, WithOutput(&outBuf))
		if err == nil {
			t.Fatal("expected Init() error")
		}
		if outBuf.String() != "Host key verification failed.\n" {
			t.Fatalf("WithOutput = %q, want only non-JSON SSH line", outBuf.String())
		}
		if strings.Contains(err.Error(), `"message_type"`) {
			t.Fatalf("expected clean error without raw JSON, got %q", err.Error())
		}
		if !strings.Contains(err.Error(), "Host key verification failed.") {
			t.Fatalf("expected SSH host-key line preserved in err.Error() for isHostKeyError, got %q", err.Error())
		}
		code, msg := ExtractErrorDetails(err)
		if code != 1 {
			t.Fatalf("ExtractErrorDetails() code = %d, want 1", code)
		}
		wantMsg := "Host key verification failed.\nunable to open repository at sftp:nas:/repo: unable to start the sftp session"
		if msg != wantMsg {
			t.Fatalf("ExtractErrorDetails() msg = %q, want %q", msg, wantMsg)
		}
	})
}

func TestResticExists(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()

	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Exists(context.Background()); err == nil {
		t.Fatalf("expected repo not to exist")
	}
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}
	r2 := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r2.Exists(context.Background()); err != nil {
		t.Fatalf("expected repo to exist, got error: %v", err)
	}
}

func TestResticConfig(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()

	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Exists(context.Background()); err == nil {
		t.Fatalf("expected repo not to exist")
	}
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}
	r2 := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r2.Exists(context.Background()); err != nil {
		t.Fatalf("expected repo to exist, got error: %v", err)
	}
	cfg, err := r2.Config(context.Background())
	if err != nil {
		t.Fatalf("failed to get repo config: %v", err)
	}
	if cfg.Id == "" {
		t.Errorf("expected repo id to be set, got: %s", cfg.Id)
	}
	if cfg.ChunkerPolynomial == "" {
		t.Errorf("expected chunker polynomial to be set, got: %s", cfg.ChunkerPolynomial)
	}
	if cfg.Version == 0 {
		t.Errorf("expected version to be set, got: %d", cfg.Version)
	}
}

func TestResticExistsDoesNotCacheTransientOrMissingErrors(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()

	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))

	// Cancelled context causes Exists to fail transiently.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Exists(cancelledCtx); err == nil {
		t.Fatalf("expected Exists with cancelled context to fail")
	}

	// Uninitialized repo returns ErrRepoNotFound.
	if err := r.Exists(context.Background()); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("expected ErrRepoNotFound before Init, got: %v", err)
	}

	// Once initialized externally, the same *Repo instance must detect it and return Config.
	rInit := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := rInit.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	if err := r.Exists(context.Background()); err != nil {
		t.Fatalf("expected Exists to succeed after repo initialized, got: %v", err)
	}
	cfg, err := r.Config(context.Background())
	if err != nil {
		t.Fatalf("expected Config to succeed, got: %v", err)
	}
	if cfg.Id == "" {
		t.Fatalf("expected non-empty RepoConfig.Id")
	}
}

func TestResticInitDetectsAlreadyInitializedStderrAndClearsExists(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()

	// Initialize with one password.
	rGood := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=right-pw"))
	if err := rGood.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	// With wrong password, Exists fails, then Init sees "config file already exists" on stderr.
	rWrong := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=wrong-pw"))
	if err := rWrong.Exists(context.Background()); err == nil {
		t.Fatalf("expected Exists with wrong password to fail")
	}
	if err := rWrong.Init(context.Background()); !errors.Is(err, errAlreadyInitialized) {
		t.Fatalf("expected errAlreadyInitialized when config exists on stderr, got: %v", err)
	}
	// Behaviorally verify Exists is neither stuck on a cached failure nor falsely cached as nil.
	if err := rWrong.Exists(context.Background()); err == nil {
		t.Fatalf("expected Exists with wrong password to still fail after errAlreadyInitialized")
	}
	if err := rWrong.Exists(context.Background(), WithEnv("RESTIC_PASSWORD=right-pw")); err != nil {
		t.Fatalf("expected Exists with right password to recover, got: %v", err)
	}
	cfg, err := rWrong.Config(context.Background())
	if err != nil {
		t.Fatalf("expected Config to succeed once Exists cached repoConfig, got: %v", err)
	}
	if cfg.Id == "" {
		t.Fatalf("expected non-empty RepoConfig.Id")
	}

	if runtime.GOOS == "windows" {
		return
	}

	// Also verify "already initialized" on stderr is recognized, does not cache failure or empty config,
	// and recovers once `cat config` subsequently succeeds.
	fakeDir := t.TempDir()
	readyMarker := filepath.Join(fakeDir, "ready")
	fakeRestic := filepath.Join(fakeDir, "restic")
	script := `#!/bin/sh
if [ "$1" = "cat" ]; then
  if [ -f "` + readyMarker + `" ]; then
    echo '{"id":"fake-repo-id","version":2,"chunker_polynomial":"123"}'
    exit 0
  fi
  echo "transient failure" >&2
  exit 1
fi
if [ "$1" = "init" ]; then
  echo "repository already initialized" >&2
  exit 1
fi
exit 1
`
	if err := os.WriteFile(fakeRestic, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rFake := NewRepo(fakeRestic, repo)
	if err := rFake.Exists(context.Background()); err == nil {
		t.Fatalf("expected fake Exists to fail")
	}
	if err := rFake.Init(context.Background()); !errors.Is(err, errAlreadyInitialized) {
		t.Fatalf("expected errAlreadyInitialized on stderr 'already initialized', got: %v", err)
	}
	if err := rFake.Exists(context.Background()); err == nil {
		t.Fatalf("expected fake Exists to still fail before cat config recovers")
	}

	if err := os.WriteFile(readyMarker, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rFake.Exists(context.Background()); err != nil {
		t.Fatalf("expected fake Exists to recover once cat config succeeds, got: %v", err)
	}
	fakeCfg, err := rFake.Config(context.Background())
	if err != nil {
		t.Fatalf("expected fake Config to succeed after recovery, got: %v", err)
	}
	if fakeCfg.Id != "fake-repo-id" {
		t.Fatalf("expected fake-repo-id, got: %q", fakeCfg.Id)
	}
}

func TestResticConcurrentExistsInitConfig(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()

	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			switch idx % 3 {
			case 0:
				_ = r.Init(context.Background())
			case 1:
				_ = r.Exists(context.Background())
			case 2:
				_, _ = r.Config(context.Background())
			}
		}(i)
	}
	wg.Wait()

	if err := r.Exists(context.Background()); err != nil {
		t.Fatalf("expected Exists to succeed after concurrent Init, got: %v", err)
	}
	cfg, err := r.Config(context.Background())
	if err != nil {
		t.Fatalf("expected Config to succeed, got: %v", err)
	}
	if cfg.Id == "" {
		t.Fatalf("expected non-empty RepoConfig.Id")
	}
}

func TestResticBackup(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()

	// create a new repo with cache disabled for testing
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}
	if err := r.Exists(context.Background()); err != nil {
		t.Fatalf("expected repo to exist, got error: %v", err)
	}

	testData := helpers.CreateTestData(t)
	testData2 := helpers.CreateTestData(t)
	testDataUnreadable := t.TempDir()
	helpers.CreateUnreadable(t, testDataUnreadable+"/unreadable")

	var tests = []struct {
		name     string
		opts     []GenericOption
		paths    []string
		files    int64 // expected files at the end of the backup
		wantErr  bool
		unixOnly bool
	}{
		{
			name:  "no options",
			paths: []string{testData},
			opts:  []GenericOption{},
			files: 100,
		},
		{
			name:  "with two paths",
			paths: []string{testData, testData2},
			opts:  []GenericOption{},
			files: 200,
		},
		{
			name:  "with exclude",
			paths: []string{testData},
			opts:  []GenericOption{WithFlags("--exclude", "file1*")},
			files: 90,
		},
		{
			name:  "with exclude pattern",
			paths: []string{testData},
			opts:  []GenericOption{WithFlags("--iexclude=file*")},
			files: 0,
		},
		{
			name:    "with nothing to backup",
			paths:   []string{},
			opts:    []GenericOption{},
			wantErr: true,
		},
		{
			name:  "with unreadable file",
			paths: []string{testData, testDataUnreadable},
			opts:  []GenericOption{},
			// A read-deny DACL is bypassed by SeBackupPrivilege (held by admin/CI
			// accounts), which restic enables before reading files, so the file is
			// readable on Windows and no partial-backup error occurs.
			wantErr:  true,
			unixOnly: true,
		},
		{
			name:  "with wrapper process",
			paths: []string{testData},
			opts: []GenericOption{
				WithPrefixCommand("nice", "-n", "19"),
			},
			files:    100,
			unixOnly: true,
		},
		{
			name:  "with invalid wrapper process",
			paths: []string{testData},
			opts: []GenericOption{
				WithPrefixCommand("invalid-wrapper"),
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if runtime.GOOS == "windows" && tc.unixOnly {
				t.Skip("test is unix only")
			}

			gotEvent := false
			summary, err := r.Backup(context.Background(), tc.paths, func(event *BackupProgressEntry) {
				t.Logf("backup event: %v", event)
				gotEvent = true
			}, tc.opts...)
			if (err != nil) != tc.wantErr {
				t.Fatalf("wanted error: %v, got: %v", tc.wantErr, err)
			}

			if tc.wantErr {
				return
			}

			if summary == nil {
				t.Fatalf("wanted summary, got: nil")
			}

			if summary.TotalFilesProcessed != tc.files {
				t.Errorf("wanted %d files, got: %d", tc.files, summary.TotalFilesProcessed)
			}

			if !gotEvent {
				t.Errorf("wanted backup event, got: false")
			}
		})
	}
}

func TestFilterExistingBackupPaths(t *testing.T) {
	t.Parallel()
	existingPath := t.TempDir()
	missingPath := filepath.Join(existingPath, "moved-away")

	var entries []*BackupProgressEntry
	existing, skipped := FilterExistingBackupPaths(
		[]string{existingPath, missingPath},
		func(entry *BackupProgressEntry) { entries = append(entries, entry) },
	)
	if !slices.Equal(existing, []string{existingPath}) {
		t.Errorf("expected existing paths [%s], got %v", existingPath, existing)
	}
	if !slices.Equal(skipped, []string{missingPath}) {
		t.Errorf("expected skipped paths [%s], got %v", missingPath, skipped)
	}
	if len(entries) != 1 || entries[0].MessageType != "error" || entries[0].Item != missingPath {
		t.Errorf("expected one error entry for the missing path, got %+v", entries)
	}
}

func TestResticBackupAllPathsMissing(t *testing.T) {
	t.Parallel()
	r := NewRepo("restic", t.TempDir())
	missingPath := filepath.Join(t.TempDir(), "moved-away")

	var entries []*BackupProgressEntry
	summary, err := r.Backup(context.Background(), []string{missingPath}, func(entry *BackupProgressEntry) {
		entries = append(entries, entry)
	})
	if err == nil || !strings.Contains(err.Error(), "none of the backup paths exist") {
		t.Fatalf("expected error when no backup path exists, got summary=%v err=%v", summary, err)
	}
	if len(entries) != 1 || entries[0].Item != missingPath {
		t.Errorf("expected one error entry for the missing path, got %+v", entries)
	}
}

// A configured path that was moved or deleted must not prevent the remaining
// paths from being backed up; the result is a partial backup instead.
func TestResticBackupSkipsMissingPath(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=backrest-test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testData := helpers.CreateTestData(t)
	missingPath := filepath.Join(t.TempDir(), "moved-away")

	var entries []BackupProgressEntry
	summary, err := r.Backup(context.Background(), []string{testData, missingPath}, func(entry *BackupProgressEntry) {
		entries = append(entries, *entry)
	})
	if !errors.Is(err, ErrPartialBackup) {
		t.Fatalf("wanted error to be partial backup, got: %v", err)
	}
	if summary == nil || summary.SnapshotId == "" {
		t.Fatalf("wanted a created snapshot, got summary: %+v", summary)
	}
	if summary.TotalFilesProcessed != 100 {
		t.Errorf("wanted 100 files processed, got: %d", summary.TotalFilesProcessed)
	}
	if !slices.ContainsFunc(entries, func(e BackupProgressEntry) bool {
		return e.MessageType == "error" && e.Item == missingPath
	}) {
		t.Errorf("wanted entries to contain an error event for the missing path (%s)", missingPath)
	}
}

func TestResticPartialBackup(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		// A read-deny DACL is bypassed by SeBackupPrivilege (held by admin/CI
		// accounts), which restic enables before reading files, so the file is
		// readable on Windows and no partial-backup error occurs.
		t.Skip("cannot reliably create an unreadable file on Windows")
	}
	repo := t.TempDir()

	// create a new repo with cache disabled for testing
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testDataUnreadable := t.TempDir()
	unreadablePath := filepath.Join(testDataUnreadable, "unreadable")
	helpers.CreateUnreadable(t, unreadablePath)

	var entries []BackupProgressEntry

	summary, err := r.Backup(context.Background(), []string{testDataUnreadable}, func(entry *BackupProgressEntry) {
		entries = append(entries, *entry)
	})
	if !errors.Is(err, ErrPartialBackup) {
		t.Fatalf("wanted error to be partial backup, got: %v", err)
	}
	if summary == nil {
		t.Fatalf("wanted summary, got: nil")
	}

	if !slices.ContainsFunc(entries, func(e BackupProgressEntry) bool {
		return e.MessageType == "error" && strings.Contains(e.Item, unreadablePath)
	}) {
		t.Errorf("wanted entries to contain an error event for the unreadable file (%s), but did not find it", unreadablePath)
		t.Logf("entries:\n")
		for _, entry := range entries {
			t.Logf("%+v\n", entry)
		}
	}
}

func TestResticBackupLots(t *testing.T) {
	t.Parallel()
	t.Skip("this test takes a long time to run")

	repo := t.TempDir()

	// create a new repo with cache disabled for testing
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testData := helpers.CreateTestData(t)

	// backup 25 times
	for i := 0; i < 25; i++ {
		_, err := r.Backup(context.Background(), []string{testData}, func(e *BackupProgressEntry) {
			t.Logf("backup event: %+v", e)
		})
		if err != nil {
			t.Fatalf("failed to backup and create new snapshot: %v", err)
		}
	}
}

func TestSnapshot(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()

	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testData := helpers.CreateTestData(t)

	for i := 0; i < 10; i++ {
		_, err := r.Backup(context.Background(), []string{testData}, nil, WithFlags("--tag", fmt.Sprintf("tag%d", i)))
		if err != nil {
			t.Fatalf("failed to backup and create new snapshot: %v", err)
		}
	}

	var tests = []struct {
		name                string
		opts                []GenericOption
		count               int
		checkSnapshotFields bool
	}{
		{
			name:  "no options",
			opts:  []GenericOption{},
			count: 10,
		},
		{
			name:                "with tag",
			opts:                []GenericOption{WithTags("tag1")},
			count:               1,
			checkSnapshotFields: true,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			snapshots, err := r.Snapshots(context.Background(), tc.opts...)
			if err != nil {
				t.Fatalf("failed to list snapshots: %v", err)
			}

			if len(snapshots) != tc.count {
				t.Errorf("wanted %d snapshots, got: %d", tc.count, len(snapshots))
			}

			// Ensure that snapshot timestamps are set, this is critical for correct ordering in the orchestrator.
			for _, snapshot := range snapshots {
				if snapshot.UnixTimeMs() == 0 {
					t.Errorf("wanted snapshot time to be non-zero, got: %v", snapshot.UnixTimeMs())
				}
				if snapshot.SnapshotSummary.DurationMs() == 0 {
					t.Errorf("wanted snapshot duration to be non-zero, got: %v", snapshot.SnapshotSummary.DurationMs())
				}
				if tc.checkSnapshotFields {
					checkSnapshotFieldsHelper(t, snapshot)
				}
			}
		})
	}
}

func checkSnapshotFieldsHelper(t *testing.T, snapshot *Snapshot) {
	if snapshot.Id == "" {
		t.Errorf("wanted snapshot ID to be non-empty, got: %v", snapshot.Id)
	}
	if snapshot.Tree == "" {
		t.Errorf("wanted snapshot tree to be non-empty, got: %v", snapshot.Tree)
	}
	if snapshot.Hostname == "" {
		t.Errorf("wanted snapshot hostname to be non-empty, got: %v", snapshot.Hostname)
	}
	if snapshot.Username == "" {
		t.Errorf("wanted snapshot username to be non-empty, got: %v", snapshot.Username)
	}
	if len(snapshot.Paths) == 0 {
		t.Errorf("wanted snapshot paths to be non-empty, got: %v", snapshot.Paths)
	}
	if len(snapshot.Tags) == 0 {
		t.Errorf("wanted snapshot tags to be non-empty, got: %v", snapshot.Tags)
	}
	if snapshot.UnixTimeMs() == 0 {
		t.Errorf("wanted snapshot time to be non-zero, got: %v", snapshot.UnixTimeMs())
	}
	if snapshot.SnapshotSummary.TotalFilesProcessed == 0 {
		t.Errorf("wanted snapshot total files processed to be non-zero, got: %v", snapshot.SnapshotSummary.TotalFilesProcessed)
	}
	if snapshot.SnapshotSummary.TotalBytesProcessed == 0 {
		t.Errorf("wanted snapshot total bytes processed to be non-zero, got: %v", snapshot.SnapshotSummary.TotalBytesProcessed)
	}
	if snapshot.SnapshotSummary.DurationMs() == 0 {
		t.Errorf("wanted snapshot duration to be non-zero, got: %v", snapshot.SnapshotSummary.DurationMs())
	}
}

func TestLs(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testData := helpers.CreateTestData(t)

	snapshot, err := r.Backup(context.Background(), []string{testData}, nil)
	if err != nil {
		t.Fatalf("failed to backup and create new snapshot: %v", err)
	}

	_, entries, err := r.ListDirectory(context.Background(), snapshot.SnapshotId, toRepoPath(testData))

	if err != nil {
		t.Fatalf("failed to list directory: %v", err)
	}

	if len(entries) != 101 {
		t.Errorf("wanted 101 entries, got: %d", len(entries))
	}
}

func TestResticForget(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testData := helpers.CreateTestData(t)

	ids := make([]string, 0)
	for i := 0; i < 10; i++ {
		output, err := r.Backup(context.Background(), []string{testData}, nil)
		if err != nil {
			t.Fatalf("failed to backup and create new snapshot: %v", err)
		}
		ids = append(ids, output.SnapshotId)
	}

	// forget snapshots
	res, err := r.Forget(context.Background(), &RetentionPolicy{KeepLastN: 3})
	if err != nil {
		t.Fatalf("failed to forget snapshots: %v", err)
	}

	if len(res.Keep) != 3 {
		t.Errorf("wanted 3 snapshots to be kept, got: %d", len(res.Keep))
	}

	if len(res.Remove) != 7 {
		t.Errorf("wanted 7 snapshots to be removed, got: %d", len(res.Remove))
	}

	removedIds := make([]string, 0)
	for _, snapshot := range res.Remove {
		removedIds = append(removedIds, snapshot.Id)
	}
	slices.Reverse(removedIds)
	keptIds := make([]string, 0)
	for _, snapshot := range res.Keep {
		keptIds = append(keptIds, snapshot.Id)
	}
	slices.Reverse(keptIds)

	if !reflect.DeepEqual(removedIds, ids[:7]) {
		t.Errorf("wanted removed ids to be %v, got: %v", ids[:7], removedIds)
	}

	if !reflect.DeepEqual(keptIds, ids[7:]) {
		t.Errorf("wanted kept ids to be %v, got: %v", ids[7:], keptIds)
	}
}

func TestRetentionPolicyToForgetFlags(t *testing.T) {
	t.Parallel()

	var nilPolicy *RetentionPolicy
	if flags := nilPolicy.toForgetFlags(); len(flags) != 0 {
		t.Errorf("expected empty flags for nil policy, got %v", flags)
	}

	emptyPolicy := &RetentionPolicy{}
	if flags := emptyPolicy.toForgetFlags(); len(flags) != 0 {
		t.Errorf("expected empty flags for empty policy, got %v", flags)
	}

	fullPolicy := &RetentionPolicy{
		KeepLastN:          3,
		KeepHourly:         24,
		KeepDaily:          7,
		KeepWeekly:         4,
		KeepMonthly:        12,
		KeepYearly:         2,
		KeepWithinDuration: "1y2m3d",
	}
	want := []string{
		"--keep-last", "3",
		"--keep-hourly", "24",
		"--keep-daily", "7",
		"--keep-weekly", "4",
		"--keep-monthly", "12",
		"--keep-yearly", "2",
		"--keep-within", "1y2m3d",
	}
	if got := fullPolicy.toForgetFlags(); !reflect.DeepEqual(got, want) {
		t.Errorf("toForgetFlags() = %v, want %v", got, want)
	}
}

func TestResticForgetNilPolicy(t *testing.T) {
	t.Parallel()

	// Use a nonexistent binary path to prove Forget rejects a nil policy
	// explicitly before attempting to spawn restic or dereferencing policy.
	r := NewRepo("/nonexistent/restic", t.TempDir())
	res, err := r.Forget(context.Background(), nil)
	if err == nil {
		t.Fatalf("expected error for nil retention policy, got nil (res=%+v)", res)
	}
	if res != nil {
		t.Errorf("expected nil result for nil retention policy, got %+v", res)
	}
}

func TestResticForgetMultiGroup(t *testing.T) {
	t.Parallel()

	repoDir := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repoDir, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testData := helpers.CreateTestData(t)

	// Create snapshots with two different tags to produce multiple groups
	var groupAIDs, groupBIDs []string
	for i := 0; i < 5; i++ {
		output, err := r.Backup(context.Background(), []string{testData}, nil, WithTags("group-a"))
		if err != nil {
			t.Fatalf("failed to backup group-a snapshot %d: %v", i, err)
		}
		groupAIDs = append(groupAIDs, output.SnapshotId)
	}
	for i := 0; i < 4; i++ {
		output, err := r.Backup(context.Background(), []string{testData}, nil, WithTags("group-b"))
		if err != nil {
			t.Fatalf("failed to backup group-b snapshot %d: %v", i, err)
		}
		groupBIDs = append(groupBIDs, output.SnapshotId)
	}

	// Forget with --group-by tags, keeping 2 per group
	res, err := r.Forget(context.Background(), &RetentionPolicy{KeepLastN: 2}, WithFlags("--group-by", "tags"))
	if err != nil {
		t.Fatalf("failed to forget snapshots: %v", err)
	}

	// Should keep 2 from each group = 4 total kept, 5 total removed (3 from A + 2 from B)
	if len(res.Keep) != 4 {
		t.Errorf("wanted 4 kept snapshots (2 per group), got: %d", len(res.Keep))
	}
	if len(res.Remove) != 5 {
		t.Errorf("wanted 5 removed snapshots (3 from A + 2 from B), got: %d", len(res.Remove))
	}

	// Verify the kept snapshots are the most recent from each group
	keptIDs := make(map[string]bool)
	for _, s := range res.Keep {
		keptIDs[s.Id] = true
	}
	for _, id := range groupAIDs[3:] {
		if !keptIDs[id] {
			t.Errorf("expected group-a snapshot %v to be kept", id)
		}
	}
	for _, id := range groupBIDs[2:] {
		if !keptIDs[id] {
			t.Errorf("expected group-b snapshot %v to be kept", id)
		}
	}
}

func TestForgetSnapshotId(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testData := helpers.CreateTestData(t)

	ids := make([]string, 0)
	for i := 0; i < 5; i++ {
		output, err := r.Backup(context.Background(), []string{testData}, nil)
		if err != nil {
			t.Fatalf("failed to backup and create new snapshot: %v", err)
		}
		ids = append(ids, output.SnapshotId)
	}

	// forget snapshot by ID
	err := r.ForgetSnapshot(context.Background(), ids[0])
	if err != nil {
		t.Fatalf("failed to forget snapshots: %v", err)
	}

	snapshots, err := r.Snapshots(context.Background())
	if err != nil {
		t.Fatalf("failed to list snapshots: %v", err)
	}
	if len(snapshots) != 4 {
		t.Errorf("wanted 4 snapshots, got: %d", len(snapshots))
	}
}

func TestResticPrune(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testData := helpers.CreateTestData(t)

	for i := 0; i < 3; i++ {
		_, err := r.Backup(context.Background(), []string{testData}, nil)
		if err != nil {
			t.Fatalf("failed to backup: %v", err)
		}
	}

	// forget recent snapshots
	_, err := r.Forget(context.Background(), &RetentionPolicy{KeepLastN: 1})
	if err != nil {
		t.Fatalf("failed to forget snapshots: %v", err)
	}

	// prune all snapshots
	output := bytes.NewBuffer(nil)
	if err := r.Prune(context.Background(), output); err != nil {
		t.Fatalf("failed to prune snapshots: %v", err)
	}

	wantStr := "collecting packs for deletion and repacking"

	if !bytes.Contains(output.Bytes(), []byte(wantStr)) {
		t.Errorf("wanted output to contain 'keep 1 snapshots', got: %s", output.String())
	}
}

func TestResticRestore(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	restorePath := t.TempDir()

	testData := helpers.CreateTestData(t)
	dirCount := strings.Count(testData, string(filepath.Separator))
	if runtime.GOOS == "windows" {
		// On Windows, the volume name is also included as a dir in the path.
		dirCount += 1
	}

	snapshot, err := r.Backup(context.Background(), []string{testData}, nil)
	if err != nil {
		t.Fatalf("failed to backup and create new snapshot: %v", err)
	}

	// restore all files
	summary, err := r.Restore(context.Background(), snapshot.SnapshotId, func(event *RestoreProgressEntry) {
		t.Logf("restore event: %v", event)
	}, WithFlags("--target", restorePath))
	if err != nil {
		t.Fatalf("failed to restore snapshot: %v", err)
	}

	// should be 100 files + parent directories.
	fileCount := 100 + dirCount
	if summary.TotalFiles != int64(fileCount) {
		t.Errorf("wanted %d files to be restored, got: %d", fileCount, summary.TotalFiles)
	}
}

func TestResticStats(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testData := helpers.CreateTestData(t)

	_, err := r.Backup(context.Background(), []string{testData}, nil)
	if err != nil {
		t.Fatalf("failed to backup and create new snapshot: %v", err)
	}

	// restore all files
	stats, err := r.Stats(context.Background())
	if err != nil {
		t.Fatalf("failed to get stats: %v", err)
	}
	if stats.SnapshotsCount != 1 {
		t.Errorf("wanted 1 snapshot, got: %d", stats.SnapshotsCount)
	}
	if stats.TotalSize == 0 {
		t.Errorf("wanted non-zero total size, got: %d", stats.TotalSize)
	}
	if stats.TotalUncompressedSize == 0 {
		t.Errorf("wanted non-zero total uncompressed size, got: %d", stats.TotalUncompressedSize)
	}
	if stats.TotalBlobCount == 0 {
		t.Errorf("wanted non-zero total blob count, got: %d", stats.TotalBlobCount)
	}
}

func TestResticCheck(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testData := helpers.CreateTestData(t)

	_, err := r.Backup(context.Background(), []string{testData}, nil)
	if err != nil {
		t.Fatalf("failed to backup and create new snapshot: %v", err)
	}

	// check repo
	output := bytes.NewBuffer(nil)
	if err := r.Check(context.Background(), output, WithFlags("--read-data")); err != nil {
		t.Fatalf("failed to check repo: %v", err)
	}

	wantStr := "no errors were found"
	if !bytes.Contains(output.Bytes(), []byte(wantStr)) {
		t.Errorf("wanted output to contain 'no errors were found', got: %s", output.String())
	}
}

func TestResticDump(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("skipping on windows")
	}

	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	testDataDir := t.TempDir()
	if err := os.WriteFile(path.Join(testDataDir, "test.txt"), []byte("test data"), 0644); err != nil {
		t.Fatalf("failed to create test data: %v", err)
	}

	_, err := r.Backup(context.Background(), []string{testDataDir}, nil)
	if err != nil {
		t.Fatalf("failed to backup and create new snapshot: %v", err)
	}

	// dump all files
	output := bytes.NewBuffer(nil)
	if err := r.Dump(context.Background(), "latest", path.Join(testDataDir, "test.txt"), output); err != nil {
		t.Fatalf("failed to dump repo: %v", err)
	}

	if !bytes.Contains(output.Bytes(), []byte("test data")) {
		t.Errorf("wanted output to contain 'test data', got: %s", output.String())
	}
}

func TestResticExitError(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("skipping on windows")
	}

	// Create a directory that isn't writable
	tmpDir := t.TempDir()
	os.Chmod(tmpDir, 0000)
	defer os.Chmod(tmpDir, 0755)

	// Test data
	testData := helpers.CreateTestData(t)

	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test", "TMPDIR="+tmpDir))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	_, err := r.Backup(context.Background(), []string{testData}, nil)
	if err == nil {
		t.Fatal("expected backup to fail, got nil error")
	}
	if !strings.Contains(err.Error(), "unable to save snapshot") {
		t.Errorf("expected error to contain 'unable to save snapshot', got: %v", err)
	}
}

func TestJSONCommand(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("this test is designed to run on Linux, as it uses bash")
	}

	tests := []struct {
		name           string
		command        string
		expectedResult string
		expectError    bool
		errorContains  string
	}{
		{
			name:           "resilient to beginning prints",
			command:        "echo 'warning: this is a warning' >&1; echo '{\"foo\": \"bar\"}';",
			expectedResult: "bar",
			expectError:    false,
		},
		{
			name:           "resilient to beginning warnings",
			command:        "echo 'warning: this is a warning' >&2; echo '{\"foo\": \"bar\"}';",
			expectedResult: "bar",
			expectError:    false,
		},
		{
			name:          "fails with prints after JSON",
			command:       "echo '{\"foo\": \"bar\"}'; echo 'warning: this is a warning' >&1;",
			expectError:   true,
			errorContains: "command output is not valid JSON",
		},
		{
			name:           "succeeds with warnings after JSON",
			command:        "echo '{\"foo\": \"bar\"}'; echo 'warning: this is a warning' >&2;",
			expectError:    false,
			expectedResult: "bar",
		},
		{
			name:          "fails if no valid JSON",
			command:       "echo 'not really any valid\njson here\n'",
			expectError:   true,
			errorContains: "command output is not valid JSON",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := NewRepo("bash", "")
			var result struct {
				Foo string `json:"foo"`
			}
			err := r.executeWithJSONOutput(context.Background(), []string{"-c", tc.command}, &result)

			if tc.expectError {
				if err == nil {
					t.Fatal("expected command to fail, but it succeeded")
				}
				if !strings.Contains(err.Error(), tc.errorContains) {
					t.Errorf("expected error to contain '%s', got: %v", tc.errorContains, err)
				}
			} else {
				if err != nil {
					t.Fatalf("expected command to succeed, got error: %v", err)
				}
				if result.Foo != tc.expectedResult {
					t.Errorf("expected foo to be '%s', got: '%s'", tc.expectedResult, result.Foo)
				}
			}
		})
	}
}

func toRepoPath(path string) string {
	if runtime.GOOS != "windows" {
		return path
	}

	// On Windows, the temp directory path needs to be converted to a repo path
	// for restic to interpret it correctly in restore/snapshot operations.
	sepIdx := strings.Index(path, string(filepath.Separator))
	if sepIdx != 2 || path[1] != ':' {
		return path
	}
	return filepath.ToSlash(filepath.Join(
		string(filepath.Separator), // leading slash
		string(path[0]),            // drive volume
		path[3:],                   // path
	))
}

func TestGracefulCancelSendsSIGINT(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX SIGINT test on windows")
	}

	tmpDir := t.TempDir()
	readyFile := filepath.Join(tmpDir, "ready")
	cleanupFile := filepath.Join(tmpDir, "cleaned")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	r := NewRepo("sh", "", WithEnviron())
	script := fmt.Sprintf(`
trap 'echo cleaned > %q; exit 42' INT
touch %q
while true; do sleep 0.05; done
`, cleanupFile, readyFile)
	cmd := r.commandWithContext(ctx, []string{"-c", script})
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if cmd.WaitDelay != platformutil.GracefulCancelTimeout {
		t.Fatalf("expected WaitDelay=%v, got %v", platformutil.GracefulCancelTimeout, cmd.WaitDelay)
	}
	if cmd.WaitDelay != 5*time.Second {
		t.Fatalf("expected GracefulCancelTimeout=5s, got %v", cmd.WaitDelay)
	}

	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start test subprocess: %v", err)
	}

	waitDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitDeadline) {
		if _, err := os.Stat(readyFile); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(readyFile); err != nil {
		t.Fatalf("subprocess did not signal ready: %v (stderr: %s)", err, stderr.String())
	}

	start := time.Now()
	cancel()
	err := cmd.Wait()
	elapsed := time.Since(start)

	if elapsed > 2*time.Second {
		t.Fatalf("expected subprocess to handle SIGINT promptly, took %v (stderr: %s)", elapsed, stderr.String())
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
		t.Fatalf("expected exit code 42 from SIGINT trap, got err=%v (stderr: %s)", err, stderr.String())
	}
	got, readErr := os.ReadFile(cleanupFile)
	if readErr != nil || strings.TrimSpace(string(got)) != "cleaned" {
		t.Fatalf("expected cleanup marker 'cleaned', got %q (err=%v)", string(got), readErr)
	}
}

func TestGracefulCancelEscalatesAfterWaitDelay(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX SIGINT escalation test on windows")
	}

	tmpDir := t.TempDir()
	readyFile := filepath.Join(tmpDir, "ready")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	r := NewRepo("sh", "", WithEnviron())
	script := fmt.Sprintf(`
trap '' INT
touch %q
sleep 30
`, readyFile)
	cmd := r.commandWithContext(ctx, []string{"-c", script})
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if cmd.WaitDelay != 5*time.Second {
		t.Fatalf("expected default WaitDelay=5s, got %v", cmd.WaitDelay)
	}
	cmd.WaitDelay = 200 * time.Millisecond

	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start test subprocess: %v", err)
	}

	waitDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitDeadline) {
		if _, err := os.Stat(readyFile); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(readyFile); err != nil {
		t.Fatalf("subprocess did not signal ready: %v (stderr: %s)", err, stderr.String())
	}

	start := time.Now()
	cancel()
	err := cmd.Wait()
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected error after WaitDelay escalation, got nil")
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("expected WaitDelay grace period before forced kill, exited in %v", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected WaitDelay escalation to kill process promptly, took %v", elapsed)
	}
}

func TestSetPlatformOptionsWithoutContext(t *testing.T) {
	t.Parallel()

	cmd := exec.Command("sh", "-c", "true")
	platformutil.SetPlatformOptions(cmd)
	if cmd.Cancel != nil {
		t.Fatal("expected cmd.Cancel to remain nil for exec.Command without context")
	}
	if runtime.GOOS != "windows" {
		if err := cmd.Run(); err != nil {
			t.Fatalf("expected exec.Command without context to run cleanly, got: %v", err)
		}
	}
}

func TestResticGracefulCancelRemovesLock(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX SIGINT lock-cleanup test on windows")
	}

	repoDir := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repoDir, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	dataDir := t.TempDir()
	payload := make([]byte, 20*1024*1024)
	for i := range payload {
		payload[i] = byte((i*31 + 17) ^ (i >> 8))
	}
	if err := os.WriteFile(filepath.Join(dataDir, "big.bin"), payload, 0o600); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		_, err := r.Backup(ctx, []string{dataDir}, nil, WithFlags("--limit-upload", "10"))
		errCh <- err
	}()

	locksDir := filepath.Join(repoDir, "locks")
	deadline := time.Now().Add(10 * time.Second)
	locksBefore := 0
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(locksDir)
		if err == nil && len(entries) > 0 {
			locksBefore = len(entries)
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if locksBefore == 0 {
		cancel()
		t.Fatalf("timed out waiting for restic lock file in %s (backup err=%v)", locksDir, <-errCh)
	}

	// Allow restic to move past lock creation into active backup.
	time.Sleep(200 * time.Millisecond)
	cancel()

	var backupErr error
	select {
	case backupErr = <-errCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for canceled restic backup to exit")
	}
	if backupErr == nil {
		t.Fatal("expected canceled backup to return an error, got nil")
	}

	entries, err := os.ReadDir(locksDir)
	if err != nil {
		t.Fatalf("failed to read locks dir %s: %v", locksDir, err)
	}
	t.Logf("locks before cancel: %d, locks after cancel: %d, backup err: %v", locksBefore, len(entries), backupErr)
	if len(entries) != 0 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Fatalf("expected 0 lock files after graceful cancel, got %d: %v", len(entries), names)
	}
}

func BenchmarkBackup(t *testing.B) {
	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	workdir, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get working directory: %v", err)
	}

	t.ResetTimer()

	for i := 0; i < t.N; i++ {
		_, err := r.Backup(context.Background(), []string{workdir}, func(e *BackupProgressEntry) {})
		if err != nil {
			t.Fatalf("failed to backup: %v", err)
		}
	}
}

func BenchmarkBackupWithSimulatedCallback(t *testing.B) {
	repo := t.TempDir()
	r := NewRepo(helpers.ResticBinary(t), repo, WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("failed to init repo: %v", err)
	}

	workdir, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get working directory: %v", err)
	}

	t.ResetTimer()

	for i := 0; i < t.N; i++ {
		_, err := r.Backup(context.Background(), []string{workdir}, func(e *BackupProgressEntry) {
			time.Sleep(50 * time.Millisecond) // simulate work being done in the callback
		})
		if err != nil {
			t.Fatalf("failed to backup: %v", err)
		}
	}
}

func TestProgressDeadlockStderrAndEnv(t *testing.T) {
	t.Setenv("BACKREST_TEST_EXTRA_VAR", "expected-value")
	if !slices.Contains(ResolveGenericOpts(WithPropagatedEnvVars("BACKREST_TEST_EXTRA_VAR")).ExtraEnv(), "BACKREST_TEST_EXTRA_VAR=expected-value") {
		t.Fatal("expected extra env var to be propagated")
	}
	if runtime.GOOS == "windows" {
		return
	}
	flood := filepath.Join(t.TempDir(), "flood.txt")
	if err := os.WriteFile(flood, bytes.Repeat([]byte("a"), 64*1024), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	script := fmt.Sprintf(`echo '{"message_type":"exit_error","code":1,"message":"fatal early error"}'; cat %q; exit 1`, flood)
	if _, err := runCommandWithProgress[*BackupProgressEntry](ctx, NewRepo("/bin/sh", "/tmp/repo", WithEnviron()), []string{"-c", script}, nil, ErrBackupFailed); err == nil || !strings.Contains(err.Error(), "fatal early error") {
		t.Fatalf("expected fatal early error without deadlock, got: %v", err)
	}
	var out any
	err := NewRepo("/bin/sh", "/tmp/repo").executeWithJSONOutput(ctx, []string{"-c", `printf '{"pad":"%2000s"}\n' ""; echo "Fatal: backend failure" >&2; exit 1`}, &out)
	if err == nil || !strings.Contains(err.Error(), "Fatal: backend failure") {
		t.Fatalf("expected stderr preserved when stdout > 1000B, got: %v", err)
	}
}
