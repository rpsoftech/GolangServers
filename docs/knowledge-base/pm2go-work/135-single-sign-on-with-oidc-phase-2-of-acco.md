# #135: Single sign-on with OIDC (phase 2 of accounts)

Status: done
Branch: feat/hub-sso
PR: https://github.com/rpsoftech/GolangServers/pull/190
Issue: https://github.com/rpsoftech/GolangServers/issues/135
Size: L | Lane: hub | Needs first: #132 (merge order, migration 11)
Hot files: `hub/auth.go`, `hub/api.go`, login UI

> The session working on #135 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: Standard library only, `go.mod` untouched. Why: JWT RS256/ES256 verification and JWKS parsing are small and a `go.mod` change releases every component.
- 2026-11-30: Login state (state, nonce, PKCE verifier, next) is an in-memory store with a 10 minute TTL, no `oidc_state` table. Why: single hub process, state is single use and short lived; a restart in the middle of a login only means trying again.
- 2026-11-30: Migration 11 adds `users.source`, `users.oidc_sub` (`<issuer> <sub>`, unique) and `users.email`. `User` got a `Source` field and `userCols` a column, so other sessions that add user columns must append to `userCols` and the two queries in `hub/sessions.go`.
- 2026-11-30: The whole `oidc` setting is a sealed setting (`secretSettings["oidc"]`). Other sessions: read it only through `LoadOIDCSettings`.
- 2026-11-30: `pm2go hub --reset-admin` switches "disable password login" off. Why: it is the break glass when the provider is down.
- 2026-11-30: Public routes added: `GET /auth/oidc/login`, `GET /auth/oidc/callback`, `GET /api/auth/options`. Admin: `GET`/`PUT /api/settings/oidc` (PUT session only). `routeMatrix` and `publicRoutes` in `hub/accounts_test.go` got the entries; the route file list in `TestRouteMatrixCoversEveryRoute` got `api_oidc.go`.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: Built and tested. `go test -race` on hub, agent, common, e2e pass on Windows; `TestDefaultDial` (cli) and `TestServeMetricsLoopback` (daemon) fail on Windows because of unix sockets, unrelated to this change, left to CI on Linux. vet clean for linux, windows, darwin. UI checked in a browser against the fake issuer (login button, SSO sign-in, settings card), not against a real provider. Worktree folder keeps its random suffix (moving it under a running session was not safe).

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- single sign-on with OIDC (#135) done: see `pm2go-sso.md`
