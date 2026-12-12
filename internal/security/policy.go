package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

// Profile identifies a built-in security posture preset.
type Profile string

const (
	ProfilePermissive Profile = "permissive"
	ProfileHardened   Profile = "hardened"
	ProfileStrict     Profile = "strict"
)

// Capability identifies an individual feature or boundary controlled by Policy.
type Capability string

const (
	CapCommandHooks      Capability = "command_hooks"
	CapNotificationHooks Capability = "notification_hooks"
	CapDockerRead        Capability = "docker_read"
	CapDockerWrite       Capability = "docker_write"
	CapRunCommand        Capability = "run_command"
	CapFileSecrets       Capability = "file_secrets"
	CapSystemPaths       Capability = "system_paths"
	CapUnmountedPaths    Capability = "unmounted_paths"
)

var allCapabilities = []Capability{
	CapCommandHooks,
	CapNotificationHooks,
	CapDockerRead,
	CapDockerWrite,
	CapRunCommand,
	CapFileSecrets,
	CapSystemPaths,
	CapUnmountedPaths,
}

var validCapabilities = func() map[Capability]bool {
	m := make(map[Capability]bool, len(allCapabilities))
	for _, c := range allCapabilities {
		m[c] = true
	}
	return m
}()

var profileDefaults = map[Profile]map[Capability]bool{
	ProfilePermissive: {
		CapCommandHooks:      true,
		CapNotificationHooks: true,
		CapDockerRead:        true,
		CapDockerWrite:       true,
		CapRunCommand:        true,
		CapFileSecrets:       true,
		CapSystemPaths:       true,
		CapUnmountedPaths:    true,
	},
	ProfileHardened: {
		CapCommandHooks:      true,
		CapNotificationHooks: true,
		CapDockerRead:        true,
		CapDockerWrite:       false,
		CapRunCommand:        false,
		CapFileSecrets:       false,
		CapSystemPaths:       false,
		CapUnmountedPaths:    false,
	},
	ProfileStrict: {
		CapCommandHooks:      false,
		CapNotificationHooks: false,
		CapDockerRead:        true,
		CapDockerWrite:       false,
		CapRunCommand:        false,
		CapFileSecrets:       false,
		CapSystemPaths:       false,
		CapUnmountedPaths:    false,
	},
}

// Config specifies operator-supplied security policy parameters (from CLI flags / env vars).
type Config struct {
	Profile            string
	Allow              []string
	Deny               []string
	AllowedPaths       []string
	WritablePaths      []string
	DeniedPaths        []string
	SecretDirs         []string
	InternalDirs       []string
	ExternalConfigMode bool
	DetectMounts       func() (bool, []MountRoot, error) // optional override for testing
}

// Policy enforces capability gates and filesystem path restrictions.
type Policy struct {
	profile        Profile
	allowed        map[Capability]bool
	inContainer    bool
	allowedPaths   []string
	writablePaths  []string
	explicitDenied []string
	defaultDenied  []string
	internalDirs   []string
	secretDirs     []string
}

// PermissivePolicy returns a Policy with the default permissive profile and no path restrictions.
func PermissivePolicy() *Policy {
	p, _ := NewPolicy(Config{Profile: string(ProfilePermissive)})
	return p
}

// NewPolicy constructs and validates a Policy from cfg.
func NewPolicy(cfg Config) (*Policy, error) {
	profStr := strings.ToLower(strings.TrimSpace(cfg.Profile))
	if profStr == "" {
		profStr = string(ProfilePermissive)
	}
	prof := Profile(profStr)
	base, ok := profileDefaults[prof]
	if !ok {
		return nil, fmt.Errorf("unknown security profile %q (valid profiles: permissive, hardened, strict)", cfg.Profile)
	}

	allowed := make(map[Capability]bool, len(allCapabilities))
	for k, v := range base {
		allowed[k] = v
	}

	allowExplicit := make(map[Capability]bool)
	for _, raw := range cfg.Allow {
		c := Capability(strings.ToLower(strings.TrimSpace(raw)))
		if c == "" {
			continue
		}
		if !validCapabilities[c] {
			return nil, fmt.Errorf("unknown capability %q in security allow list", raw)
		}
		allowed[c] = true
		allowExplicit[c] = true
	}

	if cfg.ExternalConfigMode && !allowExplicit[CapRunCommand] {
		allowed[CapRunCommand] = false
	}

	for _, raw := range cfg.Deny {
		c := Capability(strings.ToLower(strings.TrimSpace(raw)))
		if c == "" {
			continue
		}
		if !validCapabilities[c] {
			return nil, fmt.Errorf("unknown capability %q in security deny list", raw)
		}
		allowed[c] = false
	}

	p := &Policy{
		profile: prof,
		allowed: allowed,
	}

	var err error
	if p.allowedPaths, err = canonicalizeList(cfg.AllowedPaths); err != nil {
		return nil, fmt.Errorf("invalid allowed path: %w", err)
	}
	if p.writablePaths, err = canonicalizeList(cfg.WritablePaths); err != nil {
		return nil, fmt.Errorf("invalid writable path: %w", err)
	}
	if p.explicitDenied, err = canonicalizeList(cfg.DeniedPaths); err != nil {
		return nil, fmt.Errorf("invalid denied path: %w", err)
	}
	if p.internalDirs, err = canonicalizeList(cfg.InternalDirs); err != nil {
		return nil, fmt.Errorf("invalid internal dir: %w", err)
	}

	detectFn := cfg.DetectMounts
	if detectFn == nil {
		detectFn = DetectMountRoots
	}
	inContainer, mounts, derr := detectFn()
	if derr == nil {
		p.inContainer = inContainer
		if inContainer && !p.Allows(CapUnmountedPaths) {
			userMounts := FilterUserMounts(mounts, p.internalDirs)
			if len(p.allowedPaths) == 0 {
				for _, m := range userMounts {
					p.allowedPaths = append(p.allowedPaths, m.Path)
				}
				sort.Strings(p.allowedPaths)
			}
			if len(p.writablePaths) == 0 {
				for _, m := range userMounts {
					if !m.ReadOnly {
						p.writablePaths = append(p.writablePaths, m.Path)
					}
				}
				sort.Strings(p.writablePaths)
			}
		}
	}

	p.defaultDenied = buildDefaultDeniedPaths(p.internalDirs)
	p.secretDirs = buildSecretDirs(cfg.SecretDirs)

	return p, nil
}

func buildDefaultDeniedPaths(internalDirs []string) []string {
	var raw []string
	if runtime.GOOS == "windows" {
		if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
			raw = append(raw, filepath.Join(sysRoot, "System32", "config"))
		}
	} else {
		raw = append(raw,
			"/proc",
			"/sys",
			"/dev",
			"/run/secrets",
			"/var/run/secrets",
			"/etc/shadow",
			"/etc/gshadow",
		)
	}
	out, _ := canonicalizeList(raw)
	for _, d := range internalDirs {
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

func buildSecretDirs(extra []string) []string {
	var raw []string
	if runtime.GOOS != "windows" {
		raw = append(raw, "/run/secrets")
	}
	if credDir := os.Getenv("CREDENTIALS_DIRECTORY"); credDir != "" {
		raw = append(raw, credDir)
	}
	raw = append(raw, extra...)
	dirs, _ := canonicalizeList(raw)
	return dirs
}

func canonicalizeList(raw []string) ([]string, error) {
	var out []string
	for _, r := range raw {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		c, err := canonicalizePath(r)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", r, err)
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (p *Policy) Profile() Profile {
	if p == nil {
		return ProfilePermissive
	}
	return p.profile
}

func (p *Policy) Allows(c Capability) bool {
	if p == nil {
		return true
	}
	return p.allowed[c]
}

// AllowedCapabilities returns a sorted slice of currently enabled capability names.
func (p *Policy) AllowedCapabilities() []string {
	if p == nil {
		p = PermissivePolicy()
	}
	var out []string
	for _, c := range allCapabilities {
		if p.allowed[c] {
			out = append(out, string(c))
		}
	}
	return out
}

func (p *Policy) AllowedPaths() []string  { return slices.Clone(p.allowedPaths) }
func (p *Policy) WritablePaths() []string { return slices.Clone(p.writablePaths) }
func (p *Policy) DeniedPaths() []string   { return slices.Clone(p.explicitDenied) }
func (p *Policy) SecretDirs() []string    { return slices.Clone(p.secretDirs) }

func isDefaultDeniedOverridden(deniedRoot, target string, allowList []string) bool {
	for _, a := range allowList {
		if isFilesystemRoot(a) {
			continue // '/' never implicitly grants /proc or Backrest state
		}
		if isPathWithin(a, deniedRoot) && isPathWithin(target, a) {
			return true
		}
	}
	return false
}

func (p *Policy) checkDeniedAndSystem(target, rawPath string, allowList []string, rejectInternalAncestors bool) error {
	for _, d := range p.explicitDenied {
		if isPathWithin(target, d) {
			return fmt.Errorf("path %q is denied by security policy", rawPath)
		}
	}
	if p.Allows(CapSystemPaths) {
		return nil
	}
	if isFilesystemRoot(target) {
		return fmt.Errorf("filesystem root %q is denied by security policy %q (use --allowed-paths or --security-allow=system_paths to override)", rawPath, p.profile)
	}
	for _, d := range p.defaultDenied {
		if isPathWithin(target, d) && !isDefaultDeniedOverridden(d, target, allowList) {
			return fmt.Errorf("system or internal path %q is denied by security policy %q", rawPath, p.profile)
		}
	}
	if rejectInternalAncestors {
		for _, intDir := range p.internalDirs {
			if isStrictAncestor(target, intDir) {
				return fmt.Errorf("path %q encompasses Backrest internal directory %q and is denied by security policy %q", rawPath, intDir, p.profile)
			}
		}
	}
	return nil
}

// CheckBackupPath verifies that rawPath is permitted as a backup source path.
func (p *Policy) CheckBackupPath(rawPath string) error {
	if p == nil {
		return nil
	}
	target, err := canonicalizePath(rawPath)
	if err != nil {
		return fmt.Errorf("invalid backup path %q: %w", rawPath, err)
	}
	if err := p.checkDeniedAndSystem(target, rawPath, p.allowedPaths, true); err != nil {
		return err
	}
	if len(p.allowedPaths) > 0 || (p.inContainer && !p.Allows(CapUnmountedPaths)) {
		for _, a := range p.allowedPaths {
			if isPathWithin(target, a) {
				return nil
			}
		}
		if len(p.allowedPaths) == 0 {
			return fmt.Errorf("backup path %q is denied: no mounted user volumes or --allowed-paths configured", rawPath)
		}
		return fmt.Errorf("backup path %q is outside allowed paths %v", rawPath, p.allowedPaths)
	}
	return nil
}

// CheckWritablePath verifies that rawPath is permitted as a restore target or local repo directory.
func (p *Policy) CheckWritablePath(rawPath string) error {
	if p == nil {
		return nil
	}
	target, err := canonicalizePath(rawPath)
	if err != nil {
		return fmt.Errorf("invalid writable path %q: %w", rawPath, err)
	}
	if err := p.checkDeniedAndSystem(target, rawPath, p.writablePaths, true); err != nil {
		return err
	}
	if len(p.writablePaths) > 0 || (p.inContainer && !p.Allows(CapUnmountedPaths)) {
		for _, w := range p.writablePaths {
			if isPathWithin(target, w) {
				return nil
			}
		}
		if len(p.writablePaths) == 0 {
			return fmt.Errorf("path %q is not writable under security policy %q (mount a writable volume or configure --writable-paths)", rawPath, p.profile)
		}
		return fmt.Errorf("path %q is outside writable paths %v", rawPath, p.writablePaths)
	}
	return nil
}

var remoteRepoSchemes = []string{
	"s3:", "sftp:", "rest:", "gs:", "azure:", "b2:", "swift:", "rclone:", "opendal:", "http:", "https:",
}

// CheckLocalRepoURI validates repo URI against WritablePaths when it refers to a local filesystem repository.
func (p *Policy) CheckLocalRepoURI(uri string) error {
	if p == nil {
		return nil
	}
	trimmed := strings.TrimSpace(uri)
	if trimmed == "" {
		return nil
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "local:") {
		return p.CheckWritablePath(trimmed[len("local:"):])
	}
	for _, scheme := range remoteRepoSchemes {
		if strings.HasPrefix(lower, scheme) {
			return nil
		}
	}
	return p.CheckWritablePath(trimmed)
}

func (p *Policy) allowsBrowse(rawPath string, allowAncestors bool) bool {
	if p == nil {
		return true
	}
	target, err := canonicalizePath(rawPath)
	if err != nil {
		return false
	}
	for _, d := range p.explicitDenied {
		if isPathWithin(target, d) {
			return false
		}
	}
	if !p.Allows(CapSystemPaths) {
		for _, d := range p.defaultDenied {
			if isPathWithin(target, d) && !isDefaultDeniedOverridden(d, target, p.allowedPaths) {
				return false
			}
		}
	}
	if len(p.allowedPaths) > 0 || (p.inContainer && !p.Allows(CapUnmountedPaths)) {
		if len(p.allowedPaths) == 0 {
			return false
		}
		for _, a := range p.allowedPaths {
			if isPathWithin(target, a) {
				return true
			}
			if allowAncestors && isStrictAncestor(target, a) {
				return true
			}
		}
		return false
	}
	return true
}

// AllowsBrowseDir reports whether PathAutocomplete may list entries in rawDir.
func (p *Policy) AllowsBrowseDir(rawDir string) bool {
	return p.allowsBrowse(rawDir, true)
}

// AllowsBrowseEntry reports whether PathAutocomplete may return rawEntry in results.
func (p *Policy) AllowsBrowseEntry(rawEntry string) bool {
	return p.allowsBrowse(rawEntry, true)
}

// CheckSecretFilePath validates ${file:...} paths when CapFileSecrets is denied.
func (p *Policy) CheckSecretFilePath(rawPath string) error {
	if p == nil || p.Allows(CapFileSecrets) {
		return nil
	}
	target, err := canonicalizePath(rawPath)
	if err != nil {
		return fmt.Errorf("invalid secret file path %q: %w", rawPath, err)
	}
	for _, d := range p.explicitDenied {
		if isPathWithin(target, d) {
			return fmt.Errorf("secret file %q is denied by security policy", rawPath)
		}
	}
	for _, dir := range p.secretDirs {
		if isPathWithin(target, dir) {
			return nil
		}
	}
	return fmt.Errorf("secret file %q is outside allowed secret directories %v under security profile %q", rawPath, p.secretDirs, p.profile)
}

// ToProto converts Policy into its CapabilitiesResponse.SecurityInfo representation.
func (p *Policy) ToProto() *v1.CapabilitiesResponse_SecurityInfo {
	if p == nil {
		p = PermissivePolicy()
	}
	return &v1.CapabilitiesResponse_SecurityInfo{
		Profile:             string(p.profile),
		AllowedCapabilities: p.AllowedCapabilities(),
		AllowedPaths:        slices.Clone(p.allowedPaths),
		WritablePaths:       slices.Clone(p.writablePaths),
		DeniedPaths:         slices.Clone(p.explicitDenied),
	}
}

// FilterUserMounts removes mounts that belong to Backrest's own internal state
// directories or an exact mount of the system temp directory.
func FilterUserMounts(mounts []MountRoot, internalDirs []string) []MountRoot {
	var cleanInternal []string
	for _, d := range internalDirs {
		if d == "" {
			continue
		}
		if c, err := canonicalizePath(d); err == nil {
			cleanInternal = append(cleanInternal, c)
		}
	}
	var cleanTmp string
	if tmp := os.TempDir(); tmp != "" {
		if c, err := canonicalizePath(tmp); err == nil {
			cleanTmp = c
		}
	}

	var out []MountRoot
	for _, m := range mounts {
		c, err := canonicalizePath(m.Path)
		if err != nil {
			c = filepath.Clean(m.Path)
		}
		if cleanTmp != "" && c == cleanTmp {
			continue
		}
		skip := false
		for _, intDir := range cleanInternal {
			if isPathWithin(c, intDir) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, MountRoot{Path: c, ReadOnly: m.ReadOnly})
		}
	}
	return out
}

func isFilesystemRoot(p string) bool {
	return filepath.Dir(p) == p
}

func isPathWithin(target, root string) bool {
	if root == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func isStrictAncestor(candidate, child string) bool {
	return candidate != child && isPathWithin(child, candidate)
}

func canonicalizePath(raw string) (string, error) {
	return canonicalizePathDepth(raw, 0)
}

func canonicalizePathDepth(raw string, depth int) (string, error) {
	if depth > 40 {
		return "", errors.New("too many levels of symbolic links")
	}
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("path is empty")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(abs)

	cur := clean
	var suffix []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			parts := append([]string{resolved}, suffix...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		// Handle dangling symlinks by resolving the symlink target rather than treating it as literal.
		if info, lerr := os.Lstat(cur); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			if linkTarget, rerr := os.Readlink(cur); rerr == nil {
				if !filepath.IsAbs(linkTarget) {
					linkTarget = filepath.Join(filepath.Dir(cur), linkTarget)
				}
				resolvedTarget, cerr := canonicalizePathDepth(linkTarget, depth+1)
				if cerr != nil {
					return "", cerr
				}
				parts := append([]string{resolvedTarget}, suffix...)
				return filepath.Clean(filepath.Join(parts...)), nil
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean, nil
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		cur = parent
	}
}
