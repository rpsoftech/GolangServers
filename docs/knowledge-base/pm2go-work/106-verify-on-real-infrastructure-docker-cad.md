# #106: Verify on real infrastructure (Docker, Caddy, Linux, Telegram)

Status: in progress
Branch: docs/pm2go-container-verification
PR: (see the pull request list for this branch)
Issue: https://github.com/rpsoftech/GolangServers/issues/106
Size: M | Lane: human | Needs first: none
Hot files: docs only

> The session working on #106 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-12-31: the checklist is split. The part that works in containers on one machine is done and written down in `../pm2go-container-verify.md`; the rest stays open for a person with the platform. Why: DNS, a public certificate, a reboot and Telegram cannot be proven in local containers.
- 2026-12-31: the findings are described, not fixed here. Why: none is a small fix with a test; each needs its own change (list in `../pm2go-container-verify.md`, "Findings").

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-12-31: hub image, compose stack, hardened overlay, persistence, backup and restore into an empty home: passed.
- 2026-12-31: Caddy v2.11.9 with its internal CA: shipped files validate, Secure cookie, real client address, WebSockets, lockout per client: passed.
- 2026-12-31: log rotation: passed on disk; `pm2go logs` in follow mode skips lines at each rotation (finding 1).
- 2026-12-31: `pm2go kill`: "Server offline" fired after 62 s. No channel was configured.
- 2026-12-31: load, 51 processes and 450 lines per second for about 10 minutes: hub at 16 % of one core, 48 MB RSS, 0 lines dropped.
- 2026-12-31: restore rehearsal (asked for in `../pm2go-backup.md`): done between two containers on one machine, not on a second machine.
- 2026-12-31: not done: public DNS and certificate, host Caddy reload, browser check, reboot, numbers against `top` on the target host, Telegram.


## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Deployment files: "image and compose stack not yet run by hand" (done in containers on 2026-12-31)
- Verify first: "build the Docker image and run the compose stack"
- Verify first: "load test: many processes and chatty logs, watch hub CPU and database size"
- Leave unticked: host Caddy with the public name, `/proc` against `top` on a real host, reboot, Telegram
- `pm2go-deploy.md` still says at the top that the Docker and Caddy files have not been run by hand; `pm2go-backup.md` needs the secret key in its rehearsal steps
