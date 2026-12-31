package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

const wantFormattedConfig = `{
  "modno": 1,
  "version": 7,
  "instance": "test",
  "repos": [
    {
      "id": "test-repo"
    }
  ]
}`

func TestFormatJSON(t *testing.T) {
	// protojson output of the same config from two builds, one space or two spaces after "key:"
	tests := []struct {
		name string
		src  string
	}{
		{
			name: "one space",
			src:  wantFormattedConfig,
		},
		{
			name: "two spaces",
			src:  strings.ReplaceAll(wantFormattedConfig, `": `, `":  `),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := formatJSON([]byte(tc.src))
			if err != nil {
				t.Fatalf("formatJSON() error = %v", err)
			}
			if string(got) != wantFormattedConfig {
				t.Errorf("formatJSON() = %s, want %s", got, wantFormattedConfig)
			}
		})
	}
}

func TestJsonFileStoreUpdateFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	store := &JsonFileStore{Path: path}

	config := &v1.Config{
		Modno:    1,
		Version:  7,
		Instance: "test",
		Repos:    []*v1.Repo{{Id: "test-repo"}},
	}
	if err := store.Update(config); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if strings.TrimSpace(string(got)) != wantFormattedConfig {
		t.Errorf("config file = %s, want %s", got, wantFormattedConfig)
	}
}
