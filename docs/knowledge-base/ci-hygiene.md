# CI hygiene

How the workflows decide what to run, and what they check besides tests. Issue #144.

## Change detector

`ops-kit/ci/changes.sh` prints `docs_only`, `pm2go`, `utility`, `servers_other`, `workflows`, `pm2go_runtime`, `repo_wide` as `name=true|false` lines. It reads `git diff --name-only <base>...<head>` or, with `--stdin`, a list of paths (used by the tests). The local composite action `.github/actions/changes` wraps it: on pull requests it diffs against the base branch; on every other event (push to `main`, tag, manual run) all code flags are true, so nothing is skipped on `main`.

Rules (the tests in `ops-kit/ci/test_changes.sh` pin them):

- `go.mod`, `go.sum`, `utility/deploy/` and anything under `.github/workflows/` or `.github/actions/` mean **everything**: all code flags true.
- `docs_only` is true when every file is under `docs/`, a `*.md` file, `LICENSE` or a GitHub template.
- `pm2go` is `servers/pm2go/**` or `docs/knowledge-base/pm2go*`. `utility` covers the shared packages, `servers_other` other servers and `apps/`.
- `pm2go_runtime` is code that ships in the binary or image: `servers/pm2go/{agent,cli,common,daemon,deploy,e2e,hub}/` and `main.go`. `sdk/` and pm2go docs set `pm2go` only.
- `repo_wide` is any non-docs change outside `servers/pm2go`, `ops-kit/` and `.github/` (including a top-level file nobody mapped). A pm2go-only change cannot break other packages, so it leaves `repo_wide` false.
- An empty list counts as everything (when in doubt, run all).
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

`ci-ok` (in `ci.yml`) and `pm2go-ok` (in `pm2go.yml`) always run, `need` every other job of their workflow, fail when one failed or was cancelled and accept skipped. A workflow cannot wait for a job of another workflow, so there are two. **Owner action** (not done by code): in the branch protection of `main`, require `ci-ok` and `pm2go-ok` instead of the individual jobs. The advisory `tests on windows` job is not part of `pm2go-ok`.

## Lint and security jobs

- `govulncheck`: `ops-kit/ci/govulncheck.sh` runs `go run golang.org/x/vuln/cmd/govulncheck@<pinned> ./...`, so `go.mod` stays untouched, and fails on every vulnerability the code calls except entries of `ops-kit/ci/govulncheck-allow.txt` (id, reason, expiry month; an expired entry fails the job). The job uses the latest Go 1.26 patch release, because the `go.mod` floor `go 1.26.0` has dozens of fixed standard library vulnerabilities: raising that floor (and the Go version of `release.yml` and `builder.yml`) is a `go.mod` change that releases every component, so it is a separate decision for the owner. Bump the pinned tool version in the script when a new release comes out.
- `actionlint`: a pinned release binary; the SHA-256 from the release's checksum file is compared before it runs. Update version and checksum together.
- `shellcheck`: every tracked `*.sh` under `ops-kit/` and `servers/pm2go/deploy/`.
- `compose validation`: `docker compose config -q` for every tracked compose file with a dummy env file (overlays together with their base file).

Findings in existing code are fixed. An allow-list entry needs a narrow scope (one line or one rule), a reason and an expiry note in a comment next to it; blanket ignores are not accepted. Current allow-list: `GO-2026-6278` (gorilla/websocket v1.5.3, fix only on an unreleased commit, expires 2027-02); in `.github/actionlint.yaml` two shellcheck style findings in `pm2go-image.yml`, left to the ops-kit change (#141) that rewrites it (expires 2027-01).

## Dependabot and PR template

`.github/dependabot.yml`: `gomod` grouped (minor and patch in one monthly PR, majors separate), `github-actions` grouped, `docker` and `docker-compose` for `servers/pm2go/deploy`. The config is checked by GitHub itself when it is pushed (the Dependabot tab reports a schema error). `.github/pull_request_template.md` has a required "Not tested locally" section.
