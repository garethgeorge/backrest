#!/usr/bin/env bash
# Updates nix/sources.json for a tagged Backrest release (stable or beta)
# by computing srcHash, pnpmDepsHash, and vendorHash via Nix and verifying
# the resulting package build.
#
# Usage: ./scripts/update-nix-sources.sh <tag>
#   e.g. ./scripts/update-nix-sources.sh v1.16.0
#        ./scripts/update-nix-sources.sh v1.16.0-beta.1
set -euo pipefail

TAG="${1:-}"
if [[ -z "$TAG" || ! "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+ ]]; then
  echo "usage: $0 <vX.Y.Z|vX.Y.Z-beta.N>" >&2
  exit 1
fi

VERSION="${TAG#v}"
if [[ "$TAG" == *-* ]]; then
  CHANNEL="beta"
  ATTR="backrest-beta"
else
  CHANNEL="stable"
  ATTR="backrest"
fi

SOURCES_FILE="nix/sources.json"
FAKE_HASH="sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

set_field() {
  local field="$1"
  local value="$2"
  local tmp
  tmp="$(mktemp)"
  jq --arg ch "$CHANNEL" --arg f "$field" --arg v "$value" '.[$ch][$f] = $v' "$SOURCES_FILE" > "$tmp"
  mv "$tmp" "$SOURCES_FILE"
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
tmp="$(mktemp)"
jq --arg ch "$CHANNEL" --arg version "$VERSION" --arg commit "$TAG" --arg fake "$FAKE_HASH" \
  '.[$ch] = { version: $version, commit: $commit, srcHash: $fake, vendorHash: $fake, pnpmDepsHash: $fake }' \
  "$SOURCES_FILE" > "$tmp"
mv "$tmp" "$SOURCES_FILE"

resolve_hash "$ATTR" "srcHash"
resolve_hash "${ATTR}.frontend" "pnpmDepsHash"
resolve_hash "$ATTR" "vendorHash"

echo "Verifying full build for .#${ATTR}..."
nix build --no-link -L ".#${ATTR}"
echo "Done: updated ${SOURCES_FILE} (${CHANNEL} -> ${TAG})."
