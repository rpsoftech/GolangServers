# Coordinator handover

For a new coordinating session. State changes fast: read the live state first (`gh pr list`, roadmap issue #146, `pm2go-work/board.sh`), then use this file for what does not change. Setup of a new machine: [coordinator-setup.md](coordinator-setup.md). Rules: [orchestration-playbook.md](orchestration-playbook.md).

## State on 2026-12-31

- PR #88 merged to `main` on 2026-12-02 and the integration branch `feat/pm2go-process-manager` is deleted. pm2go pull requests now target `main`. Later work (mostly Windows support, PRs #228 to #266) is listed in [pm2go-status.md](pm2go-status.md).
- Open: #106 (verification on real infrastructure), #220 (flaky daemon tests), #201 (backup upload to the owner's file server; deferred until the owner confirms that the file server contract is ready).
- Everything else planned in waves A to E is merged. The roadmap's "later" items each wait for a decision: see [pm2go-next-wave.md](pm2go-next-wave.md). Project overview: [pm2go-project-report.md](pm2go-project-report.md). History of the waves: [pm2go-next-wave.md](pm2go-next-wave.md). Ideas not yet issues: [pm2go-assessment.md](pm2go-assessment.md) and the "later" row of the report.

## Standing instructions from the owner

- Every session (coordinator, workers) replies in caveman mode, level full; first action is the `caveman:caveman` skill. Commits, PR and issue text, docs and code comments stay normal prose.
- Never mention the tools used to write the work anywhere (commits, PRs, issues, branch names, tags, code comments). No co-author trailers. Commits only by the owner's git identity.
- Worker PRs target `main` and contain `Closes #N`; only the owner merges to `main`. (Until 2026-12-02 they targeted the integration branch.) Merge one PR at a time when green. After merges clean up sessions, branches, worktrees and caches (local and remote).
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
