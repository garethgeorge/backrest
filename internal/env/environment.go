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
	EnvVarConfigPath                 = "BACKREST_CONFIG"                              // path to config file
	EnvVarExternalConfigPath         = "BACKREST_EXTERNAL_CONFIG"                     // path to authoritative external config file
	EnvVarDataDir                    = "BACKREST_DATA"                                // path to data directory
	EnvVarBindAddress                = "BACKREST_PORT"                                // port to bind to (default 9898)
	EnvVarBinPath                    = "BACKREST_RESTIC_COMMAND"                      // path to restic binary (default restic)
	EnvVarRusticBinPath              = "BACKREST_RUSTIC_COMMAND"                      // path to rustic binary (default rustic)
	EnvVarEnableRustic               = "BACKREST_ENABLE_RUSTIC"                       // experimental: enable rustic backup engine support
	EnvVarMultihostHeartbeatInterval = "BACKREST_MULTIHOST_HEARTBEAT_INTERVAL"        // interval for multihost heartbeat messages
	EnvVarReadyTimeout               = "BACKREST_READY_TIMEOUT"                       // timeout for the /readyz readiness check
	EnvVarSnapshotCacheListings      = "BACKREST_SNAPSHOT_VIEWER_CACHE_LISTINGS"      // max cached snapshot folder listings per repo (default 512, 0 disables)
	EnvVarSnapshotCacheDiffs         = "BACKREST_SNAPSHOT_VIEWER_CACHE_DIFFS"         // max cached snapshot diffs per repo (default 32, 0 disables)
	EnvVarSnapshotPreloadMaxEntries  = "BACKREST_SNAPSHOT_VIEWER_PRELOAD_MAX_ENTRIES" // max files+folders of a snapshot to preload in the background when it is first browsed (default 200000, 0 disables)
	EnvVarAuthSessionDuration        = "BACKREST_AUTH_SESSION_DURATION"               // how long a login stays valid (default 168h)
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
var flagSnapshotCacheListings = flag.Int("snapshot-viewer-cache-listings", -1, "maximum number of snapshot folder listings cached in memory per repo, 0 disables the cache. -1 (unset) uses the environment variable or the default of 512. Overrides the BACKREST_SNAPSHOT_VIEWER_CACHE_LISTINGS environment variable.")
var flagSnapshotCacheDiffs = flag.Int("snapshot-viewer-cache-diffs", -1, "maximum number of snapshot diffs cached in memory per repo, 0 disables the cache. -1 (unset) uses the environment variable or the default of 32. Overrides the BACKREST_SNAPSHOT_VIEWER_CACHE_DIFFS environment variable.")
var flagSnapshotPreloadMaxEntries = flag.Int("snapshot-viewer-preload-max-entries", -1, "maximum number of files and folders of a snapshot that are preloaded in the background when it is first browsed, snapshots with more entries are not preloaded, 0 disables preloading. -1 (unset) uses the environment variable or the default of 200000. Overrides the BACKREST_SNAPSHOT_VIEWER_PRELOAD_MAX_ENTRIES environment variable.")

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

const defaultAuthSessionDuration = 7 * 24 * time.Hour

// AuthSessionDuration returns how long a login stays valid. It is set with
// BACKREST_AUTH_SESSION_DURATION and defaults to 7 days.
func AuthSessionDuration() time.Duration {
	if val := os.Getenv(EnvVarAuthSessionDuration); val != "" {
		if d, err := time.ParseDuration(val); err == nil && d > 0 {
			return d
		}
		zap.S().Warnf("Invalid duration for %s: %q, using default %s", EnvVarAuthSessionDuration, val, defaultAuthSessionDuration)
	}
	return defaultAuthSessionDuration
}

// SnapshotCacheListings returns the maximum number of snapshot folder listings
// cached in memory per repo. 0 disables the cache.
func SnapshotCacheListings() int {
	if *flagSnapshotCacheListings >= 0 {
		return *flagSnapshotCacheListings
	}
	return nonNegativeIntEnv(EnvVarSnapshotCacheListings, 512)
}

// SnapshotCacheDiffs returns the maximum number of snapshot diffs cached in
// memory per repo. 0 disables the cache.
func SnapshotCacheDiffs() int {
	if *flagSnapshotCacheDiffs >= 0 {
		return *flagSnapshotCacheDiffs
	}
	return nonNegativeIntEnv(EnvVarSnapshotCacheDiffs, 32)
}

func nonNegativeIntEnv(name string, def int) int {
	val := os.Getenv(name)
	if val == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(val))
	if err != nil || n < 0 {
		zap.S().Warnf("Invalid value for %s: %q, using default %d", name, val, def)
		return def
	}
	return n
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

// SnapshotPreloadMaxEntries returns the maximum number of entries (files and
// folders) of a snapshot that are loaded in the background when the snapshot is
// first browsed. Larger snapshots are not preloaded. 0 disables preloading.
func SnapshotPreloadMaxEntries() int {
	if *flagSnapshotPreloadMaxEntries >= 0 {
		return *flagSnapshotPreloadMaxEntries
	}
	return nonNegativeIntEnv(EnvVarSnapshotPreloadMaxEntries, 200000)
}
