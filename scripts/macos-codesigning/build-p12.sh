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
P12_FILE="$OUT_DIR/dev-id.p12"
B64_FILE="$OUT_DIR/dev-id.p12.b64"

if [ ! -f "$CER_FILE" ]; then
  echo "Error: certificate file not found: $CER_FILE" >&2
  exit 1
fi

if [ ! -f "$KEY_FILE" ]; then
  echo "Error: private key not found at $KEY_FILE (run gen-csr.sh first)" >&2
  exit 1
fi

mkdir -p "$OUT_DIR"

# Convert Apple's DER .cer to PEM
openssl x509 -in "$CER_FILE" -inform DER -out "$PEM_FILE"

# OpenSSL 3 defaults to PBES2/AES which macOS `security import` rejects in CI
LEGACY_ARGS=()
if openssl pkcs12 -help 2>&1 | grep -q -- '-legacy'; then
  LEGACY_ARGS=(-legacy)
fi

PASS_ARGS=()
if [ -n "${MACOS_CERT_PASSWORD:-}" ]; then
  PASS_ARGS=(-passout env:MACOS_CERT_PASSWORD)
else
  echo "Enter an export password for the .p12 (save it as MACOS_CERT_PASSWORD):"
fi

openssl pkcs12 -export \
  ${LEGACY_ARGS[@]+"${LEGACY_ARGS[@]}"} \
  ${PASS_ARGS[@]+"${PASS_ARGS[@]}"} \
  -out "$P12_FILE" \
  -inkey "$KEY_FILE" \
  -in "$PEM_FILE"

base64 < "$P12_FILE" | tr -d '\n' > "$B64_FILE"
chmod 600 "$P12_FILE" "$B64_FILE"

identity="$(openssl x509 -in "$PEM_FILE" -noout -subject -nameopt RFC2253 | sed -E 's/.*CN=([^,]+).*/\1/')"

echo ""
echo "Created PKCS#12 bundle and base64 secret:"
echo "  P12 backup            : $P12_FILE"
echo "  MACOS_CERT_P12_BASE64 : $B64_FILE"
echo "  MACOS_SIGNING_IDENTITY: $identity"
