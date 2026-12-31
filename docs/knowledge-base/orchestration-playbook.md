# Orchestration playbook (parallel sessions)

How this repository is worked on by many sessions at once, so a new coordinator or a new project can repeat it without the original conversation. The pm2go project (#88 and issues #89 to #160) was built this way. Keep this file current: any rule or lesson learned while coordinating goes here in the same PR as the change.

## Roles

- **Coordinator**: one session. Owns the roadmap issue, creates issues, starts sessions, merges conflicts between parallel PRs when asked, regenerates `docs/knowledge-base/graph/*`, ticks `pm2go-status.md`, cleans up after merges. Does not implement features itself.
- **Worker sessions**: one per issue, each in its own git worktree and branch. Read the issue, work only on its files, open one PR, report briefly.
- **Reviewer (the owner)**: approves and merges PRs. Only the owner merges `main`.

## Branch and PR flow

1. PRs target `main`. Every push to `main` releases the changed components to STAGING, so a PR must be complete and green before the merge, and states its release impact.
   The first phase of pm2go used an integration branch instead (`feat/pm2go-process-manager`, merged through PR #88 on 2026-12-02 and deleted). That suits a large new component that should reach `main` once; pm2go work since then goes to `main` directly.
2. Worker branch is cut from the PR's base branch with a plain name (`feat/<topic>`, `fix/<topic>`). No random suffixes, no tool names: renaming a pushed branch closes its PR.
3. PR title is a conventional commit (`feat(pm2go): ...`), body contains `Closes #N`, and the PR template sections (checklist, release impact, "Not tested locally") are filled honestly. GitHub closes the issue when the PR merges into `main`. It does not do that for another base; `pm2go-close-issues.yml` did it for the integration branch and has nothing to do now.
4. Merge PRs one at a time. After each merge the others may conflict; the worker merges `main` into its branch, keeps both sides, reruns tests and pushes. Squash merges make stacked branches conflict, so never stack PRs.
5. After merging: delete remote and local branches, remove worktrees (`git worktree remove`, `git worktree prune`), delete GitHub Actions caches of closed PR refs (`gh cache delete --all --ref refs/pull/N/merge`, `--ref refs/heads/<branch>`), archive the worker session.

## Avoiding conflicts

- One status file per issue: `pm2go-work/<NNN>-*.md`. Workers never edit `pm2go-work-log.md`, `pm2go-status.md` or generated `graph/*`.
- New behaviour goes in a new file (code and doc). Existing hot files (`hub/api.go`, `hub/server.go`, `hub/migrations.go`, `common/types.go`, `common/proto.go`, `agent/agent.go`, `cli/commands.go`, `daemon/proc.go`, `hub/ui/index.html`) get small additive edits only.
- Reserve resources up front in the issue: hub migration versions (set-based runner, one number per issue), file ownership, workflow file names.
- Pick a wave of issues that touch different areas (daemon, hub backend, hub UI, CLI, new directories, CI). Do not start two issues that both rewrite the same file.
- A go.mod change releases every component on `main`: no new dependencies unless the issue says so.

## Worker prompt checklist

Every `start_session` prompt:

1. First line: `FIRST ACTION: invoke the caveman:caveman skill (level full)` and keep caveman for every reply and the final report. Commits, PR text, issue text, docs and code comments stay normal prose.
2. Issue number and `gh issue view N` (the issue carries the spec and the "How to work on this" rules).
3. Files the session owns and files other running sessions own.
4. Branch name, PR base, PR title, `Closes #N`.
5. Done means: tests with `-race`, `gofmt`, `go vet` (also `GOOS=windows`, `GOOS=darwin`), both CI workflows green on the head including `ci-ok`, `main` merged in before the PR and before reporting done.
6. Rules: no AI mention anywhere, no co-author trailers, commits by the repo owner only, no publishing, no tags, clean up test processes.

Check the first report of each session for caveman style and remind once if it slipped.

## Rules for CI cost

Many sessions push often, so CI must run only what a change needs.

- The change detector (`ops-kit/ci/changes.sh`, wrapped by `.github/actions/changes`) decides per PR which jobs run. Docs-only changes skip heavy jobs. `go.mod`, `go.sum`, `utility/deploy/` and workflow changes run everything. Pushes to `main` and tags always run everything.
- Required status for branch protection is the aggregate `ci-ok` job (and `pm2go-ok`), never the individual jobs, so skipped jobs do not block a merge.
- Scope each job by what it can break: pm2go jobs only for pm2go paths; repo-wide `go vet ./...` and govulncheck only when code outside pm2go changed; Windows tests and image smoke test only for pm2go runtime paths; SDK tests only for the SDK paths (own workflow with path filters).
- A new workflow must use path filters or the detector from the start. Show in the PR how it behaves for a docs-only change.
- Tests must not depend on timing, socket buffer sizes or the current second: runners are slower and more loaded than laptops. See `lessons.md`.
- Pin action versions. `ubuntu-latest` moves (it became Ubuntu 26.04 and dropped Python 3.9 builds): pin the runner image when a job needs an old toolchain.

Details and the demonstration runs are in [ci-hygiene.md](ci-hygiene.md).

## Coordinator tooling notes

Things that cost time while running the sessions. They are about the tools, not about pm2go.

- **Merging.** The auto-mode classifier blocks scripts that merge several PRs in one command. Run one `gh pr merge <n> --squash --delete-branch` per command, only after `gh pr view <n> --json mergeStateStatus` is `CLEAN` and `gh pr checks <n>` shows nothing pending or failing. The state is `UNKNOWN` right after a push or a merge: wait.
- **Conflicts after a merge.** The remaining PRs usually conflict in the `README.md` index. Send the owning session: merge `origin/main`, keep both sides' rows, push, wait for green. It can happen twice in one wave.
- **Check scope.** Compare a PR's changed files with its issue before merging. A session may open an extra PR (the CI scoping PR #160 turned out to be wanted; check each time).
- **Archiving sessions.** `archive_session` input is rewritten by a hook: repeat the call with exactly the input quoted in the refusal. It refuses while the session is still working, so archive after its last turn ends. Archive only after the PR merged.
- **Cleanup after a merge.** Remove the worktree (`git worktree remove`, `git worktree prune`), local branches, remote branches (merge with `--delete-branch`) and the Actions caches of closed refs. Keep caches of `main` and of open PRs. Never touch directories outside the repository.
- **GitHub calls can hang.** Wrap them in `timeout`, retry once, run slow cleanups in the background. See `lessons.md`.
- **Worker notes are not proof.** "CI running" and "stale event" notes are noise: read the PR state yourself.
- **Waiting.** The shell tool blocks a leading `sleep`; poll in a loop that checks the condition instead.
- **Timers.** A scheduled start (`CronCreate`) lives only in the app session that created it, is not written to disk and dies when the app closes. Use one timer per machine and delete the old one when the coordinator moves. A timer prompt may only start sessions; the classifier refused one that also merged and archived.
- **Moving the coordinator.** A session cannot be transplanted. Set up the other machine from [coordinator-setup.md](coordinator-setup.md) and start from [coordinator-handover.md](coordinator-handover.md).
- **Close-out report.** After each wave, report in the owner's format: done, pending, what could improve, bugs and risks, what is ready to start next. Use the template in `coordinator-handover.md`.

## Documentation rule

Everything decided or learned goes into the knowledge base in the same change, not into chat:

- Behaviour of a component: its `pm2go-<topic>.md` (new file for new features, in-place corrections for old ones).
- Practices for this or other projects: [engineering-practices.md](engineering-practices.md) with a status per practice.
- Surprises and failures: [lessons.md](lessons.md), dated, with what happened, why, what to do.
- Coordination rules and the way sessions work: this file.
- Release and deploy: [release-pipeline.md](release-pipeline.md), [pm2go-deploy.md](pm2go-deploy.md), [pm2go-ops-kit.md](pm2go-ops-kit.md).
- Index of all files: [README.md](README.md). Add new files there.

A PR that changes behaviour, a workflow or a rule without touching the matching doc is incomplete.

## Using this in another project

Copy this file, `pm2go-work/` (README, TEMPLATE, board.sh), `ops-kit/ci/` and the PR template. Create a roadmap issue with checkboxes, one issue per piece of work with a "How to work on this" section, and, for a large new component, an integration branch with a single review PR to the release branch.
