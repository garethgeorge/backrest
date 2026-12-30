#!/usr/bin/env bash
# Updates nix/sources.json for a tagged Backrest release (stable or beta)
# by computing srcHash, pnpmDepsHash, and vendorHash via Nix and verifying
# the resulting package build.
#
# Note: Only works for release tags that include vendored @inlang/* plugins
# and the `-tags no_auto_install` build tag (v1.16.0+ / PR #1504+).
#
# Usage: ./scripts/update-nix-sources.sh <tag> [commit-sha]
#   e.g. ./scripts/update-nix-sources.sh v1.16.0
#        ./scripts/update-nix-sources.sh v1.16.0-beta.1
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

for cmd in jq nix; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "error: required command '$cmd' not found in PATH" >&2
    exit 1
  fi
done

TAG="${1:-}"
COMMIT_SHA="${2:-}"
if [[ -z "$TAG" || ! "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-beta\.[0-9]+)?$ ]]; then
  echo "usage: $0 <vX.Y.Z|vX.Y.Z-beta.N> [commit-sha]" >&2
  exit 1
fi

VERSION="${TAG#v}"
if [[ "$TAG" == *-beta.* ]]; then
  CHANNEL="beta"
  ATTR="backrest-beta"
else
  CHANNEL="stable"
  ATTR="backrest"
fi

SOURCES_FILE="nix/sources.json"
FAKE_HASH="sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

# Compare two X.Y.Z versions (returns 0 if $1 < $2).
semver_lt() {
  local a="$1" b="$2"
  [[ "$a" != "$b" && "$(printf '%s\n%s\n' "$a" "$b" | sort -V | head -n1)" == "$a" ]]
}

# Prevent downgrading an already-recorded version (e.g. maintenance patch tag on an older branch).
CURRENT_VERSION="$(jq -r --arg ch "$CHANNEL" '.[$ch].version // empty' "$SOURCES_FILE")"
if [[ -n "$CURRENT_VERSION" ]]; then
  cur_base="${CURRENT_VERSION%%-*}"
  new_base="${VERSION%%-*}"
  if semver_lt "$new_base" "$cur_base"; then
    echo "Skipping update: ${CHANNEL} version ${VERSION} is older than current ${CURRENT_VERSION}."
    exit 0
  fi
  if [[ "$CHANNEL" == "beta" && "$new_base" == "$cur_base" ]]; then
    cur_beta="${CURRENT_VERSION#*-beta.}"
    new_beta="${VERSION#*-beta.}"
    if (( new_beta < cur_beta )); then
      echo "Skipping update: beta ${VERSION} is older than current ${CURRENT_VERSION}."
      exit 0
    fi
  fi
fi

# Resolve commit SHA if not explicitly provided.
if [[ -z "$COMMIT_SHA" ]]; then
  COMMIT_SHA="$(git rev-parse --verify "${TAG}^{commit}" 2>/dev/null || true)"
fi
if [[ -z "$COMMIT_SHA" ]]; then
  COMMIT_SHA="$(git ls-remote origin "refs/tags/${TAG}^{}" 2>/dev/null | awk '{print $1}' | head -n1 || true)"
fi
if [[ -z "$COMMIT_SHA" ]]; then
  COMMIT_SHA="$TAG"
fi

BACKUP_FILE="$(mktemp "${SOURCES_FILE}.backup.XXXXXX")"
cp "$SOURCES_FILE" "$BACKUP_FILE"
cleanup() {
  local rc=$?
  if [[ $rc -ne 0 && -f "$BACKUP_FILE" ]]; then
    mv "$BACKUP_FILE" "$SOURCES_FILE"
  else
    rm -f "$BACKUP_FILE"
  fi
  exit $rc
}
trap cleanup EXIT

write_json() {
  local tmp
  tmp="$(mktemp "${SOURCES_FILE}.XXXXXX")"
  jq "$@" "$SOURCES_FILE" > "$tmp"
  chmod 0644 "$tmp"
  mv "$tmp" "$SOURCES_FILE"
}

set_field() {
  write_json --arg ch "$CHANNEL" --arg f "$1" --arg v "$2" '.[$ch][$f] = $v'
}

resolve_hash() {
  local target_attr="$1"
  local field="$2"

  echo "Computing ${CHANNEL}.${field} via nix build .#${target_attr}..."
  set_field "$field" "$FAKE_HASH"

  local output new_hash
  set +e
  output="$(nix build --no-link ".#${target_attr}" 2>&1)"
  local status=$?
  set -e

  if [[ $status -eq 0 ]]; then
    echo "error: expected hash mismatch for ${field}, but build succeeded unexpectedly" >&2
    exit 1
  fi

  new_hash="$(printf '%s\n' "$output" | sed -nE 's/.*got:[[:space:]]+(sha256-[A-Za-z0-9+/=]+).*/\1/p' | tail -n1)"
  if [[ -z "$new_hash" ]]; then
    echo "$output" >&2
    echo "error: failed to extract new ${field} from nix build .#${target_attr}" >&2
    exit 1
  fi

  echo "Updated ${CHANNEL}.${field} -> ${new_hash}"
  set_field "$field" "$new_hash"
}

# Initialize entry for this channel with fake hashes.
write_json --arg ch "$CHANNEL" --arg version "$VERSION" --arg commit "$COMMIT_SHA" --arg fake "$FAKE_HASH" \
  '.[$ch] = { version: $version, commit: $commit, srcHash: $fake, vendorHash: $fake, pnpmDepsHash: $fake }'

# Target exact fixed-output derivations to avoid redundant parallel builds.
resolve_hash "${ATTR}.src" "srcHash"
resolve_hash "${ATTR}.frontend.pnpmDeps" "pnpmDepsHash"
resolve_hash "${ATTR}.goModules" "vendorHash"

# Clear beta when a superseding stable release is published.
if [[ "$CHANNEL" == "stable" ]]; then
  BETA_VERSION="$(jq -r '.beta.version // empty' "$SOURCES_FILE")"
  if [[ -n "$BETA_VERSION" ]]; then
    beta_base="${BETA_VERSION%%-*}"
    if ! semver_lt "$VERSION" "$beta_base"; then
      echo "Clearing superseded beta entry (${BETA_VERSION})."
      write_json '.beta = null'
    fi
  fi
fi

echo "Verifying full build for .#${ATTR}..."
nix build --no-link -L ".#${ATTR}"
echo "Done: updated ${SOURCES_FILE} (${CHANNEL} -> ${TAG})."
