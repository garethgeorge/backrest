#!/bin/bash
set -euo pipefail

# Detect curl-piped invocation (e.g. `curl ... | bash` or `curl ... | sudo bash`).
# Under that mode $0 is "bash" rather than a path to a real script file.
if [ -f "$0" ]; then
  PIPED_INVOCATION=false
  SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
else
  PIPED_INVOCATION=true
  SCRIPT_DIR=""
fi

# --- Defaults ---
DEFAULT_BIN_DIR="/usr/local/bin"
BIN_DIR="$DEFAULT_BIN_DIR"
BIN_DIR_EXPLICIT=false
if [ -n "${BACKREST_BIN_DIR:-}" ]; then
  BIN_DIR="$BACKREST_BIN_DIR"
  BIN_DIR_EXPLICIT=true
fi
BIN_PATH=""           # resolved after BIN_DIR validation / fallback
BIN_DIR_USE_SUDO=false
ALLOW_REMOTE_ACCESS=false
INSTALL_MODE=""       # "tray", "service", or "" (auto-detect)
UNINSTALL_ONLY=false
ACQUISITION_MODE=""   # "local", "source", "release", or "" (auto-detect)
RELEASE_BINARY=""     # set by acquire_binary in release mode
ROOT_INSTALL=false    # acknowledged install as root (services run as root)

print_usage() {
  local progname="$0"
  [ "$PIPED_INVOCATION" = true ] && progname="install.sh"
  echo "Usage: $progname [OPTIONS]"
  echo ""
  echo "Options:"
  echo "  --uninstall                 Uninstall backrest (remove all artifacts, don't reinstall)"
  echo "  --bin-dir <dir>             Install binary into <dir> (default: /usr/local/bin; env: BACKREST_BIN_DIR)"
  echo "  --experimental-linux-tray   Install as desktop tray app (Linux only, XDG autostart; experimental)"
  echo "  --no-tray                   Install as system service (Linux: systemd/openrc; skip tray)"
  echo "  --allow-remote-access       Bind to 0.0.0.0:9898 instead of 127.0.0.1:9898"
  echo "  --from-local                Use ./backrest binary in script directory (default if present)"
  echo "  --from-source               Build from source"
  echo "  --from-release              Download latest release from GitHub"
  echo "  --root                      Acknowledge install as root (services run as root)"
  echo "  -h, --help                  Show this help message and exit"
  echo ""
  echo "Curl-piped invocation:"
  echo "  curl -fsSL https://raw.githubusercontent.com/garethgeorge/backrest/main/install.sh | sudo bash"
  echo "  curl -fsSL https://raw.githubusercontent.com/garethgeorge/backrest/main/install.sh | sudo bash -s -- --no-tray"
}

# --- Parse arguments ---
while [ $# -gt 0 ]; do
  case "$1" in
    --uninstall)
      UNINSTALL_ONLY=true
      shift
      ;;
    --bin-dir)
      if [ $# -lt 2 ]; then
        echo "Error: --bin-dir requires a directory argument." >&2
        exit 1
      fi
      BIN_DIR="$2"
      BIN_DIR_EXPLICIT=true
      shift 2
      ;;
    --bin-dir=*)
      BIN_DIR="${1#--bin-dir=}"
      BIN_DIR_EXPLICIT=true
      shift
      ;;
    --allow-remote-access)
      ALLOW_REMOTE_ACCESS=true
      shift
      ;;
    --experimental-linux-tray)
      INSTALL_MODE="tray"
      shift
      ;;
    --no-tray)
      INSTALL_MODE="service"
      shift
      ;;
    --from-local)
      ACQUISITION_MODE="local"
      shift
      ;;
    --from-source)
      ACQUISITION_MODE="source"
      shift
      ;;
    --from-release)
      ACQUISITION_MODE="release"
      shift
      ;;
    --root)
      ROOT_INSTALL=true
      shift
      ;;
    -h|--help)
      print_usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1"
      print_usage
      exit 1
      ;;
  esac
done

normalize_dir_path() {
  local dir="$1"
  while [ "$dir" != "/" ] && [ "${dir%/}" != "$dir" ]; do
    dir="${dir%/}"
  done
  echo "$dir"
}

set_bin_dir() {
  BIN_DIR="$(normalize_dir_path "$1")"
  if [ "$BIN_DIR" = "/" ]; then
    BIN_PATH="/backrest"
  else
    BIN_PATH="$BIN_DIR/backrest"
  fi
}

if [ -z "$BIN_DIR" ] || [[ "$BIN_DIR" != /* ]] || [[ "$BIN_DIR" == *$'\n'* ]]; then
  echo "Error: --bin-dir / BACKREST_BIN_DIR must be a non-empty absolute path (got: '$BIN_DIR')." >&2
  exit 1
fi
set_bin_dir "$BIN_DIR"

# --- Curl-piped invocation guards ---
if [ "$PIPED_INVOCATION" = true ]; then
  case "$ACQUISITION_MODE" in
    local|source)
      echo "Error: --from-$ACQUISITION_MODE is not supported when running via 'curl | bash';"
      echo "the script has no on-disk location to read from. Either drop the flag"
      echo "(downloads the latest release from GitHub) or download install.sh to disk first."
      exit 1
      ;;
  esac
  # Force release acquisition; SCRIPT_DIR is empty so local detection wouldn't work anyway.
  if [ -z "$ACQUISITION_MODE" ]; then
    ACQUISITION_MODE="release"
  fi
fi

resolve_user_home() {
  local user="$1"
  local home_dir=""

  if command -v getent &>/dev/null; then
    home_dir="$(getent passwd "$user" 2>/dev/null | cut -d: -f6 || true)"
  fi

  if [ -z "$home_dir" ]; then
    if [ "$(uname -s)" = "Darwin" ]; then
      if command -v dscl &>/dev/null; then
        home_dir="$(dscl . -read "/Users/$user" NFSHomeDirectory 2>/dev/null | awk '/^NFSHomeDirectory:/ { sub(/^NFSHomeDirectory:[[:space:]]*/, ""); print; exit }' || true)"
      fi
      [ -z "$home_dir" ] && home_dir="/Users/$user"
    else
      if [ -r /etc/passwd ]; then
        home_dir="$(awk -F: -v u="$user" '$1 == u { print $6; exit }' /etc/passwd || true)"
      fi
      [ -z "$home_dir" ] && home_dir="/home/$user"
    fi
  fi

  echo "$home_dir"
}

# --- Determine the install user (whose name goes into service units / autostart) ---
# When invoked via sudo, $(whoami) is "root" but $SUDO_USER points at the real user;
# we want services owned by that user, not root. Bare-root installs require --root.
if [ "$(id -u)" -eq 0 ]; then
  if [ "$ROOT_INSTALL" = true ]; then
    INSTALL_USER="root"
    INSTALL_HOME="/root"
  elif [ -n "${SUDO_USER:-}" ] && [ "$SUDO_USER" != "root" ]; then
    INSTALL_USER="$SUDO_USER"
    INSTALL_HOME="$(resolve_user_home "$SUDO_USER")"
  else
    echo "Error: this script is being run as root directly."
    echo ""
    echo "Running as root means backrest will run as root and store its config"
    echo "and data under /root, which is rarely what you want. Either:"
    echo "  - Re-run as your normal user (sudo will be invoked when needed), or"
    echo "  - Pass --root to acknowledge that you really want a root install."
    exit 1
  fi
else
  INSTALL_USER="$(whoami)"
  INSTALL_HOME="$HOME"
fi
INSTALL_HOME="$(normalize_dir_path "$INSTALL_HOME")"

# Resolve the install user's XDG config dir. Don't honor $XDG_CONFIG_HOME from
# the current env when running via sudo -- that value belongs to root.
if [ "$(id -u)" -eq 0 ] && [ "$INSTALL_USER" != "root" ]; then
  INSTALL_XDG_CONFIG_HOME="$INSTALL_HOME/.config"
else
  INSTALL_XDG_CONFIG_HOME="${XDG_CONFIG_HOME:-$INSTALL_HOME/.config}"
fi

# Run a command as the install user (drop privileges if currently root).
run_as_install_user() {
  if [ "$(id -u)" -eq 0 ] && [ "$INSTALL_USER" != "root" ]; then
    sudo -u "$INSTALL_USER" "$@"
  else
    "$@"
  fi
}

is_in_install_home() {
  local path="$1"
  if [ "$INSTALL_USER" != "root" ] && [ -n "$INSTALL_HOME" ] && [ "$INSTALL_HOME" != "/" ]; then
    case "$path" in
      "$INSTALL_HOME"|"$INSTALL_HOME"/*)
        return 0
        ;;
    esac
  fi
  return 1
}

is_in_path() {
  local dir="$1"
  local remaining="${PATH:-}"
  local entry
  while [ -n "$remaining" ]; do
    case "$remaining" in
      *:*)
        entry="${remaining%%:*}"
        remaining="${remaining#*:}"
        ;;
      *)
        entry="$remaining"
        remaining=""
        ;;
    esac
    entry="$(normalize_dir_path "$entry")"
    if [ "$entry" = "$dir" ]; then
      return 0
    fi
  done
  return 1
}

quote_if_spaces() {
  case "$1" in
    *[[:space:]]*)
      printf '"%s"' "$1"
      ;;
    *)
      printf '%s' "$1"
      ;;
  esac
}

xml_escape() {
  printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'
}

# --- Bind address ---
if [ "$ALLOW_REMOTE_ACCESS" = true ]; then
  BACKREST_PORT="0.0.0.0:9898"
else
  BACKREST_PORT="127.0.0.1:9898"
fi

# --- Sudo authentication helper (called only when planned steps need root) ---
# When piped from curl, stdin is occupied by the script body, so sudo can't read
# a password from it. We force a TTY prompt up front; if no TTY is available
# (e.g. fully non-interactive shell), fail clearly with the canonical fix.
SUDO_READY=false

ensure_sudo() {
  if [ "$(id -u)" -eq 0 ] || [ "$SUDO_READY" = true ]; then
    return 0
  fi
  if ! command -v sudo &>/dev/null; then
    echo "Error: sudo is required for this operation, but 'sudo' was not found." >&2
    exit 1
  fi
  if ! sudo -n true 2>/dev/null; then
    if [ -t 0 ] || [ -t 1 ] || [ -r /dev/tty ]; then
      echo "Caching sudo credentials (you may be prompted for your password)..."
      if [ -r /dev/tty ]; then
        sudo -v </dev/tty
      else
        sudo -v
      fi
    else
      echo "Error: this script needs sudo, but no TTY is available to prompt for a password."
      if [ "$PIPED_INVOCATION" = true ]; then
        echo "Re-run with sudo on the outside, e.g.:"
        echo "  curl -fsSL https://raw.githubusercontent.com/garethgeorge/backrest/main/install.sh | sudo bash"
      else
        echo "Run 'sudo -v' first, or invoke the script with sudo."
      fi
      exit 1
    fi
  fi
  SUDO_READY=true
}

# =============================================================================
# Binary directory writability / read-only filesystem handling
# =============================================================================

PROBE_ERR=""
PROBE_USED_SUDO=false

is_mount_readonly() {
  local path="$1"
  if command -v findmnt &>/dev/null; then
    local opts
    opts="$(findmnt -no OPTIONS -T "$path" 2>/dev/null || true)"
    opts="${opts%%$'\n'*}"
    case ",$opts," in
      *,ro,*)
        return 0
        ;;
    esac
  fi
  return 1
}

probe_with() {
  local runner="$1"
  local probe_dir="$2"
  local tmpfile
  if tmpfile="$(${runner:+"$runner"} env LC_ALL=C mktemp "$probe_dir/.backrest-write-test.XXXXXX" 2>&1)"; then
    ${runner:+"$runner"} rm -f "$tmpfile" 2>/dev/null || true
    return 0
  fi
  PROBE_ERR="$tmpfile"
  return 1
}

probe_bin_dir_writable() {
  local dir="$1"
  local probe_dir="$dir"

  PROBE_ERR=""
  PROBE_USED_SUDO=false

  while [ ! -e "$probe_dir" ] && [ ! -L "$probe_dir" ] && [ "$probe_dir" != "/" ]; do
    probe_dir="$(dirname "$probe_dir")"
  done

  if [ -L "$probe_dir" ] && [ ! -e "$probe_dir" ]; then
    PROBE_ERR="broken symlink at '$probe_dir'"
    return 1
  fi

  if [ ! -d "$probe_dir" ]; then
    PROBE_ERR="'$probe_dir' exists and is not a directory"
    return 1
  fi

  if is_in_install_home "$dir"; then
    if probe_with run_as_install_user "$probe_dir"; then
      return 0
    fi
    return 1
  fi

  if [ "$(id -u)" -eq 0 ]; then
    if probe_with "" "$probe_dir"; then
      return 0
    fi
    return 1
  fi

  if probe_with "" "$probe_dir"; then
    PROBE_USED_SUDO=false
    return 0
  fi

  if is_mount_readonly "$probe_dir"; then
    PROBE_ERR="Read-only file system"
    return 1
  fi

  ensure_sudo
  if probe_with sudo "$probe_dir"; then
    PROBE_USED_SUDO=true
    return 0
  fi
  return 1
}

is_readonly_err() {
  case "$1" in
    *[Rr]ead-only*|*EROFS*)
      return 0
      ;;
  esac
  return 1
}

resolve_bin_dir() {
  if probe_bin_dir_writable "$BIN_DIR"; then
    BIN_DIR_USE_SUDO="$PROBE_USED_SUDO"
    return 0
  fi

  local orig_err="$PROBE_ERR"

  if [ "$BIN_DIR_EXPLICIT" = true ]; then
    echo "Error: cannot install binary to '$BIN_DIR': $orig_err" >&2
    if is_readonly_err "$orig_err"; then
      echo "The target filesystem appears to be read-only." >&2
    fi
    echo "Specify a writable directory with --bin-dir <dir> or BACKREST_BIN_DIR=<dir>." >&2
    exit 1
  fi

  if is_readonly_err "$orig_err"; then
    echo "Notice: default binary directory '$BIN_DIR' is on a read-only filesystem."
  else
    echo "Error: cannot install binary to default directory '$BIN_DIR': $orig_err" >&2
    echo "Specify a writable directory with --bin-dir <dir> or BACKREST_BIN_DIR=<dir>." >&2
    exit 1
  fi

  local candidates
  if [ "$INSTALL_USER" != "root" ]; then
    candidates="$INSTALL_HOME/.local/bin"$'\n'"/var/local/bin"$'\n'"/opt/backrest/bin"
  else
    candidates="/var/local/bin"$'\n'"/opt/backrest/bin"$'\n'"$INSTALL_HOME/.local/bin"
  fi

  local candidate
  while IFS= read -r candidate; do
    [ -z "$candidate" ] && continue
    if probe_bin_dir_writable "$candidate"; then
      echo "Falling back to '$candidate'."
      set_bin_dir "$candidate"
      BIN_DIR_USE_SUDO="$PROBE_USED_SUDO"
      return 0
    fi
  done <<< "$candidates"

  echo "Error: default binary directory '$BIN_DIR' is read-only and no writable fallback directory was found." >&2
  echo "Specify a writable directory with --bin-dir <dir> or BACKREST_BIN_DIR=<dir>." >&2
  exit 1
}

# =============================================================================
# Detection helpers
# =============================================================================

extract_kv_bin() {
  local file="$1"
  local key="$2"
  [ -r "$file" ] || return 0
  awk -v key="$key" -v sq="'" '
    $0 ~ "^[[:space:]]*" key "=" {
      val = $0
      sub("^[[:space:]]*" key "=[[:space:]]*", "", val)
      if (key == "ExecStart") {
        sub(/^[-@:+!]+/, "", val)
      } else if (key == "Exec" && val ~ /^env[[:space:]]+/) {
        sub(/^env[[:space:]]+/, "", val)
        while (val ~ /^[A-Za-z_][A-Za-z0-9_]*=/) {
          if (val ~ /^[A-Za-z_][A-Za-z0-9_]*="[^"]*"[[:space:]]*/) {
            sub(/^[A-Za-z_][A-Za-z0-9_]*="[^"]*"[[:space:]]*/, "", val)
          } else {
            sub(/^[A-Za-z_][A-Za-z0-9_]*=[^[:space:]]*[[:space:]]*/, "", val)
          }
        }
      }
      if (substr(val, 1, 1) == "\"") {
        sub(/^"/, "", val)
        sub(/".*/, "", val)
      } else if (substr(val, 1, 1) == sq) {
        val = substr(val, 2)
        idx = index(val, sq)
        if (idx > 0) val = substr(val, 1, idx - 1)
      } else {
        sub(/[[:space:]].*/, "", val)
      }
      if (val ~ /^\//) print val
      exit
    }
  ' "$file"
}

extract_launchd_bin() {
  local file="$1"
  [ -r "$file" ] || return 0
  awk '
    /<key>ProgramArguments<\/key>/ { in_prog=1; next }
    in_prog && /<\/array>/ { in_prog=0 }
    in_prog && /<string>.*<\/string>/ {
      val = $0
      sub(/.*<string>/, "", val)
      sub(/<\/string>.*/, "", val)
      gsub(/&lt;/, "<", val)
      gsub(/&gt;/, ">", val)
      gsub(/&amp;/, "\\&", val)
      if (val ~ /^\//) print val
      exit
    }
  ' "$file"
}

PREV_BINARIES=""

add_prev_binary_if_exists() {
  local candidate="$1"
  [ -n "$candidate" ] || return 0
  if [ ! -f "$candidate" ] && [ ! -L "$candidate" ]; then
    return 0
  fi
  local existing
  while IFS= read -r existing; do
    [ -z "$existing" ] && continue
    [ "$existing" = "$candidate" ] && return 0
  done <<< "$PREV_BINARIES"
  if [ -n "$PREV_BINARIES" ]; then
    PREV_BINARIES="${PREV_BINARIES}"$'\n'"${candidate}"
  else
    PREV_BINARIES="$candidate"
  fi
}

detect_previous_binaries() {
  PREV_BINARIES=""
  local p=""

  if [ -f /etc/systemd/system/backrest.service ]; then
    p="$(extract_kv_bin /etc/systemd/system/backrest.service ExecStart)"
    add_prev_binary_if_exists "$p"
  fi
  if [ -f /etc/init.d/backrest ]; then
    p="$(extract_kv_bin /etc/init.d/backrest command)"
    add_prev_binary_if_exists "$p"
  fi
  if [ -f /Library/LaunchAgents/com.backrest.plist ]; then
    p="$(extract_launchd_bin /Library/LaunchAgents/com.backrest.plist)"
    add_prev_binary_if_exists "$p"
  fi
  local desktop_file="$INSTALL_XDG_CONFIG_HOME/autostart/backrest.desktop"
  if [ -f "$desktop_file" ]; then
    p="$(extract_kv_bin "$desktop_file" Exec)"
    add_prev_binary_if_exists "$p"
  fi

  add_prev_binary_if_exists "$BIN_PATH"

  if [ "$BIN_DIR_EXPLICIT" = false ]; then
    add_prev_binary_if_exists "/usr/local/bin/backrest"
    add_prev_binary_if_exists "$INSTALL_HOME/.local/bin/backrest"
    add_prev_binary_if_exists "/var/local/bin/backrest"
    add_prev_binary_if_exists "/opt/backrest/bin/backrest"
  fi
}

has_system_artifacts() {
  if [ -f /etc/systemd/system/backrest.service ] || \
     [ -f /etc/init.d/backrest ] || \
     [ -f /Library/LaunchAgents/com.backrest.plist ]; then
    return 0
  fi

  local bin dir
  while IFS= read -r bin; do
    [ -z "$bin" ] && continue
    if [ -f "$bin" ] || [ -L "$bin" ]; then
      dir="$(dirname "$bin")"
      if [ ! -w "$dir" ] || { [ -k "$dir" ] && [ ! -O "$bin" ]; }; then
        return 0
      fi
    fi
  done <<< "$PREV_BINARIES"

  return 1
}

needs_sudo() {
  if [ "$(id -u)" -eq 0 ]; then
    return 1
  fi
  if has_system_artifacts; then
    return 0
  fi
  if [ "$UNINSTALL_ONLY" = true ]; then
    return 1
  fi
  if [ "$EFFECTIVE_MODE" != "tray" ] || [ "$BIN_DIR_USE_SUDO" = true ]; then
    return 0
  fi
  return 1
}

detect_previous_version() {
  local bin
  while IFS= read -r bin; do
    [ -z "$bin" ] && continue
    if [ -x "$bin" ]; then
      "$bin" --version 2>/dev/null || echo "unknown"
      return 0
    fi
  done <<< "$PREV_BINARIES"

  while IFS= read -r bin; do
    [ -z "$bin" ] && continue
    if [ -f "$bin" ] || [ -L "$bin" ]; then
      echo "unknown"
      return 0
    fi
  done <<< "$PREV_BINARIES"

  echo ""
}

detect_previous_mode() {
  if [ -f /etc/systemd/system/backrest.service ]; then
    echo "systemd"
  elif [ -f /etc/init.d/backrest ]; then
    echo "openrc"
  elif [ -f /Library/LaunchAgents/com.backrest.plist ]; then
    echo "launchd"
  elif [ -f "$INSTALL_XDG_CONFIG_HOME/autostart/backrest.desktop" ]; then
    echo "tray"
  else
    echo ""
  fi
}

# Returns 0 if a D-Bus session and graphical display are available (tray mode viable)
# Currently unused: tray install is opt-in via --experimental-linux-tray.
# detect_dbus_desktop() {
#   if [ -z "${DISPLAY:-}" ] && [ -z "${WAYLAND_DISPLAY:-}" ]; then
#     return 1
#   fi
#   if [ -n "${DBUS_SESSION_BUS_ADDRESS:-}" ]; then
#     return 0
#   fi
#   if command -v dbus-launch &>/dev/null || command -v dbus-daemon &>/dev/null; then
#     return 0
#   fi
#   return 1
# }

# =============================================================================
# Removal functions (idempotent, shared by uninstall and pre-install cleanup)
# =============================================================================

remove_systemd_service() {
  if [ -f /etc/systemd/system/backrest.service ]; then
    if systemctl is-active --quiet backrest 2>/dev/null; then
      sudo systemctl stop backrest || true
    fi
    sudo systemctl disable backrest 2>/dev/null || true
    sudo rm -f /etc/systemd/system/backrest.service
    sudo systemctl daemon-reload
    echo "Removed systemd service"
  fi
}

remove_openrc_service() {
  if [ -f /etc/init.d/backrest ]; then
    sudo rc-service backrest --ifstarted stop 2>/dev/null || true
    sudo rc-update del backrest default 2>/dev/null || true
    sudo rm -f /etc/init.d/backrest
    echo "Removed openrc service"
  fi
}

remove_launchd_plist() {
  if [ -f /Library/LaunchAgents/com.backrest.plist ]; then
    local uid prefix
    uid="$(id -u "$(logname 2>/dev/null || echo "$USER")")"
    if [ "$(id -u)" -eq 0 ]; then
      prefix="sudo -u #$uid "
    else
      prefix=""
    fi
    echo "Tearing down launchd agent:"
    echo "  ${prefix}launchctl bootout gui/$uid/com.backrest"
    if [ "$(id -u)" -eq 0 ]; then
      sudo -u "#$uid" launchctl bootout "gui/$uid/com.backrest" 2>/dev/null || true
    else
      launchctl bootout "gui/$uid/com.backrest" 2>/dev/null || true
    fi
    launchctl unload /Library/LaunchAgents/com.backrest.plist 2>/dev/null || true
    sudo rm -f /Library/LaunchAgents/com.backrest.plist
    echo "Removed launchd plist"
  fi
}

remove_autostart_desktop() {
  local desktop_file="$INSTALL_XDG_CONFIG_HOME/autostart/backrest.desktop"
  if [ -f "$desktop_file" ]; then
    run_as_install_user rm -f "$desktop_file"
    echo "Removed tray autostart entry"
  fi
}

remove_binary() {
  local bin
  while IFS= read -r bin; do
    [ -z "$bin" ] && continue
    if [ -f "$bin" ] || [ -L "$bin" ]; then
      if is_in_install_home "$bin"; then
        if ! run_as_install_user rm -f "$bin" 2>/dev/null; then
          sudo rm -f "$bin"
        fi
      elif [ "$(id -u)" -eq 0 ]; then
        rm -f "$bin"
      elif [ -w "$(dirname "$bin")" ] && rm -f "$bin" 2>/dev/null; then
        :
      else
        sudo rm -f "$bin"
      fi
      echo "Removed $bin"
    fi
  done <<< "$PREV_BINARIES"
}

# Remove all known install artifacts
remove_all() {
  remove_systemd_service
  remove_openrc_service
  remove_launchd_plist
  remove_autostart_desktop
  run_as_install_user pkill -f "backrest.*--tray" 2>/dev/null || true
  remove_binary
}

# =============================================================================
# Binary acquisition
# =============================================================================

acquire_binary() {
  local mode="$1"

  case "$mode" in
    local)
      if [ ! -f "$SCRIPT_DIR/backrest" ]; then
        echo "Error: no backrest binary found in $SCRIPT_DIR"
        exit 1
      fi
      echo "Using local binary from $SCRIPT_DIR/backrest"
      ;;
    source)
      echo "Building from source..."
      if ! command -v go &>/dev/null; then
        echo "Error: go is not installed or not in PATH."
        exit 1
      fi
      if ! command -v npm &>/dev/null; then
        echo "Error: npm is not installed or not in PATH."
        exit 1
      fi

      echo "Installing webui dependencies..."
      pushd "$SCRIPT_DIR/webui" >/dev/null
      if command -v pnpm &>/dev/null; then
        echo "Using pnpm..."
        pnpm install
      else
        echo "Using npm..."
        npm install
      fi
      popd >/dev/null

      (cd "$SCRIPT_DIR" && go generate ./... && go build -tags tray -o backrest ./cmd/backrest)
      echo "Build complete"
      ;;
    release)
      echo "Downloading latest release from GitHub..."
      local os arch artifact url tmpdir
      os="$(uname -s)"
      arch="$(uname -m)"

      # Map architecture to goreleaser artifact naming
      case "$arch" in
        x86_64)        arch="x86_64" ;;
        aarch64|arm64) arch="arm64" ;;
        armv6l)        arch="armv6" ;;
        armv7l)        arch="armv7" ;;
        *)
          echo "Error: unsupported architecture: $arch"
          exit 1
          ;;
      esac

      artifact="backrest_${os}_${arch}.tar.gz"
      url="https://github.com/garethgeorge/backrest/releases/latest/download/${artifact}"

      tmpdir="$(mktemp -d)"
      # shellcheck disable=SC2064
      trap "rm -rf '$tmpdir'" EXIT

      echo "Downloading $url"
      if command -v curl &>/dev/null; then
        curl -fsSL "$url" -o "$tmpdir/$artifact"
      elif command -v wget &>/dev/null; then
        wget -qO "$tmpdir/$artifact" "$url"
      else
        echo "Error: neither curl nor wget found"
        exit 1
      fi

      tar -xzf "$tmpdir/$artifact" -C "$tmpdir"
      if [ ! -f "$tmpdir/backrest" ]; then
        echo "Error: backrest binary not found in downloaded archive"
        exit 1
      fi

      # Stage in tmpdir; install_binary reads RELEASE_BINARY
      RELEASE_BINARY="$tmpdir/backrest"
      echo "Downloaded $artifact"
      ;;
    *)
      echo "Error: unknown acquisition mode: $mode"
      exit 1
      ;;
  esac
}

run_for_bin_dir() {
  if is_in_install_home "$BIN_DIR"; then
    run_as_install_user "$@"
  elif [ "$(id -u)" -eq 0 ] || [ "$BIN_DIR_USE_SUDO" = false ]; then
    "$@"
  else
    sudo "$@"
  fi
}

install_binary() {
  local src
  if [ -n "${RELEASE_BINARY:-}" ]; then
    src="$RELEASE_BINARY"
  else
    src="$SCRIPT_DIR/backrest"
  fi
  echo "Installing backrest to $BIN_DIR"
  run_for_bin_dir mkdir -p "$BIN_DIR"
  if is_in_install_home "$BIN_DIR" && [ "$(id -u)" -eq 0 ] && [ "$INSTALL_USER" != "root" ]; then
    install -m 755 -o "$INSTALL_USER" -g "$(id -gn "$INSTALL_USER")" "$src" "$BIN_PATH"
  else
    run_for_bin_dir install -m 755 "$src" "$BIN_PATH"
  fi
}

# =============================================================================
# Service creation functions
# =============================================================================

create_systemd_service() {
  echo "Creating systemd service at /etc/systemd/system/backrest.service"
  sudo tee /etc/systemd/system/backrest.service >/dev/null <<-EOM
[Unit]
Description=Backrest Service
After=network.target

[Service]
Type=simple
User=${INSTALL_USER}
Group=${INSTALL_USER}
ExecStart=$(quote_if_spaces "$BIN_PATH")
Restart=on-failure
Environment="BACKREST_PORT=$BACKREST_PORT"

[Install]
WantedBy=multi-user.target
EOM
  sudo systemctl daemon-reload
}

create_openrc_service() {
  echo "Creating openrc service at /etc/init.d/backrest"
  sudo tee /etc/init.d/backrest >/dev/null <<-EOM
#!/sbin/openrc-run
description="Backrest Service"

depend() {
    need loopback
    use net logger
}

export BACKREST_PORT="${BACKREST_PORT}"

command=$(quote_if_spaces "$BIN_PATH")
command_background=true
pidfile="/run/\${RC_SVCNAME}.pid"
command_user="${INSTALL_USER}:${INSTALL_USER}"
supervisor=supervise-daemon

EOM
  sudo chmod 755 /etc/init.d/backrest
}

create_autostart_desktop() {
  local autostart_dir="$INSTALL_XDG_CONFIG_HOME/autostart"
  local desktop_file="$autostart_dir/backrest.desktop"

  run_as_install_user mkdir -p "$autostart_dir"
  run_as_install_user tee "$desktop_file" >/dev/null <<-EOM
[Desktop Entry]
Name=Backrest
Comment=Backrest backup manager tray applet
Exec=env BACKREST_PORT=$BACKREST_PORT $(quote_if_spaces "$BIN_PATH") --tray
Icon=backrest
Type=Application
Categories=Utility;
X-GNOME-Autostart-enabled=true
EOM
  echo "Created tray autostart entry at $desktop_file"
}

create_launchd_plist() {
  local launchd_path="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
  case ":$launchd_path:" in
    *":$BIN_DIR:"*) ;;
    *) launchd_path="${BIN_DIR}:${launchd_path}" ;;
  esac

  echo "Creating launchd plist at /Library/LaunchAgents/com.backrest.plist"
  sudo tee /Library/LaunchAgents/com.backrest.plist >/dev/null <<-EOM
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.backrest</string>
    <key>ProgramArguments</key>
    <array>
    <string>$(xml_escape "$BIN_PATH")</string>
    </array>
    <key>KeepAlive</key>
    <true/>
    <key>EnvironmentVariables</key>
    <dict>
        <key>PATH</key>
        <string>$(xml_escape "$launchd_path")</string>
        <key>BACKREST_PORT</key>
        <string>$BACKREST_PORT</string>
    </dict>
</dict>
</plist>
EOM
}

enable_launchd_plist() {
  local uid target prefix
  uid="$(id -u "$(logname 2>/dev/null || echo "$USER")")"
  target="gui/$uid"

  if [ "$(id -u)" -eq 0 ]; then
    prefix="sudo -u #$uid "
  else
    prefix=""
  fi

  echo "Bootstrapping launchd agent into $target:"
  echo "  ${prefix}launchctl bootout $target/com.backrest    # tear down any existing instance"
  echo "  ${prefix}launchctl bootstrap $target /Library/LaunchAgents/com.backrest.plist"
  echo "  ${prefix}launchctl kickstart -k $target/com.backrest"

  if [ "$(id -u)" -eq 0 ]; then
    sudo -u "#$uid" launchctl bootout "$target/com.backrest" 2>/dev/null || true
    sudo -u "#$uid" launchctl bootstrap "$target" /Library/LaunchAgents/com.backrest.plist
    sudo -u "#$uid" launchctl kickstart -k "$target/com.backrest"
  else
    launchctl bootout "$target/com.backrest" 2>/dev/null || true
    launchctl bootstrap "$target" /Library/LaunchAgents/com.backrest.plist
    launchctl kickstart -k "$target/com.backrest"
  fi
  echo "Loaded and started launchd agent"
  echo ""
  echo "To manually stop/unload later:"
  echo "  ${prefix}launchctl bootout $target/com.backrest"
  echo "To manually start/load again:"
  echo "  ${prefix}launchctl bootstrap $target /Library/LaunchAgents/com.backrest.plist"
  echo "  ${prefix}launchctl kickstart -k $target/com.backrest"
}

# =============================================================================
# Install orchestration
# =============================================================================

install_linux() {
  local mode="$1"

  case "$mode" in
    tray)
      install_binary
      create_autostart_desktop
      echo ""
      echo "Backrest installed in tray mode."
      echo "It will start automatically when you next log in to your desktop session."
      # Try to start it now in the background so the user doesn't have to log out/in.
      # This only works if we have access to the user's graphical session; if not,
      # the autostart entry will still pick it up on next login.
      if [ "$(id -u)" -eq 0 ] && [ "$INSTALL_USER" != "root" ]; then
        echo "Starting backrest tray as $INSTALL_USER..."
        sudo -u "$INSTALL_USER" \
          env BACKREST_PORT="$BACKREST_PORT" \
          nohup "$BIN_PATH" --tray >/dev/null 2>&1 &
        disown 2>/dev/null || true
        echo "(If the tray icon doesn't appear, your graphical session may not be"
        echo " reachable from this shell -- log out/in and the autostart entry will"
        echo " launch it. Or run manually: $(quote_if_spaces "$BIN_PATH") --tray &)"
      else
        echo "Starting backrest tray..."
        BACKREST_PORT="$BACKREST_PORT" \
          nohup "$BIN_PATH" --tray >/dev/null 2>&1 &
        disown 2>/dev/null || true
      fi
      ;;
    service)
      install_binary
      if systemctl --version &>/dev/null; then
        echo "Systemd detected."
        create_systemd_service
        sudo systemctl enable backrest
        sudo systemctl start backrest
        echo "Started backrest systemd service"
      elif rc-status --version &>/dev/null; then
        echo "OpenRC detected."
        create_openrc_service
        sudo rc-update add backrest default
        sudo rc-service backrest start
        echo "Started backrest openrc service"
      else
        echo "Neither systemd nor openrc found. Binary installed without service."
      fi
      ;;
  esac
}

install_darwin() {
  install_binary
  run_for_bin_dir xattr -d com.apple.quarantine "$BIN_PATH" 2>/dev/null || true
  create_launchd_plist
  enable_launchd_plist
}

# =============================================================================
# Main
# =============================================================================

OS="$(uname -s)"
if [ "$OS" != "Darwin" ] && [ "$OS" != "Linux" ]; then
  echo "Error: unsupported OS '$OS'. This script supports Linux and macOS (Darwin) only."
  exit 1
fi

# Verify target binary directory is writable (and fall back if default is read-only)
# before touching any existing installation or downloading artifacts.
if [ "$UNINSTALL_ONLY" = false ]; then
  resolve_bin_dir
fi

# Step 1: Detect previous installation
detect_previous_binaries
PREV_VERSION="$(detect_previous_version)"
PREV_MODE="$(detect_previous_mode)"

if [ -n "$PREV_VERSION" ]; then
  echo "Detected previous installation: version=${PREV_VERSION}, mode=${PREV_MODE:-unknown}"
elif [ -n "$PREV_MODE" ]; then
  echo "Detected previous installation: mode=${PREV_MODE} (version unknown)"
fi

# Determine effective install mode early so we know whether upfront sudo auth is needed.
EFFECTIVE_MODE=""
if [ "$UNINSTALL_ONLY" = false ]; then
  if [ "$OS" = "Darwin" ]; then
    EFFECTIVE_MODE="launchd"
  elif [ -n "$INSTALL_MODE" ]; then
    EFFECTIVE_MODE="$INSTALL_MODE"
  elif [ "$PREV_MODE" = "tray" ]; then
    EFFECTIVE_MODE="tray"
  else
    EFFECTIVE_MODE="service"
  fi
fi

# Pre-authenticate sudo only when planned steps actually require root privileges.
if needs_sudo; then
  ensure_sudo
fi

# Step 2: Remove all existing artifacts
if [ -n "$PREV_MODE" ] || [ -n "$PREV_VERSION" ]; then
  echo "Removing previous installation..."
  remove_all
  echo ""
fi

# If uninstall-only, we're done
if [ "$UNINSTALL_ONLY" = true ]; then
  if [ -n "$PREV_MODE" ] || [ -n "$PREV_VERSION" ]; then
    echo "Uninstall complete."
  else
    echo "No existing backrest installation found. Nothing to remove."
  fi
  exit 0
fi

# Step 3: Determine acquisition mode
# (Already forced to "release" earlier under PIPED_INVOCATION, so SCRIPT_DIR is
# guaranteed non-empty when we hit the local-detect branch below.)
if [ -z "$ACQUISITION_MODE" ]; then
  if [ -n "$SCRIPT_DIR" ] && [ -f "$SCRIPT_DIR/backrest" ]; then
    ACQUISITION_MODE="local"
  else
    ACQUISITION_MODE="release"
  fi
fi

# Acquire the binary
acquire_binary "$ACQUISITION_MODE"

# Announce auto-detected / defaulted Linux install mode
if [ "$OS" = "Linux" ] && [ -z "$INSTALL_MODE" ]; then
  # Auto-detect from previous install; default to service otherwise.
  if [ "$PREV_MODE" = "tray" ]; then
    echo "Re-using previous install mode: tray"
  elif [ "$PREV_MODE" = "systemd" ] || [ "$PREV_MODE" = "openrc" ]; then
    echo "Re-using previous install mode: service"
  # elif detect_dbus_desktop; then
  #   echo "Desktop session with D-Bus detected -- installing as tray app."
  #   echo "Use --no-tray to install as a system service instead."
  else
    echo "Defaulting to system service install."
  fi
fi

# Step 4: Install
echo ""
if [ "$OS" = "Darwin" ]; then
  echo "Installing on macOS (launchd)..."
  install_darwin
elif [ "$OS" = "Linux" ]; then
  echo "Installing on Linux (${EFFECTIVE_MODE})..."
  install_linux "$EFFECTIVE_MODE"
fi

# Step 5: Summary
NEW_VERSION="$("$BIN_PATH" --version 2>/dev/null || echo "unknown")"

echo ""
echo "=== Installation Summary ==="
if [ -n "$PREV_VERSION" ]; then
  echo "  Previous version : $PREV_VERSION"
  echo "  New version      : $NEW_VERSION"
else
  echo "  Version          : $NEW_VERSION"
fi
echo "  Installed binary : $BIN_PATH"
echo "  Install mode     : $EFFECTIVE_MODE"
echo "  Logs             : ~/.local/share/backrest/processlogs/backrest.log"
if [ "$ALLOW_REMOTE_ACCESS" = true ]; then
  echo "  Access URL       : http://0.0.0.0:9898 (remote access enabled)"
  echo "  Note: Ensure proper firewall configuration or authentication is set up."
else
  echo "  Access URL       : http://localhost:9898"
fi
echo "============================"

if ! is_in_path "$BIN_DIR"; then
  echo ""
  echo "Note: '$BIN_DIR' is not in your current PATH."
  echo "Add it to your shell profile (e.g. ~/.bashrc or ~/.zshrc) to invoke 'backrest' directly:"
  echo "  export PATH=\"$BIN_DIR:\$PATH\""
fi
