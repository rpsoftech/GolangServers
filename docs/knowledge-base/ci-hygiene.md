# CI hygiene

How the workflows decide what to run, and what they check besides tests. Issue #144.

## Change detector

`ops-kit/ci/changes.sh` prints `docs_only`, `pm2go`, `utility`, `servers_other`, `workflows`, `pm2go_runtime`, `repo_wide`, `pm2go_api` as `name=true|false` lines. It reads `git diff --name-only <base>...<head>` or, with `--stdin`, a list of paths (used by the tests). The local composite action `.github/actions/changes` wraps it: on pull requests it diffs against the base branch; on every other event (push to `main`, tag, manual run) all code flags are true, so nothing is skipped on `main`.

Rules (the tests in `ops-kit/ci/test_changes.sh` pin them):

- `go.mod`, `go.sum`, `utility/deploy/` and anything under `.github/workflows/` or `.github/actions/` mean **everything**: all code flags true.
- `docs_only` is true when every file is under `docs/`, a `*.md` file, `LICENSE` or a GitHub template.
- `pm2go` is `servers/pm2go/**` or `docs/knowledge-base/pm2go*`. `utility` covers the shared packages, `servers_other` other servers and `apps/`.
- `pm2go_runtime` is code that ships in the binary or image: `servers/pm2go/{agent,cli,common,daemon,deploy,e2e,hub}/` and `main.go`. `sdk/` and pm2go docs set `pm2go` only.
- `repo_wide` is any non-docs change outside `servers/pm2go`, `ops-kit/` and `.github/` (including a top-level file nobody mapped). A pm2go-only change cannot break other packages, so it leaves `repo_wide` false.
- An empty list counts as everything (when in doubt, run all).
- `pm2go_api` is the OpenAPI spec, the Postman collection or its generator under `servers/pm2go/hub/` (`openapi.yaml`, `postman/`, `tools/postmangen/`), or everything. It gates only the step `Postman collection is current` of `pm2go.yml` (regenerate, fail when `git status` shows a change); the route check is a normal Go test. A docs-only change, even to `pm2go-api.md`, leaves it false, so the step is skipped. `test_changes.sh` reads the first seven lines in its table and checks `pm2go_api` in separate cases (issue #143).
- `ops-kit/` scripts and other `.github` files set no flag: the lint jobs below always run.

The detector is a plain script on purpose: no third-party action to trust or update. The detector tests run in CI as the job `change detector tests`.

## What runs when

| Job | Workflow | Runs |
|-----|----------|------|
| `repo (vet and test ./...)`, `govulncheck` | `ci.yml` | when `repo_wide` (skipped for pm2go-only, docs-only, ops-kit-only and `.github`-only changes; `pm2go.yml` covers pm2go, so a vulnerable dependency is caught by the next non-pm2go-only PR or a `go.mod` change, which counts as everything) |
| `mysql-backup-exe` (matrix and windows) | `ci.yml` | when `utility` or `servers_other` |
| `change detector tests`, `actionlint`, `shellcheck`, `compose validation` | `ci.yml` | always |
| `format, vet, test, build`, `dashboard JS unit tests` | `pm2go.yml` | when `pm2go` or `utility` (pm2go imports shared packages) |
| `tests on windows`, `hub image` | `pm2go.yml` | when `pm2go_runtime` or `utility` (not for `sdk/` or docs only) |

Job names are unchanged, so existing required checks keep working. A skipped job reports as skipped, which branch protection accepts.

## Aggregate checks and branch protection

`ci-ok` (in `ci.yml`), `pm2go-ok` (in `pm2go.yml`) and `sdks-ok` (in `pm2go-sdks.yml`, issue #171) always run, `need` every other job of their workflow, fail when one failed or was cancelled and accept skipped. A workflow cannot wait for a job of another workflow, so there are three. `pm2go-ok` includes `tests on windows` since it became blocking (see below).

**Owner action** (not done by code): in the branch protection of `main` require `ci-ok` and `pm2go-ok` instead of the individual jobs. Do not require `sdks-ok`: `pm2go-sdks.yml` has a `paths` filter, so on a pull request that touches no SDK path the workflow does not start and a required `sdks-ok` would stay "expected" forever and block the merge. `sdks-ok` is the single status to read on a pull request that touches the SDKs, and the one to require if the workflow ever gets an always-run trigger (for example the change detector instead of `paths`). The SDK jobs only matter on `main` after a merge when SDK paths changed, and the pull request that changed them already ran the workflow.

## Runner images

Every job pins its image: `ubuntu-24.04` and `windows-2025`, never `ubuntu-latest` or `windows-latest`. Reason: `ubuntu-latest` moved to Ubuntu 26.04 and dropped Python 3.9 builds, which broke the SDK workflow (#156), and a moving image breaks a green workflow without any change in the repository.

When to move: when GitHub announces the deprecation of an image (it gives a few months' notice), or when a job needs a newer toolchain than the image has. Move all workflows in one change, in a pull request of its own, change `ubuntu-24.04` everywhere with one search, and watch the first run on the new image. Python 3.9 (the oldest supported SDK version) needs a setup-python build for the new image first: check the `actions/python-versions` manifest before moving the SDK workflow. The Windows image follows the same rule.

## Windows job policy

`tests on windows` (`pm2go.yml`) was non-blocking (`continue-on-error`) while it stabilised. Evidence on 2026-11-30: of the last 40 runs of the `pm2go` workflow, the job succeeded in 14 consecutive runs (skipped and cancelled runs ignored; the two earlier failures were `TestResolveSecretForms` on an old head, fixed since). Threshold is 10, so it is now **blocking** and part of `pm2go-ok`. If it turns flaky, fix the test; do not put `continue-on-error` back without writing the reason and a re-check date here. `mysql-backup-exe (windows build and test)` in `ci.yml` was already blocking.

## Grouped Dependabot pull requests (process)

1. Wait for the pull request's checks (`ci-ok`, `pm2go-ok`). Dependabot runs the same workflows; docs-only and unrelated jobs skip themselves.
2. `gomod` group: read the changelog of every major or security entry. A `go.mod` change makes the release workflow release every component on `main`, so merge it in a quiet moment and expect that release.
3. `github-actions` group: look at the changed `uses:` lines only; keep action versions pinned to a major tag. If actionlint or a runner image change is part of it, run the workflow once manually.
4. A red check is fixed on the Dependabot branch (comment `@dependabot rebase` after a base change) or the group is split with `@dependabot ignore` for the failing dependency, with the reason written in the pull request.
5. Merge into the integration branch first when one is open; otherwise into `main` with the squash button. Never merge a red `ci-ok` or `pm2go-ok`.

## Lint and security jobs

- `govulncheck`: `ops-kit/ci/govulncheck.sh` runs `go run golang.org/x/vuln/cmd/govulncheck@<pinned> ./...`, so `go.mod` stays untouched, and fails on every vulnerability the code calls except entries of `ops-kit/ci/govulncheck-allow.txt` (id, reason, expiry month; an expired entry fails the job). The job uses the latest Go 1.26 patch release, because the `go.mod` floor `go 1.26.0` has dozens of fixed standard library vulnerabilities: raising that floor (and the Go version of `release.yml` and `builder.yml`) is a `go.mod` change that releases every component, so it is a separate decision for the owner. Bump the pinned tool version in the script when a new release comes out.
- `actionlint`: a pinned release binary; the SHA-256 from the release's checksum file is compared before it runs. Update version and checksum together.
- `shellcheck`: every tracked `*.sh` under `ops-kit/` and `servers/pm2go/deploy/`.
- `compose validation`: `docker compose config -q` for every tracked compose file with a dummy env file (overlays together with their base file).

Findings in existing code are fixed. An allow-list entry needs a narrow scope (one line or one rule), a reason and an expiry note in a comment next to it; blanket ignores are not accepted. Current allow-list: `GO-2026-6278` (gorilla/websocket v1.5.3, fix only on an unreleased commit, expires 2027-02); in `.github/actionlint.yaml` two shellcheck style findings in `pm2go-image.yml`, left to the ops-kit change (#141) that rewrites it (expires 2027-01).

## Dependabot and PR template

`.github/dependabot.yml`: `gomod` grouped (minor and patch in one monthly PR, majors separate), `github-actions` grouped, `docker` and `docker-compose` for `servers/pm2go/deploy`. The config is checked by GitHub itself when it is pushed (the Dependabot tab reports a schema error). `.github/pull_request_template.md` has a required "Not tested locally" section.

## Soak, chaos and fuzz workflow (#166)

`pm2go-soak.yml` runs the soak and load test, the chaos tests and the fuzz targets. Triggers: weekly schedule, manual dispatch, and pull requests whose changed paths are the soak and chaos test files, `fuzz_test.go` files, fuzz corpora or the workflow itself (a `paths` filter, like `pm2go-sdks.yml`). It has no aggregate job and is not part of `pm2go-ok` or `ci-ok`; do not require its checks in branch protection. Details: `pm2go-load.md`.
