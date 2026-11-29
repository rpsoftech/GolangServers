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

A demo line.
