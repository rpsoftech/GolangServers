# #162: Rate limits for all API routes, CSRF token, security headers

Status: done
Branch: feat/hub-security-hardening
PR: https://github.com/rpsoftech/GolangServers/pull/183
Issue: https://github.com/rpsoftech/GolangServers/issues/162
Size: M | Lane: hub | Needs first: none
Hot files: `hub/server.go` (wiring only)

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: rate limits cover `/api/` routes only; `/metrics` (#134) is outside `/api/`, so it is exempt and needs nothing from #134. Why: scrapers poll at a fixed interval and must not get 429. If #134 wants a limit, add its own bucket in `ratelimit.go`.
- 2026-11-30: no migration used, CSRF token is an HMAC of the session cookie with `session_secret`. Why: migrations 12 and 15 belong to #136 and #163; no state to store.
- 2026-11-30: `GET /api/csrf` is a new session-only route (matrix entry added in `accounts_test.go`). #136 and others adding routes: state-changing UI calls must go through `api()` in `ui/core.js`, which sends the token; tests using cookies via `do()` get the token automatically.
- 2026-11-30: off switch is `PMGO_RATE_LIMIT=off`; hub tests set it in `security_test.go` `init`.

## Log

- 2026-11-30: implemented limits, CSRF, headers, UI helper, tests and docs; checked in a browser (login, password change with CSRF token). Full `go test -race ./servers/pm2go/...` green locally.

## Handoff

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #162 rate limits, CSRF token, security headers for the hub
