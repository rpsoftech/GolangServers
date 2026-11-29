# #144: CI hygiene: change detector, aggregate check, govulncheck, actionlint, PR template, grouped Dependabot, lessons page

Status: done
Branch: ci/hygiene
PR: https://github.com/rpsoftech/GolangServers/pull/151
Issue: https://github.com/rpsoftech/GolangServers/issues/144
Size: M-L | Lane: ci | Needs first: none
Hot files: `.github/workflows/*`, `.github/dependabot.yml`

> The session working on #144 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: demo, docs-only change skips heavy jobs, `ci-ok` and `pm2go-ok` green: https://github.com/rpsoftech/GolangServers/actions/runs/46312260787 (CI) and https://github.com/rpsoftech/GolangServers/actions/runs/46312260678 (pm2go).
- 2026-11-30: demo, deliberate failing test turns `ci-ok` red: https://github.com/rpsoftech/GolangServers/actions/runs/46312267753. Test branches deleted.
- 2026-11-30: govulncheck found 44 standard library vulnerabilities with the `go 1.26.0` floor (all fixed in later 1.26 patches) and `GO-2026-6278` in gorilla/websocket (fix only on an unreleased commit). The job uses the latest 1.26 patch; the websocket finding is allow-listed until 2027-02. Follow-up for the owner: raise the Go floor in `go.mod`, `release.yml` and `builder.yml` (releases every component).
- 2026-11-30: not verified locally: actionlint, shellcheck, govulncheck, compose validation (not installed here); verified by CI. Dependabot config is validated by GitHub when pushed.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Engineering practices: change detector, aggregate check, govulncheck/actionlint/compose, grouped Dependabot, PR template, lessons page, dependency PR rule: done (see `engineering-practices.md`).
- Owner action: require `ci-ok` and `pm2go-ok` in branch protection of `main`.
