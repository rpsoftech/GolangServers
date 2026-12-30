# Coordinator setup on a new machine

Use this when the coordinating session has to run on another computer (for example a remote desktop machine that stays on). Nothing the coordinator needs lives only in a chat: rules are in the project instruction file in the repository root, the playbook, the plan and the prompts in this folder.

## One-time setup (about 10 minutes)

1. Install the same assistant app as on the main machine (desktop or command line) and sign in with the same account.
2. Install `git`, `go` (version in `go.mod`), `gh` and `node` (for the dashboard unit tests). Run `gh auth login` with an account that can push to the repository and run `gh auth status` to check.
3. Set the git identity to the repository owner (commits are authored only by the owner; no tool trailers): `git config --global user.name` and `user.email`.
4. Install the caveman plugin so every session can run the `caveman:caveman` skill (level full).
5. Clone the repository and check out the integration branch:
   ```bash
   git clone https://github.com/rpsoftech/GolangServers.git
   cd GolangServers
   git checkout feat/pm2go-process-manager
   ```
6. Keep the machine awake (power plan: never sleep, disconnect from RDP without logging off) and keep the app open.
7. Open a session in the clone with permission mode as on the main machine. Worker sessions need to create worktrees in the app's worktree folder inside the clone.

## Starting a wave

Tell the coordinator session exactly this (change the wave name):

> Caveman full. Read `docs/knowledge-base/pm2go-wave-c.md` and `orchestration-playbook.md`. Run the pre-flight, mark a chapter, start the five sessions as written (caveman first action in every prompt). Merge PRs one at a time when green and clean, forward README index conflicts to the owning session, archive sessions after merge, clean branches, worktrees and caches of closed refs, then report in caveman.

## Check before starting

- `git fetch --prune && git status` clean on `feat/pm2go-process-manager`; fast-forward to origin.
- `gh pr list --state open` shows only #88 (integration branch to `main`).
- `gh run list --branch feat/pm2go-process-manager --limit 4` green.
- `gh issue view 146` roadmap matches `pm2go-project-report.md`.

## What does not move with you

Chat history, local memory files and scheduled timers stay on the first machine. The repository holds everything else. If the first machine still has a scheduled start, delete it so a wave does not start twice.
