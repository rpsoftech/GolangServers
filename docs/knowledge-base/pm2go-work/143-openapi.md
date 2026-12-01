# #143: OpenAPI spec as the source, generated Postman collection, CI route check

Status: in progress
Branch: feat/hub-openapi
PR:
Issue: https://github.com/rpsoftech/GolangServers/issues/143
Size: medium to large | Lane: hub API | Needs first: all feature routes merged (waves A to E)
Hot files: hub/api.go (one added line), ops-kit/ci/changes.sh, .github/actions/changes/action.yml, .github/workflows/pm2go.yml, hub/ui/core.js and style.css (footer link)

## Decisions

- 2026-12-01: the route check reads the source with go/ast (all non-test files of the hub package) instead of the regexp over a file list that `TestRouteMatrixCoversEveryRoute` uses. Why: that list misses newer route files (status page, config, install); a new route file must not be able to hide from the check.
- 2026-12-01: API tokens have a role cap, not scopes, so the spec has `bearerToken` plus `x-pm2go-role`, no scope list. Why: it is how the hub works.
- 2026-12-01: new detector flag `pm2go_api` (an eighth line after `repo_wide`) gates the stale-collection step. Why: the step needs only spec, collection and generator; `test_changes.sh` pins the first seven lines, the new flag has its own cases.
- 2026-12-01: no new Go dependency; the spec reader and the generator use `go.yaml.in/yaml/v3`, already a direct dependency.

## Log

- 2026-12-01: spec, route check, generator, collection, route `GET /api/openapi.yaml`, footer link, CI step, docs written.

## Handoff

- Response bodies of many routes are still `type: object`; tighten them route by route.
- The external validator run is not done in this session (the download of a validator was not allowed); run one locally, for example `npx @redocly/cli lint servers/pm2go/hub/openapi.yaml`.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- OpenAPI spec, generated Postman collection and CI route check (#143)
