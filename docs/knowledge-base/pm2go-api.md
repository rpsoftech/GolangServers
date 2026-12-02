# pm2go hub API: OpenAPI spec, Postman collection, route check

Issue #143. The hub API has one machine-readable description, `servers/pm2go/hub/openapi.yaml` (OpenAPI 3.1). Everything else about the API contract follows from it or is checked against it.

## The three pieces

| Piece | File | Role |
|-------|------|------|
| Spec | `hub/openapi.yaml` | Source of truth, written by hand. Every route, method, path and query parameter, request and response bodies, error shape, security schemes, the minimum role (`x-pm2go-role`), examples |
| Route check | `hub/openapi_test.go` | Go tests that keep the spec equal to the routes `Handler()` registers |
| Collection | `hub/postman/pm2go-hub.postman_collection.json` | Generated from the spec by `hub/tools/postmangen`; never edited by hand |

The spec is embedded in the binary (`hub/api_openapi.go`, `go:embed`) and served at `GET /api/openapi.yaml` (role viewer). The dashboard has a plain "API spec (OpenAPI)" link in its footer; there is no bundled viewer (the CSP forbids external assets), so open the file in any OpenAPI tool or import the Postman collection.

## Conventions in the spec

- `x-pm2go-role`: `viewer`, `operator` or `admin` for routes that need a login, `public` for routes with no check (login, UI, `/healthz`, `/install.sh`, status page, single sign-on redirects) and `agent` for routes that take an agent key (`/agent/ws`, `PUT /agent/profiles`).
- `x-pm2go-session-only: true` marks routes registered with `requireSession`: API tokens are refused (they hold or mint secrets).
- Security: `sessionCookie` and `bearerToken` apply to every operation by default; public operations set `security: []`, agent operations `agentKey`. An API token has a **role cap**, not scopes: it can never exceed the role of its user.
- Errors are `{"error", "request_id"}` (components `Error` and the shared `responses`). Unsafe methods with a cookie need `X-CSRF-Token` (`GET /api/csrf`); bearer requests do not.
- Every operation has a unique `operationId` and at least one tag. The first tag becomes the Postman folder, in the order of the top level `tags` list.
- Shared shapes live in `components/schemas` (`ProcessInfo`, `Rule`, `AlertState`, `User`, `Token`, `Command`, `Channel`, `StatusPageSettings`, ...), taken from the Go types. Some responses are still `type: object`: tighten them when you touch the route.

## What the tests check (`hub/openapi_test.go`)

- `TestOpenAPIMatchesRoutes` reads every non-test `.go` file of the hub package with `go/ast`, collects the `mux.Handle` / `mux.HandleFunc` calls (the pattern may be a literal or a literal joined with a string constant) and takes the role from the wrapper around the handler: `viewer(...)`, `operator(...)`, `admin(...)`, or `requireSession` / `guard` with a role constant. It then fails, listing **every** mismatch, when
  - a registered route is missing from the spec;
  - the spec lists a route the hub does not register;
  - the role in the spec differs from the code (a route with no wrapper must say `public` or `agent`; `selfGuarded` in the test lists the exception: `GET /metrics` checks its token inside the handler);
  - `x-pm2go-session-only` differs from `requireSession` use;
  - a `{param}` of a path is not declared (`in: path`, `required: true`), or a declared path parameter is not in the path;
  - the spec itself is malformed (OpenAPI version not 3.1.x, missing `operationId`, tags, role or responses, duplicate `operationId`, a `$ref` that does not resolve).
- `TestOpenAPIRoutesAnswer` sends every spec route with no credentials to a real handler. A route that `Handler()` does not mount answers 404 or 405 instead of 401, so a route that the source scan sees but that is never mounted still fails.
- `TestOpenAPIServed` checks the served file is the embedded one and needs the viewer role.
- `TestOpenAPIReaderCatchesMistakes` feeds the reader broken specs, so the check itself cannot rot silently.
- `hub/tools/postmangen/main_test.go` fails when the checked-in collection differs from what the generator makes (and when generation is not deterministic), so `go test ./servers/pm2go/...` already catches a stale collection on a laptop.

A route registered through something other than a `mux.Handle(Func)` call with a readable pattern makes the scan report an error: keep using that form. The role table for people is in `pm2go-accounts.md`, enforced by `routeMatrix`; the spec and the matrix must agree, a role change touches both.

## The Postman collection

`go run ./servers/pm2go/hub/tools/postmangen` (from the repository root) writes the collection; `-check` only compares. Standard library plus the YAML package already in `go.mod`. The output is deterministic: paths sorted, methods in a fixed order, folders in tag order, map keys sorted by the JSON encoder, no timestamps and no generated ids. Variables: `baseUrl`, `token` (collection level bearer auth) and `agentKey` (only the `/agent/*` requests). Path parameters become `:name` variables, query parameters are listed disabled, bodies come from the `example` (or the first of `examples`) of the request body, and a success response example is stored when the spec has one.

CI (`pm2go.yml`, job `format, vet, test, build`) regenerates the collection and fails when `git status` shows a change under `hub/postman/`. The step runs only when the change detector flag `pm2go_api` is true: the spec, the collection or the generator changed, or everything counts as changed (see `ci-hygiene.md`). A docs-only change, or a change to `hub/api.go` alone, skips it; the Go route check still runs in the test step.

## How to add or change a route

1. Register it in the hub package with `mux.HandleFunc("METHOD /path", viewer|operator|admin(handler))` (or `requireSession`), and add it to `routeMatrix` in `hub/accounts_test.go`.
2. Add it to `hub/openapi.yaml`: path, method, `operationId`, tag, `x-pm2go-role`, parameters, request body with an example, responses. Reuse `components`.
3. Run `go run ./servers/pm2go/hub/tools/postmangen` and commit the collection.
4. `go test ./servers/pm2go/hub/... ./servers/pm2go/hub/tools/...` and fix whatever the route check lists.
5. A new public or agent route also needs the role word `public` or `agent` in the spec; a handler that checks the caller by itself needs an entry in `selfGuarded` in `openapi_test.go`.

## Mutation checks (done once when the check was written)

| Change | Test output |
|--------|-------------|
| role of `GET /api/tags` set to admin in the spec | `GET /api/tags: registered with role viewer, the spec says x-pm2go-role "admin"` |
| new `GET /api/tags2` route in code, no spec entry | `route GET /api/tags2 (role viewer) is registered but missing from openapi.yaml` |
| `/api/tags` removed from the spec | `route GET /api/tags (role viewer) is registered but missing from openapi.yaml` |
| `parameters` of `GET /api/servers/{name}` emptied | `GET /api/servers/{name}: path parameter {name} is not declared` |
| `/api/ghost` added to the spec | `openapi.yaml lists GET /api/ghost but the hub does not register that route` |

## Validator

CI relies on the in-repo tests only. The structure of the file was written to OpenAPI 3.1; an external validator (Redocly CLI, Spectral or `openapi-spec-validator`) is useful as a one-off check after large edits but is not a dependency of the repository.
