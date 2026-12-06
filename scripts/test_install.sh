#!/usr/bin/env bash
# Self-contained local sandbox test suite for install.sh and uninstall.sh.
#
# Runs completely offline inside an ephemeral mktemp -d sandbox cleaned up on
# EXIT, using lightweight mock binaries (sudo, systemctl, findmnt, tee, curl,
# pkill, plus safety wrappers for mktemp/rm) so host state is never mutated
# and real systemd/root/sudo/GitHub access is never required.

set -euo pipefail

if [ "$(uname -s)" != "Linux" ]; then
  echo "Error: $0 only supports Linux (this tray/systemd/SteamOS sandbox harness does not mock macOS launchd)." >&2
  exit 1
fi

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
INSTALL_SH="$REPO_ROOT/install.sh"
UNINSTALL_SH="$REPO_ROOT/uninstall.sh"

ORIG_PATH="$PATH"
REAL_MKTEMP="$(command -v mktemp)"
REAL_TEE="$(command -v tee)"
REAL_RM="$(command -v rm)"

SANDBOX_ROOT="$("$REAL_MKTEMP" -d)"
cleanup() {
  if [ -d "$SANDBOX_ROOT" ]; then
    chmod -R u+w "$SANDBOX_ROOT" 2>/dev/null || true
    "$REAL_RM" -rf "$SANDBOX_ROOT"
  fi
}
trap cleanup EXIT

export SANDBOX_ROOT
export TMPDIR="$SANDBOX_ROOT/tmp"
MOCK_BIN="$SANDBOX_ROOT/mocks/bin"
LIB_INSTALL="$SANDBOX_ROOT/lib_install.sh"
mkdir -p "$TMPDIR" "$MOCK_BIN" "$SANDBOX_ROOT/cases"

# Extract everything in install.sh before "# Main" so unit tests can source
# helper functions without triggering top-level main execution.
if ! grep -q '^# Main$' "$INSTALL_SH"; then
  echo "Error: expected '# Main' marker not found in $INSTALL_SH" >&2
  exit 1
fi
sed '/^# Main$/,$d' "$INSTALL_SH" > "$LIB_INSTALL"

# =============================================================================
# Lightweight mock binaries & safety wrappers
# =============================================================================

cat > "$MOCK_BIN/sudo" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

if [ -n "${MOCK_LOG:-}" ]; then
  printf 'sudo %s\n' "$*" >> "$MOCK_LOG"
fi

if [ "${1:-}" = "-n" ] && [ "${2:-}" = "true" ]; then
  exit 1
fi

if [ "${1:-}" = "-v" ]; then
  exit 0
fi

if [ "${1:-}" = "-u" ]; then
  shift 2
  exec "$@"
fi

run_with_sandbox_write() {
  local target="$1"
  shift
  case "$target" in
    "$SANDBOX_ROOT"/*)
      local parent orig_mode=""
      parent="$(dirname "$target")"
      if [ -d "$parent" ] && [ ! -w "$parent" ]; then
        orig_mode="$(stat -c '%a' "$parent" 2>/dev/null || stat -f '%OLp' "$parent" 2>/dev/null || true)"
        chmod u+w "$parent"
      fi
      local rc=0
      "$@" || rc=$?
      if [ -n "$orig_mode" ]; then
        chmod "$orig_mode" "$parent"
      fi
      return "$rc"
      ;;
    *)
      echo "mock sudo: refusing write outside sandbox: $target" >&2
      return 1
      ;;
  esac
}

cmd="${1:-}"
case "$cmd" in
  systemctl|tee)
    exec "$@"
    ;;
  rm)
    for arg in "${@:2}"; do
      case "$arg" in
        -*) continue ;;
        "$SANDBOX_ROOT"/*)
          run_with_sandbox_write "$arg" "$REAL_RM" -f "$arg"
          ;;
        *)
          if [ -n "${MOCK_CAPTURE_DIR:-}" ] && [ -e "$MOCK_CAPTURE_DIR$arg" ]; then
            "$REAL_RM" -f "$MOCK_CAPTURE_DIR$arg"
          fi
          ;;
      esac
    done
    exit 0
    ;;
  chmod)
    mode="${2:-}"
    for arg in "${@:3}"; do
      case "$arg" in
        "$SANDBOX_ROOT"/*) chmod "$mode" "$arg" ;;
        *) ;;
      esac
    done
    exit 0
    ;;
  env|mkdir|install)
    last_arg="${!#}"
    run_with_sandbox_write "$last_arg" "$@"
    exit $?
    ;;
  *)
    exec "$@"
    ;;
esac
EOF

cat > "$MOCK_BIN/systemctl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

if [ -n "${MOCK_LOG:-}" ]; then
  printf 'systemctl %s\n' "$*" >> "$MOCK_LOG"
fi

case "${1:-}" in
  --version)
    echo "systemd 255 (mock)"
    exit 0
    ;;
  is-active)
    exit 3
    ;;
  *)
    exit 0
    ;;
esac
EOF

cat > "$MOCK_BIN/findmnt" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

target=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "-T" ]; then
    target="$arg"
    break
  fi
  prev="$arg"
done

if [ -n "${MOCK_LOG:-}" ]; then
  printf 'findmnt %s\n' "$*" >> "$MOCK_LOG"
fi

IFS=':' read -r -a ro_paths <<< "${MOCK_FINDMNT_RO_PATHS:-}"
for prefix in "${ro_paths[@]}"; do
  [ -z "$prefix" ] && continue
  if [ "$target" = "$prefix" ] || [[ "$target" == "$prefix"/* ]]; then
    echo "nosuid,nodev,ro,relatime"
    exit 0
  fi
done

echo "rw,relatime"
EOF

cat > "$MOCK_BIN/tee" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

append=false
targets=()
for arg in "$@"; do
  case "$arg" in
    -a|--append) append=true ;;
    -*) ;;
    *) targets+=("$arg") ;;
  esac
done

if [ "${#targets[@]}" -eq 0 ]; then
  exec "$REAL_TEE" "$@"
fi

all_in_sandbox=true
for t in "${targets[@]}"; do
  case "$t" in
    "$SANDBOX_ROOT"/*) ;;
    *) all_in_sandbox=false; break ;;
  esac
done

if [ "$all_in_sandbox" = true ]; then
  exec "$REAL_TEE" "$@"
fi

tmp_in="$("$REAL_MKTEMP" "$SANDBOX_ROOT/tmp/tee.XXXXXX")"
cat > "$tmp_in"

for t in "${targets[@]}"; do
  case "$t" in
    "$SANDBOX_ROOT"/*)
      mkdir -p "$(dirname "$t")"
      if [ "$append" = true ]; then
        cat "$tmp_in" >> "$t"
      else
        cp "$tmp_in" "$t"
      fi
      ;;
    *)
      if [ -n "${MOCK_LOG:-}" ]; then
        printf 'tee %s\n' "$t" >> "$MOCK_LOG"
      fi
      if [ -n "${MOCK_CAPTURE_DIR:-}" ]; then
        dest="$MOCK_CAPTURE_DIR$t"
        mkdir -p "$(dirname "$dest")"
        if [ "$append" = true ]; then
          cat "$tmp_in" >> "$dest"
        else
          cp "$tmp_in" "$dest"
        fi
      fi
      ;;
  esac
done

cat "$tmp_in"
"$REAL_RM" -f "$tmp_in"
EOF

cat > "$MOCK_BIN/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

if [ -n "${MOCK_LOG:-}" ]; then
  printf 'curl %s\n' "$*" >> "$MOCK_LOG"
fi

out=""
url=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o|--output)
      out="${2:-}"
      shift 2
      ;;
    -*)
      shift
      ;;
    *)
      url="$1"
      shift
      ;;
  esac
done

if [ -z "${MOCK_RELEASE_TARBALL:-}" ] || [ ! -f "$MOCK_RELEASE_TARBALL" ]; then
  echo "mock curl: MOCK_RELEASE_TARBALL not found: ${MOCK_RELEASE_TARBALL:-unset}" >&2
  exit 22
fi

if [ -n "${MOCK_CURL_EXPECTED_SUFFIX:-}" ]; then
  case "$url" in
    *"$MOCK_CURL_EXPECTED_SUFFIX") ;;
    *)
      echo "mock curl: unexpected URL '$url' (expected suffix '$MOCK_CURL_EXPECTED_SUFFIX')" >&2
      exit 22
      ;;
  esac
fi

if [ -z "$out" ]; then
  cat "$MOCK_RELEASE_TARBALL"
  exit 0
fi

case "$out" in
  "$SANDBOX_ROOT"/*)
    cp "$MOCK_RELEASE_TARBALL" "$out"
    ;;
  *)
    echo "mock curl: refusing to write outside sandbox: $out" >&2
    exit 1
    ;;
esac
EOF

cat > "$MOCK_BIN/pkill" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

if [ -n "${MOCK_LOG:-}" ]; then
  printf 'pkill %s\n' "$*" >> "$MOCK_LOG"
fi
exit 0
EOF

cat > "$MOCK_BIN/mktemp" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

tmpl=""
for arg in "$@"; do
  case "$arg" in
    -*) ;;
    *) tmpl="$arg" ;;
  esac
done

if [ -z "$tmpl" ]; then
  exec "$REAL_MKTEMP" "$@"
fi

case "$tmpl" in
  "$SANDBOX_ROOT"/*)
    exec "$REAL_MKTEMP" "$@"
    ;;
  *)
    echo "mktemp: failed to create file via template '$tmpl': Permission denied" >&2
    exit 1
    ;;
esac
EOF

cat > "$MOCK_BIN/rm" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

after_dashdash=false
for arg in "$@"; do
  if [ "$after_dashdash" = false ]; then
    case "$arg" in
      --) after_dashdash=true; continue ;;
      -*) continue ;;
    esac
  fi
  if [[ "$arg" == *"/../"* ]] || [[ "$arg" == *"/.." ]] || [ "$arg" = ".." ]; then
    echo "mock rm: refusing traversal path: $arg" >&2
    exit 1
  fi
  if [[ "$arg" == /* ]]; then
    case "$arg" in
      "$SANDBOX_ROOT"/*) ;;
      *)
        echo "mock rm: refusing to delete outside sandbox: $arg" >&2
        exit 1
        ;;
    esac
  else
    case "$PWD" in
      "$SANDBOX_ROOT"|"$SANDBOX_ROOT"/*) ;;
      *)
        echo "mock rm: refusing relative delete from outside sandbox ($PWD): $arg" >&2
        exit 1
        ;;
    esac
  fi
done

exec "$REAL_RM" "$@"
EOF

cat > "$MOCK_BIN/getent" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

if [ "${1:-}" = "passwd" ] && [ -n "${MOCK_GETENT_HOME:-}" ]; then
  user="${2:-user}"
  printf '%s:x:1000:100::%s:/bin/sh\n' "$user" "$MOCK_GETENT_HOME"
  exit 0
fi

real_getent="$(PATH="$ORIG_PATH" type -P getent || true)"
if [ -n "$real_getent" ]; then
  exec "$real_getent" "$@"
fi
exit 2
EOF

chmod +x \
  "$MOCK_BIN/sudo" \
  "$MOCK_BIN/systemctl" \
  "$MOCK_BIN/findmnt" \
  "$MOCK_BIN/tee" \
  "$MOCK_BIN/curl" \
  "$MOCK_BIN/pkill" \
  "$MOCK_BIN/mktemp" \
  "$MOCK_BIN/rm" \
  "$MOCK_BIN/getent"

export ORIG_PATH REAL_MKTEMP REAL_TEE REAL_RM
export PATH="$MOCK_BIN:$ORIG_PATH"

# =============================================================================
# Test harness & fixture builders
# =============================================================================

PASS_COUNT=0
FAIL_COUNT=0
TOTAL_COUNT=0

run_test() {
  local name="$1"
  local fn="$2"
  local err_file="$SANDBOX_ROOT/tmp/case_err.log"
  : > "$err_file"
  TOTAL_COUNT=$((TOTAL_COUNT + 1))

  set +e
  (
    set -euo pipefail
    "$fn"
  ) 2>"$err_file"
  local rc=$?
  set -e

  if [ "$rc" -eq 0 ]; then
    PASS_COUNT=$((PASS_COUNT + 1))
    echo "PASS: $name"
  else
    FAIL_COUNT=$((FAIL_COUNT + 1))
    echo "FAIL: $name (exit=$rc)"
    if [ -s "$err_file" ]; then
      sed 's/^/  | /' "$err_file"
    fi
  fi
}

assert_eq() {
  local expected="$1"
  local actual="$2"
  local msg="${3:-values differ}"
  if [ "$expected" != "$actual" ]; then
    echo "Assertion failed ($msg): expected=[$expected] actual=[$actual]" >&2
    return 1
  fi
}

assert_contains() {
  local haystack="$1"
  local needle="$2"
  local msg="${3:-substring not found}"
  if [[ "$haystack" != *"$needle"* ]]; then
    echo "Assertion failed ($msg): expected substring [$needle] in:" >&2
    printf '%s\n' "$haystack" >&2
    return 1
  fi
}

assert_not_contains() {
  local haystack="$1"
  local needle="$2"
  local msg="${3:-unexpected substring found}"
  if [[ "$haystack" == *"$needle"* ]]; then
    echo "Assertion failed ($msg): unexpected substring [$needle] found in:" >&2
    printf '%s\n' "$haystack" >&2
    return 1
  fi
}

assert_file_exists() {
  local path="$1"
  local msg="${2:-file missing}"
  if [ ! -f "$path" ]; then
    echo "Assertion failed ($msg): file does not exist: $path" >&2
    return 1
  fi
}

assert_not_exists() {
  local path="$1"
  local msg="${2:-file unexpectedly exists}"
  if [ -e "$path" ] || [ -L "$path" ]; then
    echo "Assertion failed ($msg): path unexpectedly exists: $path" >&2
    return 1
  fi
}

assert_executable() {
  local path="$1"
  local msg="${2:-not executable}"
  if [ ! -x "$path" ]; then
    echo "Assertion failed ($msg): file is not executable: $path" >&2
    return 1
  fi
}

assert_mock_logged() {
  local log_file="$1"
  local pattern="$2"
  local msg="${3:-expected mock call not logged}"
  if [ ! -f "$log_file" ] || ! grep -Fq -- "$pattern" "$log_file"; then
    echo "Assertion failed ($msg): pattern [$pattern] not found in $log_file" >&2
    [ -f "$log_file" ] && cat "$log_file" >&2
    return 1
  fi
}

assert_no_sudo_called() {
  local log_file="$1"
  local msg="${2:-sudo should not have been called}"
  if [ -f "$log_file" ] && grep -q '^sudo ' "$log_file"; then
    echo "Assertion failed ($msg): unexpected sudo invocation in $log_file:" >&2
    grep '^sudo ' "$log_file" >&2
    return 1
  fi
}

# Create a self-contained per-case sandbox directory and export HOME / XDG /
# mock logging variables inside the caller's test subshell.
setup_case() {
  local case_name="$1"
  CASE_DIR="$SANDBOX_ROOT/cases/$case_name"
  CASE_HOME="$CASE_DIR/home"
  CASE_STAGE="$CASE_DIR/stage"
  CASE_RELEASE="$CASE_DIR/release"
  mkdir -p "$CASE_HOME/.config" "$CASE_STAGE" "$CASE_RELEASE" "$CASE_DIR/captured"

  cp "$INSTALL_SH" "$CASE_STAGE/install.sh"
  cp "$UNINSTALL_SH" "$CASE_STAGE/uninstall.sh"
  chmod +x "$CASE_STAGE/install.sh" "$CASE_STAGE/uninstall.sh"

  export HOME="$CASE_HOME"
  export XDG_CONFIG_HOME="$CASE_HOME/.config"
  export MOCK_LOG="$CASE_DIR/mock.log"
  export MOCK_CAPTURE_DIR="$CASE_DIR/captured"
  export MOCK_FINDMNT_RO_PATHS=""
  export MOCK_RELEASE_TARBALL=""
  export MOCK_CURL_EXPECTED_SUFFIX=""
  export MOCK_GETENT_HOME="$CASE_HOME"
  unset BACKREST_BIN_DIR || true
  : > "$MOCK_LOG"
}

make_mock_backrest() {
  local dest="$1"
  local version="$2"
  mkdir -p "$(dirname "$dest")"
  cat > "$dest" <<EOF
#!/usr/bin/env bash
case "\${1:-}" in
  --version)
    echo "$version"
    ;;
  --tray)
    if [ -n "\${BACKREST_TRAY_LOG:-}" ]; then
      printf 'tray BACKREST_PORT=%s\n' "\${BACKREST_PORT:-}" >> "\$BACKREST_TRAY_LOG"
    fi
    ;;
esac
exit 0
EOF
  chmod +x "$dest"
}

expected_release_artifact() {
  local os arch
  os="$(uname -s)"
  arch="$(uname -m)"
  case "$arch" in
    x86_64)        arch="x86_64" ;;
    aarch64|arm64) arch="arm64" ;;
    armv6l)        arch="armv6" ;;
    armv7l)        arch="armv7" ;;
    *)             arch="$arch" ;;
  esac
  echo "backrest_${os}_${arch}.tar.gz"
}

make_release_tarball() {
  local version="$1"
  local out_tar="$2"
  local build_dir
  build_dir="$("$REAL_MKTEMP" -d "$SANDBOX_ROOT/tmp/tarbuild.XXXXXX")"
  make_mock_backrest "$build_dir/backrest" "$version"
  tar -czf "$out_tar" -C "$build_dir" backrest
  "$REAL_RM" -rf "$build_dir"
}

# Run a command ensuring a controlling terminal exists for `sudo -v </dev/tty`
# even when invoked from a detached/cron/CI session without /dev/tty.
run_with_tty_fallback() {
  if (: </dev/tty) 2>/dev/null; then
    "$@"
  elif command -v python3 &>/dev/null; then
    python3 -c '
import os, pty, sys
pid, fd = pty.fork()
if pid == 0:
    os.execvp(sys.argv[1], sys.argv[1:])
else:
    chunks = []
    while True:
        try:
            data = os.read(fd, 4096)
            if not data:
                break
            chunks.append(data)
        except OSError:
            break
    _, status = os.waitpid(pid, 0)
    sys.stdout.buffer.write(b"".join(chunks).replace(b"\r\n", b"\n"))
    sys.exit(os.waitstatus_to_exitcode(status))
' "$@"
  else
    "$@"
  fi
}

source_lib_install() {
  set --
  # shellcheck source=/dev/null
  source "$LIB_INSTALL"
}

# Build an isolated bin directory containing standard tools + sandbox mocks
# WITHOUT sudo, runuser, or su unless the caller adds them explicitly.
setup_no_sudo_bin() {
  local dest="$1"
  mkdir -p "$dest"

  local f base
  for f in "$MOCK_BIN"/*; do
    [ -e "$f" ] || continue
    base="${f##*/}"
    [ "$base" = "sudo" ] && continue
    ln -sf "$f" "$dest/$base"
  done

  local cmd resolved
  for cmd in \
    awk bash cat chmod cp cut dirname echo env false getent grep gzip head \
    id install ln ls mkdir mv nohup printf sed sh stat tar tr true uname \
    wc whoami
  do
    [ -e "$dest/$cmd" ] && continue
    if resolved="$(PATH="$ORIG_PATH" type -P "$cmd" 2>/dev/null)"; then
      ln -sf "$resolved" "$dest/$cmd"
    fi
  done
}

make_mock_id() {
  local dir="$1"
  local mock_uid="$2"
  local mock_group="$3"
  local real_id
  real_id="$(PATH="$ORIG_PATH" command -v id)"
  "$REAL_RM" -f "$dir/id"
  cat > "$dir/id" <<EOF
#!/usr/bin/env bash
case "\${1:-}" in
  -u)
    echo "$mock_uid"
    ;;
  -gn)
    if [ "$mock_group" = "__FAIL__" ]; then
      exit 1
    elif [ "\${2:-}" = "root" ]; then
      echo "root"
    else
      echo "$mock_group"
    fi
    ;;
  -nu)
    echo "\${SUDO_USER:-$(whoami)}"
    ;;
  *)
    exec "$real_id" "\$@"
    ;;
esac
EOF
  chmod +x "$dir/id"
}

make_mock_runuser() {
  local dir="$1"
  "$REAL_RM" -f "$dir/runuser"
  cat > "$dir/runuser" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [ -n "${MOCK_LOG:-}" ]; then
  printf 'runuser %s\n' "$*" >> "$MOCK_LOG"
fi
if [ "${1:-}" = "-u" ]; then
  shift 2
fi
if [ "${1:-}" = "--" ]; then
  shift
fi
exec "$@"
EOF
  chmod +x "$dir/runuser"
}

make_mock_su() {
  local dir="$1"
  "$REAL_RM" -f "$dir/su"
  cat > "$dir/su" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [ -n "${MOCK_LOG:-}" ]; then
  printf 'su %s\n' "$*" >> "$MOCK_LOG"
fi
cmd=""
while [ $# -gt 0 ]; do
  case "$1" in
    -s) shift 2 ;;
    -c) cmd="${2:-}"; shift 2 ;;
    *) shift ;;
  esac
done
exec /bin/sh -c "$cmd"
EOF
  chmod +x "$dir/su"
}

# =============================================================================
# Unit tests (sourced helper functions + syntax check)
# =============================================================================

test_syntax_check() {
  bash -n "$INSTALL_SH" "$UNINSTALL_SH"
}

test_extract_kv_bin() {
  setup_case "unit_extract_kv_bin"
  source_lib_install

  local systemd_unit="$CASE_DIR/backrest.service"
  cat > "$systemd_unit" <<'EOF'
[Service]
ExecStart=/usr/local/bin/backrest
EOF
  assert_eq "/usr/local/bin/backrest" "$(extract_kv_bin "$systemd_unit" ExecStart)" "systemd unquoted"

  cat > "$systemd_unit" <<'EOF'
[Service]
ExecStart=-@"/opt/my backrest/bin/backrest" --flag
EOF
  assert_eq "/opt/my backrest/bin/backrest" "$(extract_kv_bin "$systemd_unit" ExecStart)" "systemd prefixed double-quoted spaces"

  cat > "$systemd_unit" <<'EOF'
[Service]
ExecStart='/opt/my backrest/bin/backrest' --flag
EOF
  assert_eq "/opt/my backrest/bin/backrest" "$(extract_kv_bin "$systemd_unit" ExecStart)" "systemd single-quoted spaces"

  local openrc_init="$CASE_DIR/backrest.initd"
  cat > "$openrc_init" <<'EOF'
command=/usr/local/bin/backrest
EOF
  assert_eq "/usr/local/bin/backrest" "$(extract_kv_bin "$openrc_init" command)" "openrc unquoted"

  cat > "$openrc_init" <<'EOF'
command="/var/my apps/backrest"
EOF
  assert_eq "/var/my apps/backrest" "$(extract_kv_bin "$openrc_init" command)" "openrc double-quoted spaces"

  cat > "$openrc_init" <<'EOF'
command='/var/my apps/backrest'
EOF
  assert_eq "/var/my apps/backrest" "$(extract_kv_bin "$openrc_init" command)" "openrc single-quoted spaces"

  local desktop_file="$CASE_DIR/backrest.desktop"
  cat > "$desktop_file" <<'EOF'
[Desktop Entry]
Exec=/home/user/.local/bin/backrest --tray
EOF
  assert_eq "/home/user/.local/bin/backrest" "$(extract_kv_bin "$desktop_file" Exec)" "desktop plain unquoted"

  cat > "$desktop_file" <<'EOF'
[Desktop Entry]
Exec=env BACKREST_PORT=127.0.0.1:9898 /home/user/.local/bin/backrest --tray
EOF
  assert_eq "/home/user/.local/bin/backrest" "$(extract_kv_bin "$desktop_file" Exec)" "desktop env unquoted"

  cat > "$desktop_file" <<'EOF'
[Desktop Entry]
Exec=env FOO="bar baz" BACKREST_PORT=0.0.0.0:9898 "/home/user/my apps/backrest" --tray
EOF
  assert_eq "/home/user/my apps/backrest" "$(extract_kv_bin "$desktop_file" Exec)" "desktop env quoted spaces"

  cat > "$desktop_file" <<'EOF'
[Desktop Entry]
Exec=env BACKREST_PORT=127.0.0.1:9898 '/home/user/my apps/backrest' --tray
EOF
  assert_eq "/home/user/my apps/backrest" "$(extract_kv_bin "$desktop_file" Exec)" "desktop env single-quoted spaces"

  cat > "$desktop_file" <<'EOF'
[Desktop Entry]
Exec=backrest --tray
EOF
  assert_eq "" "$(extract_kv_bin "$desktop_file" Exec)" "non-absolute path ignored"
  assert_eq "" "$(extract_kv_bin "$CASE_DIR/missing.desktop" Exec)" "missing file returns empty"
}

test_probe_bin_dir_writable() {
  setup_case "unit_probe_bin_dir"
  source_lib_install

  local rc

  # 1. User $HOME writable dir (including non-existent nested dir under $HOME)
  rc=0
  probe_bin_dir_writable "$INSTALL_HOME/.local/bin" || rc=$?
  assert_eq "0" "$rc" "home dir should be writable"
  assert_eq "false" "$PROBE_USED_SUDO" "home dir should not use sudo"
  assert_eq "" "$PROBE_ERR" "home dir should have empty PROBE_ERR"
  assert_no_sudo_called "$MOCK_LOG" "home probe should not invoke sudo"

  # 2. Simulated read-only mount via mock findmnt (,ro,)
  local ro_dir="$CASE_DIR/ro_mount/bin"
  mkdir -p "$CASE_DIR/ro_mount"
  chmod 555 "$CASE_DIR/ro_mount"
  MOCK_FINDMNT_RO_PATHS="$CASE_DIR/ro_mount"
  rc=0
  probe_bin_dir_writable "$ro_dir" || rc=$?
  assert_eq "1" "$rc" "read-only mount should fail probe"
  assert_eq "Read-only file system" "$PROBE_ERR" "read-only mount error message"
  assert_no_sudo_called "$MOCK_LOG" "read-only mount should not invoke sudo"
  MOCK_FINDMNT_RO_PATHS=""
  chmod 755 "$CASE_DIR/ro_mount"

  # 3. Uncreatable /dev/null/sub
  rc=0
  probe_bin_dir_writable "/dev/null/sub" || rc=$?
  assert_eq "1" "$rc" "/dev/null/sub should fail probe"
  assert_contains "$PROBE_ERR" "is not a directory" "/dev/null/sub error message"
  assert_no_sudo_called "$MOCK_LOG" "/dev/null/sub should not invoke sudo"

  # 4. Writable non-home dir
  local nonhome_dir="$CASE_DIR/nonhome_writable"
  mkdir -p "$nonhome_dir"
  rc=0
  probe_bin_dir_writable "$nonhome_dir" || rc=$?
  assert_eq "0" "$rc" "writable non-home dir should succeed"
  assert_eq "false" "$PROBE_USED_SUDO" "writable non-home dir should not need sudo"
  assert_eq "" "$PROBE_ERR" "writable non-home dir PROBE_ERR empty"
  assert_no_sudo_called "$MOCK_LOG" "writable non-home dir should not invoke sudo"

  # 5. Non-writable non-home dir on rw mount -> falls back to sudo probe
  local locked_nonhome="$CASE_DIR/locked_nonhome"
  mkdir -p "$locked_nonhome"
  chmod 555 "$locked_nonhome"
  local probe_res
  probe_res="$(
    run_with_tty_fallback bash -c '
      set -euo pipefail
      lib="$1"
      target="$2"
      set --
      source "$lib"
      rc=0
      probe_bin_dir_writable "$target" >/dev/null 2>&1 || rc=$?
      printf "%s:%s\n" "$rc" "$PROBE_USED_SUDO"
    ' _ "$LIB_INSTALL" "$locked_nonhome"
  )"
  assert_eq "0:true" "$probe_res" "locked non-home rw dir should succeed via sudo"
  assert_mock_logged "$MOCK_LOG" "sudo -v" "locked non-home probe should call sudo -v"
  chmod 755 "$locked_nonhome"
}

test_needs_sudo() {
  setup_case "unit_needs_sudo"
  source_lib_install

  local rc

  # Isolate unit assertions from any host system files for cases A-D;
  # also verify real has_system_artifacts() with locked-dir fixture below.
  has_system_artifacts() { return 1; }

  # Case A: Rootless tray
  UNINSTALL_ONLY=false
  EFFECTIVE_MODE="tray"
  BIN_DIR_USE_SUDO=false
  rc=0
  needs_sudo || rc=$?
  assert_eq "1" "$rc" "rootless tray should not need sudo"

  # Case B: SteamOS RO fallback (resolve_bin_dir falls back to $HOME/.local/bin)
  BIN_DIR="/usr/local/bin"
  BIN_DIR_EXPLICIT=false
  MOCK_FINDMNT_RO_PATHS="/usr:/usr/local:/usr/local/bin"
  resolve_bin_dir >/dev/null
  assert_eq "$INSTALL_HOME/.local/bin" "$BIN_DIR" "SteamOS fallback dir"
  assert_eq "false" "$BIN_DIR_USE_SUDO" "SteamOS fallback should not use sudo"
  EFFECTIVE_MODE="tray"
  UNINSTALL_ONLY=false
  rc=0
  needs_sudo || rc=$?
  assert_eq "1" "$rc" "SteamOS RO tray fallback should not need sudo"
  MOCK_FINDMNT_RO_PATHS=""

  # Case C: Headless --no-tray service mode (even with home BIN_DIR)
  UNINSTALL_ONLY=false
  EFFECTIVE_MODE="service"
  BIN_DIR_USE_SUDO=false
  rc=0
  needs_sudo || rc=$?
  assert_eq "0" "$rc" "service mode should need sudo"

  # Case D: Rootless --uninstall (no system artifacts)
  UNINSTALL_ONLY=true
  EFFECTIVE_MODE=""
  BIN_DIR_USE_SUDO=false
  rc=0
  needs_sudo || rc=$?
  assert_eq "1" "$rc" "rootless uninstall should not need sudo"

  # Case E: Existing system unit files (has_system_artifacts returns 0)
  has_system_artifacts() { return 0; }
  UNINSTALL_ONLY=false
  EFFECTIVE_MODE="tray"
  BIN_DIR_USE_SUDO=false
  rc=0
  needs_sudo || rc=$?
  assert_eq "0" "$rc" "tray upgrade with existing system units needs sudo"

  UNINSTALL_ONLY=true
  EFFECTIVE_MODE=""
  rc=0
  needs_sudo || rc=$?
  assert_eq "0" "$rc" "system-artifact uninstall needs sudo"

  # Case F: Real has_system_artifacts detects locked binary dir
  unset -f has_system_artifacts
  source_lib_install
  local locked_dir="$CASE_DIR/locked_bin"
  mkdir -p "$locked_dir"
  make_mock_backrest "$locked_dir/backrest" "v1.0.0"
  chmod 555 "$locked_dir"
  PREV_BINARIES="$locked_dir/backrest"
  UNINSTALL_ONLY=true
  EFFECTIVE_MODE=""
  BIN_DIR_USE_SUDO=false
  rc=0
  needs_sudo || rc=$?
  assert_eq "0" "$rc" "locked bin dir triggers has_system_artifacts -> needs_sudo"
  chmod 755 "$locked_dir"
}

# =============================================================================
# End-to-end sandbox scenarios
# =============================================================================

test_e2e_rootless_tray_lifecycle() {
  setup_case "e2e_tray_lifecycle"
  local bin_dir="$CASE_HOME/.local/bin"
  local desktop_file="$XDG_CONFIG_HOME/autostart/backrest.desktop"
  local artifact tarball out
  artifact="$(expected_release_artifact)"
  tarball="$CASE_RELEASE/$artifact"

  export MOCK_CURL_EXPECTED_SUFFIX="/$artifact"
  export MOCK_RELEASE_TARBALL="$tarball"

  # 1. Fresh rootless tray install via offline release tarball
  make_release_tarball "v1.0.0" "$tarball"
  out="$("$CASE_STAGE/install.sh" --experimental-linux-tray --bin-dir "$bin_dir" --from-release)"

  assert_executable "$bin_dir/backrest" "installed v1.0.0 binary"
  assert_eq "v1.0.0" "$("$bin_dir/backrest" --version)" "installed v1.0.0 version"
  assert_file_exists "$desktop_file" "autostart desktop entry created"
  assert_contains "$(cat "$desktop_file")" "Exec=env BACKREST_PORT=127.0.0.1:9898 $bin_dir/backrest --tray" "desktop Exec line"
  assert_contains "$out" "Version          : v1.0.0" "fresh install version summary"
  assert_contains "$out" "Install mode     : tray" "fresh install mode summary"
  assert_no_sudo_called "$MOCK_LOG" "rootless tray install must not call sudo"

  # 2. Upgrade v1.0.0 -> v2.0.0 (auto-detecting previous tray mode)
  : > "$MOCK_LOG"
  make_release_tarball "v2.0.0" "$tarball"
  out="$("$CASE_STAGE/install.sh" --bin-dir "$bin_dir" --from-release)"

  assert_executable "$bin_dir/backrest" "upgraded v2.0.0 binary"
  assert_eq "v2.0.0" "$("$bin_dir/backrest" --version)" "upgraded v2.0.0 version"
  assert_file_exists "$desktop_file" "autostart desktop entry preserved"
  assert_contains "$out" "Detected previous installation: version=v1.0.0, mode=tray" "previous install detected"
  assert_contains "$out" "Re-using previous install mode: tray" "tray mode auto-reused"
  assert_contains "$out" "Previous version : v1.0.0" "upgrade previous version summary"
  assert_contains "$out" "New version      : v2.0.0" "upgrade new version summary"
  assert_no_sudo_called "$MOCK_LOG" "rootless tray upgrade must not call sudo"

  # 3. Uninstall via install.sh --uninstall
  : > "$MOCK_LOG"
  out="$("$CASE_STAGE/install.sh" --uninstall --bin-dir "$bin_dir")"
  assert_not_exists "$bin_dir/backrest" "binary removed by --uninstall"
  assert_not_exists "$desktop_file" "desktop removed by --uninstall"
  assert_contains "$out" "Uninstall complete." "uninstall completion message"
  assert_no_sudo_called "$MOCK_LOG" "rootless --uninstall must not call sudo"

  # 4. Re-install using local binary and uninstall via uninstall.sh wrapper
  : > "$MOCK_LOG"
  make_mock_backrest "$CASE_STAGE/backrest" "v2.1.0-local"
  "$CASE_STAGE/install.sh" --experimental-linux-tray --bin-dir "$bin_dir" --from-local >/dev/null
  assert_executable "$bin_dir/backrest" "local install binary present"
  assert_file_exists "$desktop_file" "local install desktop present"

  out="$("$CASE_STAGE/uninstall.sh" --bin-dir "$bin_dir")"
  assert_not_exists "$bin_dir/backrest" "binary removed by uninstall.sh"
  assert_not_exists "$desktop_file" "desktop removed by uninstall.sh"
  assert_contains "$out" "Uninstall complete." "uninstall.sh completion message"
  assert_no_sudo_called "$MOCK_LOG" "rootless uninstall.sh must not call sudo"

  # 5. Idempotent second uninstall
  out="$("$CASE_STAGE/uninstall.sh" --bin-dir "$bin_dir")"
  assert_contains "$out" "No existing backrest installation found." "idempotent uninstall message"
  assert_no_sudo_called "$MOCK_LOG" "idempotent uninstall must not call sudo"
}

test_e2e_steamos_ro_fallback() {
  setup_case "e2e_steamos_ro"
  local bin_dir="$CASE_HOME/.local/bin"
  local desktop_file="$XDG_CONFIG_HOME/autostart/backrest.desktop"
  local out

  export MOCK_FINDMNT_RO_PATHS="/usr:/usr/local:/usr/local/bin"
  make_mock_backrest "$CASE_STAGE/backrest" "v1.5.0"

  out="$("$CASE_STAGE/install.sh" --experimental-linux-tray)"

  assert_contains "$out" "Notice: default binary directory '/usr/local/bin' is on a read-only filesystem." "RO notice"
  assert_contains "$out" "Falling back to '$bin_dir'." "fallback notice"
  assert_executable "$bin_dir/backrest" "fallback binary installed"
  assert_eq "v1.5.0" "$("$bin_dir/backrest" --version)" "fallback binary version"
  assert_file_exists "$desktop_file" "fallback desktop entry created"
  assert_no_sudo_called "$MOCK_LOG" "SteamOS RO tray fallback must not call sudo"
}

test_e2e_no_tray_service_mode() {
  setup_case "e2e_service_mode"
  local bin_dir="$CASE_HOME/.local/bin"
  local desktop_file="$XDG_CONFIG_HOME/autostart/backrest.desktop"
  local unit_capture="$MOCK_CAPTURE_DIR/etc/systemd/system/backrest.service"
  local out

  make_mock_backrest "$CASE_STAGE/backrest" "v1.6.0"

  out="$(run_with_tty_fallback "$CASE_STAGE/install.sh" --no-tray --bin-dir "$bin_dir")"

  assert_executable "$bin_dir/backrest" "service mode binary installed in home bin"
  assert_not_exists "$desktop_file" "service mode must not create desktop autostart"
  assert_contains "$out" "Install mode     : service" "service mode summary"
  assert_mock_logged "$MOCK_LOG" "sudo -v" "service mode must authenticate sudo"
  assert_mock_logged "$MOCK_LOG" "sudo tee /etc/systemd/system/backrest.service" "systemd unit written via sudo tee"
  assert_mock_logged "$MOCK_LOG" "systemctl daemon-reload" "systemctl daemon-reload called"
  assert_mock_logged "$MOCK_LOG" "systemctl enable backrest" "systemctl enable called"
  assert_mock_logged "$MOCK_LOG" "systemctl start backrest" "systemctl start called"
  assert_file_exists "$unit_capture" "systemd unit captured in sandbox"
  assert_contains "$(cat "$unit_capture")" "ExecStart=$bin_dir/backrest" "systemd ExecStart matches bin_dir"
  assert_contains "$(cat "$unit_capture")" 'Environment="BACKREST_PORT=127.0.0.1:9898"' "systemd default bind addr"
}

test_e2e_explicit_bin_dir_and_spaces() {
  setup_case "e2e_spaces"
  local env_dir="$CASE_HOME/custom bin env"
  local arg_dir="$CASE_HOME/bin with spaces"
  local desktop_file="$XDG_CONFIG_HOME/autostart/backrest.desktop"
  local out

  make_mock_backrest "$CASE_STAGE/backrest" "v1.7.0"

  # 1. Explicit BACKREST_BIN_DIR with spaces
  BACKREST_BIN_DIR="$env_dir" "$CASE_STAGE/install.sh" --experimental-linux-tray >/dev/null
  assert_executable "$env_dir/backrest" "BACKREST_BIN_DIR with spaces installed"
  assert_file_exists "$desktop_file" "desktop entry created for BACKREST_BIN_DIR"
  assert_contains "$(cat "$desktop_file")" "Exec=env BACKREST_PORT=127.0.0.1:9898 \"$env_dir/backrest\" --tray" "quoted Exec path with spaces"
  assert_no_sudo_called "$MOCK_LOG" "BACKREST_BIN_DIR tray install must not call sudo"

  source_lib_install
  assert_eq "$env_dir/backrest" "$(extract_kv_bin "$desktop_file" Exec)" "extract_kv_bin round-trips spaces"

  "$CASE_STAGE/install.sh" --uninstall --bin-dir="$env_dir" >/dev/null
  assert_not_exists "$env_dir/backrest" "BACKREST_BIN_DIR binary uninstalled"

  # 2. --bin-dir=<dir> with spaces (and overriding BACKREST_BIN_DIR)
  : > "$MOCK_LOG"
  out="$(BACKREST_BIN_DIR="$env_dir" "$CASE_STAGE/install.sh" --experimental-linux-tray --bin-dir="$arg_dir/")"
  assert_executable "$arg_dir/backrest" "--bin-dir=<dir> with spaces installed"
  assert_not_exists "$env_dir/backrest" "--bin-dir overrides BACKREST_BIN_DIR"
  assert_contains "$out" "Installed binary : $arg_dir/backrest" "trailing slash normalized in summary"
  assert_contains "$(cat "$desktop_file")" "\"$arg_dir/backrest\" --tray" "desktop quotes --bin-dir path with spaces"
  assert_no_sudo_called "$MOCK_LOG" "--bin-dir=<dir> tray install must not call sudo"

  "$CASE_STAGE/uninstall.sh" --bin-dir="$arg_dir" >/dev/null
  assert_not_exists "$arg_dir/backrest" "--bin-dir=<dir> binary uninstalled"
}

test_e2e_help_and_invalid_bin_dir() {
  setup_case "e2e_cli_errors"
  local out rc

  # --help usage output
  out="$("$CASE_STAGE/install.sh" --help)"
  assert_contains "$out" "Usage:" "help prints usage"
  assert_contains "$out" "--uninstall" "help lists --uninstall"
  assert_contains "$out" "--bin-dir <dir>" "help lists --bin-dir"
  assert_contains "$out" "--experimental-linux-tray" "help lists --experimental-linux-tray"
  assert_contains "$out" "--no-tray" "help lists --no-tray"

  # Relative --bin-dir fails
  rc=0
  out="$("$CASE_STAGE/install.sh" --bin-dir relative/path 2>&1)" || rc=$?
  assert_eq "1" "$rc" "relative --bin-dir exit code"
  assert_contains "$out" "non-empty absolute path" "relative --bin-dir error"

  # Empty --bin-dir fails
  rc=0
  out="$("$CASE_STAGE/install.sh" --bin-dir "" 2>&1)" || rc=$?
  assert_eq "1" "$rc" "empty --bin-dir exit code"
  assert_contains "$out" "non-empty absolute path" "empty --bin-dir error"

  # Missing --bin-dir value fails
  rc=0
  out="$("$CASE_STAGE/install.sh" --bin-dir 2>&1)" || rc=$?
  assert_eq "1" "$rc" "missing --bin-dir arg exit code"
  assert_contains "$out" "requires a directory argument" "missing --bin-dir arg error"

  # Explicit read-only --bin-dir does NOT fall back and fails
  export MOCK_FINDMNT_RO_PATHS="/usr:/usr/local:/usr/local/bin"
  rc=0
  out="$("$CASE_STAGE/install.sh" --experimental-linux-tray --bin-dir /usr/local/bin 2>&1)" || rc=$?
  assert_eq "1" "$rc" "explicit RO --bin-dir fails"
  assert_contains "$out" "read-only" "explicit RO --bin-dir error"
  assert_not_contains "$out" "Falling back" "explicit RO --bin-dir must not fall back"
}

test_e2e_locked_dir_uninstall_invokes_sudo() {
  setup_case "e2e_locked_uninstall"
  local locked_dir="$CASE_DIR/locked_system_bin"
  local out

  mkdir -p "$locked_dir"
  make_mock_backrest "$locked_dir/backrest" "v1.2.3"
  chmod 555 "$locked_dir"

  out="$(run_with_tty_fallback "$CASE_STAGE/install.sh" --uninstall --bin-dir "$locked_dir")"

  assert_contains "$out" "Uninstall complete." "locked dir uninstall complete"
  assert_mock_logged "$MOCK_LOG" "sudo -v" "locked dir uninstall invokes sudo -v"
  assert_mock_logged "$MOCK_LOG" "sudo rm -f $locked_dir/backrest" "locked dir uninstall invokes sudo rm -f"
  assert_not_exists "$locked_dir/backrest" "locked dir binary removed"

  chmod 755 "$locked_dir"
  make_mock_backrest "$locked_dir/backrest" "v1.2.3"
  chmod 555 "$locked_dir"
  : > "$MOCK_LOG"

  out="$(run_with_tty_fallback "$CASE_STAGE/uninstall.sh" --bin-dir "$locked_dir")"
  assert_contains "$out" "Uninstall complete." "locked dir uninstall.sh complete"
  assert_mock_logged "$MOCK_LOG" "sudo -v" "locked dir uninstall.sh invokes sudo -v"
  assert_not_exists "$locked_dir/backrest" "locked dir binary removed by uninstall.sh"

  chmod 755 "$locked_dir"
}

test_root_without_sudo_unit() {
  setup_case "unit_root_no_sudo"
  local no_sudo_bin="$CASE_DIR/no_sudo_bin"
  setup_no_sudo_bin "$no_sudo_bin"

  # 1. Non-root without sudo binary in PATH: ensure_sudo must fail clearly
  #    (not fooled by the sudo() bash function).
  local rc=0 out
  out="$(
    PATH="$no_sudo_bin" bash -c '
      set -euo pipefail
      lib="$1"
      set --
      source "$lib"
      ensure_sudo
    ' _ "$LIB_INSTALL" 2>&1
  )" || rc=$?
  assert_eq "1" "$rc" "non-root ensure_sudo without sudo binary fails"
  assert_contains "$out" "'sudo' was not found" "ensure_sudo missing sudo error"

  # 2. Mocked root (id -u = 0) without sudo binary in PATH:
  #    ensure_sudo, sudo -v, sudo -n true, direct sudo commands, and probe_with sudo
  make_mock_id "$no_sudo_bin" "0" "root"
  mkdir -p "$CASE_DIR/probe_target"
  out="$(
    PATH="$no_sudo_bin" SUDO_USER="" bash -c '
      set -euo pipefail
      lib="$1"
      probe_dir="$2"
      set -- --root
      source "$lib"
      ensure_sudo
      sudo -v
      sudo -n true
      sudo printf "direct:%s\n" "space arg"
      probe_with sudo "$probe_dir"
      echo "probe=ok"
    ' _ "$LIB_INSTALL" "$CASE_DIR/probe_target" 2>&1
  )"
  assert_contains "$out" "direct:space arg" "root sudo runs command directly"
  assert_contains "$out" "probe=ok" "probe_with sudo succeeds as root without sudo binary"
  assert_no_sudo_called "$MOCK_LOG" "root sudo wrapper must not invoke external sudo"

  # 3. Privilege drop chain: runuser -> su -> command sudo -u -> clear failure
  local drop_dir="$CASE_DIR/drop_chain"
  mkdir -p "$drop_dir"

  # 3a. runuser available (no sudo, no su)
  setup_no_sudo_bin "$drop_dir/only_runuser"
  make_mock_id "$drop_dir/only_runuser" "0" "users"
  make_mock_runuser "$drop_dir/only_runuser"
  : > "$MOCK_LOG"
  out="$(
    PATH="$drop_dir/only_runuser" SUDO_USER="alice" bash -c '
      set -euo pipefail
      lib="$1"
      out_file="$2"
      set --
      source "$lib"
      run_as_install_user tee "$out_file" >/dev/null <<< "from-runuser"
      sudo -u alice printf "[%s|%s]\n" "a b" "it'\''s \$100"
    ' _ "$LIB_INSTALL" "$CASE_DIR/runuser_out.txt"
  )"
  assert_eq "from-runuser" "$(cat "$CASE_DIR/runuser_out.txt")" "runuser preserves stdin for tee"
  assert_contains "$out" "[a b|it's \$100]" "runuser preserves spaces and special chars"
  assert_mock_logged "$MOCK_LOG" "runuser -u alice -- tee" "run_as_install_user uses runuser"
  assert_no_sudo_called "$MOCK_LOG" "runuser branch must not invoke sudo"

  # 3b. su fallback (no runuser, no sudo)
  setup_no_sudo_bin "$drop_dir/only_su"
  make_mock_id "$drop_dir/only_su" "0" "users"
  make_mock_su "$drop_dir/only_su"
  : > "$MOCK_LOG"
  out="$(
    PATH="$drop_dir/only_su" SUDO_USER="alice" bash -c '
      set -euo pipefail
      lib="$1"
      out_file="$2"
      set --
      source "$lib"
      run_as_install_user tee "$out_file" >/dev/null <<< "from-su"
      sudo -u alice printf "[%s|%s]\n" "a b" "it'\''s \$100"
    ' _ "$LIB_INSTALL" "$CASE_DIR/su_out.txt"
  )"
  assert_eq "from-su" "$(cat "$CASE_DIR/su_out.txt")" "su preserves stdin for tee"
  assert_contains "$out" "[a b|it's \$100]" "su preserves spaces, single quotes, and dollar signs"
  assert_mock_logged "$MOCK_LOG" "su -s /bin/sh alice -c" "run_as_install_user falls back to su"
  assert_no_sudo_called "$MOCK_LOG" "su branch must not invoke sudo"

  # 3c. command sudo -u fallback (no runuser, no su)
  setup_no_sudo_bin "$drop_dir/only_sudo"
  make_mock_id "$drop_dir/only_sudo" "0" "users"
  ln -sf "$MOCK_BIN/sudo" "$drop_dir/only_sudo/sudo"
  : > "$MOCK_LOG"
  out="$(
    PATH="$drop_dir/only_sudo" SUDO_USER="alice" bash -c '
      set -euo pipefail
      lib="$1"
      set --
      source "$lib"
      run_as_install_user printf "[%s]\n" "via sudo"
    ' _ "$LIB_INSTALL"
  )"
  assert_eq "[via sudo]" "$out" "command sudo -u fallback executes command"
  assert_mock_logged "$MOCK_LOG" "sudo -u alice printf" "command sudo -u fallback logged"

  # 3d. None of runuser/su/sudo available -> clear error
  setup_no_sudo_bin "$drop_dir/none"
  make_mock_id "$drop_dir/none" "0" "users"
  rc=0
  out="$(
    PATH="$drop_dir/none" SUDO_USER="alice" bash -c '
      set -euo pipefail
      lib="$1"
      set --
      source "$lib"
      run_as_install_user true
    ' _ "$LIB_INSTALL" 2>&1
  )" || rc=$?
  assert_eq "1" "$rc" "missing all privilege-drop binaries fails"
  assert_contains "$out" "neither runuser, su, nor sudo found" "clear error when no privilege dropper exists"
}

test_e2e_root_without_sudo() {
  setup_case "e2e_root_no_sudo"
  local no_sudo_bin="$CASE_DIR/no_sudo_bin"
  local bin_dir="$CASE_HOME/.local/bin"
  local sys_bin_dir="$CASE_DIR/opt/bin"
  local desktop_file="$XDG_CONFIG_HOME/autostart/backrest.desktop"
  local unit_capture="$MOCK_CAPTURE_DIR/etc/systemd/system/backrest.service"
  local out

  make_mock_backrest "$CASE_STAGE/backrest" "v1.9.0"

  # 1. Rootless tray install & uninstall without sudo binary in PATH
  setup_no_sudo_bin "$no_sudo_bin"
  out="$(PATH="$no_sudo_bin" "$CASE_STAGE/install.sh" --experimental-linux-tray --bin-dir "$bin_dir" --from-local)"
  assert_executable "$bin_dir/backrest" "rootless tray without sudo installed"
  assert_file_exists "$desktop_file" "rootless tray without sudo desktop created"
  assert_contains "$out" "Install mode     : tray" "rootless tray without sudo summary"
  PATH="$no_sudo_bin" "$CASE_STAGE/uninstall.sh" --bin-dir "$bin_dir" >/dev/null
  assert_not_exists "$bin_dir/backrest" "rootless uninstall without sudo removed binary"

  # 2. Mock root (--root --no-tray) service install & uninstall without sudo binary in PATH
  make_mock_id "$no_sudo_bin" "0" "root"
  : > "$MOCK_LOG"
  out="$(PATH="$no_sudo_bin" "$CASE_STAGE/install.sh" --root --no-tray --bin-dir "$sys_bin_dir" --from-local)"
  assert_executable "$sys_bin_dir/backrest" "--root service binary installed without sudo"
  assert_file_exists "$unit_capture" "--root systemd unit created without sudo"
  assert_contains "$(cat "$unit_capture")" "User=root" "--root systemd User=root"
  assert_contains "$(cat "$unit_capture")" "Group=root" "--root systemd Group=root"
  assert_mock_logged "$MOCK_LOG" "systemctl enable backrest" "--root systemctl enable"
  assert_mock_logged "$MOCK_LOG" "systemctl start backrest" "--root systemctl start"
  assert_no_sudo_called "$MOCK_LOG" "--root service install must not call sudo"

  out="$(PATH="$no_sudo_bin" "$CASE_STAGE/uninstall.sh" --root --bin-dir "$sys_bin_dir")"
  assert_contains "$out" "Uninstall complete." "--root uninstall completes without sudo"
  assert_not_exists "$sys_bin_dir/backrest" "--root uninstall removed binary"
  assert_no_sudo_called "$MOCK_LOG" "--root uninstall must not call sudo"

  # 3. Mock root with SUDO_USER in tray mode without sudo binary (uses runuser)
  make_mock_id "$no_sudo_bin" "0" "$(PATH="$ORIG_PATH" id -gn)"
  make_mock_runuser "$no_sudo_bin"
  : > "$MOCK_LOG"
  out="$(
    PATH="$no_sudo_bin" SUDO_USER="$(whoami)" HOME="/root" \
      "$CASE_STAGE/install.sh" --experimental-linux-tray --bin-dir "$bin_dir" --from-local
  )"
  assert_executable "$bin_dir/backrest" "SUDO_USER tray binary installed without sudo"
  assert_file_exists "$desktop_file" "SUDO_USER tray desktop created without sudo"
  assert_mock_logged "$MOCK_LOG" "runuser -u $(whoami) -- tee $desktop_file" "SUDO_USER tray creates desktop via runuser"
  assert_no_sudo_called "$MOCK_LOG" "SUDO_USER tray without sudo must not call sudo"

  PATH="$no_sudo_bin" SUDO_USER="$(whoami)" HOME="/root" \
    "$CASE_STAGE/install.sh" --uninstall --bin-dir "$bin_dir" >/dev/null
  assert_not_exists "$bin_dir/backrest" "SUDO_USER uninstall without sudo removed binary"
  assert_not_exists "$desktop_file" "SUDO_USER uninstall without sudo removed desktop"
}

test_install_group_primary_group() {
  setup_case "install_group"
  local group_bin="$CASE_DIR/group_bin"
  mkdir -p "$group_bin"
  make_mock_id "$group_bin" "1000" "users"

  # 1. Unit test: INSTALL_GROUP renders into systemd Group= and openrc command_user=
  #    even when user name != primary group name (e.g. openSUSE users).
  PATH="$group_bin:$PATH" bash -c '
    set -euo pipefail
    lib="$1"
    set --
    source "$lib"
    INSTALL_USER="opensuse_user"
    INSTALL_GROUP="$(id -gn "$INSTALL_USER" 2>/dev/null || true)"
    : "${INSTALL_GROUP:=$INSTALL_USER}"
    BIN_PATH="/usr/local/bin/backrest"
    create_systemd_service >/dev/null
    create_openrc_service >/dev/null
  ' _ "$LIB_INSTALL"

  local unit_capture="$MOCK_CAPTURE_DIR/etc/systemd/system/backrest.service"
  local initd_capture="$MOCK_CAPTURE_DIR/etc/init.d/backrest"
  assert_file_exists "$unit_capture" "systemd unit captured"
  assert_file_exists "$initd_capture" "openrc script captured"
  assert_contains "$(cat "$unit_capture")" "User=opensuse_user" "systemd User"
  assert_contains "$(cat "$unit_capture")" "Group=users" "systemd Group uses INSTALL_GROUP"
  assert_contains "$(cat "$initd_capture")" 'command_user="opensuse_user:users"' "openrc command_user uses INSTALL_USER:INSTALL_GROUP"

  # 2. Unit test: fallback to INSTALL_USER when id -gn fails
  make_mock_id "$group_bin" "1000" "__FAIL__"
  local resolved_group
  resolved_group="$(
    PATH="$group_bin:$PATH" bash -c '
      set -euo pipefail
      lib="$1"
      set --
      source "$lib"
      printf "%s:%s\n" "$INSTALL_USER" "$INSTALL_GROUP"
    ' _ "$LIB_INSTALL"
  )"
  assert_eq "$(whoami):$(whoami)" "$resolved_group" "INSTALL_GROUP falls back to INSTALL_USER when id -gn fails"

  # 3. E2E test: --no-tray renders Group=users from id -gn
  make_mock_id "$group_bin" "$(id -u)" "users"
  : > "$MOCK_LOG"
  make_mock_backrest "$CASE_STAGE/backrest" "v1.8.0"
  rm -f "$unit_capture"
  PATH="$group_bin:$PATH" run_with_tty_fallback \
    "$CASE_STAGE/install.sh" --no-tray --bin-dir "$CASE_HOME/.local/bin" >/dev/null
  assert_file_exists "$unit_capture" "e2e systemd unit captured"
  assert_contains "$(cat "$unit_capture")" "User=$(whoami)" "e2e systemd User"
  assert_contains "$(cat "$unit_capture")" "Group=users" "e2e systemd Group=users"
}

test_macos_launchd_uid_and_session_guard() {
  setup_case "unit_launchd_helpers"
  local mock_darwin_bin="$CASE_DIR/darwin_bin"
  mkdir -p "$mock_darwin_bin"

  cat > "$mock_darwin_bin/launchctl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [ -n "${MOCK_LOG:-}" ]; then
  printf 'launchctl %s\n' "$*" >> "$MOCK_LOG"
fi
if [ "${1:-}" = "print" ] && [ "${MOCK_LAUNCHCTL_GUI_EXISTS:-true}" != "true" ]; then
  exit 113
fi
exit 0
EOF
  chmod +x "$mock_darwin_bin/launchctl"

  # 1. target_uid prefers SUDO_UID over id -u
  make_mock_id "$mock_darwin_bin" "501" "staff"
  local uid_res
  uid_res="$(
    PATH="$mock_darwin_bin:$PATH" SUDO_UID="502" bash -c '
      set -euo pipefail
      lib="$1"
      set --
      source "$lib"
      target_uid
    ' _ "$LIB_INSTALL"
  )"
  assert_eq "502" "$uid_res" "target_uid returns SUDO_UID when set"

  uid_res="$(
    PATH="$mock_darwin_bin:$PATH" SUDO_UID="" bash -c '
      set -euo pipefail
      lib="$1"
      set --
      source "$lib"
      target_uid
    ' _ "$LIB_INSTALL"
  )"
  assert_eq "501" "$uid_res" "target_uid falls back to id -u when SUDO_UID unset"

  # 2. require_darwin_user_uid rejects uid 0 and accepts non-zero uid
  make_mock_id "$mock_darwin_bin" "0" "wheel"
  local rc=0 out
  out="$(
    PATH="$mock_darwin_bin:$PATH" SUDO_UID="" bash -c '
      set -euo pipefail
      lib="$1"
      set -- --root
      source "$lib"
      require_darwin_user_uid
    ' _ "$LIB_INSTALL" 2>&1
  )" || rc=$?
  assert_eq "1" "$rc" "require_darwin_user_uid rejects root uid 0"
  assert_contains "$out" "graphical user session; root has none" "Darwin root error message"

  # 3. enable_launchd_plist skips bootstrap gracefully when gui/$uid has no session
  make_mock_id "$mock_darwin_bin" "501" "staff"
  : > "$MOCK_LOG"
  out="$(
    PATH="$mock_darwin_bin:$PATH" SUDO_UID="501" MOCK_LAUNCHCTL_GUI_EXISTS="false" bash -c '
      set -euo pipefail
      lib="$1"
      set --
      source "$lib"
      enable_launchd_plist
    ' _ "$LIB_INSTALL"
  )"
  assert_contains "$out" "Warning: gui/501 does not exist" "missing GUI session warning"
  assert_contains "$out" "launchctl bootstrap gui/501 /Library/LaunchAgents/com.backrest.plist" "manual bootstrap instructions"
  assert_mock_logged "$MOCK_LOG" "launchctl print gui/501" "checks gui/501 session"
  assert_not_contains "$(cat "$MOCK_LOG")" "launchctl bootstrap" "skips bootstrap without GUI session"

  # 4. enable_launchd_plist bootstraps and kickstarts when gui/$uid exists
  : > "$MOCK_LOG"
  out="$(
    PATH="$mock_darwin_bin:$PATH" SUDO_UID="501" MOCK_LAUNCHCTL_GUI_EXISTS="true" bash -c '
      set -euo pipefail
      lib="$1"
      set --
      source "$lib"
      enable_launchd_plist
    ' _ "$LIB_INSTALL"
  )"
  assert_mock_logged "$MOCK_LOG" "launchctl print gui/501" "checks gui/501 before bootstrap"
  assert_mock_logged "$MOCK_LOG" "launchctl bootout gui/501/com.backrest" "bootout before bootstrap"
  assert_mock_logged "$MOCK_LOG" "launchctl bootstrap gui/501 /Library/LaunchAgents/com.backrest.plist" "bootstrap into gui/501"
  assert_mock_logged "$MOCK_LOG" "launchctl kickstart -k gui/501/com.backrest" "kickstart gui/501"
}

test_e2e_staged_upgrade_preserves_existing_on_failure() {
  setup_case "e2e_staged_upgrade"
  local bin_dir="$CASE_HOME/.local/bin"
  local desktop_file="$XDG_CONFIG_HOME/autostart/backrest.desktop"
  local artifact tarball bad_tarball_elf bad_tarball_fail nonexec_tarball
  local out rc orig_desktop

  artifact="$(expected_release_artifact)"
  tarball="$CASE_RELEASE/$artifact"
  bad_tarball_elf="$CASE_RELEASE/bad_elf.tar.gz"
  bad_tarball_fail="$CASE_RELEASE/bad_fail.tar.gz"
  nonexec_tarball="$CASE_RELEASE/nonexec_ok.tar.gz"

  export MOCK_CURL_EXPECTED_SUFFIX="/$artifact"
  export MOCK_RELEASE_TARBALL="$tarball"

  # 1. Install working v1.0.0 tray setup
  make_release_tarball "v1.0.0" "$tarball"
  "$CASE_STAGE/install.sh" --experimental-linux-tray --bin-dir "$bin_dir" --from-release >/dev/null
  assert_eq "v1.0.0" "$("$bin_dir/backrest" --version)" "initial v1.0.0 installed"
  assert_file_exists "$desktop_file" "initial desktop entry exists"
  orig_desktop="$(cat "$desktop_file")"

  # 2. Failed download (curl error) during tray upgrade leaves v1.0.0 untouched
  local case_tmp="$TMPDIR/staged_check"
  mkdir -p "$case_tmp"
  export MOCK_RELEASE_TARBALL=""
  rc=0
  out="$(TMPDIR="$case_tmp" "$CASE_STAGE/install.sh" --bin-dir "$bin_dir" --from-release 2>&1)" || rc=$?
  assert_eq "22" "$rc" "failed curl exits 22"
  assert_executable "$bin_dir/backrest" "v1.0.0 binary still executable after failed curl"
  assert_eq "v1.0.0" "$("$bin_dir/backrest" --version)" "v1.0.0 version preserved after failed curl"
  assert_eq "$orig_desktop" "$(cat "$desktop_file")" "desktop entry preserved after failed curl"
  assert_eq "" "$(ls -A "$case_tmp")" "staging tmpdir cleaned up after failed curl"

  # 3. Tarball containing non-executable corrupt ELF binary fails validation before remove_all
  local build_dir
  build_dir="$("$REAL_MKTEMP" -d "$SANDBOX_ROOT/tmp/badelf.XXXXXX")"
  printf '\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00' > "$build_dir/backrest"
  chmod 0644 "$build_dir/backrest"
  tar -czf "$bad_tarball_elf" -C "$build_dir" backrest
  "$REAL_RM" -rf "$build_dir"

  export MOCK_RELEASE_TARBALL="$bad_tarball_elf"
  rc=0
  out="$(TMPDIR="$case_tmp" "$CASE_STAGE/install.sh" --bin-dir "$bin_dir" --from-release 2>&1)" || rc=$?
  assert_eq "1" "$rc" "unusable ELF binary exits 1"
  assert_contains "$out" "does not run on this system" "validation error message"
  assert_executable "$bin_dir/backrest" "v1.0.0 binary still executable after bad ELF"
  assert_eq "v1.0.0" "$("$bin_dir/backrest" --version)" "v1.0.0 version preserved after bad ELF"
  assert_eq "$orig_desktop" "$(cat "$desktop_file")" "desktop entry preserved after bad ELF"
  assert_eq "" "$(ls -A "$case_tmp")" "staging tmpdir cleaned up after bad ELF"

  # 4. Tarball containing script failing --version preserves existing install
  build_dir="$("$REAL_MKTEMP" -d "$SANDBOX_ROOT/tmp/badfail.XXXXXX")"
  cat > "$build_dir/backrest" <<'EOF'
#!/usr/bin/env bash
exit 1
EOF
  chmod 0755 "$build_dir/backrest"
  tar -czf "$bad_tarball_fail" -C "$build_dir" backrest
  "$REAL_RM" -rf "$build_dir"

  export MOCK_RELEASE_TARBALL="$bad_tarball_fail"
  rc=0
  out="$(TMPDIR="$case_tmp" "$CASE_STAGE/install.sh" --bin-dir "$bin_dir" --from-release 2>&1)" || rc=$?
  assert_eq "1" "$rc" "failing --version binary exits 1"
  assert_contains "$out" "does not run on this system" "failing --version error message"
  assert_eq "v1.0.0" "$("$bin_dir/backrest" --version)" "v1.0.0 preserved after failing --version"
  assert_eq "$orig_desktop" "$(cat "$desktop_file")" "desktop preserved after failing --version"
  assert_eq "" "$(ls -A "$case_tmp")" "staging tmpdir cleaned up after failing --version"

  # 5. Service-mode (--no-tray) upgrade with failed download preserves desktop & binary
  : > "$MOCK_LOG"
  export MOCK_RELEASE_TARBALL=""
  rc=0
  TMPDIR="$case_tmp" run_with_tty_fallback "$CASE_STAGE/install.sh" --no-tray --bin-dir "$bin_dir" --from-release >/dev/null 2>&1 || rc=$?
  assert_eq "22" "$rc" "service-mode failed curl exits 22"
  assert_executable "$bin_dir/backrest" "v1.0.0 binary still executable after service-mode failed upgrade"
  assert_eq "v1.0.0" "$("$bin_dir/backrest" --version)" "v1.0.0 preserved in service-mode failed upgrade"
  assert_file_exists "$desktop_file" "desktop entry still exists after service-mode failed upgrade"
  assert_eq "$orig_desktop" "$(cat "$desktop_file")" "desktop entry preserved in service-mode failed upgrade"
  assert_not_contains "$(cat "$MOCK_LOG")" "pkill" "remove_all (pkill) not called before download succeeds"
  assert_not_contains "$(cat "$MOCK_LOG")" "systemctl" "systemctl not called before download succeeds"
  assert_not_contains "$(cat "$MOCK_LOG")" "sudo tee" "sudo tee not called before download succeeds"
  assert_eq "" "$(ls -A "$case_tmp")" "staging tmpdir cleaned up after service-mode failed curl"

  # 5b. Locked system dir (--no-tray) upgrade with failed download never calls sudo rm -f
  local locked_sys_dir="$CASE_DIR/locked_sys_bin"
  mkdir -p "$locked_sys_dir"
  make_mock_backrest "$locked_sys_dir/backrest" "v1.0.0"
  chmod 555 "$locked_sys_dir"
  : > "$MOCK_LOG"
  rc=0
  TMPDIR="$case_tmp" run_with_tty_fallback "$CASE_STAGE/install.sh" --no-tray --bin-dir "$locked_sys_dir" --from-release >/dev/null 2>&1 || rc=$?
  assert_eq "22" "$rc" "locked system-dir service-mode failed curl exits 22"
  assert_executable "$locked_sys_dir/backrest" "locked system-dir v1.0.0 binary preserved"
  assert_eq "v1.0.0" "$("$locked_sys_dir/backrest" --version)" "locked system-dir v1.0.0 version preserved"
  assert_mock_logged "$MOCK_LOG" "sudo -v" "locked system-dir upgrade authenticates sudo before acquisition"
  assert_not_contains "$(cat "$MOCK_LOG")" "sudo rm -f $locked_sys_dir/backrest" "remove_binary (sudo rm -f) not called before download succeeds"
  assert_not_contains "$(cat "$MOCK_LOG")" "pkill" "remove_all (pkill) not called on locked system-dir failed upgrade"
  assert_not_contains "$(cat "$MOCK_LOG")" "systemctl" "systemctl not called on locked system-dir failed upgrade"
  assert_not_contains "$(cat "$MOCK_LOG")" "sudo tee" "sudo tee not called on locked system-dir failed upgrade"
  assert_eq "" "$(ls -A "$case_tmp")" "staging tmpdir cleaned up after locked system-dir failed curl"
  chmod 755 "$locked_sys_dir"

  # 6. Valid binary packaged as 0644 (non-executable) gets chmod 755 during validation and upgrades cleanly
  build_dir="$("$REAL_MKTEMP" -d "$SANDBOX_ROOT/tmp/nonexecok.XXXXXX")"
  make_mock_backrest "$build_dir/backrest" "v2.0.0"
  chmod 0644 "$build_dir/backrest"
  tar -czf "$nonexec_tarball" -C "$build_dir" backrest
  "$REAL_RM" -rf "$build_dir"

  export MOCK_RELEASE_TARBALL="$nonexec_tarball"
  out="$(TMPDIR="$case_tmp" "$CASE_STAGE/install.sh" --bin-dir "$bin_dir" --from-release)"
  assert_executable "$bin_dir/backrest" "upgraded v2.0.0 binary is executable"
  assert_eq "v2.0.0" "$("$bin_dir/backrest" --version)" "upgraded to v2.0.0"
  assert_contains "$out" "Previous version : v1.0.0" "upgrade summary previous version"
  assert_contains "$out" "New version      : v2.0.0" "upgrade summary new version"
  assert_eq "" "$(ls -A "$case_tmp")" "staging tmpdir cleaned up after successful upgrade"
}

# =============================================================================
# Execute suite
# =============================================================================

echo "Running installer sandbox test suite (sandbox: $SANDBOX_ROOT)..."
echo ""

run_test "syntax check (bash -n install.sh uninstall.sh)" test_syntax_check
run_test "unit: extract_kv_bin (systemd/openrc/desktop, env, spaces)" test_extract_kv_bin
run_test "unit: probe_bin_dir_writable (home, RO findmnt, /dev/null/sub, non-home)" test_probe_bin_dir_writable
run_test "unit: needs_sudo (tray, SteamOS RO, --no-tray, system units, uninstall)" test_needs_sudo
run_test "unit: root without sudo (ensure_sudo, sudo wrapper, runuser/su/sudo drop)" test_root_without_sudo_unit
run_test "unit: macOS launchd helpers (target_uid, root check, gui session guard)" test_macos_launchd_uid_and_session_guard
run_test "unit & e2e: INSTALL_GROUP primary group in systemd/openrc (openSUSE users)" test_install_group_primary_group
run_test "e2e: rootless tray install -> upgrade -> --uninstall & uninstall.sh" test_e2e_rootless_tray_lifecycle
run_test "e2e: simulated SteamOS RO /usr fallback to ~/.local/bin without sudo" test_e2e_steamos_ro_fallback
run_test "e2e: --no-tray --bin-dir ~/.local/bin service mode runs sudo -v and systemctl" test_e2e_no_tray_service_mode
run_test "e2e: rootless & root (--root / SUDO_USER) install/uninstall without sudo binary" test_e2e_root_without_sudo
run_test "e2e: explicit BACKREST_BIN_DIR and --bin-dir=<dir> with spaces" test_e2e_explicit_bin_dir_and_spaces
run_test "e2e: --help usage output and invalid --bin-dir failures" test_e2e_help_and_invalid_bin_dir
run_test "e2e: locked-dir system-artifact --uninstall invokes sudo -v" test_e2e_locked_dir_uninstall_invokes_sudo
run_test "e2e: staged upgrade preserves existing binary/service on download or validation failure" test_e2e_staged_upgrade_preserves_existing_on_failure

echo ""
echo "Summary: ${PASS_COUNT}/${TOTAL_COUNT} passed (${FAIL_COUNT} failed)"
if [ "$FAIL_COUNT" -ne 0 ]; then
  exit 1
fi
