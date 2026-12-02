# Next working session plan (waves A to E done; nothing left for sessions except the items below)

Plan so work can start the moment the limit resets, with nothing to decide first. Read [orchestration-playbook.md](orchestration-playbook.md) for the rules every worker prompt must carry. Report of the project so far: [pm2go-project-report.md](pm2go-project-report.md).

## Progress

- Wave A merged 2026-11-30: #145, #131, #170, #171, #168.
- Wave B merged 2026-11-30: #136, #134, #164, #162, #163.
- Wave C merged 2026-11-30: #135, #137, #165, #169, #167 (PRs #190, #191, #188, #189, #187). Prompts used: [pm2go-wave-c.md](pm2go-wave-c.md).
- Wave D merged 2026-12-01: #175 Help link (PR #200), #166 soak, chaos and fuzz (PR #202), #199 Linux Docker verification (PR #203).
- Wave E merged 2026-12-01: #195 add-server install command (PR #207), #196 config export and import (PR #208), #197 log-text alert rules (PR #205), #198 public status page (PR #206), #143 OpenAPI spec, Postman collection and route check (PR #210). Also merged: three review fixes (Telegram bot lock, install.sh release lookup, portable CLI tests) in PR #209.
- Open for sessions: #211 flaky `TestEndToEnd` restart check. Deferred: #201 backup upload to the owner's file server through a file queue (until pm2go is on `main` and the file server contract exists). For the owner: #106 manual verification, review and merge of PR #88.
- Migrations used so far: 1 to 4, 6 to 10, 14 (backup runs), 15 (secret key check). Wave C used 11 (#135), 13 (#137), 16 (#165); 17 spare. #136 and #164 used none.

## Pre-flight (5 minutes, coordinator)

1. `git fetch --prune`; `git worktree list`; `gh pr list --state open` (expect only #88).
2. `docs/knowledge-base/pm2go-work/board.sh` and issue #146: nothing marked open that is merged.
3. Confirm CI is green on the integration branch head.
4. Check usage limits before starting more than four sessions at once.

## Wave A (start first, low conflict: different areas)

| Issue | Area | Why now |
|-------|------|---------|
| #145 | CLI validate-first | CLI only |
| #131 | cgroup v2 limits | daemon only; files `daemon/cgroup_linux.go` and new tests |
| #170 | flaky test and timing audit | tests only; removes CI noise for everyone |
| #171 | CI pins, Windows blocking, aggregate | workflows only |
| #168 | runbook and operator guide | docs only |

## Wave B (hub backend and UI; one migration each, no overlap)

| Issue | Migration | Notes |
|-------|-----------|-------|
| #136 alert ack, runbook links, flapping | 12 | hub alerts and alert pages |
| #134 Prometheus metrics | none | new `hub/metrics*.go` and daemon endpoint |
| #164 protocol version | none | small; touches `common/proto.go` |
| #162 rate limits, CSRF, headers | none | `hub/server.go` wiring; start after #134 merges or keep wiring additive |
| #163 secrets at rest | 15 | start after #135 and #136 settings changes merge if they touch settings |

## Wave C (after waves A and B merge)

#135 SSO (migration 11), #137 dashboard UX (migration 13), #165 more metrics (migration 16), #169 Telegram buttons (needs #136), #167 packages and install script, #166 soak, chaos and fuzz, then #143 OpenAPI last because it must describe the final routes.

## Not for sessions

#106 manual verification on real infrastructure (owner). Review and merge of PR #88 (owner). Second backup bucket and age encryption (needs a dependency decision).

## Conflict map

- Hot files: `hub/api.go`, `hub/server.go`, `hub/migrations.go`, `common/types.go`, `common/proto.go`, `agent/agent.go`, `cli/commands.go`, `daemon/proc.go`, `hub/ui/index.html`. Additive edits only, new code in new files.
- Reserved migration versions: 11 #135, 12 #136, 13 #137, 14 used (backup runs), 15 #163, 16 #165, 17 spare.
- Do not start two sessions that both change hub settings storage, both change `daemon/proc.go`, or both add routes at the same time as #143.
- Merge one PR at a time; after each merge the others merge the integration branch into theirs.

## Worker prompt template

Use `orchestration-playbook.md` section "Worker prompt checklist". Fill:

- issue number and `gh issue view N`
- branch `feat/<topic>`, PR base `feat/pm2go-process-manager`, title `feat(pm2go): <what>`, body `Closes #N`
- files the session owns and files other running sessions own (from the wave table)
- first line: invoke the `caveman:caveman` skill (level full); commits, PR text and docs stay normal prose
- reminders: both CI workflows green incl. `ci-ok`, no AI mention, no co-author trailer, `go.mod` untouched, clean up processes

## After merges (coordinator)

Merge each PR when green, then: delete remote and local branches, `git worktree remove` and `prune`, delete Actions caches of closed PR refs with `timeout` (the API sometimes stalls), archive the session, tick issue #146, regenerate the graph (`go run docs/knowledge-base/graph/gen.go`), update `pm2go-status.md` and `pm2go-project-report.md`.
