# Project journal (coordinator only)

Project-level events: PR lifecycle of the integration branch, planning, releases. Sessions working on an issue write to their own issue file instead.

## Log

- 2026-11-28: PR #88 opened with the base implementation (daemon, CLI, agent, hub, dashboard, alerts, Telegram, Docker and Caddy files, docs). Race tests pass, Linux cross-build passes. Manual end-to-end run on macOS verified hub, agent, dashboard, live logs, issues, alert firing, remote restart. Not run on Linux, Docker or real Telegram.
- 2026-11-28: issues #89 to #106 created from the open items in `pm2go-status.md`, each with context, design, files, acceptance criteria and tests so sessions do not need to re-read the code.
- 2026-11-28: shared docs restructured so parallel PRs cannot conflict: static work log, one file per issue under `pm2go-work/`, no appends to shared lists.
- 2026-11-29: PRs #107 to #112 merged into the integration branch; sub-branches, worktrees and sessions cleaned up; code graph and knowledge graph added under `docs/knowledge-base/graph/`; assessment in `pm2go-assessment.md`.
- 2026-11-29: review fixes on the integration branch: `ready_timeout` exits count toward restart-loop alerts, `Registry.OnLogs` takes the registry lock once per batch, agent keeps a bounded event backlog while offline and replays it after hello (hello is now always the first message). Review items on `hub/auth.go` (bounded login-failure map, `trustProxy` out of a global, logout cookie attributes) were handed to the #102 session.
- 2026-11-29: `daemon` compiles on Windows again (`sys_windows.go`, `sampler_windows.go` dev stubs; no process groups, no usage numbers) and CI vets windows and darwin. Review items for files owned by in-flight sessions were forwarded: cfg/env races and log rotation race to #99, auth.go items and logsWS write deadline to #102.
- 2026-11-29: PRs #113 to #117 merged into the integration branch (YAML, monit, deploy, accounts, daemon restart). Next wave: #96, #100, #101, #103 (hub features), then #104 and #105. Migration versions are reserved by merge order: #96 = 3, #100 = 4, #101 = 5, #103 = 6, #104 = 7, #105 = 8; merge in that order.
- 2026-11-29: added `.github/workflows/pm2go-close-issues.yml`: issues named with `Closes #N` in a PR body are closed when the PR merges into `feat/pm2go-process-manager` (GitHub only does it for the default branch). Merged PRs #107 to #117 had their issues closed by hand.
- 2026-11-29: PRs #118 to #121 merged (deployment tracking, alert channels, log search, Go SDK). Sessions, worktrees, local and remote branches, GitHub Actions caches of merged PRs and the local Go caches were cleaned. Next: #104 tracing (migration 7) and #105 profiling (migration 8), both on the SDK socket; #106 stays with a person.
- 2026-11-29: issue #122 (over-the-air updates) created and started in parallel with #104 and #105; it uses migration version 9 and merges last. Release pipeline reuse: `utility/updater` and `utility/deploy`.
- 2026-11-29: PRs #123 (profiling) and #124 (tracing) merged; their sessions, worktrees, branches and caches cleaned. Open: #122 OTA (PR #125, conflicts and CI being fixed by its session) and #106 (real infrastructure, needs a person). Integration PR #88 waits for #125.
