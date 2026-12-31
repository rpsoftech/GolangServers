# pm2go wave plan (waves A to E done, merged to `main`)

What is open now comes first; the wave tables after it are history. Read [orchestration-playbook.md](orchestration-playbook.md) for the rules every worker prompt must carry. Report of the project so far: [pm2go-project-report.md](pm2go-project-report.md).

## Open now (2026-12-31)

- #106: verification on real infrastructure. Needs the owner's platform for most of it.
- #220: two daemon tests that fail now and then under the race detector (`TestSharedSocketServedByManyPids`, `TestRestartAllStopsInReverseAndStartsInOrder`).
- #201: backup upload to the owner's file server. Deferred by the owner until two conditions hold: pm2go is on `main` (true since 2026-12-02) and the file server contract is ready (not confirmed). Do not start before the owner confirms the second.

## Later: state and the decision each needs

None of these has an issue of its own yet. State checked in the code on 2026-12-31.

| Item | What exists | What is missing | Decision needed |
|------|-------------|-----------------|-----------------|
| Browser end-to-end tests with accessibility checks | JS unit tests in `hub/uitest/` with stubbed browser globals; a Go end-to-end test without a browser; some `aria-*` attributes in the UI | any test in a real browser, any accessibility scan | which browser tool to add (Node and browsers in CI, no `go.mod` change), and whether the check blocks a merge |
| Second backup bucket, age encryption, incremental copy | scheduled local backups with run history and a stale warning; stored channel secrets are encrypted inside the archive | any copy off the hub host, encryption of the whole archive, incremental copy of `logs.db` and `profiles/` | bucket or the file server of #201 (its design covers offsite copies and encryption with AES-GCM). The dependency question is smaller than first noted: `filippo.io/age` and `minio-go` are already direct requirements in `go.mod`, used by `servers/jwelly/mysql-backup-exe` |
| Session idle timeout and absolute cap | absolute cap: a session ends 7 days after login (`sessionTTL` in `hub/auth.go`, checked on the server); logout, password change and disabling a user end sessions | idle timeout: there is no last-seen time per session. The cap is a constant, not a setting | the idle time, whether the 7 days stay, and whether both become settings (an idle timeout needs a migration; 17 is free) |
| Hub high availability, signed hub-to-agent commands | one hub with one SQLite writer; agents reconnect and replay buffered events; commands are protected only by the agent's own connection (agent key, plus TLS when it is used) | standby hub, signature on commands | whether a second hub is worth moving off SQLite, or restore from backup is enough; for signing, where the key lives and how agents learn it |

## Progress

- Wave A merged 2026-11-30: #145, #131, #170, #171, #168.
- Wave B merged 2026-11-30: #136, #134, #164, #162, #163.
- Wave C merged 2026-11-30: #135, #137, #165, #169, #167 (PRs #190, #191, #188, #189, #187). Prompts used: [pm2go-wave-c.md](pm2go-wave-c.md).
- Wave D merged 2026-12-01: #175 Help link (PR #200), #166 soak, chaos and fuzz (PR #202), #199 Linux Docker verification (PR #203).
- Wave E merged 2026-12-01: #195 add-server install command (PR #207), #196 config export and import (PR #208), #197 log-text alert rules (PR #205), #198 public status page (PR #206), #143 OpenAPI spec, Postman collection and route check (PR #210). Also merged: three review fixes (Telegram bot lock, install.sh release lookup, portable CLI tests) in PR #209.
- #211 flaky `TestEndToEnd` restart check: closed 2026-12-01 (PR #213).
- PR #88 merged to `main` 2026-12-02. Work after that went straight to `main`; the list is in [pm2go-status.md](pm2go-status.md).
- Migrations used so far: 1 to 4, 6 to 10, 14 (backup runs), 15 (secret key check). Wave C used 11 (#135), 13 (#137), 16 (#165); 17 is the next free number. #136 and #164 used none.

## Pre-flight (5 minutes, coordinator)

1. `git fetch --prune`; `git worktree list`; `gh pr list --state open`: know what each open PR is.
2. `docs/knowledge-base/pm2go-work/board.sh` and issue #146: nothing marked open that is merged.
3. Confirm CI is green on the head of `main`, including the last weekly `pm2go soak` run.
4. Check usage limits before starting more than four sessions at once.

## Wave A (merged; started first, low conflict: different areas)

| Issue | Area | Why now |
|-------|------|---------|
| #145 | CLI validate-first | CLI only |
| #131 | cgroup v2 limits | daemon only; files `daemon/cgroup_linux.go` and new tests |
| #170 | flaky test and timing audit | tests only; removes CI noise for everyone |
| #171 | CI pins, Windows blocking, aggregate | workflows only |
| #168 | runbook and operator guide | docs only |

## Wave B (merged; hub backend and UI; one migration each, no overlap)

| Issue | Migration | Notes |
|-------|-----------|-------|
| #136 alert ack, runbook links, flapping | 12 | hub alerts and alert pages |
| #134 Prometheus metrics | none | new `hub/metrics*.go` and daemon endpoint |
| #164 protocol version | none | small; touches `common/proto.go` |
| #162 rate limits, CSRF, headers | none | `hub/server.go` wiring; start after #134 merges or keep wiring additive |
| #163 secrets at rest | 15 | start after #135 and #136 settings changes merge if they touch settings |

## Wave C (merged; after waves A and B)

#135 SSO (migration 11), #137 dashboard UX (migration 13), #165 more metrics (migration 16), #169 Telegram buttons (needs #136), #167 packages and install script, #166 soak, chaos and fuzz, then #143 OpenAPI last because it must describe the final routes.

## Not for sessions

Manual steps of #106 on the owner's platform. Review and merge of pull requests to `main` (owner). The "later" items above until their decision is made.

## Conflict map

- Hot files: `hub/api.go`, `hub/server.go`, `hub/migrations.go`, `common/types.go`, `common/proto.go`, `agent/agent.go`, `cli/commands.go`, `daemon/proc.go`, `hub/ui/index.html`. Additive edits only, new code in new files.
- Migration versions in the code: 1 to 4, 6 to 11, 13 to 16. 5 and 12 were reserved and never used. Next free: 17.
- Do not start two sessions that both change hub settings storage, both change `daemon/proc.go`, or both add routes at the same time as #143.
- Merge one PR at a time; after each merge the others merge `main` into theirs.

## Worker prompt template

Use `orchestration-playbook.md` section "Worker prompt checklist". Fill:

- issue number and `gh issue view N`
- branch `feat/<topic>`, PR base `main`, title `feat(pm2go): <what>`, body `Closes #N`
- files the session owns and files other running sessions own (from the wave table)
- first line: invoke the `caveman:caveman` skill (level full); commits, PR text and docs stay normal prose
- reminders: both CI workflows green incl. `ci-ok`, no AI mention, no co-author trailer, `go.mod` untouched, clean up processes

## After merges (coordinator)

Merge each PR when green, then: delete remote and local branches, `git worktree remove` and `prune`, delete Actions caches of closed PR refs with `timeout` (the API sometimes stalls), archive the session, tick issue #146, regenerate the graph (`go run docs/knowledge-base/graph/gen.go`), update `pm2go-status.md` and `pm2go-project-report.md`.
