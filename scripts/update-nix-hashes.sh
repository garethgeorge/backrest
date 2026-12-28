#!/usr/bin/env bash
# Recomputes pnpmDepsHash and/or vendorHash in nix/package.nix.
# Usage: ./scripts/update-nix-hashes.sh [auto|pnpm|go|all]
set -euo pipefail

TARGET="${1:-auto}"
PKG_FILE="nix/package.nix"

if [[ ! -f "$PKG_FILE" ]]; then
  echo "error: must run from repository root ($PKG_FILE not found)" >&2
  exit 1
fi

update_hash() {
  local attr="$1"
  local field="$2"
  local old_hash new_hash output

  old_hash="$(sed -nE "s/^[[:space:]]*${field} \? \"([^\"]+)\",/\1/p" "$PKG_FILE")"
  if [[ -z "$old_hash" ]]; then
    echo "error: could not find ${field} in ${PKG_FILE}" >&2
    exit 1
  fi

  # Replace hash with lib.fakeHash so Nix recomputes and reports the true hash.
  sed -i -E "s|^([[:space:]]*${field} \? ).*|\1lib.fakeHash,|" "$PKG_FILE"

  set +e
  output="$(nix build --no-link ".#${attr}" 2>&1)"
  set -e

  new_hash="$(printf '%s\n' "$output" | sed -nE 's/^[[:space:]]*got:[[:space:]]*(sha256-[A-Za-z0-9+/=]+).*$/\1/p' | head -n 1)"
  if [[ -z "$new_hash" ]]; then
    # Restore original hash before failing.
    sed -i -E "s|^([[:space:]]*${field} \? ).*|\1\"${old_hash}\",|" "$PKG_FILE"
    echo "error: failed to extract new ${field} from nix build .#${attr}" >&2
    echo "$output" >&2
    exit 1
  fi

  sed -i -E "s|^([[:space:]]*${field} \? ).*|\1\"${new_hash}\",|" "$PKG_FILE"
  if [[ "$new_hash" == "$old_hash" ]]; then
    echo "${field}: unchanged (${new_hash})"
  else
    echo "${field}: updated ${old_hash} -> ${new_hash}"
  fi
}

case "$TARGET" in
  auto)
    changed="$(git status --porcelain; git diff --name-only HEAD 2>/dev/null || true)"
    ran=0
    if printf '%s\n' "$changed" | grep -qE '(^|[[:space:]])webui/pnpm-lock\.yaml$'; then
      update_hash "backrest.frontend" "pnpmDepsHash"
      ran=1
    fi
    if printf '%s\n' "$changed" | grep -qE '(^|[[:space:]])go\.(mod|sum)$'; then
      update_hash "backrest" "vendorHash"
      ran=1
    fi
    if [[ "$ran" -eq 0 ]]; then
      echo "no dependency lockfiles changed; skipping nix hash update"
    fi
    ;;
  pnpm)
    update_hash "backrest.frontend" "pnpmDepsHash"
    ;;
  go)
    update_hash "backrest" "vendorHash"
    ;;
  all)
    update_hash "backrest.frontend" "pnpmDepsHash"
    update_hash "backrest" "vendorHash"
    ;;
  *)
    echo "usage: $0 [auto|pnpm|go|all]" >&2
    exit 1
    ;;
esac
