//go:build linux

package security

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// MountRoot describes a mounted filesystem inside the current mount namespace.
type MountRoot struct {
	Path     string
	ReadOnly bool
}

// DetectMountRoots detects whether the process appears to be running inside a
// Linux container and parses /proc/self/mountinfo for user-relevant mounts.
func DetectMountRoots() (inContainer bool, roots []MountRoot, err error) {
	inContainer = fileExists("/.dockerenv") || fileExists("/run/.containerenv")
	if !inContainer {
		return false, nil, nil
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return true, nil, err
	}
	return true, ParseMountInfo(string(data)), nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

var excludedFSTypes = map[string]bool{
	"proc":        true,
	"sysfs":       true,
	"cgroup":      true,
	"cgroup2":     true,
	"devpts":      true,
	"devtmpfs":    true,
	"mqueue":      true,
	"hugetlbfs":   true,
	"securityfs":  true,
	"debugfs":     true,
	"tracefs":     true,
	"fusectl":     true,
	"configfs":    true,
	"pstore":      true,
	"bpf":         true,
	"binfmt_misc": true,
	"autofs":      true,
	"nsfs":        true,
	"rpc_pipefs":  true,
	"efivarfs":    true,
	"ramfs":       true,
}

var excludedExactMounts = map[string]bool{
	"/":                   true,
	"/etc/hosts":          true,
	"/etc/hostname":       true,
	"/etc/resolv.conf":    true,
	"/etc/mtab":           true,
	"/run/.containerenv":  true,
	"/.dockerenv":         true,
	"/run/docker.sock":    true,
	"/var/run/docker.sock": true,
}

// ParseMountInfo extracts non-system mount roots and their read-only flags from
// /proc/self/mountinfo content.
func ParseMountInfo(data string) []MountRoot {
	byPath := make(map[string]MountRoot)

	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 7 {
			continue
		}
		sepIdx := -1
		for i := 6; i < len(fields); i++ {
			if fields[i] == "-" {
				sepIdx = i
				break
			}
		}
		if sepIdx < 0 || sepIdx+2 >= len(fields) {
			continue
		}

		mountPoint := filepath.Clean(decodeMountinfoEscapes(fields[4]))
		if mountPoint == "" || excludedExactMounts[mountPoint] {
			continue
		}
		if isPathWithin(mountPoint, "/proc") ||
			isPathWithin(mountPoint, "/sys") ||
			isPathWithin(mountPoint, "/dev") ||
			isPathWithin(mountPoint, "/run/secrets") ||
			isPathWithin(mountPoint, "/var/run/secrets") {
			continue
		}

		fsType := fields[sepIdx+1]
		if excludedFSTypes[fsType] {
			continue
		}
		if fsType == "tmpfs" && isPathWithin(mountPoint, "/run") {
			continue
		}

		ro := hasROOption(fields[5])
		if !ro && sepIdx+3 < len(fields) {
			ro = hasROOption(fields[sepIdx+3])
		}

		byPath[mountPoint] = MountRoot{
			Path:     mountPoint,
			ReadOnly: ro,
		}
	}

	out := make([]MountRoot, 0, len(byPath))
	for _, m := range byPath {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Path < out[j].Path
	})
	return out
}

func hasROOption(opts string) bool {
	for _, opt := range strings.Split(opts, ",") {
		if opt == "ro" {
			return true
		}
	}
	return false
}

func decodeMountinfoEscapes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) &&
			s[i+1] >= '0' && s[i+1] <= '7' &&
			s[i+2] >= '0' && s[i+2] <= '7' &&
			s[i+3] >= '0' && s[i+3] <= '7' {
			val := ((s[i+1] - '0') << 6) | ((s[i+2] - '0') << 3) | (s[i+3] - '0')
			b.WriteByte(val)
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
