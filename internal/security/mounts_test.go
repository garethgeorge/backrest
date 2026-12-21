//go:build linux

package security

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseMountInfo(t *testing.T) {
	sample := `
100 90 0:45 / / rw,relatime master:1 - overlay overlay rw,lowerdir=/a,upperdir=/b,workdir=/c
101 100 0:46 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw
102 100 0:47 / /sys rw,nosuid,nodev,noexec,relatime - sysfs sysfs rw
103 100 0:48 / /sys/fs/cgroup ro,nosuid,nodev,noexec - cgroup2 cgroup2 rw
104 100 0:49 / /dev rw,nosuid - tmpfs tmpfs rw,size=65536k
105 104 0:50 / /dev/pts rw,nosuid,noexec - devpts devpts rw
106 104 0:51 / /dev/mqueue rw,nosuid,nodev,noexec - mqueue mqueue rw
107 100 0:52 / /run/secrets/db_pw ro,relatime - tmpfs tmpfs rw
108 100 0:53 / /var/run/secrets/kubernetes.io/serviceaccount ro,relatime - tmpfs tmpfs ro
109 100 259:1 /etc/hosts /etc/hosts rw,relatime - ext4 /dev/nvme0n1p1 rw
110 100 259:1 /etc/resolv.conf /etc/resolv.conf ro,relatime - ext4 /dev/nvme0n1p1 rw
111 100 259:1 /var/run/docker.sock /var/run/docker.sock ro,relatime - ext4 /dev/nvme0n1p1 rw
112 100 259:1 /srv/data /userdata ro,nosuid,nodev,relatime - ext4 /dev/nvme0n1p1 rw
113 100 259:1 /srv/restore /restore rw,nosuid,nodev,relatime - ext4 /dev/nvme0n1p1 rw
114 100 259:1 /srv/superro /superro rw,relatime - ext4 /dev/nvme0n1p1 ro
115 100 259:1 /srv/spaced /mnt/my\040backup rw,relatime - ext4 /dev/nvme0n1p1 rw
116 100 0:54 / /data rw,relatime - ext4 /dev/nvme0n1p1 rw
117 100 0:55 / /run/tmpstuff rw,relatime - tmpfs tmpfs rw
`

	got := ParseMountInfo(sample)
	want := []MountRoot{
		{Path: "/data", ReadOnly: false},
		{Path: "/mnt/my backup", ReadOnly: false},
		{Path: "/restore", ReadOnly: false},
		{Path: "/superro", ReadOnly: true},
		{Path: "/userdata", ReadOnly: true},
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseMountInfo() =\n%#v\nwant:\n%#v", got, want)
	}
}

func TestFilterUserMounts(t *testing.T) {
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	configDir := filepath.Join(base, "config")
	userDir := filepath.Join(base, "userdata")
	restoreDir := filepath.Join(base, "restore")
	for _, d := range []string{dataDir, configDir, userDir, restoreDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	mounts := []MountRoot{
		{Path: dataDir, ReadOnly: false},
		{Path: configDir, ReadOnly: false},
		{Path: os.TempDir(), ReadOnly: false},
		{Path: userDir, ReadOnly: true},
		{Path: restoreDir, ReadOnly: false},
	}

	got := FilterUserMounts(mounts, []string{dataDir, configDir})
	want := []MountRoot{
		{Path: userDir, ReadOnly: true},
		{Path: restoreDir, ReadOnly: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FilterUserMounts() = %#v, want %#v", got, want)
	}
}

func TestDecodeMountinfoEscapes(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain", in: "/mnt/backups", want: "/mnt/backups"},
		{name: "space", in: `/mnt/my\040backup`, want: "/mnt/my backup"},
		{name: "tab and newline", in: `/mnt/a\011b\012c`, want: "/mnt/a\tb\nc"},
		{name: "escaped backslash before 040", in: `/mnt/dir\134040name`, want: `/mnt/dir\040name`},
		{name: "out of range octal stays literal", in: `/mnt/bad\400path`, want: `/mnt/bad\400path`},
		{name: "short or non-octal stays literal", in: `/mnt/\12/\abc\08`, want: `/mnt/\12/\abc\08`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeMountinfoEscapes(tc.in); got != tc.want {
				t.Fatalf("decodeMountinfoEscapes(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
