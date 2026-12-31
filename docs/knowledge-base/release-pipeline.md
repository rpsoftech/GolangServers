# Release pipeline knowledge base

Reference for `utility/deploy` and `.github/workflows/release.yml`.

## Build order

`releaseAll` in `utility/deploy/main.go` runs in three phases:

1. **Resolve versions**: one lookup per component, in parallel.
2. **Build**: builds are grouped by target (GOOS/GOARCH). Go caches compiled packages per GOOS/GOARCH, so the components of one target build one after another and reuse the compiled libraries; up to `-parallel` (default 3) target groups build at once.
3. **Publish**: only if every build succeeded. Uploads and KV writes run up to 4 at a time. A key-value call that gets no answer in 30 seconds, a 429 or a 5xx is tried 3 times in all.

A failed build publishes nothing. Before this change, a failure on a late target left earlier targets live at the new version.

## Limits

Only `linux_amd64` and `windows_amd64` have several components, and `linux_arm64` is shared by `soham-whatsapp-client` and `pm2go`. The other four targets belong to `soham-whatsapp-client` alone, so each recompiles its dependencies. A warm build cache across runs helps more than any ordering.

Measured on an 8-core Mac, cold cache, `-component all -dry-run`: `-parallel 1` 130 s, targets in parallel (`-parallel 3`) 109 s. Building targets one at a time with components in parallel inside a target was slower (152 s vs 133 s): the CPU was already saturated.

## CI build cache

`release.yml` uses `actions/cache` with a key that ends in `github.run_id`, and `restore-keys` that load the newest earlier cache. `setup-go`'s own cache is off (`cache: false`).

Why: an `actions/cache` entry is saved only when its exact key does not exist yet, and `setup-go` works the same way. A push to main builds only the changed components. If such a run was the first under a given `go.sum`, the saved cache held only those targets, and later runs hit that key and never added the other targets. The Go cache itself keeps every GOOS/GOARCH side by side and never evicts one for another (checked locally: linux 18 s cold, 2 s again after windows and darwin builds).

## Notes

- `-ldflags` only affects linking, so different `-X main.version` values per component do not invalidate cached compiled packages.
- Build output is captured per build and printed in one piece so parallel builds do not interleave.
- GitHub runners have 4 vCPUs (public repo) or 2 (private). `go build` already uses all cores, so keep `-parallel` at 3 or lower.

## pm2go

`pm2go` (`./servers/pm2go`, linux amd64 and arm64) is a component like the others. The deploy tool injects `-X main.version=<N>`, which `servers/pm2go/main.go` copies into `cli.Version`, so the published number, `pm2go version` and the agent's hello are the same. Hosts update from these releases; see `pm2go-ota.md`. Any change under `servers/pm2go`, `utility/updater` or the packages they import releases `pm2go` to STAGING on the next push to `main`.

## pm2go hub image

The pm2go hub Docker image follows the same STAGING and PRODUCTION model through `.github/workflows/pm2go-image.yml`: a push to `main` that touches `servers/pm2go` publishes `ghcr.io/<owner>/pm2go-hub:staging`; production is a manual promotion of a published staging image (workflow dispatch or tag `release/PRODUCTION/pm2go-hub/<version>`). The staging build is also tagged `:sha-<commit>` (full commit id, immutable); `:latest` is never published and the `ops-kit` workflow fails if a workflow file mentions it. Base images are pinned by digest. Details: `pm2go-deploy.md`, section "Image channels"; the update script, timer and watchdog that consume the tags: `pm2go-ops-kit.md`.

## Dependency PRs

A `go.mod` or `go.sum` change releases every component to STAGING when it lands on `main`. Dependabot therefore opens one grouped PR per month (`.github/dependabot.yml`); majors come separately. Rules:

- When two dependency PRs conflict, close them and combine the updates in one branch: apply the version changes, run `go mod tidy` to regenerate `go.sum`, run the tests, open one PR. Never edit `go.sum` by hand or resolve its conflict markers.
- Read the log of a red dependency PR before blaming the update; the failure is often an unrelated flaky test or a moved base branch.
- State in the PR that merging releases all components, and merge it when a STAGING release of everything is acceptable.
