# Contributing to Backrest

Thanks for your interest in contributing to Backrest! Both human and AI-assisted contributions are welcome.

If you use AI tools or coding agents, please disclose the tool you used in the PR description, review every line of the diff yourself, and run the relevant verification steps before submitting.

## Where to Go

- **Bug reports & feature requests:** Open a [GitHub Issue](https://github.com/garethgeorge/backrest/issues/new/choose) using the provided forms.
- **Setup, Docker, restic/rclone, or usage questions:** Ask in [GitHub Discussions → Q&A](https://github.com/garethgeorge/backrest/discussions/categories/q-a).
- **Early feature brainstorming:** Start a thread in [GitHub Discussions → Ideas](https://github.com/garethgeorge/backrest/discussions/categories/ideas).
- **Security vulnerabilities:** Do **not** open a public issue. Use [GitHub Private Vulnerability Reporting](https://github.com/garethgeorge/backrest/security/advisories/new) as described in [SECURITY.md](./SECURITY.md).

## Before Opening a PR

- Small bug fixes, documentation improvements, and translation fixes can be submitted directly as PRs.
- For larger features, new subsystems, or architectural changes, please open an issue or Discussion first so we can align on design and scope.

## Pull Request Conventions

- **Conventional Commit titles:** Backrest uses squash merges and [release-please](https://github.com/googleapis/release-please), so PR titles become `main`-branch commits. Use prefixes like `feat:`, `fix:`, `docs:`, `chore:`, `refactor:`, `test:`, or `ci:` (with optional scope, e.g. `fix(webui): ...`).
- **Focused diffs:** Keep changes scoped to one logical change and avoid unrelated reformatting.
- **Tests:** Add or update tests for behavior changes and report what you ran in the PR description.
- **Generated files:** Never hand-edit `gen/`, `webui/gen/`, or `webui/src/paraglide/` — regenerate them with the documented commands.

## Development Setup & Commands

See [AGENTS.md](./AGENTS.md) for the single source of truth on repository layout, Nix and manual setup, dependency installation, protobuf generation, Go/WebUI/i18n commands, and conventions. For Playwright end-to-end test conventions, see [webui/e2e/README.md](./webui/e2e/README.md).
