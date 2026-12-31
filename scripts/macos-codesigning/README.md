# macOS Code Signing & Notarization Setup

Configures Apple Developer ID signing and notarization for both Backrest macOS targets (`Backrest.app` and the standalone CLI binary, both signed and notarized natively on `macos-latest` via `codesign` / `xcrun notarytool` / `xcrun stapler`) using portable `openssl` scripts (works on Linux or macOS without Keychain Access).

Generated files default to `~/backrest-apple-signing` (outside the repository).

## Prerequisites

- Enrolled Apple Developer Program membership (\$99/year).

## Setup Steps

### 1. Register the Explicit App ID (No Capabilities or Provisioning Profile)

1. Open [developer.apple.com/account/resources/identifiers/list](https://developer.apple.com/account/resources/identifiers/list) and click **+**.
2. Choose **App IDs** → **App**.
3. Set:
   - **Platform:** macOS
   - **Description:** `Backrest`
   - **Bundle ID (Explicit):** `com.garethgeorge.backrest` (matches `build/darwin/Info.plist`)
4. **Capabilities:** Leave **all** unchecked, then register.

**Why no capabilities, provisioning profile, or Hardened Runtime exception entitlements?**
- Per Apple **TN3125**, Developer ID macOS apps only require a provisioning profile when using server-backed restricted entitlements (iCloud, APNs, App Groups, Keychain Access Groups, Network Extensions, DriverKit). Backrest uses none of these.
- `fyne.io/systray` uses standard AppKit status bar APIs, launching the WebUI/logs calls `/usr/bin/open`, and `ncruces/go-sqlite3` uses AOT-compiled WebAssembly with data-only `mmap` (no JIT/executable-memory entitlement needed).
- User-granted **Full Disk Access** is granted manually by the user in *System Settings → Privacy & Security*; signing with a stable Developer ID + registered Bundle ID ensures that permission persists across Backrest upgrades.

### 2. Generate the `Developer ID Application` Certificate & `.p12`

1. Generate the private key and CSR:
   ```bash
   ./scripts/macos-codesigning/gen-csr.sh
   ```
2. Open [developer.apple.com/account/resources/certificates/list](https://developer.apple.com/account/resources/certificates/list) → **+** → **Developer ID Application** (under *Software*; **not** *Apple Development* or *Mac App Distribution*).
3. Upload `~/backrest-apple-signing/dev-id.csr` and download `developerID_application.cer`.
4. Convert the `.cer` + `.key` + Apple's `DeveloperIDG2CA.cer` intermediate CA into `dev-id.p12` and base64 secrets:
   ```bash
   ./scripts/macos-codesigning/build-p12.sh /path/to/developerID_application.cer
   ```
   This embeds Apple's G2 intermediate CA into `dev-id.p12`, auto-generates a random export password (`dev-id.p12.password`), writes `dev-id.p12.b64`, and prints `MACOS_SIGNING_IDENTITY`.

### 3. Create an App Store Connect API **Team Key**

> **Important:** `xcrun notarytool` does **not** support Individual (Personal) API keys. Even on a 1-person Individual membership, generate a **Team Key** under **Team Keys**.

1. Open [appstoreconnect.apple.com](https://appstoreconnect.apple.com) → **Users and Access** → **Integrations** → **App Store Connect API**.
2. Under **Team Keys** (click **Request Access** first if not yet enabled), click **+**:
   - **Name:** `backrest-ci-notarize`
   - **Access:** **Developer** (or **App Manager**)
3. Record the **Issuer ID** (UUID at the top of the page) and the 10-character **Key ID**.
4. Download `AuthKey_<KEY_ID>.p8` (one-time download) and base64-encode it:
   ```bash
   base64 < /path/to/AuthKey_<KEY_ID>.p8 | tr -d '\n' > ~/backrest-apple-signing/apple-api-key.p8.b64
   ```

### 4. Add GitHub Actions Repository Secrets

In GitHub (**Settings → Secrets and variables → Actions**), add:

| Secret | Value |
|---|---|
| `MACOS_CERT_P12_BASE64` | Contents of `~/backrest-apple-signing/dev-id.p12.b64` |
| `MACOS_CERT_PASSWORD` | Contents of `~/backrest-apple-signing/dev-id.p12.password` |
| `MACOS_SIGNING_IDENTITY` | Printed by `build-p12.sh` (e.g. `Developer ID Application: ... (<TEAM_ID>)`) |
| `APPLE_API_KEY_P8_BASE64` | Contents of `~/backrest-apple-signing/apple-api-key.p8.b64` |
| `APPLE_API_KEY_ID` | 10-character Team Key ID |
| `APPLE_API_ISSUER_ID` | Team Issuer UUID |

## Cleanup & Maintenance

- Back up `dev-id.p12`, `dev-id.p12.password`, and `AuthKey_<KEY_ID>.p8` in your password manager, then delete `~/backrest-apple-signing`.
- **Developer ID Application** certificates are valid for **5 years**; **Team API Keys** (`.p8`) do **not** expire unless revoked.
- When Apple publishes an updated **Developer Program License Agreement** (typically annually), accept it in Apple Developer / App Store Connect so `notarytool` keeps working.
