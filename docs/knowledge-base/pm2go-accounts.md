# pm2go hub accounts, roles, API tokens and audit log

Phase 1 of issue #102: local accounts. Phase 2, single sign-on with OIDC, is in [pm2go-sso.md](pm2go-sso.md). Code: `hub/auth.go` (middleware, login backoff), `hub/users.go` (accounts, argon2id), `hub/sessions.go` (sessions and API tokens), `hub/audit.go`, `hub/api_accounts.go` (handlers), migration 2 in `hub/migrations.go`. Tests: `hub/accounts_test.go`.

## Roles

| Role | Can do |
|------|--------|
| viewer | read everything except secrets (agent keys beyond their names, alert channels, users, audit log) |
| operator | viewer plus process commands (restart, reload, stop, scale, flush, save) and issue status. `start` and `delete` need admin: `start` runs an arbitrary command as the daemon user on that host |
| admin | everything: alert rules, alert channels, delete a process, users, audit log, agent keys |

A request's effective role is the user's role, lowered by the API token's `role_cap` for token requests. The check is `auth.requireRole(min, handler)`; the UI hides what a role cannot use but never decides anything.

## Route to role

| Route | Minimum role |
|-------|--------------|
| `GET /`, `/healthz`, `POST /api/login`, `POST /api/logout` | none |
| `GET /agent/ws`, `PUT /agent/profiles` | agent key (not a user); see `pm2go-agent-keys.md` |
| `GET /api/me` | any signed-in user, also while a password change is pending |
| `POST /api/password` | any session (not a token), also while a change is pending |
| `GET /api/servers`, `/servers/{name}`, `/servers/{name}/metrics`, `/servers/{name}/logs`, `/logs/ws`, `/events`, `/issues` | viewer |
| `GET /api/alerts/rules`, `/alerts/active`, `/alerts/history` | viewer |
| `GET /api/settings/info` | viewer (the legacy `agent_key`, only while that key is enabled, and its flag only in the admin response) |
| `GET /api/agent-keys` | viewer (names and state only; admins also see prefix, machine, last use and IP) |
| `POST /api/agent-keys`, `POST /api/agent-keys/{id}/revoke`, `POST /api/agent-keys/{id}/rotate`, `PUT /api/agent-keys/legacy` | admin, session only |
| `POST /api/servers/{name}/command` | operator; actions `delete` and `start` need admin |
| `POST /api/issues/status` | operator |
| `GET /api/tags` | viewer |
| `PUT`/`DELETE /api/servers/{name}/tags` | operator (server tags and group, see `pm2go-dashboard-ux.md`) |
| `POST /api/alerts/rules`, `PUT`/`DELETE /api/alerts/rules/{id}` | admin |
| `POST /api/config/export`, `POST /api/config/import` | admin |
| `GET`/`POST /api/channels`, `PUT`/`DELETE /api/channels/{id}`, `POST /api/channels/{id}/test` | admin |
| `GET /api/alerts/deliveries`, `GET /api/silences` | viewer |
| `POST /api/silences`, `DELETE /api/silences/{id}` | operator |
| `GET /api/users` | admin |
| `POST /api/users`, `PUT`/`DELETE /api/users/{id}`, `POST /api/users/{id}/password`, `POST /api/users/{id}/revoke-sessions` | admin, session only |
| `GET`/`POST /api/tokens`, `DELETE /api/tokens/{id}`, `POST /api/sessions/revoke-all` | any user, session only (admins also list `?all=1` and revoke any token) |
| `GET /api/audit` | admin (every `?format=csv` export needs the role of the data it exports, see `pm2go-dashboard-ux.md`) |
| `GET /auth/oidc/login`, `GET /auth/oidc/callback`, `GET /api/auth/options` | none (single sign-on flow and the login screen's options, see `pm2go-sso.md`) |
| `GET /api/settings/oidc` | admin |
| `PUT /api/settings/oidc` | admin, session only (holds the client secret) |
| `GET /metrics` | API token with role viewer or higher (session cookies refused), see `pm2go-metrics-endpoint.md` |

"Session only" routes refuse API tokens, so a stolen token cannot mint more tokens, change passwords or create users. `TestRouteMatrixCoversEveryRoute` fails when a route in `api.go` is missing from the matrix, and `TestRoleMatrix` runs every route as no user, viewer, operator and admin, by session and by token.

## Bootstrap and upgrade

On start, when the `users` table is empty, the hub creates user `admin` (role admin) with the password in `config.json` (`admin_password`) and sets `must_change_password`. Existing installs keep working: the old password logs in as `admin`, and the UI asks for a new one before anything else (every other route answers 403 `password change required`). After that `admin_password` is never read again. `pm2go hub --reset-admin` gives `admin` a new random password (creates or re-enables it, ends its sessions) for a lost password. The old "Bearer admin password" API access is gone; use API tokens.

## Account source

`users.source` is `local` (created by an admin or the bootstrap) or `oidc` (provisioned at the first single sign-on login, no usable password, role from the groups mapping at every login). With "disable password login" on, `POST /api/login` answers 403 and `pm2go hub --reset-admin` switches it back on. Details in [pm2go-sso.md](pm2go-sso.md).

## Passwords

argon2id (`golang.org/x/crypto/argon2`, m=64 MiB, t=1, p=4, 16-byte salt), stored as a PHC string with its own parameters so they can change later. At most 4 hashes run at once. A login for an unknown user verifies a dummy hash so timing does not reveal which names exist. Minimum 8 characters, maximum 256. New and reset passwords are temporary: the user must change them at next sign-in. Changing a password ends the user's other sessions.

## Sessions (decision: server-side)

The cookie `pm2go_session` holds 32 random bytes; the `sessions` table stores only their SHA-256, with expiry (7 days), IP and user agent. Logout deletes the row, disabling a user deletes all their rows, password change and reset delete the others. Cookie flags are unchanged (`HttpOnly`, `SameSite=Strict`, `Secure` over HTTPS). `session_secret` in `config.json` no longer signs sessions; it keys the CSRF token (see [pm2go-security.md](pm2go-security.md)). Expired rows are pruned hourly.

## API tokens

`Authorization: Bearer pm2go_<43 random chars>`. Created under Account, shown once, stored as SHA-256 plus a short display prefix. Fields: name, `role_cap` (at most the creator's role), optional expiry, `last_used_at` (updated at most once a minute). A token stops working when it is revoked, expired, or its owner is disabled or deleted.

## Login backoff

2 seconds per recent failure, up to 12 seconds, tracked per IP+username (targeted guessing) and per IP (guessing across usernames). Both answer 429 while waiting, even for the right password. Entries expire after 10 minutes idle. The IP comes from `clientIP` (honours trust-proxy).

## Audit log

Table `audit(id, ts, user, ip, action, target, detail, success)`, pruned after `retention_days` with the other data (raise it if you need a longer trail). `GET /api/audit?user=&action=&failed=1&before=<id>&limit=` (admin); `action` may end in `*` (`user.*`). Actions: `login` (success and failure, also single sign-on, whose detail starts with `sso`; the name is logged only when it is a real account, otherwise `unknown`), `logout`, `command`, `issue.status`, `rule.create|update|delete`, `channel.create|update|delete|test`, `silence.create|delete`, `user.create|update|delete|password_reset|revoke_sessions`, `password.change`, `session.revoke_all`, `token.create|revoke`, `agentkey.create|revoke|rotate|legacy`, `settings.oidc` (changed field names only), `agentkey.auth` (failed agent authentication: wrong, revoked, expired, legacy-disabled or wrong machine; the key itself is never logged). Detail holds names, ids and flags, never passwords, tokens, the bot token or session ids (tested). Requests made with an API token are tagged `(api token)`.

## Not done

- OIDC refresh tokens, userinfo, back-channel logout and several providers: see the end of `pm2go-sso.md`.
- No per-user rate limit on API token use, no TOTP.

## Dummy hash is made on first use

A login for an unknown user is verified against a dummy Argon2id hash, so a missing user costs the same time as a wrong password. The hash was made in a package `init()`. The pm2go CLI links the hub package, so every command (`version`, `ls`, ...) allocated 64 MiB and ran four threads before `main`. On one VM that took 55 s (sys time 3m36). `dummyHash()` now builds it on the first failed login, behind a `sync.Once`. Hub init dropped from 49 ms and 68 MB to 1 ms and 0.9 MB (`GODEBUG=inittrace=1 pm2go version`). Test: `hub/dummyhash_test.go`.

## "Disable password sign-in" needs SSO on (December 2026)

`passwordLoginOff()` is true only when SSO is enabled **and** `disable_password_login` is set. With SSO off the switch is ignored (and `normalize` clears it), so nobody is locked out. Before, saving the switch with SSO off looked like it worked and did nothing, which was reported as "login still works with the flag off". `PUT /api/settings/oidc` now answers 400 ("turn SSO on first") when SSO was off and the request asks for the switch. Turning SSO off while the switch is on is still allowed and clears it; the dashboard says so after saving. Sessions that already exist stay valid when the switch is turned on. Test: `TestDisablePasswordNeedsSSOEnabled`.

The dummy hash (see above) is also made when the hub starts (`go dummyHash()` in `hub.Run`), so the first login with an unknown name is not slower than the others.
