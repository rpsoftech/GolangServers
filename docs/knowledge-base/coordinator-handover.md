# Coordinator handover

For a new coordinating session. State changes fast: read the live state first (`gh pr list`, roadmap issue #146, `pm2go-work/board.sh`), then use this file for what does not change. Setup of a new machine: [coordinator-setup.md](coordinator-setup.md). Rules: [orchestration-playbook.md](orchestration-playbook.md).

## State on 2026-12-02

- Integration branch `feat/pm2go-process-manager` holds waves A to E (PRs up to #214). The only open PR is #88 (integration branch to `main`), waiting for the owner's review.
- Open for sessions: #211 (flaky `TestEndToEnd` restart check). Deferred: #201 (backup upload to the owner's file server). For the owner: #106 (manual verification on real infrastructure), review and merge of #88, GHCR package visibility after the first image publish.
- Everything else planned is merged. Project overview: [pm2go-project-report.md](pm2go-project-report.md). History of the waves: [pm2go-next-wave.md](pm2go-next-wave.md). Ideas not yet issues: [pm2go-assessment.md](pm2go-assessment.md) and the "later" row of the report.

## Standing instructions from the owner

- Every session (coordinator, workers) replies in caveman mode, level full; first action is the `caveman:caveman` skill. Commits, PR and issue text, docs and code comments stay normal prose.
- Never mention Claude, Anthropic or any AI tool anywhere (commits, PRs, issues, branch names, tags, code comments). No co-author trailers. Commits only by the owner's git identity.
- Worker PRs target the integration branch, never `main`, and contain `Closes #N`. Merge one PR at a time when green. After merges clean up sessions, branches, worktrees and caches (local and remote).
- Keep CI cheap: it must run only what a change needs (change detector, aggregate checks `ci-ok`, `pm2go-ok`, `sdks-ok`).
- Everything learned or decided goes into `docs/knowledge-base/` in the same change.
- Do not add Go dependencies without need: a `go.mod` change releases every component on `main`. Never publish, push tags or run `utility/deploy` without `-dry-run`.

## Start prompt for the new session

> Caveman full. Read `CLAUDE.md`, `docs/knowledge-base/orchestration-playbook.md`, `coordinator-handover.md` and `pm2go-project-report.md`. Run the pre-flight from `pm2go-next-wave.md`. Report the state in the close-out format and wait for my decision before starting sessions.

## Close-out report template

1. **Done** since the last report (issues and PR numbers).
2. **Pending** (open issues, owner tasks, deferred items).
3. **Could improve** (ideas, with priority).
4. **Bugs and risks** (known failures, flaky tests, release risks).
5. **Ready to start** (issues with prompts ready, reserved migration versions, files each session owns).
6. **Cleanup done** (sessions archived, branches, worktrees, caches).
