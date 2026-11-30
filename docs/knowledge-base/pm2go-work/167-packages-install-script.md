# #167: deb and rpm packages, install script, release notes

Status: done
Branch: feat/packages-install-script
PR: https://github.com/rpsoftech/GolangServers/pull/187
Issue: https://github.com/rpsoftech/GolangServers/issues/167
Size: M | Lane: tooling | Needs first: none
Hot files: new workflow file preferred

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: nfpm installed with `go install ...@v2.46.3` outside the module. Why: no go.mod change. Details in `pm2go-packaging.md`.
- 2026-11-30: release job of `pm2go.yml` got a small additive step and generated notes. Why: packages ship with the binaries; no tag pushed by a session.

## Log

- 2026-11-30: scripts, tests, workflow and doc done; PR 187, all checks green.

## Handoff

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
