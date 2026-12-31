package repo

import (
	"reflect"
	"testing"
)

func TestSplitFlagsForOS(t *testing.T) {
	tests := []struct {
		name    string
		goos    string
		input   string
		want    []string
		wantErr bool
	}{
		{
			name:  "windows unc path preserves backslashes",
			goos:  "windows",
			input: `--exclude-file \\example\share\exclude.txt`,
			want:  []string{"--exclude-file", `\\example\share\exclude.txt`},
		},
		{
			name:  "windows drive path preserves backslashes",
			goos:  "windows",
			input: `--exclude-file C:\Users\me\excl.txt`,
			want:  []string{"--exclude-file", `C:\Users\me\excl.txt`},
		},
		{
			name:  "windows quoted path with spaces",
			goos:  "windows",
			input: `--exclude-file "C:\Program Files\My App\excl.txt"`,
			want:  []string{"--exclude-file", `C:\Program Files\My App\excl.txt`},
		},
		{
			name:  "windows single-quoted path with spaces",
			goos:  "windows",
			input: `--exclude-file 'C:\My Docs\excl.txt'`,
			want:  []string{"--exclude-file", `C:\My Docs\excl.txt`},
		},
		{
			name:  "windows empty quoted argument preserved",
			goos:  "windows",
			input: `--opt ""`,
			want:  []string{"--opt", ""},
		},
		{
			name:  "windows trailing backslash preserved",
			goos:  "windows",
			input: `--path D:\data\`,
			want:  []string{"--path", `D:\data\`},
		},
		{
			name:    "windows unclosed quote returns error",
			goos:    "windows",
			input:   `--exclude-file "C:\Users\me\excl.txt`,
			wantErr: true,
		},
		{
			name:  "linux preserves POSIX shlex escaping",
			goos:  "linux",
			input: `--exclude-file /tmp/my\ file.txt`,
			want:  []string{"--exclude-file", "/tmp/my file.txt"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := splitFlagsForOS(tc.input, tc.goos)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("splitFlagsForOS(%q, %q) expected error, got %v", tc.input, tc.goos, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("splitFlagsForOS(%q, %q) unexpected error: %v", tc.input, tc.goos, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("splitFlagsForOS(%q, %q) = %#v, want %#v", tc.input, tc.goos, got, tc.want)
			}
		})
	}
}
