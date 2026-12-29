#!/bin/bash
{
# The rest of this script is one group in braces. bash reads a group up to its
# closing brace before it runs any of it. Piped in from curl, a download that
# stops early is then a syntax error and nothing runs. Read line by line, bash
# would run the part that arrived: it could remove the previous installation
# and stop before the new one is in place.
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
BIN_DIR="${BACKREST_BIN_DIR:-$DEFAULT_BIN_DIR}"
BIN_PATH=""
ALLOW_REMOTE_ACCESS=false
INSTALL_MODE=""       # "tray", "service", or "" (auto-detect)
UNINSTALL_ONLY=false
ACQUISITION_MODE=""   # "local", "source", "release", or "" (auto-detect)
RELEASE_VERSION="${BACKREST_VERSION:-}"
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
  echo "  --version <tag>             Download a specific release tag (e.g. v1.15.0-beta.1 or latest; env: BACKREST_VERSION)"
  echo "  --root                      Acknowledge install as root (services run as root)"
  echo "  -h, --help                  Show this help message and exit"
  echo ""
  echo "Curl-piped invocation:"
  echo "  curl -fsSL https://raw.githubusercontent.com/garethgeorge/backrest/main/install.sh | sudo bash"
  echo "  curl -fsSL https://raw.githubusercontent.com/garethgeorge/backrest/main/install.sh | sudo bash -s -- --no-tray"
  echo "  curl -fsSL https://raw.githubusercontent.com/garethgeorge/backrest/main/install.sh | bash -s -- --version v1.15.0-beta.1"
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
      shift 2
      ;;
    --bin-dir=*)
      BIN_DIR="${1#--bin-dir=}"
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
    --version)
      if [ $# -lt 2 ] || [ -z "$2" ]; then
        echo "Error: --version requires a non-empty release tag argument." >&2
        exit 1
      fi
      RELEASE_VERSION="$2"
      shift 2
      ;;
    --version=*)
      RELEASE_VERSION="${1#--version=}"
      if [ -z "$RELEASE_VERSION" ]; then
        echo "Error: --version requires a non-empty release tag argument." >&2
        exit 1
      fi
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

if [ -n "$RELEASE_VERSION" ]; then
  case "$ACQUISITION_MODE" in
    local|source)
      echo "Error: --version cannot be combined with --from-$ACQUISITION_MODE." >&2
      exit 1
      ;;
  esac
  if [ "$RELEASE_VERSION" = "latest" ]; then
    RELEASE_VERSION=""
  else
    if [[ "$RELEASE_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z._-]+)?$ ]]; then
      RELEASE_VERSION="v${RELEASE_VERSION}"
    fi
    if [[ ! "$RELEASE_VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z._-]+)?$ ]]; then
      echo "Error: invalid --version tag '${RELEASE_VERSION}' (expected e.g. v1.15.0, v1.15.0-beta.1, or latest)." >&2
      exit 1
    fi
  fi
  if [ -z "$ACQUISITION_MODE" ]; then
    ACQUISITION_MODE="release"
  fi
fi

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

# Service units need the primary group name, which is not always the user name
# (e.g. openSUSE puts users in "users").
INSTALL_GROUP="$(id -gn "$INSTALL_USER" 2>/dev/null || true)"
: "${INSTALL_GROUP:=$INSTALL_USER}"

# Resolve the install user's XDG config dir. Don't honor $XDG_CONFIG_HOME from
# the current env when running via sudo -- that value belongs to root.
if [ "$(id -u)" -eq 0 ] && [ "$INSTALL_USER" != "root" ]; then
  INSTALL_XDG_CONFIG_HOME="$INSTALL_HOME/.config"
else
  INSTALL_XDG_CONFIG_HOME="${XDG_CONFIG_HOME:-$INSTALL_HOME/.config}"
fi

# Run a command as a target user. When already root, drop privileges via
# runuser -> su -> sudo so root installs work even without a sudo binary.
run_as_user() {
  local user="$1"
  shift
  [ $# -gt 0 ] || return 0

  if [ "$(id -u)" -ne 0 ]; then
    command sudo -u "$user" "$@"
    return $?
  fi

  case "$user" in
    \#*)
      local uid="${user#\#}"
      if [ "$uid" = "0" ]; then
        "$@"
        return $?
      fi
      # macOS launchctl targets "#$uid"; command sudo handles numeric UIDs
      # natively and preserves Darwin bootstrap context.
      if type -P sudo &>/dev/null; then
        command sudo -u "$user" "$@"
        return $?
      fi
      local resolved=""
      if command -v getent &>/dev/null; then
        resolved="$(getent passwd "$uid" 2>/dev/null | cut -d: -f1 || true)"
      fi
      if [ -z "$resolved" ] && command -v id &>/dev/null; then
        resolved="$(id -nu "$uid" 2>/dev/null || true)"
      fi
      user="${resolved:-$uid}"
      ;;
    root)
      "$@"
      return $?
      ;;
  esac

  if command -v runuser &>/dev/null; then
    runuser -u "$user" -- "$@"
  elif command -v su &>/dev/null; then
    local cmd="" arg sq="'"
    for arg in "$@"; do
      cmd="${cmd:+$cmd }'${arg//$sq/$sq\\$sq$sq}'"
    done
    if [ "$(uname -s)" = "Darwin" ]; then
      su "$user" -c "exec $cmd"
    else
      su -s /bin/sh "$user" -c "exec $cmd"
    fi
  elif type -P sudo &>/dev/null; then
    command sudo -u "$user" "$@"
  else
    echo "Error: cannot drop privileges to '$user': neither runuser, su, nor sudo found." >&2
    return 1
  fi
}

# Run a command as the install user (drop privileges if currently root).
run_as_install_user() {
  if [ "$(id -u)" -eq 0 ] && [ "$INSTALL_USER" != "root" ]; then
    run_as_user "$INSTALL_USER" "$@"
  else
    "$@"
  fi
}

# Root already has the permissions that sudo would grant, and minimal root
# environments (e.g. containers, Proxmox VE) may not have sudo installed.
sudo() {
  if [ "$(id -u)" -ne 0 ]; then
    command sudo "$@"
    return $?
  fi

  case "${1:-}" in
    -v)
      return 0
      ;;
    -n)
      if [ "${2:-}" = "true" ] && [ $# -eq 2 ]; then
        return 0
      fi
      ;;
    -u)
      if [ $# -lt 3 ]; then
        echo "sudo: option '-u' requires a user and command" >&2
        return 1
      fi
      local user="$2"
      shift 2
      run_as_user "$user" "$@"
      return $?
      ;;
    -u?*)
      local user="${1#-u}"
      shift
      run_as_user "$user" "$@"
      return $?
      ;;
  esac

  "$@"
}

# Resolve the uid whose GUI session owns the launch agent. $SUDO_UID is the
# invoking user under sudo; logname/$USER are unreliable without a controlling
# terminal and used to resolve to root, i.e. the invalid domain "gui/0".
target_uid() {
  printf '%s' "${SUDO_UID:-$(id -u)}"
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
SUDO_READY=false

ensure_sudo() {
  if [ "$(id -u)" -eq 0 ] || [ "$SUDO_READY" = true ]; then
    return 0
  fi
  if ! type -P sudo &>/dev/null; then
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
# Detection helpers
# =============================================================================

detect_previous_version() {
  if [ -x "$BIN_PATH" ]; then
    "$BIN_PATH" --version 2>/dev/null || echo "unknown"
  elif [ -f "$BIN_PATH" ] || [ -L "$BIN_PATH" ]; then
    echo "unknown"
  else
    echo ""
  fi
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

run_launchctl_gui() {
  local uid="$1"
  shift
  if [ "$(id -u)" -eq 0 ]; then
    sudo -u "#$uid" launchctl "$@"
  else
    launchctl "$@"
  fi
}

remove_launchd_plist() {
  if [ -f /Library/LaunchAgents/com.backrest.plist ]; then
    local uid prefix=""
    uid="$(target_uid)"
    if [ "$(id -u)" -eq 0 ]; then
      prefix="sudo -u #$uid "
    fi
    if [ "$uid" -ne 0 ] && launchctl print "gui/$uid" >/dev/null 2>&1; then
      echo "Tearing down launchd agent:"
      echo "  ${prefix}launchctl bootout gui/$uid/com.backrest"
      run_launchctl_gui "$uid" bootout "gui/$uid/com.backrest" 2>/dev/null || true
    else
      echo "No active GUI session for uid $uid; skipping launchctl bootout."
    fi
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
  if [ -f "$BIN_PATH" ] || [ -L "$BIN_PATH" ]; then
    if is_in_install_home "$BIN_PATH"; then
      run_as_install_user rm -f "$BIN_PATH"
    else
      sudo rm -f "$BIN_PATH"
    fi
    echo "Removed $BIN_PATH"
  fi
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

STAGE_TMPDIR=""
cleanup_stage_tmpdir() {
  if [ -n "${STAGE_TMPDIR:-}" ] && [ -d "$STAGE_TMPDIR" ]; then
    rm -rf "$STAGE_TMPDIR"
  fi
  STAGE_TMPDIR=""
}

acquire_binary() {
  local mode="$1"

  case "$mode" in
    local)
      if [ ! -f "$SCRIPT_DIR/backrest" ]; then
        echo "Error: no backrest binary found in $SCRIPT_DIR"
        exit 1
      fi
      echo "Using local binary from $SCRIPT_DIR/backrest"
      cleanup_stage_tmpdir
      STAGE_TMPDIR="$(mktemp -d)"
      trap cleanup_stage_tmpdir EXIT
      cp "$SCRIPT_DIR/backrest" "$STAGE_TMPDIR/backrest"
      RELEASE_BINARY="$STAGE_TMPDIR/backrest"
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
      local os arch artifact url tmpdir
      if [ -n "$RELEASE_VERSION" ]; then
        echo "Downloading release ${RELEASE_VERSION} from GitHub..."
      else
        echo "Downloading latest release from GitHub..."
      fi
      os="$(uname -s)"
      arch="$(uname -m)"

      case "$arch" in
        x86_64)              arch="x86_64" ;;
        i386|i486|i586|i686) arch="i386" ;;
        aarch64|arm64)       arch="arm64" ;;
        armv6l)              arch="armv6" ;;
        armv7l)              arch="armv7" ;;
        *)
          echo "Error: unsupported architecture: $arch"
          exit 1
          ;;
      esac

      artifact="backrest_${os}_${arch}.tar.gz"
      if [ -n "$RELEASE_VERSION" ]; then
        url="https://github.com/garethgeorge/backrest/releases/download/${RELEASE_VERSION}/${artifact}"
      else
        url="https://github.com/garethgeorge/backrest/releases/latest/download/${artifact}"
      fi

      cleanup_stage_tmpdir
      STAGE_TMPDIR="$(mktemp -d)"
      tmpdir="$STAGE_TMPDIR"
      trap cleanup_stage_tmpdir EXIT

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
  else
    sudo "$@"
  fi
}

check_bin_dir_writable() {
  local probe
  if ! run_for_bin_dir mkdir -p "$BIN_DIR" 2>/dev/null || \
     ! probe="$(run_for_bin_dir mktemp "$BIN_DIR/.backrest-install-probe.XXXXXX" 2>/dev/null)"; then
    echo "Error: failed to install backrest into '$BIN_DIR'." >&2
    echo "If '$BIN_DIR' is on a read-only filesystem (e.g. SteamOS), re-run with:" >&2
    echo "  --bin-dir \"\$HOME/.local/bin\" (or BACKREST_BIN_DIR=\"\$HOME/.local/bin\")" >&2
    return 1
  fi
  run_for_bin_dir rm -f "$probe" 2>/dev/null || true
}

install_binary() {
  local src
  if [ -n "${RELEASE_BINARY:-}" ]; then
    src="$RELEASE_BINARY"
  else
    src="$SCRIPT_DIR/backrest"
  fi
  echo "Installing backrest to $BIN_DIR"
  if ! run_for_bin_dir mkdir -p "$BIN_DIR" || ! (
    if is_in_install_home "$BIN_DIR" && [ "$(id -u)" -eq 0 ] && [ "$INSTALL_USER" != "root" ]; then
      install -m 755 -o "$INSTALL_USER" -g "$INSTALL_GROUP" "$src" "$BIN_PATH"
    else
      run_for_bin_dir install -m 755 "$src" "$BIN_PATH"
    fi
  ); then
    echo "Error: failed to install backrest into '$BIN_DIR'." >&2
    echo "If '$BIN_DIR' is on a read-only filesystem (e.g. SteamOS), re-run with:" >&2
    echo "  --bin-dir \"\$HOME/.local/bin\" (or BACKREST_BIN_DIR=\"\$HOME/.local/bin\")" >&2
    return 1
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
Group=${INSTALL_GROUP}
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
command_user="${INSTALL_USER}:${INSTALL_GROUP}"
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
  local uid target prefix=""
  uid="$(target_uid)"
  target="gui/$uid"

  if [ "$(id -u)" -eq 0 ]; then
    prefix="sudo -u #$uid "
  fi

  if ! launchctl print "$target" >/dev/null 2>&1; then
    echo "Warning: $target does not exist -- user $uid has no active graphical session."
    echo "The agent is installed and will be loaded at the next graphical login."
    echo ""
    echo "To start it manually from that session:"
    echo "  launchctl bootstrap $target /Library/LaunchAgents/com.backrest.plist"
    return 0
  fi

  echo "Bootstrapping launchd agent into $target:"
  echo "  ${prefix}launchctl bootout $target/com.backrest    # tear down any existing instance"
  echo "  ${prefix}launchctl bootstrap $target /Library/LaunchAgents/com.backrest.plist"
  echo "  ${prefix}launchctl kickstart -k $target/com.backrest"

  run_launchctl_gui "$uid" bootout "$target/com.backrest" 2>/dev/null || true
  run_launchctl_gui "$uid" bootstrap "$target" /Library/LaunchAgents/com.backrest.plist
  run_launchctl_gui "$uid" kickstart -k "$target/com.backrest"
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
      if [ "$(id -u)" -eq 0 ] && [ "$INSTALL_USER" != "root" ]; then
        echo "Starting backrest tray as $INSTALL_USER..."
        run_as_install_user \
          env BACKREST_PORT="$BACKREST_PORT" \
          nohup "$BIN_PATH" --tray </dev/null >/dev/null 2>&1 &
        disown 2>/dev/null || true
        echo "(If the tray icon doesn't appear, your graphical session may not be"
        echo " reachable from this shell -- log out/in and the autostart entry will"
        echo " launch it. Or run manually: $(quote_if_spaces "$BIN_PATH") --tray &)"
      else
        echo "Starting backrest tray..."
        BACKREST_PORT="$BACKREST_PORT" \
          nohup "$BIN_PATH" --tray </dev/null >/dev/null 2>&1 &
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

require_darwin_user_uid() {
  local uid
  uid="$(target_uid)"
  if [ "$uid" -eq 0 ]; then
    echo "Error: macOS installs need a graphical user session; root has none."
    echo "Re-run as your desktop user (sudo will be invoked where needed)."
    exit 1
  fi
}

install_darwin() {
  require_darwin_user_uid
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

if [ "$UNINSTALL_ONLY" = false ] && [ "$OS" = "Darwin" ]; then
  require_darwin_user_uid
fi

# Step 1: Detect previous installation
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
if [ "$(id -u)" -ne 0 ]; then
  if [ "$UNINSTALL_ONLY" = true ] || [ "$EFFECTIVE_MODE" = "tray" ]; then
    if ! is_in_install_home "$BIN_DIR" || \
       [ -f /etc/systemd/system/backrest.service ] || \
       [ -f /etc/init.d/backrest ] || \
       [ -f /Library/LaunchAgents/com.backrest.plist ]; then
      ensure_sudo
    fi
  else
    ensure_sudo
  fi
fi

# Step 2: Uninstall-only runs never need the network
if [ "$UNINSTALL_ONLY" = true ]; then
  if [ -n "$PREV_MODE" ] || [ -n "$PREV_VERSION" ]; then
    echo "Removing previous installation..."
    remove_all
    echo ""
    echo "Uninstall complete."
  else
    echo "No existing backrest installation found. Nothing to remove."
  fi
  exit 0
fi

# Step 3: Determine acquisition mode
if [ -z "$ACQUISITION_MODE" ]; then
  if [ -n "$SCRIPT_DIR" ] && [ -f "$SCRIPT_DIR/backrest" ]; then
    ACQUISITION_MODE="local"
  else
    ACQUISITION_MODE="release"
  fi
fi

# Step 4: Acquire and validate the new binary *before* removing anything: a
# failed download or unusable binary must not leave the host without a working
# installation (GH #1218).
acquire_binary "$ACQUISITION_MODE"

if [ -n "${RELEASE_BINARY:-}" ]; then
  chmod 755 "$RELEASE_BINARY"
  if ! "$RELEASE_BINARY" --version >/dev/null 2>&1; then
    echo "Error: the acquired backrest binary does not run on this system."
    exit 1
  fi
fi

# Verify destination writability before tearing down any existing installation.
check_bin_dir_writable

# Announce auto-detected / defaulted Linux install mode
if [ "$OS" = "Linux" ] && [ -z "$INSTALL_MODE" ]; then
  if [ "$PREV_MODE" = "tray" ]; then
    echo "Re-using previous install mode: tray"
  elif [ "$PREV_MODE" = "systemd" ] || [ "$PREV_MODE" = "openrc" ]; then
    echo "Re-using previous install mode: service"
  else
    echo "Defaulting to system service install."
  fi
fi

# Step 5: Remove the previous installation only now that a usable binary is staged.
if [ -n "$PREV_MODE" ] || [ -n "$PREV_VERSION" ]; then
  echo "Removing previous installation..."
  remove_all
  echo ""
fi

# Step 6: Install
echo ""
if [ "$OS" = "Darwin" ]; then
  echo "Installing on macOS (launchd)..."
  install_darwin
elif [ "$OS" = "Linux" ]; then
  echo "Installing on Linux (${EFFECTIVE_MODE})..."
  install_linux "$EFFECTIVE_MODE"
fi

# Step 7: Summary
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
}
