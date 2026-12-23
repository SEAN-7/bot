# Project instructions

Read [the spec](bot/docs/spec.md) and [the philosophy](bot/docs/philosophy.md) before
making design or implementation changes. Keep the harness small: if the agent
could build something as a script, it does not belong in the harness.

The harness lives in `bot/`, the Go module root; the website lives in
`website/`, a separate Go module that builds the site from the docs. Paths
below are relative to `bot/`, and Go commands run there (and in `website/`
when changing the site).

## Workflow

- Go standard library only in the harness; the website also uses SQLite and a
  markdown renderer. Tests run here, not on GitHub: `sh test.sh` at the
  repository root runs all of them, the root privilege tests and the
  reproducible release check included. `sh test.sh origin/main` runs only those
  that the commits since can affect.
- Commit completed changes to `main` and push it directly; no pull requests.
  A push to `main` runs the affected tests first and stops if one fails
  (`.githooks/pre-push`; a new clone needs `git config core.hooksPath
  .githooks`). It is public and goes live on the hosted gateway and website in
  under a minute, with nothing else checking it, so never skip the hook and
  never commit secrets or business figures. See that it deployed (`journalctl
  -u bot-cloud-deploy`). Verify the working tree is clean and local `main`
  matches its remote before reporting completion.
- Old and new gateway run side by side during a deploy, and open pages keep
  their old script. `../website/cloud/README.md` (Automatic deploys) says what
  that asks of a change to the database, locks or requests.
- `bot-cloud-deploy.timer` on the VM deploys the gateway and
  https://bot.seanstevens.work (`website/cloud/README.md`), and the `pages`
  workflow deploys GitHub Pages. Neither touches the harness or its agents,
  which change only with a release.
- Report lines added, removed and remaining for each change. Include
  production Go lines separately to track harness size.
- Record agent-facing changes in `internal/notes/notes.md` under the release's
  version (facts, not instructions). Agents can read the notes at
  `~/source/bot/internal/notes/notes.md`.
- Docs, one home per subject: `../README.md` is the quick start and index;
  `docs/install.md`, `docs/guide.md` and `docs/security.md` are for the
  human who runs it; `docs/manual.md` is for agents; `docs/spec.md` holds
  the implementation details. Agents can read them all in the shared release
  checkout. Keep the README's "Talk to it" heading: installers link to it.
- Plans in `docs/plans/` are history. Don't update them for later changes.
- Releases: run `scripts/release.sh X.Y.Z` and push the updated `install.sh`
  to `main`, then tag that commit `vX.Y.Z` and push the tag.
  The release workflow runs `test.sh`, rebuilds and refuses to publish if any checksum differs.
- Deploy the harness to the VM (SSH host `bot`) by running the release's `install.sh`
  there; on an existing installation it upgrades in place and keeps the
  agents' files, journals and credentials. An installation older than 0.4.1
  upgrades with the v0.4.1 `install.sh` first. All pre-0.9.0 installations
  must complete the v0.9.0 user and inbox migration before upgrading further.
- Verify service health after deploying (`systemctl is-active agent`,
  `journalctl -u agent`) with read-only checks.
- Keep the cached prompt prefix stable: the system prompt, the `sh` tool
  definition and how plugins build requests. Changing any of them rebuilds
  every agent's prompt cache once; change them rarely and deliberately.
- Never send synthetic messages, test prompts or diagnostic instructions to
  the live agent. Messages labelled as the owner's must come from the human.
  Run tests in temporary roots; the VM has no Go, so cross-compile test
  binaries (`GOOS=linux go test -c`) and set `REPLAY_BIN` when running them
  there, using a throwaway user and directory.
