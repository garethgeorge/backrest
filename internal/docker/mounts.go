package docker

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

// PathMapping maps a host filesystem path prefix to a mount path inside Backrest's own container.
type PathMapping struct {
	HostSource    string
	ContainerDest string
}

var hexContainerIDRegexp = regexp.MustCompile(`([a-f0-9]{64})`)

// DetectSelfContainer reports whether Backrest appears to be running inside a Docker/Podman
// container and returns host-to-container mount mappings from its own container inspect record.
func DetectSelfContainer(containers []ContainerInspect) (bool, []PathMapping) {
	inContainerEnv := fileExists("/.dockerenv") || fileExists("/run/.containerenv")
	selfID := readSelfContainerID()
	hostname, _ := os.Hostname()
	return detectSelfContainerWith(inContainerEnv, selfID, hostname, containers)
}

// IsSelfContainer reports whether insp appears to be the Backrest process's own container.
func IsSelfContainer(insp ContainerInspect) bool {
	inContainerEnv := fileExists("/.dockerenv") || fileExists("/run/.containerenv")
	selfID := readSelfContainerID()
	hostname, _ := os.Hostname()
	return isSelfContainerWith(inContainerEnv, selfID, hostname, insp)
}

func isSelfContainerWith(inContainerEnv bool, selfID, hostname string, insp ContainerInspect) bool {
	if (!inContainerEnv && selfID == "") || insp.ID == "" {
		return false
	}
	if selfID != "" {
		return insp.ID == selfID || strings.HasPrefix(insp.ID, selfID) || strings.HasPrefix(selfID, insp.ID)
	}
	return inContainerEnv && hostname != "" && ShortID(insp.ID) == hostname
}

func detectSelfContainerWith(inContainerEnv bool, selfID, hostname string, containers []ContainerInspect) (bool, []PathMapping) {
	if !inContainerEnv && selfID == "" {
		return false, nil
	}

	var matched *ContainerInspect
	for i := range containers {
		if isSelfContainerWith(inContainerEnv, selfID, hostname, containers[i]) {
			matched = &containers[i]
			break
		}
	}

	// Returning true with empty mappings when Backrest is inside a container we
	// couldn't match prevents TranslateHostPath from falling back to host paths.
	if matched == nil {
		return true, nil
	}

	var mappings []PathMapping
	for _, mp := range matched.Mounts {
		if (mp.Type != "bind" && mp.Type != "volume") || mp.Source == "" || mp.Destination == "" {
			continue
		}
		mappings = append(mappings, PathMapping{
			HostSource:    cleanDockerPath(mp.Source),
			ContainerDest: cleanDockerPath(mp.Destination),
		})
	}

	sort.Slice(mappings, func(i, j int) bool {
		if len(mappings[i].HostSource) != len(mappings[j].HostSource) {
			return len(mappings[i].HostSource) > len(mappings[j].HostSource)
		}
		return mappings[i].HostSource < mappings[j].HostSource
	})

	return true, mappings
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func readSelfContainerID() string {
	if data, err := os.ReadFile("/proc/self/cgroup"); err == nil {
		if id := parseSelfContainerIDFromCgroup(string(data)); id != "" {
			return id
		}
	}
	if data, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		if id := parseSelfContainerIDFromMountInfo(string(data)); id != "" {
			return id
		}
	}
	return ""
}

func parseSelfContainerIDFromCgroup(data string) string {
	for _, line := range strings.Split(data, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		cgroupPath := parts[2]
		if strings.Contains(cgroupPath, "docker") ||
			strings.Contains(cgroupPath, "containerd") ||
			strings.Contains(cgroupPath, "libpod") ||
			strings.Contains(cgroupPath, "crio") {
			if m := hexContainerIDRegexp.FindString(cgroupPath); m != "" {
				return m
			}
		}
	}
	return ""
}

func parseSelfContainerIDFromMountInfo(data string) string {
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mountRoot := fields[3]
		mountPoint := fields[4]
		switch mountPoint {
		case "/etc/hostname", "/etc/hosts", "/etc/resolv.conf", "/run/.containerenv":
			if strings.Contains(mountRoot, "docker") ||
				strings.Contains(mountRoot, "containerd") ||
				strings.Contains(mountRoot, "libpod") ||
				strings.Contains(mountRoot, "containers/") ||
				strings.Contains(mountRoot, "sandboxes/") {
				if m := hexContainerIDRegexp.FindString(mountRoot); m != "" {
					return m
				}
			}
		}
	}
	return ""
}

func isWindowsStylePath(p string) bool {
	if len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) {
		return true
	}
	return strings.Contains(p, "\\")
}

func cleanDockerPath(p string) string {
	if isWindowsStylePath(p) {
		if os.PathSeparator == '\\' {
			return filepath.Clean(p)
		}
		norm := strings.ReplaceAll(p, "\\", "/")
		cleaned := path.Clean(norm)
		if len(cleaned) == 2 && cleaned[1] == ':' && len(norm) > 2 && norm[2] == '/' {
			return cleaned + "\\"
		}
		return strings.ReplaceAll(cleaned, "/", "\\")
	}
	return path.Clean(p)
}

func joinDockerPath(base, rel string) string {
	if isWindowsStylePath(base) {
		if os.PathSeparator == '\\' {
			return filepath.Join(base, filepath.FromSlash(rel))
		}
		cleaned := path.Join(strings.ReplaceAll(base, "\\", "/"), rel)
		return strings.ReplaceAll(cleaned, "/", "\\")
	}
	return path.Join(base, rel)
}

// TranslateHostPath maps a Docker host path into Backrest's filesystem namespace.
// When Backrest runs directly on the host (inContainer == false), the cleaned host path is returned.
func TranslateHostPath(hostPath string, inContainer bool, mappings []PathMapping) (string, bool) {
	if strings.TrimSpace(hostPath) == "" {
		return "", false
	}
	cleanHost := cleanDockerPath(hostPath)
	if !inContainer {
		return cleanHost, true
	}

	normHost := strings.ReplaceAll(cleanHost, "\\", "/")
	for _, m := range mappings {
		src := cleanDockerPath(m.HostSource)
		dst := cleanDockerPath(m.ContainerDest)
		normSrc := strings.ReplaceAll(src, "\\", "/")
		if normSrc == "/" {
			rel := strings.TrimPrefix(normHost, "/")
			return joinDockerPath(dst, rel), true
		}
		caseInsensitive := isWindowsStylePath(cleanHost) || isWindowsStylePath(src)
		if normHost == normSrc || (caseInsensitive && strings.EqualFold(normHost, normSrc)) {
			return dst, true
		}
		prefix := strings.TrimSuffix(normSrc, "/") + "/"
		if strings.HasPrefix(normHost, prefix) || (caseInsensitive && len(normHost) >= len(prefix) && strings.EqualFold(normHost[:len(prefix)], prefix)) {
			rel := normHost[len(prefix):]
			return joinDockerPath(dst, rel), true
		}
	}
	return "", false
}

// ProbeReadable reports whether p is a readable regular file or directory for the current user.
// Non-regular files such as FIFOs, sockets, and device nodes return false immediately without blocking.
func ProbeReadable(p string) bool {
	info, err := os.Stat(p)
	if err != nil {
		return false
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

var exactSystemPaths = map[string]bool{
	"/etc/localtime":   true,
	"/etc/timezone":    true,
	"/etc/hosts":       true,
	"/etc/resolv.conf": true,
}

func isVirtualSystemFS(dest, src string) bool {
	for _, raw := range []string{dest, src} {
		if raw == "" {
			continue
		}
		clean := path.Clean("/" + strings.TrimPrefix(raw, "/"))
		if clean == "/proc" || clean == "/sys" || clean == "/dev" {
			return true
		}
		for _, prefix := range []string{"/proc/", "/sys/", "/dev/"} {
			if strings.HasPrefix(clean, prefix) {
				return true
			}
		}
	}
	return false
}

func isSystemMountPath(dest, src string) bool {
	for _, raw := range []string{dest, src} {
		if raw == "" {
			continue
		}
		clean := path.Clean("/" + strings.TrimPrefix(raw, "/"))
		if exactSystemPaths[clean] {
			return true
		}
	}
	return false
}

func isAutoSyncEligibleNeedsMount(mp MountPoint) bool {
	return !isSystemMountPath(mp.Destination, mp.Source) && !(mp.Type == "bind" && !mp.RW)
}

func formatMountHint(m MountPoint, inContainer bool) string {
	cleanSrc := cleanDockerPath(m.Source)
	hasSrc := strings.TrimSpace(m.Source) != "" && cleanSrc != "."
	if inContainer {
		if m.Type == "volume" || cleanSrc == "/var/lib/docker/volumes" || strings.HasPrefix(cleanSrc, "/var/lib/docker/volumes/") {
			return "Mount /var/lib/docker/volumes:/var/lib/docker/volumes:ro into the Backrest container"
		}
		if hasSrc {
			return fmt.Sprintf("Mount %s:%s:ro into the Backrest container", cleanSrc, cleanSrc)
		}
		return fmt.Sprintf("Mount the host source for %s read-only into the Backrest container", m.Destination)
	}
	if hasSrc {
		return fmt.Sprintf("Path %s is not readable by the Backrest process user", cleanSrc)
	}
	return fmt.Sprintf("Mount %s is not readable by the Backrest process user", m.Destination)
}

// ClassifyMount determines recommendation status and whether Backrest can directly read a container mount.
func ClassifyMount(m MountPoint, inContainer bool, mappings []PathMapping, probe func(string) bool) *v1.DockerMount {
	if probe == nil {
		probe = ProbeReadable
	}

	out := &v1.DockerMount{
		Type:        m.Type,
		Name:        m.Name,
		Source:      m.Source,
		Destination: m.Destination,
		Rw:          m.RW,
		Recommended: true,
	}

	switch {
	case m.Type == "tmpfs":
		out.AccessMode = v1.DockerMount_ACCESS_UNAVAILABLE
		out.Recommended = false
		out.SkipReason = "tmpfs"
		return out
	case strings.HasSuffix(m.Source, ".sock") || strings.HasSuffix(m.Destination, ".sock"):
		out.AccessMode = v1.DockerMount_ACCESS_UNAVAILABLE
		out.Recommended = false
		out.SkipReason = "socket"
		return out
	case isVirtualSystemFS(m.Destination, m.Source):
		out.AccessMode = v1.DockerMount_ACCESS_UNAVAILABLE
		out.Recommended = false
		out.SkipReason = "system path"
		return out
	case isSystemMountPath(m.Destination, m.Source):
		out.Recommended = false
		out.SkipReason = "system path"
	case m.Type == "bind" && !m.RW:
		out.Recommended = false
		out.SkipReason = "read-only"
	}

	if translated, ok := TranslateHostPath(m.Source, inContainer, mappings); ok && probe(translated) {
		out.AccessMode = v1.DockerMount_ACCESS_DIRECT
		out.ResolvedPath = translated
		return out
	}

	if m.Type == "volume" || m.Type == "bind" {
		out.AccessMode = v1.DockerMount_ACCESS_NEEDS_MOUNT
		out.Recommended = false
		out.SkipReason = "not readable"
		out.MountHint = formatMountHint(m, inContainer)
		return out
	}

	out.AccessMode = v1.DockerMount_ACCESS_UNAVAILABLE
	out.Recommended = false
	return out
}

var databaseImageNames = map[string]bool{
	"postgres":    true,
	"postgis":     true,
	"timescaledb": true,
	"pgvector":    true,
	"mariadb":     true,
	"mysql":       true,
	"percona":     true,
	"mongo":       true,
	"mongodb":     true,
	"redis":       true,
	"valkey":      true,
	"keydb":       true,
	"influxdb":    true,
	"clickhouse":  true,
	"couchdb":     true,
	"neo4j":       true,
	"cockroach":   true,
	"mssql":       true,
}

// IsDatabaseImage checks if a container image name refers to a well-known database engine.
func IsDatabaseImage(image string) bool {
	ref := strings.TrimSpace(image)
	if ref == "" {
		return false
	}
	if withoutDigest, _, ok := strings.Cut(ref, "@"); ok {
		ref = withoutDigest
	}
	base := path.Base(ref)
	if name, _, ok := strings.Cut(base, ":"); ok {
		base = name
	}
	return databaseImageNames[strings.ToLower(base)]
}

// SelectEffectiveMounts filters classified mounts according to a container target configuration.
func SelectEffectiveMounts(cfg *v1.DockerContainerTarget, mounts []*v1.DockerMount) []*v1.DockerMount {
	if cfg == nil {
		return nil
	}

	included := make(map[string]bool, len(cfg.MountDestinations))
	for _, d := range cfg.MountDestinations {
		included[d] = true
	}
	excluded := make(map[string]bool, len(cfg.ExcludedMountDestinations))
	for _, d := range cfg.ExcludedMountDestinations {
		excluded[d] = true
	}

	var selected []*v1.DockerMount
	for _, mt := range mounts {
		if mt.AccessMode != v1.DockerMount_ACCESS_DIRECT {
			continue
		}
		if cfg.AutoSyncMounts {
			if excluded[mt.Destination] {
				continue
			}
			if mt.Recommended || included[mt.Destination] {
				selected = append(selected, mt)
			}
			continue
		}
		if included[mt.Destination] {
			selected = append(selected, mt)
		}
	}

	slices.SortFunc(selected, func(a, b *v1.DockerMount) int {
		return strings.Compare(a.Destination, b.Destination)
	})
	return selected
}
