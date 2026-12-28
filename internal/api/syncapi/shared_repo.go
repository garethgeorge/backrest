package syncapi

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/secret"
	"github.com/google/shlex"
)

var (
	sharedRepoAllowedEnvKeys = map[string]bool{
		"AWS_ACCESS_KEY_ID":     true,
		"AWS_SECRET_ACCESS_KEY": true,
		"AWS_SESSION_TOKEN":     true,
		"AWS_DEFAULT_REGION":    true,
		"AWS_REGION":            true,
		"AWS_ENDPOINT_URL":      true,
		"B2_ACCOUNT_ID":         true,
		"B2_ACCOUNT_KEY":        true,
		"AZURE_ACCOUNT_NAME":    true,
		"AZURE_ACCOUNT_KEY":     true,
		"AZURE_ACCOUNT_SAS":     true,
		"AZURE_ENDPOINT_SUFFIX": true,
		"GOOGLE_PROJECT_ID":     true,
		"GOOGLE_ACCESS_TOKEN":   true,
		"RESTIC_REST_USERNAME":  true,
		"RESTIC_REST_PASSWORD":  true,
		"RESTIC_COMPRESSION":    true,
		"RESTIC_PACK_SIZE":      true,
		"RESTIC_READ_CONCURRENCY": true,
		"RESTIC_FEATURES":       true,
		"GOMAXPROCS":            true,
		"GOGC":                  true,
		"GOMEMLIMIT":            true,
		"HTTP_PROXY":            true,
		"HTTPS_PROXY":           true,
		"NO_PROXY":              true,
		"http_proxy":            true,
		"https_proxy":           true,
		"no_proxy":              true,
		"TZ":                    true,
	}

	sharedRepoBlockedEnvSuffixes = []string{
		"_COMMAND",
		"_FILE",
		"_PATH",
		"_CONFIG",
		"_BIN",
		"_PROGRAM",
		"_EXEC",
		"_EXECUTABLE",
	}

	sharedRepoAllowedBoolFlags = map[string]bool{
		"--no-cache":             true,
		"--cleanup-cache":        true,
		"--no-lock":              true,
		"--insecure-tls":         true,
		"--insecure-no-password": true,
		"--verbose":              true,
		"-v":                     true,
		"-vv":                    true,
		"-vvv":                   true,
		"--quiet":                true,
		"-q":                     true,
		"-qq":                    true,
		"-qqq":                   true,
		"--dry-run":              true,
		"--ignore-inode":         true,
		"--ignore-ctime":         true,
		"--ignore-xattrs":        true,
		"--one-file-system":      true,
		"-x":                     true,
		"--exclude-caches":       true,
	}

	sharedRepoAllowedValueFlags = map[string]bool{
		"--compression":      true,
		"--pack-size":        true,
		"--limit-upload":     true,
		"--limit-download":   true,
		"--read-concurrency": true,
		"--retry-lock":       true,
		"--keep-marked":      true,
	}

	sharedRepoAllowedOptionKeys = map[string]bool{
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
		"azure.access-tier":    true,
		"azure.connections":    true,
		"b2.connections":       true,
		"gs.connections":       true,
		"gs.region":            true,
		"swift.connections":    true,
		"rest.connections":     true,
		"local.connections":    true,
	}

	sharedRepoSafeOptionValueRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

func isHexGUID64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func isAllowedSharedRepoEnvKey(key string) bool {
	if sharedRepoAllowedEnvKeys[key] {
		return true
	}
	if key == "OPENDAL_ROOT" {
		return false
	}
	if strings.HasPrefix(key, "OS_") || strings.HasPrefix(key, "OPENDAL_") {
		upper := strings.ToUpper(key)
		for _, suffix := range sharedRepoBlockedEnvSuffixes {
			if strings.HasSuffix(upper, suffix) {
				return false
			}
		}
		return true
	}
	return false
}

func validateSharedRepoEnv(envVars []string) error {
	for _, entry := range envVars {
		if secret.HasReferences(entry) {
			return fmt.Errorf("secret reference not permitted in shared repo env entry %q", entry)
		}
		if strings.TrimSpace(entry) == "" {
			continue
		}
		key, _, ok := strings.Cut(entry, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return fmt.Errorf("malformed env entry %q", entry)
		}
		if !isAllowedSharedRepoEnvKey(key) {
			return fmt.Errorf("env var %q is not permitted in shared repos", key)
		}
	}
	return nil
}

func validateSharedRepoOption(rawOpt string) error {
	key, val, ok := strings.Cut(rawOpt, "=")
	if !ok {
		return fmt.Errorf("backend option %q must be in key=value form", rawOpt)
	}
	key = strings.ToLower(key)
	if !sharedRepoAllowedOptionKeys[key] {
		return fmt.Errorf("backend option %q is not permitted in shared repos", key)
	}
	if !sharedRepoSafeOptionValueRe.MatchString(val) {
		return fmt.Errorf("backend option %q has disallowed value %q", key, val)
	}
	return nil
}

func validateSharedRepoFlags(rawFlags []string) error {
	for _, raw := range rawFlags {
		if secret.HasReferences(raw) {
			return fmt.Errorf("secret reference not permitted in shared repo flag %q", raw)
		}
		tokens, err := shlex.Split(raw)
		if err != nil {
			return fmt.Errorf("invalid flag syntax %q: %w", raw, err)
		}
		for i := 0; i < len(tokens); i++ {
			tok := tokens[i]
			if tok == "" {
				continue
			}
			if sharedRepoAllowedBoolFlags[tok] {
				continue
			}
			if tok == "-o" || tok == "--option" {
				if i+1 >= len(tokens) {
					return fmt.Errorf("flag %q missing option value", tok)
				}
				i++
				if err := validateSharedRepoOption(tokens[i]); err != nil {
					return err
				}
				continue
			}
			if strings.HasPrefix(tok, "-o=") || strings.HasPrefix(tok, "--option=") {
				_, optVal, _ := strings.Cut(tok, "=")
				if err := validateSharedRepoOption(optVal); err != nil {
					return err
				}
				continue
			}
			if strings.HasPrefix(tok, "-o") && len(tok) > 2 {
				if err := validateSharedRepoOption(tok[2:]); err != nil {
					return err
				}
				continue
			}
			if name, _, hasEq := strings.Cut(tok, "="); hasEq && sharedRepoAllowedValueFlags[name] {
				continue
			}
			if sharedRepoAllowedValueFlags[tok] {
				if i+1 >= len(tokens) {
					return fmt.Errorf("flag %q missing value", tok)
				}
				i++
				if strings.HasPrefix(tokens[i], "-") {
					return fmt.Errorf("flag %q has disallowed value %q", tok, tokens[i])
				}
				continue
			}
			return fmt.Errorf("flag %q is not permitted in shared repos", tok)
		}
	}
	return nil
}

// sanitizeSharedRepo builds a safe copy of a repo received from a peer that
// holds only PERMISSION_RECEIVE_SHARED_REPOS (without config-write permission).
// It rejects missing origin/GUID, secret references, and non-allowlisted env
// vars or flags, pins OriginInstanceId to the authenticated peer, and omits
// hooks, maintenance policies, auto-unlock, auto-initialize, and command prefix.
func sanitizeSharedRepo(in *v1.Repo, peerInstanceID string) (*v1.Repo, error) {
	if peerInstanceID == "" {
		return nil, errors.New("authenticated peer instance ID is empty")
	}
	if !isHexGUID64(in.GetGuid()) {
		return nil, fmt.Errorf("shared repo guid %q must be 64 hex characters", in.GetGuid())
	}
	if secret.HasReferences(in.GetUri()) {
		return nil, errors.New("secret reference not permitted in shared repo uri")
	}
	if secret.HasReferences(in.GetPassword()) {
		return nil, errors.New("secret reference not permitted in shared repo password")
	}
	if err := validateSharedRepoEnv(in.GetEnv()); err != nil {
		return nil, err
	}
	if err := validateSharedRepoFlags(in.GetFlags()); err != nil {
		return nil, err
	}

	return &v1.Repo{
		Id:               in.GetId(),
		Guid:             in.GetGuid(),
		Uri:              in.GetUri(),
		Password:         in.GetPassword(),
		Env:              slices.Clone(in.GetEnv()),
		Flags:            slices.Clone(in.GetFlags()),
		Engine:           in.GetEngine(),
		Shared:           true,
		OriginInstanceId: peerInstanceID,
	}, nil
}
