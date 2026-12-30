#!/usr/bin/env bash
# Builds (and optionally pushes) Backrest's Nix-backed CI container images.
#
# Usage:
#   ./build/ci/build-images.sh [--push | --push-only] [--sha-tag <sha>]
#   ./build/ci/build-images.sh --print-pw-version
#
# Environment variables:
#   IMAGE_REPO   Target repository (default: ghcr.io/garethgeorge/backrest-ci)

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
IMAGE_REPO="${IMAGE_REPO:-ghcr.io/garethgeorge/backrest-ci}"
TAGS=(core e2e-chromium e2e-webkit)
PUSH=0
PUSH_ONLY=0
PRINT_PW_VERSION=0
SHA_TAG=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --push)
      PUSH=1
      shift
      ;;
    --push-only)
      PUSH_ONLY=1
      shift
      ;;
    --print-pw-version)
      PRINT_PW_VERSION=1
      shift
      ;;
    --sha-tag)
      if [[ $# -lt 2 || -z "$2" || "$2" == -* ]]; then
        echo "--sha-tag requires a non-flag value" >&2
        exit 2
      fi
      SHA_TAG="$2"
      shift 2
      ;;
    *)
      echo "Unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

cd "$REPO_ROOT"

resolve_playwright_version() {
  local ver
  ver="$(
    awk '
      /^[[:space:]]*'\''@playwright\/test'\'':[[:space:]]*$/ { found = 1; next }
      found && /^[[:space:]]*version:[[:space:]]*/ {
        sub(/^[[:space:]]*version:[[:space:]]*/, "")
        sub(/\(.*/, "")
        gsub(/^'\''|'\''$/, "")
        print
        exit
      }
    ' webui/pnpm-lock.yaml
  )"
  if [[ ! "$ver" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "Failed to resolve exact @playwright/test version from webui/pnpm-lock.yaml (got: '${ver}')" >&2
    exit 1
  fi
  printf '%s\n' "$ver"
}

push_images() {
  for tag in "${TAGS[@]}"; do
    # Push immutable SHA tag before advancing the floating tag.
    if [[ -n "$SHA_TAG" ]]; then
      docker push "${IMAGE_REPO}:${tag}-${SHA_TAG}"
    fi
    docker push "${IMAGE_REPO}:${tag}"
  done
}

if [[ "$PRINT_PW_VERSION" -eq 1 ]]; then
  resolve_playwright_version
  exit 0
fi

if [[ "$PUSH_ONLY" -eq 1 ]]; then
  push_images
  exit 0
fi

if [[ "$(uname -s)" != "Linux" || "$(uname -m)" != "x86_64" ]]; then
  echo "CI images currently target linux/amd64 and must be built on x86_64 Linux (got $(uname -s)/$(uname -m))" >&2
  exit 1
fi

ENV_OUT="$(nix build --no-link --print-out-paths .#packages.x86_64-linux.ci-env-core)"
echo "Built ci-env-core: ${ENV_OUT}"

PW_VERSION="$(resolve_playwright_version)"
echo "Resolved Playwright version: ${PW_VERSION}"

CTX="$(mktemp -d)"
cleanup() {
  chmod -R u+w "$CTX" 2>/dev/null || true
  rm -rf "$CTX"
}
trap cleanup EXIT

echo "Exporting Nix closure to build context..."
nix copy --no-check-sigs --to "local?root=${CTX}/nix-root" "${ENV_OUT}"
mv "${CTX}/nix-root/nix/store" "${CTX}/nix-store"
chmod -R u+w "${CTX}/nix-root"
rm -rf "${CTX}/nix-root"

echo "Building ${IMAGE_REPO}:core..."
docker build \
  --platform linux/amd64 \
  -f build/ci/Dockerfile \
  --build-arg "CI_ENV_PATH=${ENV_OUT}" \
  -t "${IMAGE_REPO}:core" \
  "${CTX}"

EMPTY_CTX="${CTX}/empty"
mkdir -p "${EMPTY_CTX}"

build_e2e_variant() {
  local tag="$1"
  local browser="$2"
  echo "Building ${IMAGE_REPO}:${tag} (browser=${browser})..."
  docker build \
    --platform linux/amd64 \
    -f build/ci/Dockerfile.e2e \
    --build-arg "BASE_IMAGE=${IMAGE_REPO}:core" \
    --build-arg "PLAYWRIGHT_VERSION=${PW_VERSION}" \
    --build-arg "PLAYWRIGHT_BROWSER=${browser}" \
    -t "${IMAGE_REPO}:${tag}" \
    "${EMPTY_CTX}"
}

build_e2e_variant e2e-chromium chromium-headless-shell
build_e2e_variant e2e-webkit webkit

if [[ -n "$SHA_TAG" ]]; then
  for tag in "${TAGS[@]}"; do
    docker tag "${IMAGE_REPO}:${tag}" "${IMAGE_REPO}:${tag}-${SHA_TAG}"
  done
fi

if [[ "$PUSH" -eq 1 ]]; then
  push_images
fi
