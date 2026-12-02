# pm2go hub: rate limits, CSRF token, security headers

Code: `servers/pm2go/hub/ratelimit.go`, `csrf.go`, `headers.go`. Wiring is one line at the end of `API.Handler()` in `api.go`:
`observe(secureHeaders(rateLimit(csrfProtect(mux))))`, so request ids and the JSON access log see every response, including `429` and `403`.
Tests: `hub/security_test.go` (fake clock, no sleeps), JS in `hub/uitest/core.test.js`.

## Rate limits

Scope: routes under `/api/` only. Not limited: `/agent/*` (agent WebSocket and profile upload, they have their own key checks), `/healthz`, `/metrics` (the Prometheus endpoint of #134 is outside `/api/`, so it is exempt; if it needs a limit it gets its own, not these buckets), UI files.

Every limited request counts against two buckets: the **client address** (`clientIP`, so `PMGO_TRUST_PROXY` / `--trust-proxy` decides whether `X-Forwarded-For` is believed; the address is never taken from the header otherwise) and, when it carries `Authorization: Bearer ...`, the **token** (SHA-256 of the credential, so one token used from many addresses is one budget and the secret is not kept in memory). Either bucket empty gives `429`, a `Retry-After` header (whole seconds, at least 1) and the usual JSON error with `request_id`.

Three classes, each with its own budget (token bucket: holds `burst`, refills `per minute / 60` per second):

| Class | Requests | Default per minute | Default burst |
|---|---|---|---|
| login | `POST /api/login` | 20 | 10 |
| write | any other method except GET, HEAD, OPTIONS | 120 | 30 |
| read | GET, HEAD, OPTIONS | 600 | 150 |

The dashboard polls and loads many reads at once on a page change, hence the large read burst. The login limit is in addition to the per-user and per-IP backoff in `auth.login`.

Settings (environment of the hub process):

| Variable | Meaning |
|---|---|
| `PMGO_RATE_LIMIT=off` | off switch (also `0`, `false`, `no`). Use for load tests and test suites. |
| `PMGO_RATE_LIMIT_READ`, `_WRITE`, `_LOGIN` | requests per minute, positive integer. Burst is a quarter of it (half for login), at least 1. A bad value keeps the default and logs a warning. |

The bucket table is bounded (20000 keys): idle keys go first, then arbitrary ones, so a flood of spoofed or random tokens cannot grow memory.
Limits are per hub process and kept in memory: a restart resets them.

Tests: `rateLimit(cfg, trust, clock, next)` takes the clock, `API.limitClock` and `API.limitCfg` override it for a whole `Handler()`. The hub test package sets `PMGO_RATE_LIMIT=off` in an `init` because the route matrix sends hundreds of requests from one address.

## CSRF token

Cookie sessions are `SameSite=Strict`; the token is a second layer. It applies to **state-changing methods (anything but GET, HEAD, OPTIONS) on `/api/` paths that carry the session cookie and no `Authorization: Bearer` header**.

- Token = hex HMAC-SHA256(`session_secret` from config.json, session cookie value). The cookie is HttpOnly, so another site cannot read it and cannot compute the token. Nothing is stored: the token is stable for the life of a session and survives a hub restart.
- The dashboard gets it from `GET /api/csrf` (session only; API tokens get 403, no session 401) and sends it as `X-CSRF-Token`. Wrong or missing token gives `403` `csrf token missing or wrong: reload the page`.
- Exempt: `POST /api/login` (no session yet), `POST /api/logout` (a forged sign-out changes nothing that matters), requests with an `Authorization: Bearer ...` header (API tokens, agent keys: a browser never adds it by itself; any other `Authorization` value is ignored by authentication, so such a request still needs the CSRF token when it carries the session cookie), requests without a session cookie (authentication answers 401).
- UI: `api()` in `ui/core.js` fetches the token on the first write, caches it, resets it on login and logout, and on a `403` mentioning csrf refreshes it and retries once. A `429` shows `Retry-After`.
- Clients that use cookies outside the dashboard must do the same two steps; scripts should use API tokens instead.

## Security headers

On every response: `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: same-origin`, `Permissions-Policy` (camera, microphone, geolocation, payment, usb, interest-cohort off), `Cross-Origin-Opener-Policy: same-origin`, and the CSP (`default-src 'self'`, inline styles allowed, `connect-src 'self' ws: wss:`, `img-src 'self' data:`, plus `frame-ancestors 'none'`, `base-uri 'none'`, `form-action 'self'`).
`Strict-Transport-Security: max-age=31536000` when the request is HTTPS (built-in TLS, or `X-Forwarded-Proto: https` with trust-proxy). The TLS wrapper in `tls.go` sets it too. Responses under `/api/` also get `Cache-Control: no-store`.

## Public status page

`/status...` is the one public, unauthenticated surface besides `/healthz`. It has its own limiter (`PMGO_STATUS_RATE_LIMIT`), its own stricter CSP and a fixed payload; see [pm2go-status-page.md](pm2go-status-page.md).

## Decisions and lessons

- Token derived from the cookie instead of stored in the database: no migration (versions are reserved for other issues), no extra state to expire.
- Limits sit outside CSRF in the chain so a flood of requests without tokens is still counted.
- `/metrics` is not under `/api/`, so no special case was needed for the Prometheus endpoint.
- A limiter that returns `429` for the dashboard's own polling would be worse than none: defaults are generous, tune down with the environment if needed.
