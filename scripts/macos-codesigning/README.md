# macOS Code Signing Secret Setup

Generates the `Developer ID Application` certificate bundle and base64 secrets for GitHub Actions using `openssl` (works on Linux or macOS without Keychain Access).

Output defaults to `~/backrest-apple-signing` (outside the repository).

## Steps

1. **Generate the private key and CSR:**
   ```bash
   ./scripts/macos-codesigning/gen-csr.sh
   ```
   Upload `~/backrest-apple-signing/dev-id.csr` at [developer.apple.com/account/resources/certificates/list](https://developer.apple.com/account/resources/certificates/list) (**Certificates → + → Developer ID Application**) and download `developerID_application.cer`.

2. **Convert the `.cer` + `.key` into a `.p12` and base64 secret:**
   ```bash
   ./scripts/macos-codesigning/build-p12.sh /path/to/developerID_application.cer
   ```
   This auto-generates a random export password (saved to `dev-id.p12.password` and printed), writes `dev-id.p12` and `dev-id.p12.b64`, and prints `MACOS_SIGNING_IDENTITY`.

3. **Create an App Store Connect API Key (for notarization):**
   - Open [appstoreconnect.apple.com](https://appstoreconnect.apple.com) → **Users and Access → Integrations → App Store Connect API** (**Team Keys**).
   - Generate a key with the **Developer** role, note the **Key ID** and **Issuer ID**, and download `AuthKey_<KEY_ID>.p8`.
   - Base64-encode it:
     ```bash
     base64 < /path/to/AuthKey_<KEY_ID>.p8 | tr -d '\n' > ~/backrest-apple-signing/apple-api-key.p8.b64
     ```

4. **Add GitHub Actions repository secrets (`Settings → Secrets and variables → Actions`):**
   - `MACOS_CERT_P12_BASE64`: contents of `~/backrest-apple-signing/dev-id.p12.b64`
   - `MACOS_CERT_PASSWORD`: contents of `~/backrest-apple-signing/dev-id.p12.password` (printed by `build-p12.sh`)
   - `MACOS_SIGNING_IDENTITY`: printed by `build-p12.sh` (e.g. `Developer ID Application: ... (<TEAM_ID>)`)
   - `APPLE_API_KEY_P8_BASE64`: contents of `~/backrest-apple-signing/apple-api-key.p8.b64`
   - `APPLE_API_KEY_ID`: 10-character Key ID
   - `APPLE_API_ISSUER_ID`: Issuer UUID

Back up `dev-id.p12` and `AuthKey_<KEY_ID>.p8` in your password manager, then delete `~/backrest-apple-signing`.
