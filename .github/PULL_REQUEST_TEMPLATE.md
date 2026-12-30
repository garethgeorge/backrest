## Summary

<!-- Briefly describe what this PR changes and why. -->

<!-- Link related issue(s), e.g. `Fixes #123` or `Refs #123`. Small fixes, docs, and translations don't require a prior issue; please discuss major features or architectural changes in an issue or Discussion first. -->

## Testing & Verification

<!-- List the commands you ran (Go tests, WebUI tests/typecheck, Playwright E2E, manual testing) and their results. Include screenshots or recordings for WebUI changes. -->

## AI / Tooling Disclosure

<!-- AI-assisted PRs are welcome! If an AI agent or LLM assisted with this PR, please mention which tool you used and confirm you reviewed the diff and tested the changes yourself. -->

## Checklist

- [ ] PR title follows Conventional Commits (`feat:`, `fix:`, `docs:`, `chore:`, `refactor:`, `test:`, `ci:`)
- [ ] Relevant tests/checks pass locally (see `AGENTS.md`)
- [ ] Generated files (`gen/`, `webui/gen/`, `webui/src/paraglide/`) were not hand-edited
- [ ] New user-facing UI strings were added to `webui/messages/en.json` and compiled with `pnpm run compile-i18n`
