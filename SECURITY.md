# Security Policy

Backrest is an open-source, volunteer-maintained, self-hosted backup orchestration WebUI wrapping [restic](https://restic.net/) (and experimentally [rustic](https://github.com/rustic-rs/rustic)). Responsible security reports from the community are genuinely appreciated.

This policy documents Backrest's supported versions, deployment and threat model, vulnerability scope, and disclosure process so reporters know what qualifies as a security vulnerability before submitting.

## Supported Versions

Security fixes are released on the latest minor release line only and are not backported to older releases. Please verify findings against the latest release or `main` before reporting.

| Version | Supported |
| --- | --- |
| Latest release | :white_check_mark: |
| Older releases | :x: |

## Reporting a Vulnerability

Please report suspected in-scope security vulnerabilities privately via [GitHub Private Vulnerability Reporting](https://github.com/garethgeorge/backrest/security/advisories/new). Do **not** open public GitHub issues for unpatched in-scope vulnerabilities.

For hardening suggestions, defense-in-depth improvements, or bugs in experimental features, please open a standard [GitHub issue](https://github.com/garethgeorge/backrest/issues) or pull request instead.

### What to Include

- **Environment:** Backrest version (or commit SHA), OS/architecture, deployment method (native binary, Docker, reverse proxy), and relevant configuration (such as whether authentication is enabled).
- **Security boundary violated:** Which documented boundary in the [Deployment and Threat Model](#deployment-and-threat-model) is crossed and what an attacker gains.
- **Minimal reproduction:** Clear, runnable steps (such as `curl` commands, a minimal config, or a script) demonstrating the vulnerability against the latest release or `main`.
- **Suggested fix** *(optional)*: A patch or mitigation, if you have one.

### Response and Disclosure Expectations

- **Volunteer-maintained:** Backrest is maintained on a best-effort volunteer basis. Reports are triaged and fixed as time permits; there is no guaranteed response SLA.
- **No bug bounty:** Backrest does not offer monetary bug bounties or financial rewards.
- **Coordinated disclosure:** Please allow reasonable time for triage and a fix before public disclosure. Unilateral third-party or scanner-imposed deadlines are not binding.

## Deployment and Threat Model

### Deployment Boundary

Backrest is designed for **private, single-owner self-hosted deployments**:

- **Localhost or private network:** Native installations bind to `127.0.0.1:9898` by default (configurable via `BACKREST_PORT` or `--bind-address`). Keep Backrest on loopback, a trusted LAN, or a private VPN (such as WireGuard or Tailscale).
- **Docker containers:** Official container images default to `BACKREST_PORT=0.0.0.0:9898` **inside the container** so container port publishing works. Operators are responsible for restricting host exposure (for example, publishing `127.0.0.1:9898:9898`, firewalling the host, or routing exclusively through a private Docker network and reverse proxy).
- **Reverse proxy and TLS:** Backrest serves plaintext HTTP/`h2c` and does not terminate TLS natively. Do not expose Backrest directly to the public internet; if remote access is required, place it behind a TLS-terminating, authenticating reverse proxy (see [Reverse Proxy Examples](https://garethgeorge.github.io/backrest/cookbooks/reverse-proxy-examples)).
- **First-run setup:** A fresh installation starts with authentication disabled until initial setup is completed (unless pre-configured via `config.json` or `--external-config`). Complete initial setup on a trusted local interface before exposing the port to any network.

### Trust Model

- **Single-admin privilege model:** Backrest has **no multi-tenancy or role-based access control (RBAC)**. Although `auth.users` accepts multiple user entries, every authenticated user holds identical, full administrative privileges.
- **Operator capabilities by design:** Backup orchestration inherently requires reading and restoring host files, passing flags and environment variables to backup tools, and executing user-defined commands. Treat authenticated access to the Backrest WebUI or API as equivalent to shell access as the OS user running Backrest.
- **External configuration mode (`--external-config` / `BACKREST_EXTERNAL_CONFIG`):** Disables configuration mutations through the UI and API for declarative infrastructure-as-code workflows, but is **not** a privilege sandbox — operational endpoints (including `RunCommand`, backups, restores, and log access) remain enabled for authenticated users.

### In Scope

The following classes of vulnerabilities in **stable** features are eligible for Security Advisories and CVEs:

- **Authentication and authorization bypasses** when authentication is enabled (for example: accessing authenticated API endpoints or `/metrics` without valid credentials, JWT verification flaws, or forging/bypassing signed `/download/` tokens without authentication).
- **Browser-pivoting attacks crossing the localhost or network boundary** (for example: WebUI XSS, CSRF, or DNS rebinding / cross-origin flaws that allow an untrusted website visited by the operator to interact with or take over a local Backrest instance).
- **Cryptographic, integrity, or secret-boundary flaws in stable features** (for example: checksum or PGP signature verification bypasses during automatic `restic` binary installation, broken password-hash verification, or exposure of server-side secrets to unauthenticated callers).
- **Unauthenticated remote compromise or severe denial of service** against stable endpoints in a documented deployment.

### Out of Scope

The following are **not** eligible for Security Advisories or CVEs and may be closed without detailed review or redirected to normal GitHub issues:

- **Capabilities granted to authenticated users by design:** Arbitrary command execution via Command hooks (`actionCommand`), the `RunCommand` API, repository `env` or `flags` (such as `RESTIC_PASSWORD_COMMAND` or SFTP/rclone options), or Docker lifecycle hooks (`actionDocker`); arbitrary filesystem read, write, or listing via backup paths, `Restore`, `PathAutocomplete`, or authenticated `/download/` URLs; and shell injection from unescaped Go template variables in user-configured command hooks (use `{{ .ShellEscape ... }}` per the [Hooks documentation](https://garethgeorge.github.io/backrest/docs/hooks)). Backrest is a single-admin orchestrator where authenticated users are trusted operators.
- **SSRF via notification hooks, repository URIs, or peer URLs:** Outbound requests to `localhost`, LAN, or private/RFC1918 addresses from notification hooks (Discord, Slack, Gotify, Healthchecks, Shoutrrr, Telegram), repository URIs, or Multihost `instanceUrl` values are intentional — self-hosted deployments routinely target local services such as Gotify, Healthchecks, SMTP relays, Node-RED, or LAN storage servers.
- **Unconfigured or authentication-disabled deployments exposed to untrusted networks:** Reports that rely on authentication being disabled, first-run setup being incomplete, or an unprotected instance (including Docker's container-internal `0.0.0.0:9898` default) being reachable from an untrusted network (outside of localhost browser-pivoting attacks noted above).
- **Plaintext secrets in local `config.json`:** Unattended scheduled backups require Backrest to read repository passwords and backend credentials at runtime; `config.json` and its `.bak.*` backups are written with `0600` permissions on Unix. Operators who prefer not to store plaintext secrets in `config.json` can use `${VAR}` or `${file:/path/to/secret}` secret indirection (supported since `v1.15.0`, including systemd `LoadCredential` paths) and/or [declarative external configuration](https://garethgeorge.github.io/backrest/cookbooks/declarative-config) (`--external-config`).
- **Experimental features:** Features marked experimental — currently **Multihost Sync** and the **Rustic** backup engine (and any future features labeled experimental in the UI, CLI, or documentation) — are under active development and are **not eligible for CVEs or High/Critical security advisories** until graduated to stable. Security and hardening bugs in experimental features are welcome as regular GitHub issues or low-priority private reports and are fixed on a best-effort basis.
- **Defense-in-depth and hardening gaps without a boundary violation:** Missing optional hardening that does not cross a stated security boundary (for example: login rate limiting, local multi-user OS permissions or umask on the data directory, optional HTTP response headers, or redaction of inline secrets in local process logs). These are welcome as regular GitHub issues or pull requests rather than security advisories.
- **Upstream vulnerabilities in third-party binaries or dependencies:** Vulnerabilities residing solely in `restic`, `rustic`, `rclone`, or third-party Go/npm dependencies without a Backrest-specific exploit path should be reported upstream (or opened as a regular issue for a dependency update).

## Automated Scanning and AI-Assisted Reports

Automated scanning and AI-generated vulnerability reports create significant triage overhead for a volunteer-maintained project. To keep security triage sustainable:

- **Disclose tool usage:** Explicitly state whether the report was generated or assisted by an AI agent, LLM, or automated scanner.
- **Respect the threat model:** Confirm the finding is not covered by the [Out of Scope](#out-of-scope) section and applies to the latest release or `main`.
- **Provide a runnable reproduction:** Submit a minimal, self-contained proof of concept demonstrating a concrete violation of a documented security boundary.
- **Triage policy:** Static-only code traces, raw scanner dumps, speculative findings without a working reproduction, or reports that disregard the stated threat model may be closed with a brief notice and without detailed review.

## Advisory, CVE, and Credit Policy

- **Security Advisories and CVEs:** Reserved for verified **Medium or higher** severity vulnerabilities in **stable** features that violate a documented security boundary.
- **Open fixes:** Bugs in experimental features, low-severity issues, and defense-in-depth hardening improvements are fixed openly via standard pull requests and issues rather than Security Advisories or CVEs.
- **Credit and duplicates:** Credit in published advisories and release notes is given to the first reporter of a verified root cause (upon request). Duplicate reports of an already-reported or already-known root cause are closed as duplicates.
