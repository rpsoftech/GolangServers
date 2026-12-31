# Lessons

Short dated notes about things that surprised us. Add a note when something cost time and the cause was not obvious; keep each one to a few lines: what happened, why, what to do now. Newest at the bottom.

## 2026-11 PRs into a non-default branch do not auto-close issues

`Closes #N` only closes an issue when the PR merges into the default branch. pm2go feature PRs merge into the integration branch first, so their issues stayed open. Now `.github/workflows/pm2go-close-issues.yml` closes the referenced issues when such a PR merges into `feat/pm2go-process-manager`. Do not close those issues by hand.

## 2026-11 A change under `utility/deploy/` releases every component

The release workflow treats `utility/deploy/` (the release tool itself) like `go.mod`: it cannot know which components the change affects, so it releases all of them to STAGING on the next push to `main`. Same for any `go.mod` or `go.sum` change, which is why Dependabot updates are grouped and monthly (see `release-pipeline.md`).

## 2026-11 Squash merges make stacked branches conflict

After the base PR is squash-merged, a child branch still carries the old commits and conflicts with its siblings. Rebase with `git rebase --onto origin/<base> <old base commit>`, or merge the integration branch into the child before opening its PR.

## 2026-11 CI runners differ from laptops

Runners are slower and more loaded, and have different socket buffer sizes. Tests that passed on a laptop failed on timing or on how much a socket accepts before blocking. Do not use short fixed timeouts and do not depend on buffer sizes or on the wall clock second; wait for a condition with a generous deadline, and use a past time instead of "now" in fixtures.

## 2026-11 The first Docker build happened in CI

The hub image was never built locally before the workflow ran it, so Dockerfile and context mistakes showed up only as red CI runs. Build the image locally (or use a draft PR) before relying on the smoke test; the compose files are now validated in CI as well.

## 2026-11 `go.mod` changes release everything

A new dependency, even a test helper, makes the next push to `main` release every component. Issues say explicitly when a `go.mod` change is allowed. Tools run through `go run <module>@<version>` (for example `govulncheck`) keep `go.mod` untouched.

## 2026-11 A required check that is skipped must still report

A job skipped by `if:` counts as success for branch protection, but a whole workflow skipped by `paths:` never reports, so a required check from it stays "pending" forever. The path filter on pull requests was replaced by the change detector plus an aggregate job (`ci-ok`, `pm2go-ok`) that always runs. See `ci-hygiene.md`.

## 2026-11 Compare a measurement with a measurement of the same thing, not with the wall clock

`TestTracingEndToEnd` compared the hub's p95 and rps with numbers the test client measured around its own HTTP calls. On a loaded machine the client adds its own scheduling delay, so p95 was off by 15 to 50 percent and the test failed in 26 of 56 runs under CPU load (it passed on a laptop and mostly on CI). Now the p95 is compared with the durations of the stored traces (the same measurement), the client's numbers are only an upper bound, rps is checked against the window the hub reports, and counts are waited for with `eventually`. Other causes found in the same audit: a fixed sleep to "let the watcher take its first snapshot" (write the file again until the restart shows), a "stopped falling" rule for a descriptor count (wait for the limit itself), a temp-file check made while the state writer was still writing (wait for none), a background writer still running when `t.TempDir` is removed (stop it in a cleanup), and 2 to 10 second deadlines on waits for a positive event (use 60 s; a fast machine never waits for it). Sleeps that check that something does *not* happen are fine on slow machines; they only get less sensitive. To find such flakes, run the test binary in several parallel processes next to CPU burners (see `pm2go-testing.md`).

## 2026-11 The Go 1.22 router rejects overlapping wildcard routes at startup

`DELETE /api/alerts/{key}/ack` conflicts with `DELETE /api/alerts/rules/{id}` (the path `/api/alerts/rules/ack` matches both and neither is more specific), and the hub panics while registering routes, so the first test that builds the handler fails. Put the verb in a different segment shape instead (`POST /api/alerts/{key}/unack`). Run any test that builds `API.Handler()` after adding a route with a wildcard in the second segment.

## 2026-12 Run the Linux checks in Docker before trusting a fake

Features tested only with fakes or on a Mac passed here too once run for real (`pm2go-linux-verify.md`), but the ACME path could not even be pointed at a test CA, and one check assumed that the kernel balances `accept` over a shared socket (it does not). Check what a real run can prove (socket inodes, not answer spread) and keep a run script (`servers/pm2go/verify/run.sh`) so the check is repeatable.

## 2026-12 A hub started for a manual check writes to the real home

`pm2go hub` keeps its state in `~/.pm2go-hub` unless `PMGO_HUB_HOME` is set (`PMGO_HOME` is the daemon's directory, a different variable). A manual run with only `PMGO_HOME` created a hub database and secret key in the user's real home. Set `PMGO_HUB_HOME` to a temp directory before every manual hub run.

## 2026-12 Tests must not assume sh or sleep in PATH on Windows

`go test ./servers/pm2go/...` failed on Windows machines without Git Bash in PATH, because CLI and validation tests used `sleep` and `sh` as commands that must exist. The tests now copy the test binary into a temp directory under the wanted name and put that directory first in PATH (`commandOnPath` in `cli` and `common`), so they behave the same on every OS and need no external tool. `TestDefaultDial` skips on Windows (dialing a unix socket in the temp dir fails there).

## 2026-12 Merging parallel PRs makes the shared index file conflict every time

Every feature PR adds a row to the `README.md` index of the knowledge base. After each merge the remaining open PRs conflict in that one file, sometimes twice in one wave. The fix is always the same: merge the integration branch, keep both sides' rows. Tell the owning session to do it and do not resolve it for them. Prefer rows in alphabetical order so the merge is mechanical, and merge PRs one at a time.

## 2026-12 GitHub calls from the coordinator machine can hang

`gh cache delete` on large caches and some `gh issue` calls stalled for minutes with `TLS handshake timeout`. A stuck foreground call blocks the whole session. Wrap every `gh` call in `timeout 30` to `timeout 90`, retry once, run slow cleanups in the background, and delete caches per closed ref (`refs/pull/N/merge`, `refs/heads/<branch>`) instead of listing all caches.

## 2026-12 "CI is running" is not done

Worker sessions reported a PR as open while checks were still pending, and later reported "stale event" notes about checks that had long passed. Trust `gh pr view <n> --json mergeStateStatus` and `gh pr checks <n>`: merge only when the state is `CLEAN` and nothing is pending or failing. Right after a push or a merge the state is `UNKNOWN`; wait.


- **No heavy work in `init()` of a package the CLI links** (December 2026). The hub package hashed a password with Argon2id at init, and the CLI links the hub, so `pm2go version` took 55 s on a VM with slow page faults. Check `GODEBUG=inittrace=1 pm2go version`: the sum of init clock times must stay in single digit milliseconds. Do expensive setup lazily (`sync.Once`).

## 2026-12 A Windows service cannot send Ctrl+Break to a child by itself

`GenerateConsoleCtrlEvent` only reaches processes that share the caller's console, and a service has no console. pm2go starts each child with `CREATE_NEW_PROCESS_GROUP | CREATE_NO_WINDOW` (its own windowless console) and sends the event from a short helper (`pm2go __ctrlbreak <pid>`) that attaches to that console first. Also: a Job Object with `KILL_ON_JOB_CLOSE` ends the children when the daemon dies, so a clean daemon exit must clear the flag before the next daemon adopts them. See `pm2go-windows.md`.

## 2026-12 New advisories can turn main red without a code change

Main failed the govulncheck job (and so `ci-ok`) on a docs-only-risk commit because new advisories (GO-2026-7037, 7039, 7049, 7051, 7052) appeared for `golang.org/x/net` v0.63.0 and the Go standard library. Nothing in the code had changed. Check which Go the job really uses before bumping: the job installs the latest 1.26 patch (`go-version: "1.26"`), so a new patch release (1.26.12) fixes the standard library part, but only with `check-latest: true` on `setup-go` (the runner image caches an older patch and uses it otherwise, which kept the job red at 1.26.11). Then only `golang.org/x/net` needed `go get golang.org/x/net@v0.64.0`. The `go` line in `go.mod` stays at the floor. Reproduce locally with the same toolchain (`GOTOOLCHAIN=go1.26.12 bash ops-kit/ci/govulncheck.sh`), not your newest local Go, or the report lists advisories CI never sees. A `go.mod` change releases every component to STAGING, so keep such a fix to the one module.

## 2026-12 Start a Windows child as another account through os/exec, not around it

`SysProcAttr.Token` makes os/exec call `CreateProcessAsUser`, so the suspended start, the Job Object assignment, `CREATE_NEW_PROCESS_GROUP` and the inherited log handles of #226 keep working unchanged. `CreateProcessWithLogonW` looks simpler but cannot be reached through `exec.Cmd`, would have forced a second start path and gives no inheritable log handles. The catches: `CreateProcessAsUser` needs `SeAssignPrimaryTokenPrivilege`, which LocalSystem has and an elevated administrator does not; a logon token must stay open until the process exists (a map keyed by the `exec.Cmd` closes it after `Start`); and a stop command of an app adopted after a daemon restart has no credential in memory, so anything that applies a credential must be able to resolve it again from the saved config. DPAPI user scope cannot be used when an operator seals the secret and the service opens it: use machine scope and protect the directory with an ACL.

## 2026-12 "Online" with an empty log is usually output buffering, and a service has another PATH

A Python app on Windows looked started but dead. The log was empty because Python buffers stdout when it is a file. The CLI also accepted `"interpreter": "python"` with the user's PATH while the service looked it up in the machine PATH. Tests used absolute paths and a helper that flushes, so neither showed. Test a new runtime with a script that prints once and stays up, with a daemon PATH that lacks the program. See `pm2go-python.md`.

## 2026-12 A Go program that waits in `init` gets no Ctrl+Break on Windows

A Windows test program waited for `os.Interrupt` inside an `init` function and never got it, so pm2go killed it after `kill_timeout`. It looked like a fault of the new cross-session start. The event handler runs on a thread that Windows creates, and the Go runtime holds such calls back until every `init` has returned. Start test programs from `TestMain`. A control case (the same program started the ordinary way) showed that the start was not the cause: add one before changing the product.

## 2026-12 `command | grep -q` under `pipefail` fails at random

The hub image smoke test failed with exit code 141 although the hub was healthy and had printed its keys. `grep -q` stops reading at the first match; when `docker logs` still has a line to write it gets SIGPIPE, and `set -o pipefail` turns that into a failed step. Whether it happens depends on timing, so a rerun often passes. Store the output first and search that: `logs=$(docker logs hub 2>&1)`, then `grep -q "text" <<<"$logs"`. `pm2go-image.yml` still has one such line: a change to that file publishes a new hub image to STAGING, so fix it together with the next hub change.
