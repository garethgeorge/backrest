#!/usr/bin/env bash
set -euo pipefail
umask 077

OUT_DIR="${1:-$HOME/backrest-apple-signing}"
NAME="${MACOS_CERT_NAME:-Gareth George}"
EMAIL="${MACOS_CERT_EMAIL:-gareth@lastpengu.in}"

mkdir -p "$OUT_DIR"

KEY_FILE="$OUT_DIR/dev-id.key"
CSR_FILE="$OUT_DIR/dev-id.csr"

if [ -e "$KEY_FILE" ]; then
  echo "Error: private key already exists at $KEY_FILE (refusing to overwrite)." >&2
  exit 1
fi

openssl req -new -newkey rsa:2048 -nodes \
  -keyout "$KEY_FILE" \
  -out "$CSR_FILE" \
  -subj "/CN=${NAME}/emailAddress=${EMAIL}"

chmod 600 "$KEY_FILE"

echo "Generated private key and CSR:"
echo "  Key: $KEY_FILE"
echo "  CSR: $CSR_FILE"
echo ""
echo "Next: upload $CSR_FILE to Apple Developer (Certificates -> + -> Developer ID Application),"
echo "download developerID_application.cer, and run:"
echo "  $(dirname "$0")/build-p12.sh /path/to/developerID_application.cer \"$OUT_DIR\""
