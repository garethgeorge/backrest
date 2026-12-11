#!/usr/bin/env bash
set -euo pipefail

REF="origin/main"
DRY_RUN=false
AUTO_YES=false
BASE_VERSION=""

print_usage() {
  cat <<'EOF'
Usage: ./scripts/cut-beta.sh [OPTIONS] [BASE_VERSION]

Create an SSH-signed vX.Y.Z-beta.N tag and push it to origin to trigger a
prerelease build.

Arguments:
  BASE_VERSION    Target stable version (e.g. 1.15.0 or v1.15.0).
                  Omit to infer from the open release-please PR on main.

Options:
  --ref <ref>     Git ref or commit to tag (default: origin/main)
  --dry-run       Print the computed tag and summary without creating/pushing
  -y, --yes       Skip confirmation prompt
  -h, --help      Show this help message and exit
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --ref)
      if [ $# -lt 2 ] || [ -z "$2" ]; then
        echo "Error: --ref requires a non-empty ref argument." >&2
        exit 1
      fi
      REF="$2"
      shift 2
      ;;
    --ref=*)
      REF="${1#--ref=}"
      if [ -z "$REF" ]; then
        echo "Error: --ref requires a non-empty ref argument." >&2
        exit 1
      fi
      shift
      ;;
    --dry-run)
      DRY_RUN=true
      shift
      ;;
    -y|--yes)
      AUTO_YES=true
      shift
      ;;
    -h|--help)
      print_usage
      exit 0
      ;;
    -*)
      echo "Error: unknown option '$1'." >&2
      print_usage >&2
      exit 1
      ;;
    *)
      if [ -n "$BASE_VERSION" ]; then
        echo "Error: unexpected extra argument '$1'." >&2
        print_usage >&2
        exit 1
      fi
      BASE_VERSION="$1"
      shift
      ;;
  esac
done

semver_gt() {
  local a="$1" b="$2"
  local a1 a2 a3 b1 b2 b3
  IFS='.' read -r a1 a2 a3 <<< "$a"
  IFS='.' read -r b1 b2 b3 <<< "$b"

  if [ "$((10#$a1))" -ne "$((10#$b1))" ]; then
    [ "$((10#$a1))" -gt "$((10#$b1))" ]
    return
  fi
  if [ "$((10#$a2))" -ne "$((10#$b2))" ]; then
    [ "$((10#$a2))" -gt "$((10#$b2))" ]
    return
  fi
  [ "$((10#$a3))" -gt "$((10#$b3))" ]
}

REPO_ROOT="$(git rev-parse --show-toplevel)"
cd "$REPO_ROOT"

git fetch origin main --tags --quiet

if ! TARGET_SHA="$(git rev-parse --verify "${REF}^{commit}" 2>/dev/null)"; then
  echo "Error: could not resolve ref '${REF}' to a commit." >&2
  exit 1
fi
SHORT_SHA="$(git rev-parse --short "$TARGET_SHA")"
COMMIT_INFO="$(git log -1 --format='%h %s' "$TARGET_SHA")"

if ! manifest_json="$(git show "${REF}:.release-please-manifest.json" 2>/dev/null)"; then
  if [ -f "$REPO_ROOT/.release-please-manifest.json" ]; then
    manifest_json="$(cat "$REPO_ROOT/.release-please-manifest.json")"
  else
    echo "Error: .release-please-manifest.json not found at ${REF} or in working tree." >&2
    exit 1
  fi
fi

CURRENT_STABLE="$(
  printf '%s\n' "$manifest_json" \
    | grep -oE '"[.]"[[:space:]]*:[[:space:]]*"[^"]+"' \
    | head -n 1 \
    | sed -E 's/.*"([^"]+)"$/\1/'
)"
if [[ ! "$CURRENT_STABLE" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "Error: failed to parse current stable version from .release-please-manifest.json (got '${CURRENT_STABLE}')." >&2
  exit 1
fi

if [ -z "$BASE_VERSION" ]; then
  if ! command -v gh >/dev/null 2>&1; then
    echo "Error: 'gh' CLI is required to infer BASE_VERSION automatically; pass BASE_VERSION explicitly (e.g. 1.15.0)." >&2
    exit 1
  fi
  pr_title="$(gh pr list --state open --label "autorelease: pending" --base main --limit 1 --json title --jq '.[0].title // ""')"
  if [[ "$pr_title" =~ release[[:space:]]+v?([0-9]+\.[0-9]+\.[0-9]+) ]]; then
    BASE_VERSION="${BASH_REMATCH[1]}"
  else
    echo "Error: could not infer BASE_VERSION from an open 'autorelease: pending' PR on main (found: '${pr_title:-none}'). Pass BASE_VERSION explicitly (e.g. 1.15.0)." >&2
    exit 1
  fi
fi

BASE_VERSION="${BASE_VERSION#v}"
if [[ ! "$BASE_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "Error: invalid BASE_VERSION '${BASE_VERSION}' (expected X.Y.Z, e.g. 1.15.0)." >&2
  exit 1
fi

if git rev-parse -q --verify "refs/tags/v${BASE_VERSION}" >/dev/null; then
  echo "Error: stable tag 'v${BASE_VERSION}' already exists." >&2
  exit 1
fi

if ! semver_gt "$BASE_VERSION" "$CURRENT_STABLE"; then
  echo "Error: BASE_VERSION '${BASE_VERSION}' must be strictly greater than current stable '${CURRENT_STABLE}'." >&2
  exit 1
fi

prefix="v${BASE_VERSION}-beta."
existing_tags="$(git tag -l "${prefix}*" | sort -V || true)"
max_n=0
while IFS= read -r tag; do
  [ -z "$tag" ] && continue
  suffix="${tag#"$prefix"}"
  if [[ "$suffix" =~ ^[0-9]+$ ]] && [ "$((10#$suffix))" -gt "$max_n" ]; then
    max_n="$((10#$suffix))"
  fi
done <<< "$existing_tags"

BETA_TAG="${prefix}$((max_n + 1))"
if git rev-parse -q --verify "refs/tags/${BETA_TAG}" >/dev/null; then
  echo "Error: tag '${BETA_TAG}' already exists." >&2
  exit 1
fi

echo "Current stable : v${CURRENT_STABLE}"
echo "Target ref     : ${REF} (${COMMIT_INFO})"
if [ -n "$existing_tags" ]; then
  echo "Existing betas : $(printf '%s' "$existing_tags" | tr '\n' ' ' | sed 's/ $//')"
else
  echo "Existing betas : none"
fi
echo "Next beta tag  : ${BETA_TAG}"

if [ "$DRY_RUN" = true ]; then
  echo "(dry-run: no tag created or pushed)"
  exit 0
fi

if [ "$AUTO_YES" != true ]; then
  printf 'Create signed tag %s at %s and push to origin? [y/N] ' "$BETA_TAG" "$SHORT_SHA"
  read -r reply
  if [[ ! "$reply" =~ ^[Yy]$ ]]; then
    echo "Aborted."
    exit 1
  fi
fi

git tag -s "$BETA_TAG" "$TARGET_SHA" -m "Pre-release ${BETA_TAG}"
git push origin "refs/tags/${BETA_TAG}"

echo "Pushed ${BETA_TAG} -> ${SHORT_SHA}. To promote to stable later, squash-merge the release-please PR."
