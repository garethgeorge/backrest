package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/google/shlex"
	"google.golang.org/protobuf/proto"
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
	CapRunCommand         Capability = "run_command"
	CapUnrestrictedFlags  Capability = "unrestricted_flags"
	CapUnsandboxedExec    Capability = "unsandboxed_exec"
	CapSubprocessBackends Capability = "subprocess_backends"
	CapUnrestrictedEnv    Capability = "unrestricted_env"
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
	CapUnrestrictedFlags,
	CapUnsandboxedExec,
	CapSubprocessBackends,
	CapUnrestrictedEnv,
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
		CapRunCommand:         true,
		CapUnrestrictedFlags:  true,
		CapUnsandboxedExec:    true,
		CapSubprocessBackends: true,
		CapUnrestrictedEnv:    true,
		CapFileSecrets:       true,
		CapSystemPaths:       true,
		CapUnmountedPaths:    true,
	},
	ProfileHardened: {
		CapCommandHooks:      false,
		CapNotificationHooks: true,
		CapDockerRead:        true,
		CapDockerWrite:       false,
		CapRunCommand:         false,
		CapUnrestrictedFlags:  false,
		CapUnsandboxedExec:    false,
		CapSubprocessBackends: false,
		CapUnrestrictedEnv:    false,
		CapFileSecrets:       false,
		CapSystemPaths:       false,
		CapUnmountedPaths:    false,
	},
	ProfileStrict: {
		CapCommandHooks:      false,
		CapNotificationHooks: false,
		CapDockerRead:        false,
		CapDockerWrite:       false,
		CapRunCommand:         false,
		CapUnrestrictedFlags:  false,
		CapUnsandboxedExec:    false,
		CapSubprocessBackends: false,
		CapUnrestrictedEnv:    false,
		CapFileSecrets:       false,
		CapSystemPaths:       false,
		CapUnmountedPaths:    false,
	},
}

// ErrPolicyViolation is a sentinel error matched by any *PolicyError via errors.Is.
var ErrPolicyViolation = errors.New("security policy violation")

// PolicyError describes an action or configuration rejected by Policy along with
// the active profile, required capability (if any), and remediation hint.
type PolicyError struct {
	Profile    Profile
	Capability Capability
	Message    string
	Hint       string
}

func (e *PolicyError) Error() string {
	if e == nil {
		return ""
	}
	if e.Hint != "" {
		return fmt.Sprintf("%s (%s)", e.Message, e.Hint)
	}
	return e.Message
}

func (e *PolicyError) Is(target error) bool {
	return target == ErrPolicyViolation
}

func allowCapabilityHint(c Capability) string {
	if c == "" {
		return "adjust security profile overrides to allow this operation"
	}
	return fmt.Sprintf("pass --security-allow=%s or set BACKREST_SECURITY_ALLOW=%s to enable", c, c)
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
	SandboxBinPath     string
	DetectMounts       func() (bool, []MountRoot, error) // optional override for testing
}

// Policy enforces capability gates, flag/env allowlists, and filesystem path restrictions.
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
	sandboxBinPath string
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
		profile:        prof,
		allowed:        allowed,
		sandboxBinPath: strings.TrimSpace(cfg.SandboxBinPath),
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
	if c == "" {
		return false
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

// SandboxSpec describes per-invocation kernel sandbox parameters for a repository engine process.
type SandboxSpec struct {
	AllowFork bool
	ROPaths   []string
	RWPaths   []string
}

// SeccompActive reports whether policy enables the Linux seccomp-bpf no-fork filter.
func (p *Policy) SeccompActive() bool {
	return p != nil && !p.Allows(CapUnsandboxedExec) && p.sandboxBinPath != "" && SeccompSupported()
}

// LandlockActive reports whether policy enables Linux Landlock filesystem confinement.
func (p *Policy) LandlockActive() bool {
	return p != nil && !p.Allows(CapUnsandboxedExec) && p.sandboxBinPath != "" && LandlockSupported()
}

func dedupNonEmptyPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, raw := range paths {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		cleaned := filepath.Clean(raw)
		if _, ok := seen[cleaned]; ok {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}
	return out
}

// BuildSandboxPrefix returns the `--sandbox-exec` wrapper prefix for a single
// repository command invocation, combining seccomp no-fork (unless AllowFork is true)
// and Landlock filesystem confinement when supported and enabled by policy.
func (p *Policy) BuildSandboxPrefix(spec SandboxSpec) []string {
	if p == nil || p.Allows(CapUnsandboxedExec) || p.sandboxBinPath == "" {
		return nil
	}
	useNoFork := !spec.AllowFork && SeccompSupported()
	useLandlock := LandlockSupported()
	if !useNoFork && !useLandlock {
		return nil
	}
	args := []string{p.sandboxBinPath, "--sandbox-exec"}
	if useNoFork {
		args = append(args, "--no-fork")
	}
	if useLandlock {
		args = append(args, "--landlock")
		for _, rw := range dedupNonEmptyPaths(spec.RWPaths) {
			args = append(args, "--rw", rw)
		}
		roAll := make([]string, 0, len(spec.ROPaths)+len(p.secretDirs))
		roAll = append(roAll, spec.ROPaths...)
		roAll = append(roAll, p.secretDirs...)
		for _, ro := range dedupNonEmptyPaths(roAll) {
			args = append(args, "--ro", ro)
		}
	}
	args = append(args, "--")
	return args
}

// SandboxPrefix returns the default `--sandbox-exec` command wrapper prefix when
// CapUnsandboxedExec is denied and kernel sandboxing is supported.
func (p *Policy) SandboxPrefix() []string {
	return p.BuildSandboxPrefix(SandboxSpec{})
}

func (p *Policy) newViolation(cap Capability, msg, hint string) error {
	return &PolicyError{
		Profile:    p.Profile(),
		Capability: cap,
		Message:    msg,
		Hint:       hint,
	}
}

// RequireCapability returns a *PolicyError when cap is denied by p.
func (p *Policy) RequireCapability(cap Capability, msg string) error {
	if p == nil || p.Allows(cap) {
		return nil
	}
	return p.newViolation(cap, msg, allowCapabilityHint(cap))
}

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
			return p.newViolation("", fmt.Sprintf("path %q is denied by security policy", rawPath), fmt.Sprintf("remove %q from --denied-paths", d))
		}
	}
	if p.Allows(CapSystemPaths) {
		return nil
	}
	if isFilesystemRoot(target) {
		return p.newViolation(
			CapSystemPaths,
			fmt.Sprintf("filesystem root %q is denied by security policy %q", rawPath, p.profile),
			fmt.Sprintf("configure --allowed-paths or %s", allowCapabilityHint(CapSystemPaths)),
		)
	}
	for _, d := range p.defaultDenied {
		if isPathWithin(target, d) && !isDefaultDeniedOverridden(d, target, allowList) {
			return p.newViolation(
				CapSystemPaths,
				fmt.Sprintf("system or internal path %q is denied by security policy %q", rawPath, p.profile),
				allowCapabilityHint(CapSystemPaths),
			)
		}
	}
	if rejectInternalAncestors {
		for _, intDir := range p.internalDirs {
			if isStrictAncestor(target, intDir) {
				return p.newViolation(
					CapSystemPaths,
					fmt.Sprintf("path %q encompasses Backrest internal directory %q and is denied by security policy %q", rawPath, intDir, p.profile),
					"choose a narrower path outside Backrest's state directories",
				)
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
		return p.newViolation("", fmt.Sprintf("invalid backup path %q: %v", rawPath, err), "provide a valid filesystem path")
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
			return p.newViolation(
				CapUnmountedPaths,
				fmt.Sprintf("backup path %q is denied: no mounted user volumes or --allowed-paths configured", rawPath),
				fmt.Sprintf("mount a volume, set --allowed-paths, or %s", allowCapabilityHint(CapUnmountedPaths)),
			)
		}
		return p.newViolation(
			"",
			fmt.Sprintf("backup path %q is outside allowed paths %v", rawPath, p.allowedPaths),
			fmt.Sprintf("choose a path under %v or add it to --allowed-paths", p.allowedPaths),
		)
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
		return p.newViolation("", fmt.Sprintf("invalid writable path %q: %v", rawPath, err), "provide a valid filesystem path")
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
			return p.newViolation(
				CapUnmountedPaths,
				fmt.Sprintf("path %q is not writable under security policy %q", rawPath, p.profile),
				"mount a writable volume or configure --writable-paths",
			)
		}
		return p.newViolation(
			"",
			fmt.Sprintf("path %q is outside writable paths %v", rawPath, p.writablePaths),
			fmt.Sprintf("choose a destination under %v or update --writable-paths", p.writablePaths),
		)
	}
	return nil
}

var remoteRepoSchemes = []string{
	"s3:", "rest:", "gs:", "azure:", "b2:", "swift:", "http:", "https:",
}

var remoteOpenDALServices = map[string]bool{
	"s3":     true,
	"gcs":    true,
	"azblob": true,
	"azdls":  true,
	"b2":     true,
	"cos":    true,
	"obs":    true,
	"oss":    true,
	"swift":  true,
	"webdav": true,
	"http":   true,
	"https":  true,
	"ftp":    true,
	"ftps":   true,
}

func parseOpenDALService(uri string) (service string, isOpenDAL bool) {
	lower := strings.ToLower(strings.TrimSpace(uri))
	rest, ok := strings.CutPrefix(lower, "opendal:")
	if !ok {
		return "", false
	}
	rest = strings.TrimLeft(rest, "/")
	if idx := strings.IndexAny(rest, ":/?# \t"); idx != -1 {
		rest = rest[:idx]
	}
	return rest, true
}

func isOpenDALLocalService(service string) bool {
	return service == "fs" || service == "local"
}

func isOpenDALLocalURI(uri string) bool {
	svc, ok := parseOpenDALService(uri)
	return ok && isOpenDALLocalService(svc)
}

// IsSubprocessBackendURI reports whether uri uses a repository backend (sftp: or rclone:)
// that requires the backup engine binary to spawn helper subprocesses (ssh / rclone).
func IsSubprocessBackendURI(uri string) bool {
	lower := strings.ToLower(strings.TrimSpace(uri))
	return strings.HasPrefix(lower, "sftp:") || strings.HasPrefix(lower, "rclone:")
}

// LocalRepoRoot returns the local filesystem root directory backing uri (or ""
// if uri targets a remote backend such as s3:, rest:, or sftp:).
func LocalRepoRoot(uri string, envVars []string) string {
	trimmed := strings.TrimSpace(uri)
	if trimmed == "" || IsSubprocessBackendURI(trimmed) {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if svc, isOpenDAL := parseOpenDALService(trimmed); isOpenDAL {
		if !isOpenDALLocalService(svc) {
			return ""
		}
		var root string
		for _, e := range envVars {
			k, v, ok := strings.Cut(e, "=")
			if ok && strings.TrimSpace(k) == "OPENDAL_ROOT" {
				root = strings.TrimSpace(v)
			}
		}
		if root == "" {
			root = strings.TrimSpace(os.Getenv("OPENDAL_ROOT"))
		}
		return root
	}
	if strings.HasPrefix(lower, "local:") {
		return strings.TrimSpace(trimmed[len("local:"):])
	}
	for _, scheme := range remoteRepoSchemes {
		if strings.HasPrefix(lower, scheme) {
			return ""
		}
	}
	return trimmed
}

func (p *Policy) checkRepoURI(uri string, envVars []string) error {
	if p == nil {
		return nil
	}
	trimmed := strings.TrimSpace(uri)
	if trimmed == "" {
		return nil
	}
	lower := strings.ToLower(trimmed)

	if IsSubprocessBackendURI(trimmed) {
		if !p.Allows(CapSubprocessBackends) {
			return p.newViolation(
				CapSubprocessBackends,
				fmt.Sprintf("repository URI %q requires external subprocess backend (ssh/rclone), which is disabled under security profile %q", trimmed, p.profile),
				allowCapabilityHint(CapSubprocessBackends),
			)
		}
		return nil
	}

	if svc, isOpenDAL := parseOpenDALService(trimmed); isOpenDAL {
		if isOpenDALLocalService(svc) {
			var roots []string
			for _, e := range envVars {
				k, v, ok := strings.Cut(e, "=")
				if !ok || strings.TrimSpace(k) != "OPENDAL_ROOT" {
					continue
				}
				roots = append(roots, v)
			}
			if len(roots) == 0 {
				if envRoot := os.Getenv("OPENDAL_ROOT"); envRoot != "" {
					roots = append(roots, envRoot)
				} else {
					roots = append(roots, "/")
				}
			}
			for _, r := range roots {
				if err := p.CheckWritablePath(r); err != nil {
					return err
				}
			}
			return nil
		}
		if remoteOpenDALServices[svc] {
			return nil
		}
		if !p.Allows(CapUnrestrictedFlags) {
			return p.newViolation(
				CapUnrestrictedFlags,
				fmt.Sprintf("opendal service %q in repository URI %q is not in the remote allowlist under security profile %q", svc, trimmed, p.profile),
				allowCapabilityHint(CapUnrestrictedFlags),
			)
		}
		return nil
	}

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

// CheckRepoURI validates a repository URI (without repo env context, e.g. quick checks).
func (p *Policy) CheckRepoURI(uri string) error {
	return p.checkRepoURI(uri, nil)
}

// CheckLocalRepoURI validates repo URI against security policy and WritablePaths.
func (p *Policy) CheckLocalRepoURI(uri string) error {
	return p.CheckRepoURI(uri)
}

var allowedBoolFlags = map[string]bool{
	"--no-cache":              true,
	"--cleanup-cache":         true,
	"--one-file-system":       true,
	"-x":                      true,
	"--exclude-caches":        true,
	"--ignore-inode":          true,
	"--ignore-ctime":          true,
	"--skip-if-unchanged":     true,
	"--insecure-tls":          true,
	"--insecure-no-password":  true,
	"--verbose":               true,
	"-v":                      true,
	"-vv":                     true,
	"-vvv":                    true,
	"--quiet":                 true,
	"-q":                      true,
	"-qq":                     true,
	"-qqq":                    true,
	"--no-lock":               true,
	"--json":                  true,
	"--dry-run":               true,
	"--no-scan":               true,
	"--with-atime":            true,
	"--force":                 true,
	"--ignore-xattrs":         true,
}

var allowedValueFlags = map[string]bool{
	"--compression":         true,
	"--pack-size":           true,
	"--limit-upload":        true,
	"--limit-download":      true,
	"--exclude-larger-than": true,
	"--exclude-if-present":  true,
	"--read-concurrency":    true,
	"--retry-lock":          true,
	"--tag":                 true,
	"--host":                true,
	"-H":                    true,
	"--group-by":            true,
	"--exclude":             true,
	"-e":                    true,
	"--iexclude":            true,
	"--glob":                true,
	"--iglob":               true,
	"--filter-tags":         true,
	"--keep-marked":         true,
}

// allowedOptionKeys enumerates the non-subprocess backend keys from `restic options`
// permitted under CapUnrestrictedFlags=false (explicitly excluding sftp.*, rclone.*,
// and s3.unsafe-anonymous-auth).
var allowedOptionKeys = map[string]bool{
	// S3
	"s3.bucket-lookup":     true,
	"s3.connections":       true,
	"s3.disable-dualstack": true,
	"s3.enable-restore":    true,
	"s3.layout":            true,
	"s3.list-objects-v1":   true,
	"s3.region":            true,
	"s3.restore-days":      true,
	"s3.restore-tier":      true,
	"s3.restore-timeout":   true,
	"s3.retries":           true,
	"s3.storage-class":     true,

	// Azure
	"azure.access-tier": true,
	"azure.connections": true,

	// Backblaze B2
	"b2.connections": true,

	// Google Cloud Storage
	"gs.connections": true,
	"gs.region":      true,

	// OpenStack Swift
	"swift.connections": true,

	// REST server & local
	"rest.connections":  true,
	"local.connections": true,
}

// safeOptionValueRe restricts -o/--option values to a single unquoted scalar token
// (no commas, whitespace, quotes, or newlines), eliminating pflag CSV parser differentials.
var safeOptionValueRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func (p *Policy) flagViolation(format string, args ...any) error {
	return p.newViolation(CapUnrestrictedFlags, fmt.Sprintf(format, args...), allowCapabilityHint(CapUnrestrictedFlags))
}

func (p *Policy) checkOptionFlag(rawOpt string) error {
	key, val, ok := strings.Cut(rawOpt, "=")
	if !ok {
		return p.flagViolation("backend option %q must be in key=value form under security profile %q", rawOpt, p.profile)
	}
	key = strings.ToLower(key)
	if !allowedOptionKeys[key] {
		return p.flagViolation("backend option %q is not allowlisted under security profile %q", key, p.profile)
	}
	if !safeOptionValueRe.MatchString(val) {
		return p.flagViolation("backend option %q has disallowed value %q under security profile %q (pass each option as a separate -o key=value flag)", key, val, p.profile)
	}
	return nil
}

func extractInlineOption(tok string) (string, bool) {
	if optVal, ok := strings.CutPrefix(tok, "--option="); ok {
		return optVal, true
	}
	if optVal, ok := strings.CutPrefix(tok, "-o"); ok && optVal != "" {
		return optVal, true
	}
	return "", false
}

func (p *Policy) checkFlags(rawFlags []string, kind string) error {
	if p == nil || p.Allows(CapUnrestrictedFlags) {
		return nil
	}
	var tokens []string
	for _, raw := range rawFlags {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		args, err := shlex.Split(raw)
		if err != nil {
			return p.flagViolation("malformed %s flag %q (%v) rejected under security profile %q", kind, raw, err, p.profile)
		}
		tokens = append(tokens, args...)
	}

	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if allowedBoolFlags[tok] {
			continue
		}
		if optVal, ok := extractInlineOption(tok); ok {
			if err := p.checkOptionFlag(optVal); err != nil {
				return err
			}
			continue
		}
		if tok == "--option" || tok == "-o" {
			if i+1 >= len(tokens) {
				return p.flagViolation("%s flag %q is missing a value under security profile %q", kind, tok, p.profile)
			}
			i++
			if err := p.checkOptionFlag(tokens[i]); err != nil {
				return err
			}
			continue
		}
		if name, _, hasEq := strings.Cut(tok, "="); hasEq {
			if !allowedValueFlags[name] {
				return p.flagViolation("%s flag %q is not allowlisted under security profile %q", kind, tok, p.profile)
			}
			continue
		}
		if allowedValueFlags[tok] {
			if i+1 >= len(tokens) {
				return p.flagViolation("%s flag %q is missing a value under security profile %q", kind, tok, p.profile)
			}
			val := tokens[i+1]
			if strings.HasPrefix(val, "-") {
				return p.flagViolation("%s flag %q value %q cannot start with '-' under security profile %q (use %s=%s instead)", kind, tok, val, p.profile, tok, val)
			}
			i++
			continue
		}
		return p.flagViolation("%s flag %q is not allowlisted under security profile %q", kind, tok, p.profile)
	}
	return nil
}

// CheckRepoFlags validates Repository CLI flags against the safe flag allowlist when CapUnrestrictedFlags is denied.
func (p *Policy) CheckRepoFlags(flags []string) error {
	return p.checkFlags(flags, "repo")
}

// CheckBackupFlags validates Plan backup CLI flags against the safe flag allowlist when CapUnrestrictedFlags is denied.
func (p *Policy) CheckBackupFlags(flags []string) error {
	return p.checkFlags(flags, "plan backup")
}

var allowedEnvKeys = map[string]bool{
	"AWS_ACCESS_KEY_ID":                  true,
	"AWS_SECRET_ACCESS_KEY":              true,
	"AWS_SESSION_TOKEN":                  true,
	"AWS_DEFAULT_REGION":                 true,
	"AWS_REGION":                         true,
	"AWS_ENDPOINT_URL":                   true,
	"AWS_ENDPOINT_URL_S3":                true,
	"AWS_S3_FORCE_PATH_STYLE":            true,
	"AWS_REQUEST_CHECKSUM_CALCULATION":   true,
	"AWS_RESPONSE_CHECKSUM_VALIDATION":   true,
	"B2_ACCOUNT_ID":                      true,
	"B2_ACCOUNT_KEY":                     true,
	"AZURE_ACCOUNT_NAME":                 true,
	"AZURE_ACCOUNT_KEY":                  true,
	"AZURE_ACCOUNT_SAS":                  true,
	"AZURE_ENDPOINT_SUFFIX":              true,
	"GOOGLE_PROJECT_ID":                  true,
	"GOOGLE_ACCESS_TOKEN":                true,
	"RESTIC_REST_USERNAME":               true,
	"RESTIC_REST_PASSWORD":               true,
	"RESTIC_PASSWORD":                    true,
	"RESTIC_COMPRESSION":                 true,
	"RESTIC_PACK_SIZE":                   true,
	"RESTIC_READ_CONCURRENCY":            true,
	"RESTIC_FEATURES":                    true,
	"RUSTIC_PASSWORD":                    true,
	"GOMAXPROCS":                         true,
	"GOGC":                               true,
	"GOMEMLIMIT":                         true,
	"HTTP_PROXY":                         true,
	"HTTPS_PROXY":                        true,
	"NO_PROXY":                           true,
	"http_proxy":                         true,
	"https_proxy":                        true,
	"no_proxy":                           true,
	"TZ":                                 true,
}

var blockedEnvSuffixes = []string{
	"_COMMAND",
	"_FILE",
	"_PATH",
	"_CONFIG",
	"_BIN",
	"_PROGRAM",
	"_EXEC",
}

func isAllowedRepoEnvKey(key string, allowOpenDALRoot bool) bool {
	if allowedEnvKeys[key] {
		return true
	}
	if key == "OPENDAL_ROOT" {
		return allowOpenDALRoot
	}
	if strings.HasPrefix(key, "OS_") || strings.HasPrefix(key, "OPENDAL_") {
		upper := strings.ToUpper(key)
		for _, suf := range blockedEnvSuffixes {
			if strings.HasSuffix(upper, suf) {
				return false
			}
		}
		return true
	}
	return false
}

func (p *Policy) checkRepoEnv(envVars []string, allowOpenDALRoot bool) error {
	if p == nil || p.Allows(CapUnrestrictedEnv) {
		return nil
	}
	for _, entry := range envVars {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		key, _, hasEq := strings.Cut(entry, "=")
		key = strings.TrimSpace(key)
		if !hasEq || key == "" {
			return p.newViolation(
				CapUnrestrictedEnv,
				fmt.Sprintf("malformed repo env entry %q rejected under security profile %q", entry, p.profile),
				allowCapabilityHint(CapUnrestrictedEnv),
			)
		}
		if !isAllowedRepoEnvKey(key, allowOpenDALRoot) {
			return p.newViolation(
				CapUnrestrictedEnv,
				fmt.Sprintf("repo environment variable %q is not allowlisted under security profile %q", key, p.profile),
				allowCapabilityHint(CapUnrestrictedEnv),
			)
		}
	}
	return nil
}

// CheckRepoEnv validates Repo.Env entries against the safe env allowlist when CapUnrestrictedEnv is denied.
func (p *Policy) CheckRepoEnv(envVars []string) error {
	return p.checkRepoEnv(envVars, false)
}

// CheckRepo validates a Repo's URI (with env context), flags, and environment variables.
func (p *Policy) CheckRepo(r *v1.Repo) error {
	if p == nil || r == nil {
		return nil
	}
	uri := strings.TrimSpace(r.GetUri())
	if err := p.checkRepoURI(uri, r.GetEnv()); err != nil {
		return err
	}
	if err := p.CheckRepoFlags(r.GetFlags()); err != nil {
		return err
	}
	if err := p.checkRepoEnv(r.GetEnv(), isOpenDALLocalURI(uri)); err != nil {
		return err
	}
	return nil
}

// CheckPlan validates a Plan's source paths and backup flags.
func (p *Policy) CheckPlan(plan *v1.Plan) error {
	if p == nil || plan == nil {
		return nil
	}
	for _, pathStr := range plan.GetPaths() {
		if err := p.CheckBackupPath(pathStr); err != nil {
			return err
		}
	}
	if err := p.CheckBackupFlags(plan.GetBackupFlags()); err != nil {
		return err
	}
	return nil
}

// CheckConfigMutation validates newly added or modified plan paths/flags and repo URIs/flags/envs
// between before and after config snapshots while leaving unchanged legacy entries untouched.
func (p *Policy) CheckConfigMutation(before, after *v1.Config) error {
	if p == nil || after == nil {
		return nil
	}

	oldPlans := make(map[string]*v1.Plan)
	oldPlanPaths := make(map[string]map[string]bool)
	if before != nil {
		for _, pl := range before.GetPlans() {
			oldPlans[pl.GetId()] = pl
			set := make(map[string]bool, len(pl.GetPaths()))
			for _, pathStr := range pl.GetPaths() {
				set[pathStr] = true
			}
			oldPlanPaths[pl.GetId()] = set
		}
	}

	for _, pl := range after.GetPlans() {
		prev := oldPlans[pl.GetId()]
		prevPaths := oldPlanPaths[pl.GetId()]
		for _, pathStr := range pl.GetPaths() {
			if prevPaths != nil && prevPaths[pathStr] {
				continue
			}
			if err := p.CheckBackupPath(pathStr); err != nil {
				return err
			}
		}
		if prev == nil || !slices.Equal(pl.GetBackupFlags(), prev.GetBackupFlags()) {
			if err := p.CheckBackupFlags(pl.GetBackupFlags()); err != nil {
				return err
			}
		}
	}

	oldRepos := make(map[string]*v1.Repo)
	if before != nil {
		for _, r := range before.GetRepos() {
			oldRepos[r.GetId()] = r
		}
	}

	for _, r := range after.GetRepos() {
		prev, exists := oldRepos[r.GetId()]
		if !exists {
			if err := p.CheckRepo(r); err != nil {
				return err
			}
			continue
		}
		uriChanged := r.GetUri() != prev.GetUri()
		flagsChanged := !slices.Equal(r.GetFlags(), prev.GetFlags())
		envChanged := !slices.Equal(r.GetEnv(), prev.GetEnv())
		if !uriChanged && !flagsChanged && !envChanged && proto.Equal(r, prev) {
			continue
		}
		if uriChanged || (isOpenDALLocalURI(r.GetUri()) && envChanged) {
			if err := p.checkRepoURI(r.GetUri(), r.GetEnv()); err != nil {
				return err
			}
		}
		if flagsChanged {
			if err := p.CheckRepoFlags(r.GetFlags()); err != nil {
				return err
			}
		}
		if envChanged {
			if err := p.checkRepoEnv(r.GetEnv(), isOpenDALLocalURI(r.GetUri())); err != nil {
				return err
			}
		}
	}

	return nil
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
		return p.newViolation(CapFileSecrets, fmt.Sprintf("invalid secret file path %q: %v", rawPath, err), "provide a valid secret file path")
	}
	for _, d := range p.explicitDenied {
		if isPathWithin(target, d) {
			return p.newViolation(CapFileSecrets, fmt.Sprintf("secret file %q is denied by security policy", rawPath), allowCapabilityHint(CapFileSecrets))
		}
	}
	for _, dir := range p.secretDirs {
		if isPathWithin(target, dir) {
			return nil
		}
	}
	return p.newViolation(
		CapFileSecrets,
		fmt.Sprintf("secret file %q is outside allowed secret directories %v under security profile %q", rawPath, p.secretDirs, p.profile),
		fmt.Sprintf("move secret under %v, pass --secret-dirs, or %s", p.secretDirs, allowCapabilityHint(CapFileSecrets)),
	)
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
