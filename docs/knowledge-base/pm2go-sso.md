# pm2go hub single sign-on (OpenID Connect)

Issue #135, phase 2 of accounts (phase 1: [pm2go-accounts.md](pm2go-accounts.md)). Log in to the dashboard with any standards-compliant OpenID Connect provider (Keycloak, Okta, Microsoft Entra ID, Google Workspace) using the authorization code flow with PKCE. Local accounts keep working. Standard library only: no `go.mod` change.

Code: `hub/oidc.go` (settings, discovery, JWKS cache, one-time state, account provisioning), `hub/oidc_jwt.go` (JWT verification), `hub/api_oidc.go` (routes), UI `hub/ui/sso.js`, migration 11 in `hub/migrations.go`. Tests: `hub/oidc_test.go` (in-process fake issuer), `hub/uitest/sso.test.js`.

## Setup

1. In `config.json` of the hub set `public_url` (for example `https://hub.example.com`). It must be https, or http on a loopback address. The redirect URI is `<public_url>/auth/oidc/callback`; register exactly that at the provider. Behind Caddy keep `--trust-proxy` on, so the session cookie gets `Secure`.
2. Create a client at the provider: authorization code flow, redirect URI above. A client secret is optional (a public client works with PKCE alone).
3. Dashboard, Settings, Single sign-on (admin): issuer URL, client id, client secret, scopes, allowed email domains and/or allowed groups, role map, default role, switches. Saving with SSO enabled fetches the discovery document first and refuses an unusable issuer.
4. Make sure the provider puts `email` and `email_verified: true` in the ID token (scopes `openid email profile`) and, for groups, the claim named under "Groups claim" (default `groups`, often needs the `groups` scope or a mapper).

Provider notes: Keycloak issuer is `https://host/realms/<realm>`, add a "groups" mapper (full path off) to the client. Okta: custom authorization server issuer, groups claim filter. Entra ID: issuer `https://login.microsoftonline.com/<tenant>/v2.0`; it does not send `email_verified` by default, so sign-in is refused as "email is not verified" until the provider sends it (optional claim `xms_edov`, or a mapper); this is deliberate. Google: issuer `https://accounts.google.com`; no groups claim, so use domain rules (Workspace `hd` domain through the email domain).

## Settings

| Field | Meaning |
|-------|---------|
| enabled | master switch |
| issuer, client_id, client_secret | provider; the secret is write-only (the API says `client_secret_set`, never the value) and the whole settings row is encrypted at rest ([pm2go-secrets.md](pm2go-secrets.md)) |
| scopes | default `openid email profile`; `openid` is always added |
| allowed_domains, allowed_groups | at least one is required. When both are set both must pass. Domains match the verified email's domain exactly (no sub-domains) |
| groups_claim | claim holding the groups: a JSON array, or one string with space or comma separated values |
| default_role | `viewer` (default) or `operator`. Never `admin` |
| role_map | `group value -> role`; the highest matching role wins; no match gives default_role |
| link_by_email | on first SSO sign-in, link an existing local account whose username or email equals the verified email |
| button_label | text of the login button |
| disable_password_login | only SSO can sign in (see below) |

## Flow

1. `GET /auth/oidc/login?next=/#/page` (public, rate limited per address). The hub reads the cached discovery document, creates `state`, `nonce` and a PKCE verifier (S256), keeps them server side in memory (10 minutes, single use, at most 2000 pending), sets the cookie `pm2go_oidc` (a random binding secret; HttpOnly, SameSite=Lax because it must survive the redirect back, `Secure` over https, path `/auth/oidc`) and redirects to the provider.
2. `GET /auth/oidc/callback`. The state is taken out of the store first (a replay, an expired or an unknown state is refused), then the binding cookie must match (a state given to another browser is refused: login CSRF). Provider `error` codes and an `iss` parameter that differs from the issuer (RFC 9207) are refused. The code is exchanged at the token endpoint (client secret by HTTP Basic, or in the body when the provider only lists `client_secret_post`; public clients send `client_id`) with the PKCE verifier.
3. The ID token is verified (below), then email present and `email_verified` true, then the domain and group rules, then the account is found, linked or created, then the same session cookie as password login is created and the browser is redirected to `next`.
4. Any failure redirects to `/?sso_error=<code>` and writes a failed `login` audit row; the login screen shows a fixed message for the code. Codes: `denied`, `state`, `provider`, `token`, `email`, `unverified`, `not_allowed`, `disabled`, `conflict`, `busy`, `config`, `internal`.

Discovery is cached for an hour, the JWKS for an hour and refetched for an unknown key id at most every 10 seconds (rotation without a flood to the provider). If the refetch fails the cached keys stay in use.

## Accounts

- Migration 11 adds `users.source` (`local` default, or `oidc`), `users.oidc_sub` (`"<issuer> <sub>"`, unique when set) and `users.email`.
- Lookup is by `oidc_sub` (issuer and subject), never by email, so an email change at the provider does not move an account. A new subject creates a user named after the email (characters other than letters, digits and `. _ @ -` become `_`, at most 64 characters) with source `oidc`, no usable password (an `!` hash that never verifies; an admin can set a password with the normal reset), `must_change_password` off. When the name is taken: with `link_by_email` the local account is linked (stays `source=local`, keeps its role and password), without it the sign-in is refused (`conflict`).
- For `source=oidc` users the role comes from the mapping at every login. The last enabled admin is never demoted by a groups change (the audit row says `role kept: last admin`). Linked local accounts keep the role an admin gave them.
- A disabled user is refused (audit row names the account); disabling ends their sessions as before. Deleting or disabling the account in the Users page is the "remove" step; the provider is not told.
- Users page shows an `SSO` badge. API tokens, sessions and the audit log work as for local users.

## Disable password login

Turns off `POST /api/login` (answer 403, audited). Rules so nobody is locked out:

- Cannot be saved until at least one enabled admin has signed in with SSO (409 otherwise). A viewer on SSO does not count.
- While it is on, the last SSO admin cannot be demoted, disabled or deleted (409 `errLastSSOAdmin`).
- Turning SSO off turns it off as well.
- `pm2go hub --reset-admin` switches it back on (password login allowed again) and gives `admin` a new password. Use it when the provider is down or misconfigured.
- It affects the dashboard login only. API tokens (`Authorization: Bearer`) keep working; revoke them separately if needed.

## ID token checks (security checklist)

| Topic | What the hub does |
|-------|-------------------|
| Algorithms | allow-list RS256, RS384, RS512, ES256, ES384, ES512. No `none`, no HS*: a token signed with the client secret or with the public key as an HMAC key is refused. The key type must fit the algorithm (an ES256 header on an RSA key fails); a JWK's own `alg` and `use` are honoured; RSA keys under 2048 bits and unknown key types are skipped. A token without `kid` is only tried when exactly one key fits |
| Signature | against the issuer's JWKS from the discovery document |
| `iss` | equals the configured issuer exactly; the discovery document's `issuer` must equal it too (issuer mix-up) |
| `aud`, `azp` | contains the client id; with several audiences `azp` must be the client id; a present `azp` must be the client id |
| `exp`, `nbf`, `iat` | required exp; 2 minutes of clock skew allowed |
| `nonce` | constant-time compare with the one stored for this login |
| `email`, `email_verified` | required, verified must be true (bool or the string "true") |
| Size | token at most 64 KiB; provider answers at most 1 MiB; HTTP timeouts 10 to 30 seconds; redirects only to https (or loopback) addresses |
| State | random 32 bytes, server side, 10 minutes, single use, bound to the browser by a cookie; at most 2000 pending |
| `next` | only a local path (starts with one `/`, no `//`, no backslash, no control characters, at most 200 characters); anything else becomes `/` |
| Endpoints | discovery, JWKS, authorization and token endpoint must be https, or http on loopback |
| Logout | local only: deletes the hub session. The provider session is not ended (no RP-initiated logout), so the next "Sign in with SSO" may not ask for a password again |
| Secrets in logs | client secret, codes, tokens and the provider's error text are never logged or audited; audit details use fixed phrases, ids and names; provider error codes only when they are plain identifiers |
| Rate limit | 30 requests a minute per address (burst 10) on the two `/auth/oidc/` routes, by `PMGO_TRUST_PROXY` client address |

Not done: userinfo endpoint (groups must be in the ID token), refresh tokens, back-channel logout, SCIM, several providers at once, pending logins survive no hub restart (state is in memory; a restart in the middle of a login means "try again").

## Audit

`login` rows: success detail `sso`, with `created`, `linked` or `role=...` when it happened; failure detail starts with `sso: ` and one of: single sign-on is not configured, too many sign-in attempts from this address, unknown, expired or already used state, state does not belong to this browser, provider refused: `<code>`, callback names a different issuer, no authorization code, discovery or token endpoint errors, `id token refused: <reason>`, id token has no usable email, email is not verified at the provider, email domain not allowed, no allowed group, account disabled, a local account already uses this name and linking is off. `settings.oidc` rows list the changed field names only. The target is the account name when it exists, otherwise `unknown`.

## Testing

`hub/oidc_test.go` runs a fake issuer (discovery, JWKS with generated keys, token endpoint that verifies PKCE and client authentication) in `httptest` and a fake clock; no test sleeps. It covers provisioning with domain and group rules, role mapping and demotion, repeat login, disabled user, unverified email, wrong audience, expired token, bad signature, replayed and expired state, state in the wrong browser, wrong nonce, `alg: none`, HS256 with the client secret and with the public key, wrong key type, unknown key id, JWKS rotation and its refetch limit, oversized token, link by email, the password-login lockout rules and `--reset-admin`, settings validation, secrets never in API answers or audit rows, and the route matrix (`/auth/oidc/*` and `/api/auth/options` are public by design; `/api/settings/oidc` is admin, PUT session only).

Manually checked in a browser against the fake issuer (login page button, redirect, signed-in dashboard, settings card). Not checked against a real Keycloak, Okta, Entra or Google.
