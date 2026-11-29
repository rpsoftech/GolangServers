# CI hygiene

How the workflows decide what to run, and what they check besides tests. Issue #144.

## Change detector

`ops-kit/ci/changes.sh` prints `docs_only`, `pm2go`, `utility`, `servers_other`, `workflows` as `name=true|false` lines. It reads `git diff --name-only <base>...<head>` or, with `--stdin`, a list of paths (used by the tests). The local composite action `.github/actions/changes` wraps it: on pull requests it diffs against the base branch; on every other event (push to `main`, tag, manual run) all code flags are true, so nothing is skipped on `main`.

Rules (the tests in `ops-kit/ci/test_changes.sh` pin them):

- `go.mod`, `go.sum`, `utility/deploy/` and anything under `.github/workflows/` or `.github/actions/` mean **everything**: all code flags true.
- `docs_only` is true when every file is under `docs/`, a `*.md` file, `LICENSE` or a GitHub template.
- `pm2go` is `servers/pm2go/**` or `docs/knowledge-base/pm2go*`. `utility` covers the shared packages, `servers_other` other servers and `apps/`.
- An empty list counts as everything (when in doubt, run all).
- `ops-kit/` scripts and other `.github` files set no flag: the lint jobs below always run.

The detector is a plain script on purpose: no third-party action to trust or update. The detector tests run in CI as the job `change detector tests`.

## What runs when

| Job | Workflow | Runs |
|-----|----------|------|
| `repo (vet and test ./...)`, `govulncheck` | `ci.yml` | unless `docs_only` |
| `mysql-backup-exe` (matrix and windows) | `ci.yml` | when `utility` or `servers_other` |
| `change detector tests`, `actionlint`, `shellcheck`, `compose validation` | `ci.yml` | always |
| `format, vet, test, build`, `dashboard JS unit tests`, `tests on windows`, `hub image` | `pm2go.yml` | when `pm2go` or `utility` (pm2go imports shared packages) |

Job names are unchanged, so existing required checks keep working. A skipped job reports as skipped, which branch protection accepts.

## Aggregate checks and branch protection

`ci-ok` (in `ci.yml`) and `pm2go-ok` (in `pm2go.yml`) always run, `need` every other job of their workflow, fail when one failed or was cancelled and accept skipped. A workflow cannot wait for a job of another workflow, so there are two. **Owner action** (not done by code): in the branch protection of `main`, require `ci-ok` and `pm2go-ok` instead of the individual jobs. The advisory `tests on windows` job is not part of `pm2go-ok`.

## Lint and security jobs

- `govulncheck`: `go run golang.org/x/vuln/cmd/govulncheck@<pinned> ./...`, so `go.mod` stays untouched. Bump the pinned version in `ci.yml` when a new release comes out (it only changes the tool, not the code).
- `actionlint`: a pinned release binary; the SHA-256 from the release's checksum file is compared before it runs. Update version and checksum together.
- `shellcheck`: every tracked `*.sh` under `ops-kit/` and `servers/pm2go/deploy/`.
- `compose validation`: `docker compose config -q` for every tracked compose file with a dummy env file (overlays together with their base file).

Findings in existing code are fixed. An allow-list entry needs a narrow scope (one line or one rule), a reason and an expiry note in a comment next to it; blanket ignores are not accepted. Current allow-list: none.

## Dependabot and PR template

`.github/dependabot.yml`: `gomod` grouped (minor and patch in one monthly PR, majors separate), `github-actions` grouped, `docker` and `docker-compose` for `servers/pm2go/deploy`. The config is checked by GitHub itself when it is pushed (the Dependabot tab reports a schema error). `.github/pull_request_template.md` has a required "Not tested locally" section.
