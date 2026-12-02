# pm2go per-host agent keys

Issue #132. Every host links to the hub with its own named, revocable key instead of one shared secret. Code: `hub/agentkeys.go` (store, authentication, disconnect), `hub/api_agentkeys.go` (admin API), `hub/ui/page-agentkeys.js` (page and the key form used by Settings), migration 10 in `hub/migrations.go`, `agent/refusal.go` (agent side message). Tests: `hub/agentkeys_test.go`.

## Keys

`pm2go_ak_<43 random chars>`, created by an admin (Agent keys page or `POST /api/agent-keys`), shown once, stored as SHA-256 only, like API tokens. Table `agent_keys(id, name, prefix, key_hash, created_by, created_at, last_used_at, last_ip, revoked_at, bound_machine, expires_at, rotated_at)`. `prefix` is the first characters, for display. The key is never in a log line, audit row or API response after creation (`TestAgentKeySecretsNeverLeak` greps them).

Status: `active`, `retiring` (rotated, still valid until its grace period ends), `expired`, `revoked`.

## Binding to a machine

A key may be bound at creation (`bound_machine`), otherwise it binds to the machine name in the `hello` of its first connection. Afterwards a `hello` with another name is refused: the hub closes the socket with code 1008 and the text `agent key "web-1" is bound to machine "a", not "b"`, and writes an audit row. Profile uploads (`PUT /agent/profiles`) check the same binding against the capture's machine. The legacy key is not bound.

## Revoke, rotate, expiry

- Revoke: sets `revoked_at` and closes every WebSocket of that key at once (close code 1008, reason `agent key revoked...`). The next dial gets 401.
- Rotate: creates a new key with the same name, binding and expiry; the old key stays valid for `grace_minutes` (default 60, 0 = revoke it now and disconnect), then counts as expired. Only an active key can be rotated (409 otherwise).
- Expiry: optional `expires_days`. A connected agent is also dropped when its key expires or its grace period ends (checked every 15 s per connection).
- The agent logs `pm2go agent: hub refused this agent: ...` (or the close reason) and retries every 30 s, not every second, so a revoked key does not hammer the hub. Fix: create a key, run `pm2go link` again.

## Legacy shared key

Hubs that existed before this change keep accepting `agent_key` from `config.json`. The Agent keys page shows it as legacy with a warning, when it last connected and from where. An admin can disable it (`PUT /api/agent-keys/legacy`, setting `legacy_agent_key_enabled` in the `settings` table; disabling disconnects agents using it). Absent setting means on; a new install writes off at first start. `config.json` still holds the value (unused when off). `GET /api/settings/info` returns it to admins only while it is enabled.

## First start

A new install prints `initial admin password ...` and `agent key: pm2go_ak_... (name first-host, ...)`. The CI smoke tests grep for those two strings. `pm2go hub --show-keys` cannot print hashed keys: it prints the admin password and, if the legacy key is on, the legacy line `agent key: ...`.

## Failed authentication

Per client IP (honours trust-proxy), the same back-off as dashboard login (2 s per recent failure up to 12 s, idle entries expire after 10 minutes) but its own counter, so agent failures never block dashboard sign-in. While in back-off a failing request gets 429 and writes no audit row. A valid key is never throttled: hosts that share a NAT address are not locked out by one host with a stale key. Each counted failure writes an `agentkey.auth` audit row with success false and the reason (`wrong`, `revoked`, `expired`, `legacy-disabled`, or the machine mismatch); the target is the key name or `unknown`.

## API

| Route | Role |
|-------|------|
| `GET /api/agent-keys` | viewer: id, name, state. Admin: also prefix, machine, created by, last used, last IP, expiry, connected count, legacy details |
| `POST /api/agent-keys` `{name, bound_machine?, expires_days?}` | admin, session only. Returns `key` once |
| `POST /api/agent-keys/{id}/revoke` | admin, session only |
| `POST /api/agent-keys/{id}/rotate` `{grace_minutes?}` | admin, session only. Returns the new `key` once |
| `PUT /api/agent-keys/legacy` `{enabled}` | admin, session only |

Audit actions: `agentkey.create`, `agentkey.revoke`, `agentkey.rotate`, `agentkey.legacy`, `agentkey.auth`.

## Decisions and limits

- Hash lookup is a plain indexed SQL equality, like API tokens: the keys have 256 bits of entropy.
- `pm2go link` stores whatever key it is given (`~/.pm2go/link.json`); it needs no format check.
- Tests use a fake clock (`auth.clock`) for expiry, grace and back-off; the back-off and `agentKeyRecheck` are the only real-time pieces.
- Not done: deleting revoked rows from the UI, per-key IP allow-lists.

## Add server shortcut

`POST /api/servers/add` (admin, session only) creates a key like `POST /api/agent-keys` and also returns the one-line install command; audit action `server.add`. See [pm2go-add-server.md](pm2go-add-server.md).
