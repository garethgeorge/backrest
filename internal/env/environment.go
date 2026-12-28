package env

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
)

var (
	EnvVarConfigPath                 = "BACKREST_CONFIG"                       // path to config file
	EnvVarExternalConfigPath         = "BACKREST_EXTERNAL_CONFIG"              // path to authoritative external config file
	EnvVarDataDir                    = "BACKREST_DATA"                         // path to data directory
	EnvVarBindAddress                = "BACKREST_PORT"                         // port to bind to (default 9898)
	EnvVarBinPath                    = "BACKREST_RESTIC_COMMAND"               // path to restic binary (default restic)
	EnvVarRusticBinPath              = "BACKREST_RUSTIC_COMMAND"               // path to rustic binary (default rustic)
	EnvVarEnableRustic               = "BACKREST_ENABLE_RUSTIC"                // experimental: enable rustic backup engine support
	EnvVarMultihostHeartbeatInterval = "BACKREST_MULTIHOST_HEARTBEAT_INTERVAL" // interval for multihost heartbeat messages
	EnvVarReadyTimeout               = "BACKREST_READY_TIMEOUT"                // timeout for the /readyz readiness check
	EnvVarSecurityProfile            = "BACKREST_SECURITY_PROFILE"             // security posture profile (permissive, hardened, strict)
	EnvVarSecurityAllow              = "BACKREST_SECURITY_ALLOW"               // comma-separated capabilities explicitly enabled
	EnvVarSecurityDeny               = "BACKREST_SECURITY_DENY"                // comma-separated capabilities explicitly disabled
	EnvVarAllowedPaths               = "BACKREST_ALLOWED_PATHS"                // comma-separated allowed backup/browse paths
	EnvVarWritablePaths              = "BACKREST_WRITABLE_PATHS"               // comma-separated allowed restore/local-repo paths
	EnvVarDeniedPaths                = "BACKREST_DENIED_PATHS"                 // comma-separated denied paths
	EnvVarSecretDirs                 = "BACKREST_SECRET_DIRS"                  // comma-separated extra directories allowed for ${file:...}
)

var flagDataDir = flag.String("data-dir", "", "path to data directory, defaults to XDG_DATA_HOME/.local/backrest. Overrides BACKREST_DATA environment variable.")
var flagConfigPath = flag.String("config-file", "", "path to config file, defaults to XDG_CONFIG_HOME/backrest/config.json. Overrides BACKREST_CONFIG environment variable.")
var flagExternalConfigPath = flag.String("external-config", "", "path to an authoritative external configuration JSON file (disables UI/API config mutations). Overrides BACKREST_EXTERNAL_CONFIG environment variable.")
var flagBindAddress = flag.String("bind-address", "", "address to bind to, defaults to 127.0.0.1:9898. Use :9898 to listen on all interfaces. Overrides BACKREST_PORT environment variable.")
var flagResticBinPath = flag.String("restic-cmd", "", "path to restic binary, defaults to a backrest managed version of restic. Overrides BACKREST_RESTIC_COMMAND environment variable.")
var flagRusticBinPath = flag.String("rustic-cmd", "", "path to rustic binary, defaults to a backrest managed version of rustic. Overrides BACKREST_RUSTIC_COMMAND environment variable.")
var flagEnableRustic = flag.Bool("enable-rustic", false, "experimental: enable rustic backup engine support and auto-install rustic if needed. Overrides BACKREST_ENABLE_RUSTIC environment variable.")
var flagMultihostHeartbeatInterval = flag.Duration("multihost-heartbeat-interval", 600*time.Second, "interval in seconds to send heartbeat messages to other hosts in a multihost setup. Defaults to 600 seconds, but can be set lower to keep connections alive with reverse proxies that aggressively timeout idle connections.")
var flagReadyTimeout = flag.Duration("ready-timeout", 0, "timeout for the /readyz readiness check to query the operation log. Defaults to 10 seconds. Overrides the BACKREST_READY_TIMEOUT environment variable.")
var flagSecurityProfile = flag.String("security-profile", "", "security profile: permissive (default), hardened, or strict. Overrides BACKREST_SECURITY_PROFILE.")
var flagSecurityAllow = flag.String("security-allow", "", "comma-separated security capabilities to explicitly enable. Overrides BACKREST_SECURITY_ALLOW.")
var flagSecurityDeny = flag.String("security-deny", "", "comma-separated security capabilities to explicitly disable. Overrides BACKREST_SECURITY_DENY.")
var flagAllowedPaths = flag.String("allowed-paths", "", "comma-separated directories allowed for backups and browsing. Overrides BACKREST_ALLOWED_PATHS.")
var flagWritablePaths = flag.String("writable-paths", "", "comma-separated directories allowed for restores and local repositories. Overrides BACKREST_WRITABLE_PATHS.")
var flagDeniedPaths = flag.String("denied-paths", "", "comma-separated paths explicitly denied for backups, restores, and browsing. Overrides BACKREST_DENIED_PATHS.")
var flagSecretDirs = flag.String("secret-dirs", "", "comma-separated extra directories permitted for ${file:...} secret expansion. Overrides BACKREST_SECRET_DIRS.")

// ConfigFilePath
// - *nix systems use $XDG_CONFIG_HOME/backrest/config.json
// - windows uses %APPDATA%/backrest/config.json
func ConfigFilePath() string {
	if *flagConfigPath != "" {
		return *flagConfigPath
	}
	if val := os.Getenv(EnvVarConfigPath); val != "" {
		return val
	}
	return filepath.Join(getConfigDir(), "backrest", "config.json")
}

// ExternalConfigPath returns the path to an authoritative declarative config
// file when BACKREST_EXTERNAL_CONFIG or --external-config is set, or "" otherwise.
func ExternalConfigPath() string {
	if *flagExternalConfigPath != "" {
		return *flagExternalConfigPath
	}
	if val := os.Getenv(EnvVarExternalConfigPath); val != "" {
		return val
	}
	return ""
}

// DataDir
// - *nix systems use $XDG_DATA_HOME/backrest
// - windows uses %APPDATA%/backrest/data
func DataDir() string {
	if *flagDataDir != "" {
		return *flagDataDir
	}
	if val := os.Getenv(EnvVarDataDir); val != "" {
		return val
	}
	if val := os.Getenv("XDG_DATA_HOME"); val != "" {
		return filepath.Join(val, "backrest")
	}

	if runtime.GOOS == "windows" {
		return filepath.Join(getConfigDir(), "backrest", "data")
	}
	return filepath.Join(getHomeDir(), ".local", "share", "backrest")
}

const defaultBindAddress = "127.0.0.1:9898"

// BindAddress returns the HTTP listen address configured via --bind-address or
// BACKREST_PORT, falling back to 127.0.0.1:9898. URL-formatted BACKREST_PORT
// values injected by Kubernetes service-link discovery (e.g. tcp://10.0.0.1:9898)
// are ignored with a warning.
func BindAddress() string {
	if *flagBindAddress != "" {
		return formatBindAddress(*flagBindAddress)
	}
	if val := os.Getenv(EnvVarBindAddress); val != "" {
		if strings.Contains(val, "://") {
			zap.S().Warnf(
				"Ignoring %s=%q because it contains a URL scheme (commonly caused by Kubernetes service-link collision for a Service named \"backrest\"); falling back to default %s (use --bind-address or set %s to a host:port or port to override)",
				EnvVarBindAddress, val, defaultBindAddress, EnvVarBindAddress,
			)
			return defaultBindAddress
		}
		return formatBindAddress(val)
	}
	return defaultBindAddress
}

func ResticBinPath() string {
	if *flagResticBinPath != "" {
		return *flagResticBinPath
	}
	if val := os.Getenv(EnvVarBinPath); val != "" {
		return val
	}
	return ""
}

// RusticBinPath returns the configured rustic binary path override, if any.
func RusticBinPath() string {
	if *flagRusticBinPath != "" {
		return *flagRusticBinPath
	}
	if val := os.Getenv(EnvVarRusticBinPath); val != "" {
		return val
	}
	return ""
}

// EnableRustic reports whether Backrest is configured to enable rustic backup engine support.
func EnableRustic() bool {
	flagSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "enable-rustic" {
			flagSet = true
		}
	})
	if flagSet {
		return *flagEnableRustic
	}
	if val := os.Getenv(EnvVarEnableRustic); val != "" {
		parsed, err := strconv.ParseBool(val)
		if err != nil {
			zap.S().Warnf("Invalid boolean for %s: %q, defaulting to false", EnvVarEnableRustic, val)
			return false
		}
		return parsed
	}
	if RusticBinPath() != "" {
		return true
	}
	return false
}

func MultihostHeartbeatInterval() time.Duration {
	if *flagMultihostHeartbeatInterval != 0 {
		return *flagMultihostHeartbeatInterval
	}
	if val := os.Getenv(EnvVarMultihostHeartbeatInterval); val != "" {
		if d, err := time.ParseDuration(val); err == nil {
			return d
		} else {
			zap.S().Warnf("Invalid duration for %s: %s, using default 600 seconds", EnvVarMultihostHeartbeatInterval, val)
		}
	}
	return 600 * time.Second // Default to 10 minutes.
}

func ReadyTimeout() time.Duration {
	if *flagReadyTimeout != 0 {
		return *flagReadyTimeout
	}
	if val := os.Getenv(EnvVarReadyTimeout); val != "" {
		if d, err := time.ParseDuration(val); err == nil {
			return d
		} else {
			zap.S().Warnf("Invalid duration for %s: %s, using default 10 seconds", EnvVarReadyTimeout, val)
		}
	}
	return 10 * time.Second // Default to 10 seconds.
}

func LogsPath() string {
	dataDir := DataDir()
	return filepath.Join(dataDir, "processlogs")
}

func SSHDir() string {
	// This is awkward, we don't have a flag that specifies a "config" directory persay, so we default to the directory containing the config file for our SSH keys/known_hosts file.
	return filepath.Join(filepath.Dir(ConfigFilePath()), ".backrest-ssh")
}

func getHomeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		panic(fmt.Errorf("couldn't determine home directory: %v", err))
	}
	return home
}

func getConfigDir() string {
	if runtime.GOOS == "windows" {
		cfgDir, err := os.UserConfigDir()
		if err != nil {
			panic(fmt.Errorf("couldn't determine config directory: %v", err))
		}
		return cfgDir
	}
	if val := os.Getenv("XDG_CONFIG_HOME"); val != "" {
		return val
	}
	return filepath.Join(getHomeDir(), ".config")
}

func formatBindAddress(addr string) string {
	if !strings.Contains(addr, ":") {
		return ":" + addr
	}
	return addr
}

func stringFlagOrEnv(flagVal *string, envVar string) string {
	if flagVal != nil && *flagVal != "" {
		return *flagVal
	}
	return os.Getenv(envVar)
}

func splitCommaList(val string) []string {
	if strings.TrimSpace(val) == "" {
		return nil
	}
	parts := strings.Split(val, ",")
	var out []string
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// SecurityProfile returns the configured security profile from --security-profile or BACKREST_SECURITY_PROFILE.
func SecurityProfile() string {
	return strings.TrimSpace(stringFlagOrEnv(flagSecurityProfile, EnvVarSecurityProfile))
}

// SecurityAllow returns explicitly enabled security capabilities.
func SecurityAllow() []string {
	return splitCommaList(stringFlagOrEnv(flagSecurityAllow, EnvVarSecurityAllow))
}

// SecurityDeny returns explicitly disabled security capabilities.
func SecurityDeny() []string {
	return splitCommaList(stringFlagOrEnv(flagSecurityDeny, EnvVarSecurityDeny))
}

// AllowedPaths returns configured allowed backup/browse root paths.
func AllowedPaths() []string {
	return splitCommaList(stringFlagOrEnv(flagAllowedPaths, EnvVarAllowedPaths))
}

// WritablePaths returns configured writable restore/local-repo root paths.
func WritablePaths() []string {
	return splitCommaList(stringFlagOrEnv(flagWritablePaths, EnvVarWritablePaths))
}

// DeniedPaths returns configured denied filesystem paths.
func DeniedPaths() []string {
	return splitCommaList(stringFlagOrEnv(flagDeniedPaths, EnvVarDeniedPaths))
}

// SecretDirs returns extra configured directories allowed for ${file:...} secrets.
func SecretDirs() []string {
	return splitCommaList(stringFlagOrEnv(flagSecretDirs, EnvVarSecretDirs))
}
