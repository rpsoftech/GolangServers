# #132: Per-host agent keys (named, revocable) instead of one shared key

Status: done
Branch: feat/hub-agent-keys
PR: https://github.com/rpsoftech/GolangServers/pull/150
Issue: https://github.com/rpsoftech/GolangServers/issues/132
Size: M-L | Lane: hub | Needs first: none (migration 10)
Hot files: `hub/auth.go`, `hub/api.go`, `hub/migrations.go`

> The session working on #132 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: Migration 10 creates `agent_keys` (adds `prefix`, `expires_at`, `rotated_at` to the columns in the issue). Why: display, expiry and rotation grace need them.
- 2026-11-30: `legacy_agent_key_enabled` absent = on; a new install writes off at first start (`firstRunKeys` in `hub/server.go`) and prints `agent key: pm2go_ak_...` for a first key `first-host`. Why: tests and upgrades keep the shared key (the #139 e2e test uses it), CI smoke greps `agent key:`; workflows unchanged.
- 2026-11-30: `auth.agentKeyOK` is gone; use `auth.agentAuth(w, r)` (writes refusal, audits, back-off) then `auth.agentMachineOK`. `auth.clock` is the clock for expiry, grace and back-off; tests use `useFakeClock(api.auth)`. Why: a second wrong agent key from one IP within 2 s now answers 429, so tests that send several bad keys must advance the clock.
- 2026-11-30: A valid key is never throttled by the per-IP back-off. Why: hosts behind one NAT address.

## Log

- 2026-11-30: Backend, API, UI (`page-agentkeys.js`, Settings form) and tests done; checked in a browser against a real hub, daemon and agent (create, bind, revoke disconnects, agent logs the refusal and backs off 30 s). Docs: `pm2go-agent-keys.md`, `pm2go-deploy.md`, `pm2go-accounts.md`, `pm2go.md`.

Progress, what was verified, what was not, gotchas. Newest at the bottom.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #132 all acceptance criteria met
