#!/usr/bin/env bash
set -euo pipefail

CER_FILE="${1:-}"
if [ -z "$CER_FILE" ]; then
  echo "Usage: $0 <path-to-developerID_application.cer> [out-dir]" >&2
  exit 1
fi

OUT_DIR="${2:-$HOME/backrest-apple-signing}"
KEY_FILE="$OUT_DIR/dev-id.key"
PEM_FILE="$OUT_DIR/dev-id.pem"
G2_CER="${APPLE_G2_CA_CER:-$OUT_DIR/DeveloperIDG2CA.cer}"
G2_PEM="$OUT_DIR/DeveloperIDG2CA.pem"
P12_FILE="$OUT_DIR/dev-id.p12"
B64_FILE="$OUT_DIR/dev-id.p12.b64"
PASS_FILE="$OUT_DIR/dev-id.p12.password"

if [ ! -f "$CER_FILE" ]; then
  echo "Error: certificate file not found: $CER_FILE" >&2
  exit 1
fi

if [ ! -f "$KEY_FILE" ]; then
  echo "Error: private key not found at $KEY_FILE (run gen-csr.sh first)" >&2
  exit 1
fi

mkdir -p "$OUT_DIR"

# Include Apple's Developer ID G2 intermediate CA so dev-id.p12 contains the full
# certificate chain required by GoReleaser (anchore/quill) and CI keychains.
if [ -z "${APPLE_G2_CA_CER:-}" ]; then
  curl -fsSL "https://www.apple.com/certificateauthority/DeveloperIDG2CA.cer" -o "$G2_CER"
elif [ ! -f "$G2_CER" ]; then
  echo "Error: APPLE_G2_CA_CER file not found: $G2_CER" >&2
  exit 1
fi

# Convert Apple's DER .cer files to PEM
openssl x509 -in "$CER_FILE" -inform DER -out "$PEM_FILE"
openssl x509 -in "$G2_CER" -inform DER -out "$G2_PEM"

# OpenSSL 3 defaults to PBES2/AES which macOS `security import` rejects in CI
LEGACY_ARGS=()
if openssl pkcs12 -help 2>&1 | grep -q -- '-legacy'; then
  LEGACY_ARGS=(-legacy)
fi

if [ -z "${MACOS_CERT_PASSWORD:-}" ]; then
  MACOS_CERT_PASSWORD="$(openssl rand -hex 24)"
fi
export MACOS_CERT_PASSWORD

openssl pkcs12 -export \
  ${LEGACY_ARGS[@]+"${LEGACY_ARGS[@]}"} \
  -passout env:MACOS_CERT_PASSWORD \
  -out "$P12_FILE" \
  -inkey "$KEY_FILE" \
  -in "$PEM_FILE" \
  -certfile "$G2_PEM"

printf '%s' "$MACOS_CERT_PASSWORD" > "$PASS_FILE"
base64 < "$P12_FILE" | tr -d '\n' > "$B64_FILE"
chmod 600 "$P12_FILE" "$B64_FILE" "$PASS_FILE"

identity="$(openssl x509 -in "$PEM_FILE" -noout -subject -nameopt RFC2253 | sed -E 's/.*CN=([^,]+).*/\1/')"

echo ""
echo "Created PKCS#12 bundle and CI secrets:"
echo "  P12 backup            : $P12_FILE"
echo "  MACOS_CERT_P12_BASE64 : $B64_FILE"
echo "  MACOS_CERT_PASSWORD   : $PASS_FILE ($MACOS_CERT_PASSWORD)"
echo "  MACOS_SIGNING_IDENTITY: $identity"
