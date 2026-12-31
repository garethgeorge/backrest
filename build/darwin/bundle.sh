#!/bin/bash
# bundle.sh - Assembles the macOS .app bundle for Backrest tray mode.
#
# Usage:
#   ./build/darwin/bundle.sh [binary_path] [version]
#
# Arguments:
#   binary_path  Path to the compiled backrest binary (default: ./backrest)
#   version      Version string for the bundle (default: "unknown")
#
# Output:
#   Backrest.app/ in the current directory

set -euo pipefail

BINARY="${1:-./backrest}"
VERSION="${2:-unknown}"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
APP_DIR="Backrest.app"

if [ ! -f "$BINARY" ]; then
    echo "Error: binary not found at $BINARY"
    echo "Build it first: go build -o backrest ./cmd/backrest/"
    exit 1
fi

# Clean previous bundle
rm -rf "$APP_DIR"

# Create bundle structure
mkdir -p "$APP_DIR/Contents/MacOS"
mkdir -p "$APP_DIR/Contents/Resources"

# Copy binary
cp "$BINARY" "$APP_DIR/Contents/MacOS/backrest"
chmod +x "$APP_DIR/Contents/MacOS/backrest"

# Generate Info.plist with version
# CFBundleVersion must be strictly numeric (X.Y.Z), while CFBundleShortVersionString can carry -beta.N.
BUNDLE_VERSION="${VERSION%%[-+]*}"
if [[ ! "$BUNDLE_VERSION" =~ ^[0-9]+(\.[0-9]+){0,2}$ ]]; then
    BUNDLE_VERSION="0.0.0"
fi
sed -e "s|__VERSION__|$VERSION|g" -e "s|__BUNDLE_VERSION__|$BUNDLE_VERSION|g" \
    "$SCRIPT_DIR/Info.plist" > "$APP_DIR/Contents/Info.plist"

# Generate .icns from the PNG icon
ICON_PNG="$SCRIPT_DIR/icon.png"
if [ -f "$ICON_PNG" ]; then
    ICONSET_DIR=$(mktemp -d)/backrest.iconset
    mkdir -p "$ICONSET_DIR"

    # Generate required icon sizes
    for size in 16 32 64 128 256 512; do
        sips -z $size $size "$ICON_PNG" --out "$ICONSET_DIR/icon_${size}x${size}.png" >/dev/null 2>&1
    done
    # Retina variants
    for size in 16 32 128 256 512; do
        double=$((size * 2))
        sips -z $double $double "$ICON_PNG" --out "$ICONSET_DIR/icon_${size}x${size}@2x.png" >/dev/null 2>&1
    done

    iconutil -c icns -o "$APP_DIR/Contents/Resources/backrest.icns" "$ICONSET_DIR" 2>/dev/null || {
        echo "Warning: iconutil failed, bundling without .icns icon"
    }
    rm -rf "$(dirname "$ICONSET_DIR")"
else
    echo "Warning: icon.png not found at $ICON_PNG, bundling without icon"
fi

if [ -n "${MACOS_SIGNING_IDENTITY:-}" ]; then
    echo "Signing $APP_DIR with Developer ID identity: $MACOS_SIGNING_IDENTITY"
    # Sign inside-out (binary first, then outer .app bundle) with Hardened Runtime + secure timestamp
    codesign --force --options runtime --timestamp \
        --sign "$MACOS_SIGNING_IDENTITY" \
        "$APP_DIR/Contents/MacOS/backrest"
    codesign --force --options runtime --timestamp \
        --sign "$MACOS_SIGNING_IDENTITY" \
        "$APP_DIR"
    codesign --verify --deep --strict --verbose=2 "$APP_DIR"
else
    # Ad-hoc sign so macOS shows "unverified developer" instead of "damaged"
    codesign --force --deep -s - "$APP_DIR"
fi

echo "Created $APP_DIR (version: $VERSION)"
echo "To run: open $APP_DIR"
