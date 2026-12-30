# AGENTS.md

Guide for coding agents and developers working in the Backrest repository. For human-facing contribution policy (issues, PR expectations, AI disclosure), see [CONTRIBUTING.md](./CONTRIBUTING.md).

## 1. Repository Layout

Backrest is a self-hosted web-accessible backup orchestrator built on [restic](https://restic.net/) (with experimental [rustic](https://github.com/rustic-rs/rustic) support): a Go backend serving ConnectRPC/HTTP plus an embedded React/TypeScript SPA.

- `cmd/backrest/` — main binary and OS/tray platform entrypoints
- `cmd/docker-entrypoint/` — Docker container entrypoint helper
- `proto/` — protobuf definitions (`buf.yaml`, `buf.gen.yaml`, `v1/`, `v1sync/`, `types/`)
- `gen/go/` — **generated** Go protobuf & ConnectRPC code (**read-only**)
- `webui/gen/ts/` — **generated** TypeScript protobuf code (**read-only**)
- `internal/` — backend packages:
  - `api/` — HTTP/ConnectRPC handlers and `syncapi/` (experimental multihost sync)
  - `auth/` — authentication and session management
  - `config/` — config schema, `validate.go`, `external.go` (`--external-config`), and `migrations/`
  - `cryptoutil/`, `docker/`, `env/`, `eventemitter/`, `hook/`, `ioutil/`, `kvstore/`, `logstore/`, `metric/`, `oplog/`
  - `orchestrator/` — scheduler, `repo/`, and `tasks/`
  - `platformutil/`, `protoutil/`, `queue/`, `resticinstaller/`, `rusticinstaller/`, `secret/`, `testutil/`
- `pkg/restic/`, `pkg/rustic/` — backup engine CLI wrappers
- `webui/` — React 19, TypeScript, Vite 8, Chakra UI v3, ConnectRPC, Paraglide i18n, Vitest, Playwright E2E (`webui/e2e/`)
- `test/e2e/` — backend end-to-end tests
- `docs/` — VitePress documentation site
- `nix/` — Nix package (`package.nix`), NixOS module (`module.nix`), release pins (`sources.json`), and module/VM checks (`tests/`)
- `build/` — packaging/installer assets (including Windows Inno Setup and CI container images in `build/ci/`)
- `scripts/` — release, restic update, installer test suite (`test_install.sh`), and local dev helpers (`scripts/testing/`)

## 2. Development Environment Setup

### Nix (Primary, Recommended)

All build dependencies are defined in `flake.nix` and wired into `.envrc` (`use flake`):

- `nix develop` (or `direnv allow` with direnv installed): provides Go 1.27, `gotestsum`, Node.js 24, pnpm 11, `protobuf`, `buf`, `protoc-gen-go`, `protoc-gen-go-grpc`, `protoc-gen-connect-go`, `protoc-gen-es`, `goreleaser`, `restic`, `rustic`, `rclone`, `jq`, and `gnumake`.
- `nix develop .#proto`: minimal shell (no C compiler) with only the protobuf/`buf` compilers and plugins (used by CI's `Test` workflow (`verify-protos`) to verify generated files match `proto/` and `flake.lock`).
- `nix develop .#e2e`: opt-in shell that adds nixpkgs `playwright-driver.browsers` (setting `PLAYWRIGHT_BROWSERS_PATH` and `PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS=true`), `act`, and `docker`. Use this shell when running Playwright E2E tests on NixOS (stock downloaded browsers do not run on NixOS).

### Dev Container (No Local Nix Required)

If you don't have Nix installed locally (e.g., Windows, GitHub Codespaces, or VS Code Dev Containers), `.devcontainer/devcontainer.json` provides a minimal Ubuntu container with Nix flakes and `direnv`/`nix-direnv` preinstalled—no custom Dockerfile required.

Contributors and coding agents should use either `nix develop` directly or the dev container, **especially when updating `proto/`**. Inside the dev container (and from non-interactive `devcontainer exec`, which does not source shell `direnv` hooks), run:

```sh
nix develop .#proto --command sh -c 'cd proto && buf generate'
```

### Manual Setup (Non-Nix)

- Go 1.27+
- Node.js 24.x and pnpm 9+ (note: CI uses pnpm 9; Nix uses pnpm 11 — both support the v9 lockfile)
- `restic` (for local runs/tests)
- Optional, to edit protobuf definitions: `protobuf-compiler`, `buf`, `protoc-gen-go`, `protoc-gen-go-grpc`, `protoc-gen-connect-go`, and `@bufbuild/protoc-gen-es`

## 3. Installing Dependencies & Code Generation

```sh
# Frontend dependencies
cd webui && pnpm install --frozen-lockfile

# Docs dependencies (only needed for docs changes)
cd docs && pnpm install --frozen-lockfile
```

Note: `webui/pnpm-workspace.yaml` and `docs/pnpm-workspace.yaml` declare `packages: ["."]` and `allowBuilds` so `pnpm install --frozen-lockfile` succeeds under both pnpm 11 (Nix) and pnpm 9.

```sh
# Regenerate protobuf bindings (runs with clean: true into gen/go and webui/gen/ts)
cd proto && buf generate
```

CI's `Test` workflow (`verify-protos`) verifies that `gen/go/` and `webui/gen/ts/` match `nix develop .#proto --command sh -c 'cd proto && buf generate'`. Prefer running code generation via `nix develop .#proto` (or `nix develop`) directly or inside the dev container so your compiler and plugin versions match CI.

Never hand-edit generated files in `gen/go/`, `webui/gen/ts/`, or `webui/src/paraglide/`. If you need helper methods or extended types, add wrappers in `internal/` or `webui/src/lib/` / `webui/src/api/`.

## 4. Building, Running & Testing

### Critical Gotcha: Embedded WebUI for Go Builds/Tests

`webui/webuinix.go` embeds `webui/dist` (`//go:embed dist`), and `webui/webui_test.go` asserts `index.html.gz` exists. On a fresh clone or worktree, either build the WebUI (`cd webui && pnpm run build`) or create the same stub CI uses before running `go build ./...` or `go test ./...`:

```sh
mkdir -p webui/dist && gzip -c /dev/null > webui/dist/index.html.gz
```

### Go Backend

```sh
go build ./...
go test -race ./...                              # full suite
go test -race ./internal/orchestrator/...        # targeted package
```

- Build tags: `-tags tray`, `-tags no_auto_install`, `-tags sqlite3_flock`.
- Maintain `CGO_ENABLED=0` compatibility (SQLite uses WASM via `ncruces/go-sqlite3`).
- `internal/docker/integration_test.go` skips automatically when a Docker daemon or test image is unavailable.

### WebUI

```sh
cd webui
pnpm test             # runs compile-i18n (Paraglide), then vitest run
pnpm run check        # TypeScript typecheck (tsc --noEmit)
pnpm run build        # Unix production build -> webui/dist/
pnpm run build-windows # Windows production build -> webui/dist-windows/
pnpm run format       # Prettier formatting
pnpm start            # Vite dev server (proxies backend at http://localhost:9898)
```

### Local Full-Stack Dev Runners

- `./scripts/testing/run-named.sh <name> [backend-port] [vite-port]` — runs an isolated instance under `/tmp/backrest-<name>/` with both the Go backend and Vite dev server. Run multiple names side-by-side when developing/testing multihost sync.
- `./scripts/testing/run-fresh.sh` — runs a throwaway Go backend with a temporary directory cleaned up on exit.

### Internationalization (Paraglide)

- Never hardcode user-facing strings in the WebUI. Import `m` from `@/paraglide/messages` (e.g., `m.welcome_message()`).
- Add new keys to **`webui/messages/en.json` only**, then compile:
  ```sh
  cd webui && pnpm run compile-i18n
  ```
- Do **not** run `pnpm run translate` or `pnpm run translate-reprocess` — those invoke `scripts/translate-gemini.ts`, which requires a Gemini API key and machine-translates all locales.
- Never hand-edit `webui/src/paraglide/`.

### Playwright E2E Tests

On NixOS, enter the opt-in E2E shell first (`nix develop .#e2e`). Then:

```sh
cd webui
pnpm run e2e                                                 # full suite (headless)
pnpm exec playwright test e2e/specs/<name>.spec.ts --project=chromium
```

- Env knobs: `E2E_SKIP_WEBUI_BUILD=1`, `E2E_BACKREST_BIN=<path>`, `BACKREST_RESTIC_COMMAND=<path>`.
- Read [webui/e2e/README.md](./webui/e2e/README.md) before writing or updating specs (covers harness fixtures, `gotoFresh` for HashRouter reloads, `data-testid` inventory, and asserting persistent state instead of transient toasts).
- Keep `@playwright/test` in `webui/package.json` pinned to nixpkgs `playwright-driver.version` so NixOS E2E runs stay compatible.

### Docs, Install Script & Nix Checks

```sh
# VitePress docs build (note: docs/**/*.png uses Git LFS per .gitattributes)
cd docs && pnpm run docs:build

# Offline Linux sandbox test suite for install.sh / uninstall.sh
./scripts/test_install.sh

# Nix package, NixOS module, and VM checks (Linux)
nix flake check
```

## 5. Codebase Conventions & Invariants

### WebUI Architecture & Naming

Follow the feature-based structure under `webui/src/`:

```text
webui/src/
├── api/          # Domain-specific ConnectRPC/API wrappers
├── app/          # App.tsx, main.tsx, provider.tsx
├── components/   # Shared components: ui/, layout/, common/
├── features/     # auth/, containers/, dashboard/, operations/, plans/, repositories/, settings/
├── lib/          # Stateless utilities (cronUtil, formatting, browserUtil)
├── paraglide/    # Generated i18n output (read-only)
├── state/        # Global state stores
└── test/         # Shared test helpers/setup
```

| File Type | Convention | Example |
| --- | --- | --- |
| React components | `PascalCase` | `RunCommandModal.tsx` |
| Hooks / utils / state | `camelCase` | `useAuth.ts`, `cronUtil.ts`, `peerStates.ts` |
| Feature folders | `kebab-case` | `repo-management/` |
| Unit tests | Match target | `cronUtil.test.ts` |
| Go files | `snake_case` | `webui_test.go` |

- Treat abbreviations as words (`apiClient.ts`, not `APIClient.ts`).
- `src/components/ui/` may keep kebab-case filenames when generated by a CLI tool; prefer `PascalCase` for custom components.
- Use functional React components and strict TypeScript (avoid `any`; type all props).
- Order imports: external packages → `@/` aliased imports → relative imports.
- Prefer descriptive names over noisy comments; comment **why**, not **what**.

### Backend Config & Security Invariants

- When changing the config schema (`proto/` or `internal/config/`), check:
  - Validation in `internal/config/validate.go`
  - Declarative read-only mode in `internal/config/external.go` (`--external-config`)
  - Migrations in `internal/config/migrations/` if existing configs need upgrading
  - Secret indirection and redaction in `internal/secret/`
- Respect the threat model in [SECURITY.md](./SECURITY.md): Backrest is a single-admin, self-hosted orchestrator (no multi-tenancy/RBAC; authenticated access is equivalent to OS-user shell access).
- **Multihost sync** and **rustic** are experimental features.

## 6. PR & Commit Conventions

- **Conventional Commit PR titles:** Squash merges feed directly into `release-please`. Use prefixes like `feat:`, `fix:`, `docs:`, `style:`, `refactor:`, `perf:`, `test:`, `build:`, `ci:`, `chore:`, or `revert:` (optional `(scope)` and `!`), e.g. `fix(webui): prevent crash on empty repo list`.
- **Focused diffs:** Keep changes tightly scoped to the task; avoid unrelated refactors or reformatting untouched files.
- **Honest verification:** Run the relevant checks above before opening a PR and report accurately what passed, failed, or was skipped.
