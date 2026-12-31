<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./webui/assets/logo.svg" width="400px">
    <source media="(prefers-color-scheme: light)" srcset="./webui/assets/logo-black.svg" width="400px">
    <img src="./webui/assets/logo.svg" width="400px">
  </picture>
</p>

<p align="center">
  <img src="https://github.com/garethgeorge/backrest/actions/workflows/test.yml/badge.svg" />
  <img src="https://img.shields.io/github/downloads/garethgeorge/backrest/total" />
  <img src="https://img.shields.io/docker/pulls/garethgeorge/backrest" />
</p>

---

**Overview**

Backrest is a web-accessible backup solution built on top of [restic](https://restic.net/). Backrest provides a WebUI which wraps the restic CLI and makes it easy to create repos, browse snapshots, and restore files. Additionally, Backrest can run in the background and take an opinionated approach to scheduling snapshots and orchestrating repo health operations.

By building on restic, Backrest leverages its mature, fast, reliable, and secure backup capabilities while adding an intuitive interface.

Built with Go, Backrest is distributed as a standalone, lightweight binary with restic as its sole dependency. It can securely create new repositories or manage existing ones. Once storage is configured, the WebUI handles most operations, while still allowing direct access to the powerful [restic CLI](https://restic.readthedocs.io/en/latest/manual_rest.html) for advanced operations when needed.

## Key Features

- **Web Interface**: Access locally or remotely (perfect for NAS deployments)
- **Multi-Platform Support**: 
  - Linux
  - macOS
  - Windows
  - FreeBSD
  - [Docker](https://hub.docker.com/r/garethgeorge/backrest)
- **Backup Management**:
  - Import existing restic repositories
  - Cron-scheduled backups and maintenance (e.g. prune, check, forget, etc)
  - Browse and restore files from snapshots
  - Configurable notifications (Discord, Slack, Shoutrrr, Gotify, Healthchecks)
  - Pre/post backup command hooks to execute shell scripts
- **Storage Options**:
  - Compatible with rclone remotes
  - Supports all restic storage backends (S3, B2, Azure, GCS, local, SFTP, and [all rclone remotes](https://rclone.org/))

## Preview

<p align="center">
   <img src="https://f000.backblazeb2.com/file/gshare/screenshots/backrest-1.11.1-dashboard.png" width="80%" />
   <img src="https://f000.backblazeb2.com/file/gshare/screenshots/backrest-1.11.1-browse-snapshot.png" width="80%" />
   <img src="https://f000.backblazeb2.com/file/gshare/screenshots/backrest-1.11.1-add-plan.png" width="80%" />
</p>

---

# User Guide

[See the Backrest docs](https://garethgeorge.github.io/backrest/introduction/getting-started).

---

# Installation

Backrest is packaged as a single executable. It runs directly on Linux, macOS, and Windows. [restic](https://github.com/restic/restic) is downloaded automatically on first run.

Once installed, access Backrest at `http://localhost:9898` (default port). First-time setup will prompt for username and password creation.

> [!NOTE]
> To change the default port, set the `BACKREST_PORT` environment variable (e.g., `BACKREST_PORT=0.0.0.0:9898` to listen on all interfaces). The install script accepts `--allow-remote-access` as a shortcut for this.
>
> Backrest will use your system's installed version of restic if it's available and compatible. If not, Backrest will download and install a suitable version in its data directory, keeping it updated. To use a specific restic binary, set the `BACKREST_RESTIC_COMMAND` environment variable to the desired path.

## Linux & macOS (Recommended)

The install script downloads the latest release, drops the binary into `/usr/local/bin`, and sets up the appropriate auto-start integration (systemd or OpenRC on Linux; launchd on macOS):

```sh
curl -fsSL https://raw.githubusercontent.com/garethgeorge/backrest/main/install.sh | bash
```

Flags go after `--`:

```sh
# Bind to all interfaces (default: 127.0.0.1:9898)
curl -fsSL https://raw.githubusercontent.com/garethgeorge/backrest/main/install.sh | bash -s -- --allow-remote-access

# Install the binary into a custom directory (or set BACKREST_BIN_DIR)
curl -fsSL https://raw.githubusercontent.com/garethgeorge/backrest/main/install.sh | bash -s -- --bin-dir "$HOME/.local/bin"

# Install a specific release or beta prerelease tag (or set BACKREST_VERSION)
curl -fsSL https://raw.githubusercontent.com/garethgeorge/backrest/main/install.sh | bash -s -- --version v1.15.0-beta.1

# Uninstall (removes service, autostart entry, and installed binary)
curl -fsSL https://raw.githubusercontent.com/garethgeorge/backrest/main/install.sh | bash -s -- --uninstall
```

The service runs as your user by default (so config and data live under your `$HOME`). To install as `root` instead, pass `--root`. After install, access Backrest at `http://localhost:9898`.

> [!TIP]
> Review [install.sh](./install.sh) before piping it into a shell. You can also clone the repo and run `./install.sh` locally; it accepts the same flags.

### macOS / Linux — Homebrew (alternative)

[Homebrew tap](https://github.com/garethgeorge/homebrew-backrest-tap):

```sh
brew install --cask garethgeorge/backrest-tap/backrest
backrest
```

> [!NOTE]
> The Homebrew cask installs the standalone `backrest` CLI binary only — Homebrew casks do not support `brew services`. If you want Backrest managed as a background service (LaunchAgent on macOS or systemd/OpenRC on Linux), **use [install.sh](#linux--macos-recommended) instead** (don't install both, as `install.sh` downloads its own binary into `/usr/local/bin`). On macOS, you can also download the signed `Backrest.app` bundle (with menu bar tray) from [GitHub Releases](https://github.com/garethgeorge/backrest/releases).
>
> On macOS, you may need to grant Full Disk Access to Backrest. Go to `System Settings > Privacy & Security > Full Disk Access` and add the `backrest` binary (e.g. `$(which backrest)`).

### Arch Linux (AUR)

[Backrest on AUR](https://aur.archlinux.org/packages/backrest) is third-party (not maintained by the Backrest project) and tweaks the systemd unit; see the [AUR service file](https://aur.archlinux.org/cgit/aur.git/tree/backrest@.service?h=backrest) for details.

```sh
paru -Sy backrest  # or: yay -Sy backrest
sudo systemctl enable --now backrest@$USER.service
```

### Nix / NixOS

Backrest is packaged in nixpkgs (`pkgs.backrest`) and via this repository's flake (pinned to tagged releases via `nix/sources.json`):

```sh
nix run nixpkgs#backrest                  # from nixpkgs
nix run github:garethgeorge/backrest      # latest stable release
nix run github:garethgeorge/backrest#backrest-beta  # latest beta release (when available)
```

For declarative NixOS deployments using `--external-config` and systemd `LoadCredential`, import `nixosModules.default` from this flake and configure `services.backrest`. See the [Declarative External Configuration cookbook](./docs/src/cookbooks/declarative-config.md) for a full example.

## Docker

Image: `ghcr.io/garethgeorge/backrest` (also on [Docker Hub](https://hub.docker.com/r/garethgeorge/backrest)).
- Includes rclone and common Unix utilities
- For a minimal image, use `ghcr.io/garethgeorge/backrest:scratch`
- For prerelease/beta testing, use `:beta`, `:beta-scratch`, `:beta-flock`, or a pinned prerelease tag (e.g. `:v1.15.0-beta.1`)

### Docker Compose

```yaml
services:
  backrest:
    image: ghcr.io/garethgeorge/backrest:latest
    container_name: backrest
    hostname: backrest
    volumes:
      - ./backrest/data:/data
      - ./backrest/config:/config
      - ./backrest/cache:/cache
      - ./backrest/tmp:/tmp
      - ./backrest/rclone:/root/.config/rclone # Mount for rclone config (needed when using rclone remotes)
      - /path/to/backup/data:/userdata  # Mount local paths to backup
      - /path/to/local/repos:/repos     # Mount local repos (optional for remote storage)
    environment:
      - BACKREST_DATA=/data
      - BACKREST_CONFIG=/config/config.json
      - XDG_CACHE_HOME=/cache
      - TMPDIR=/tmp
      - TZ=America/Los_Angeles
    ports:
      - "9898:9898"
    restart: unless-stopped
    # Optional security settings for Docker Compose v3.8+ (recommended)
    cap_drop:
      - ALL
    cap_add:
      # Replace with 'CAP_DAC_OVERRIDE' if you need to write to local repos from this instance
      - CAP_DAC_READ_SEARCH
    security_opt:
      - no-new-privileges:true
    # Resource constraints (optional)
    deploy:
      resources:
        limits:
          cpus: '0.15'
          memory: 250M
        reservations:
          cpus: '0.001'
          memory: 15M
```

### Docker security

By default, Backrest runs as the root user inside the container, which is desired for most "backup" use cases but gives way more privileges to the process than needed for the intended functions, increasing the attack surface to the maximum possible (i.e. grant all [Linux capabilities](https://man7.org/linux/man-pages/man7/capabilities.7.html)). 

The `cap_drop` and `cap_add` sections strip the Backrest proccess of all  capabilities except for read-only access to any files and directories regardless of their ownership and permission settings. 

The `security_opt` section causes the `no_new_privs` flag to be set for the Backrest process, reducing the risk of privilege escalation attacks.

## Windows

Download the Windows installer for your architecture from the [releases page](https://github.com/garethgeorge/backrest/releases). The installer, named `Backrest-setup-[arch].exe`, places Backrest and a GUI tray application in `%localappdata%\Programs\Backrest\`. The tray application, set to start on login, monitors Backrest.

> [!TIP]
> To override the default port before installation, set a user environment variable named `BACKREST_PORT`. On Windows 10+, navigate to Settings > About > Advanced system settings > Environment Variables. Under "User variables", create a new variable `BACKREST_PORT` with the value `127.0.0.1:port` (e.g. `127.0.0.1:8080`). If changing post-installation, re-run the installer to update shortcuts with the new port.

---

# Configuration

## Environment Variables (Unix)

| Variable                  | Description                 | Default                                                                                                             |
| ------------------------- | --------------------------- | ------------------------------------------------------------------------------------------------------------------- |
| `BACKREST_PORT`           | Port to bind to             | 127.0.0.1:9898 (or 0.0.0.0:9898 for the docker images)                                                              |
| `BACKREST_CONFIG`         | Path to config file         | `$HOME/.config/backrest/config.json`<br>(or, if `$XDG_CONFIG_HOME` is set, `$XDG_CONFIG_HOME/backrest/config.json`) |
| `BACKREST_DATA`           | Path to the data directory  | `$HOME/.local/share/backrest`<br>(or, if `$XDG_DATA_HOME` is set, `$XDG_DATA_HOME/backrest`)                        |
| `BACKREST_RESTIC_COMMAND` | Path to restic binary       | Defaults to a Backrest managed version of restic at `$XDG_DATA_HOME/backrest/restic-x.x.x`                          |
| `BACKREST_ENABLE_RUSTIC`  | Experimental: enable rustic backup engine support | `false`                                                                                                      |
| `BACKREST_RUSTIC_COMMAND` | Path to rustic binary (implicitly enables rustic) | Defaults to a Backrest managed version of rustic at `$XDG_DATA_HOME/backrest/rustic` when enabled            |
| `BACKREST_READY_TIMEOUT`  | Timeout for the `/readyz` readiness check | `10s`                                                                                               |
| `BACKREST_AUTH_SESSION_DURATION` | How long a login to the web UI stays valid | `168h` (7 days)                                                                                    |
| `XDG_CACHE_HOME`          | Path to the cache directory |                                                                                                                     |

## Environment Variables (Windows)

| Variable                  | Description                 | Default                                                                                    |
| ------------------------- | --------------------------- | ------------------------------------------------------------------------------------------ |
| `BACKREST_PORT`           | Port to bind to             | 127.0.0.1:9898                                                                             |
| `BACKREST_CONFIG`         | Path to config file         | `%appdata%\backrest\config.json`                                                           |
| `BACKREST_DATA`           | Path to the data directory  | `%appdata%\backrest\data`                                                                  |
| `BACKREST_RESTIC_COMMAND` | Path to restic binary       | Defaults to a Backrest managed version of restic in `C:\Program Files\restic\restic-x.x.x` |
| `BACKREST_ENABLE_RUSTIC`  | Experimental: enable rustic backup engine support | `false`                                                            |
| `BACKREST_RUSTIC_COMMAND` | Path to rustic binary (implicitly enables rustic) | Defaults to a Backrest managed version of rustic in `$BACKREST_DATA\rustic.exe` when enabled |
| `BACKREST_READY_TIMEOUT`  | Timeout for the `/readyz` readiness check | `10s`                                                                  |
| `BACKREST_AUTH_SESSION_DURATION` | How long a login to the web UI stays valid | `168h` (7 days)                                                       |
| `XDG_CACHE_HOME`          | Path to the cache directory |                                                                                            |


# Development

## Contributing

Contributions are welcome! See [CONTRIBUTING.md](./CONTRIBUTING.md) for guidelines on issues, PRs, and AI-assisted contributions, and [AGENTS.md](./AGENTS.md) for development setup, build, protobuf generation, and testing commands.

Beyond the core codebase, contributions to [documentation](https://garethgeorge.github.io/backrest/introduction/getting-started), [cookbooks](https://garethgeorge.github.io/backrest/cookbooks/command-hook-examples), and testing are always welcome.

## Build Dependencies

All build dependencies are defined in [flake.nix](./flake.nix) and can be activated automatically using [Nix](https://nixos.org/) and [direnv](https://direnv.net/).

### Using Nix + direnv (Recommended)

1. Install [Nix](https://nixos.org/download/) and [direnv](https://direnv.net/docs/installation.html)
2. [Hook direnv into your shell](https://direnv.net/docs/hook.html) (e.g. `eval "$(direnv hook bash)"` in your `.bashrc`)
3. Clone the repo and `cd` into it
4. Run `direnv allow` to trust `.envrc` — or run `nix develop` directly — to get Go, Node.js, pnpm, protoc, buf, `protoc-gen-es`, restic, rclone, and more. For Playwright E2E tests (and `act`/`docker`), enter `nix develop .#e2e`.

### Using a Dev Container (No Local Nix)

If you don't have Nix installed locally, open the repo in VS Code Dev Containers or GitHub Codespaces using [`.devcontainer/devcontainer.json`](./.devcontainer/devcontainer.json) — it installs Nix with flakes and `direnv`/`nix-direnv` so you can use `flake.nix` directly (especially helpful when regenerating protobuf definitions). See [AGENTS.md](./AGENTS.md) for commands.

### Manual Setup

If you prefer not to use Nix, install the following manually:

- [Go](https://go.dev/) 1.27 or greater
- [Node.js](https://nodejs.org/en) 24.x and [pnpm](https://pnpm.io/) 9+
- [goreleaser](https://github.com/goreleaser/goreleaser) `go install github.com/goreleaser/goreleaser/v2@latest`

**(Optional) To edit protobuf definitions:**

```sh
apt install -y protobuf-compiler
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
go install github.com/bufbuild/buf/cmd/buf@latest
go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
go install connectrpc.com/connect/cmd/protoc-gen-connect-go@latest
npm install -g @bufbuild/protoc-gen-es
```

## Compiling

```sh
(cd webui && pnpm install --frozen-lockfile && pnpm run build)
(cd cmd/backrest && go build .)
```

See [AGENTS.md](./AGENTS.md) for testing, protobuf regeneration, local dev runners, and E2E instructions.

## Translations

Translations are stored in [./webui/messages](./webui/messages) and compiled with [Paraglide / inlang](https://inlang.com/).

Text is translated on a best-effort basis and is not guaranteed to be accurate. If you find any translations that are incorrect, please submit a pull request to fix them. See [AGENTS.md](./AGENTS.md) for how to add and compile new message keys.
