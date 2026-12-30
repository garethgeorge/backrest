package repo

import "testing"

func TestResticRestoreSpec(t *testing.T) {
	tests := []struct {
		name         string
		snapshotID   string
		snapshotPath string
		wantSpec     string
		wantInclude  string
	}{
		{
			name:         "empty path restores full snapshot",
			snapshotID:   "abc123",
			snapshotPath: "",
			wantSpec:     "abc123",
			wantInclude:  "",
		},
		{
			name:         "root path restores full snapshot without invalid include",
			snapshotID:   "abc123",
			snapshotPath: "/",
			wantSpec:     "abc123",
			wantInclude:  "",
		},
		{
			name:         "multiple slashes normalized to root",
			snapshotID:   "abc123",
			snapshotPath: "///",
			wantSpec:     "abc123",
			wantInclude:  "",
		},
		{
			name:         "dot path restores full snapshot",
			snapshotID:   "abc123",
			snapshotPath: ".",
			wantSpec:     "abc123",
			wantInclude:  "",
		},
		{
			name:         "file path",
			snapshotID:   "abc123",
			snapshotPath: "/userdata/dir/file.txt",
			wantSpec:     "abc123:/userdata/dir",
			wantInclude:  "/file.txt",
		},
		{
			name:         "directory path with trailing slash",
			snapshotID:   "abc123",
			snapshotPath: "/userdata/dir/",
			wantSpec:     "abc123:/userdata",
			wantInclude:  "/dir",
		},
		{
			name:         "windows directory path with trailing backslash",
			snapshotID:   "abc123",
			snapshotPath: `\userdata\dir\`,
			wantSpec:     "abc123:/userdata",
			wantInclude:  "/dir",
		},
		{
			name:         "top-level file path",
			snapshotID:   "abc123",
			snapshotPath: "/file.txt",
			wantSpec:     "abc123:/",
			wantInclude:  "/file.txt",
		},
		{
			name:         "top-level directory with trailing slash",
			snapshotID:   "abc123",
			snapshotPath: "/dir/",
			wantSpec:     "abc123:/",
			wantInclude:  "/dir",
		},
		{
			name:         "literal brackets are escaped",
			snapshotID:   "abc123",
			snapshotPath: "/userdata/report[1].txt/",
			wantSpec:     "abc123:/userdata",
			wantInclude:  `/report\[1\].txt`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotSpec, gotInclude := resticRestoreSpec(tc.snapshotID, tc.snapshotPath)
			if gotSpec != tc.wantSpec || gotInclude != tc.wantInclude {
				t.Fatalf("resticRestoreSpec(%q, %q) = (%q, %q), want (%q, %q)",
					tc.snapshotID, tc.snapshotPath, gotSpec, gotInclude, tc.wantSpec, tc.wantInclude)
			}
		})
	}
}
