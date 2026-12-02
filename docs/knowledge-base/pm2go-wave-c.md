# Wave C: session prompts

Ready-to-use prompts for the next five worker sessions. The coordinator builds each prompt as: **header for the issue** (table below) + **shared tail** (section after the table). Rules behind them: [orchestration-playbook.md](orchestration-playbook.md). Plan and order: [pm2go-next-wave.md](pm2go-next-wave.md).

Start options for every session: `initiation` user_asked, `context` fresh, `use_worktree` true, `source_branch` `feat/pm2go-process-manager`, `wake_when_done` true. Mark a chapter first. Archive each session after its PR merges.

Pre-flight (coordinator, before starting): `git fetch --prune`, fast-forward the integration worktree, `gh pr list --state open` shows only #88, last runs of `pm2go`, `CI`, `ops-kit` and `pm2go-sdks` on the integration branch are green.

## Headers

| Issue | Session name | Branch | PR title | Owns | Special notes |
|-------|--------------|--------|----------|------|---------------|
| #135 | pm2go-sso | `feat/hub-sso` | `feat(pm2go): single sign-on with OIDC` | hub migration 11, new `hub/oidc*.go`, login page UI, settings for the provider | Follow the dependency statement in the issue. Prefer the standard library. If a new Go dependency is unavoidable, stop and report to the coordinator before adding it (a `go.mod` change releases every component). Secrets (client secret) go through the secret box from #163. Local accounts keep working. Doc `pm2go-sso.md`. |
| #137 | pm2go-dashboard-ux | `feat/dashboard-ux` | `feat(pm2go): dashboard tags, groups, search, mobile layout, light theme, CSV export` | hub migration 13, UI modules (new files), small additive API routes in a new file | Check in a browser at desktop and phone width, light and dark theme; JS unit tests; no sideways scroll at 375 px. Keep strict CSP, no innerHTML with data. Doc `pm2go-dashboard-ux.md`. |
| #165 | pm2go-host-metrics | `feat/host-process-metrics` | `feat(pm2go): disk per mount, network, fds, threads and IO metrics` | hub migration 16, `daemon/sampler_linux.go` additions, new files for mounts and network, alert rule cases, chart modules | Fake `/proc` tests (existing fixtures), macOS and Windows stubs return empty, bounded snapshot size, configurable interval. Reuse the metrics endpoint from #134 for exposure. Doc `pm2go-host-metrics.md`. |
| #169 | pm2go-telegram-buttons | `feat/telegram-buttons` | `feat(pm2go): Telegram inline buttons for acknowledge, silence and restart` | new `hub/telegram_bot.go`, callback handling, mapping Telegram users to hub accounts (settings) | Needs #136 (merged). Fake Telegram server tests; role check per action; replay and expiry; audit entries; secrets through the secret box. Doc `pm2go-telegram-bot.md`. |
| #167 | pm2go-packages | `feat/packages-install-script` | `feat(pm2go): deb and rpm packages, checksum-verifying install script, release notes` | new `servers/pm2go/packaging/`, new workflow file `.github/workflows/pm2go-packages.yml`, `ops-kit`-style script tests | No new Go dependency. Never publish, push tags or run the release. Packages are built as PR artifacts only. Install script POSIX sh, shellcheck clean, tested with fake commands. Use the change detector or path filters in the new workflow. Doc `pm2go-packaging.md`. |

## Shared tail (append to every header)

Prompt text, in this order:

1. `FIRST ACTION: invoke the caveman:caveman skill (level full)` and keep that style for every reply to the user and to the coordinating session, including the final report (3 to 6 short lines: what changed, what was verified, what was not, PR link). Commits, PR and issue text, docs and code comments stay normal prose. Then do the task.
2. `Implement GitHub issue #N in rpsoftech/GolangServers: <title>. Run gh issue view N: full spec, files, acceptance criteria AND the "How to work on this" rules. Follow all of it. Also read docs/knowledge-base/orchestration-playbook.md, lessons.md and the doc of the area you touch.`
3. Parallel sessions: the other four issues of this wave with their owned files (from the table), so the session keeps edits to shared hot files (`hub/api.go`, `hub/server.go`, `hub/migrations.go`, `common/types.go`, `common/proto.go`, `agent/agent.go`, `cli/commands.go`, `daemon/proc.go`, `hub/ui/index.html`, `docs/knowledge-base/README.md` index) small and additive. Index rows in `README.md` are the usual conflict: merge the integration branch before the PR and again before reporting done.
4. Branch and PR from the table. Rename the local branch before pushing (no random suffix). PR base `feat/pm2go-process-manager`, never `main`. Body contains `Closes #N`, PR template filled honestly (what was not run).
5. Status only in the session's own `pm2go-work/N-*.md`. Do not edit `pm2go-work-log.md`, `pm2go-status.md` or generated `graph/*`. `go.mod` untouched.
6. Done means: `go test -race -count=1 ./servers/pm2go/...`, `gofmt -l servers/pm2go` empty, vet for linux, windows and darwin, docs written, UI checked in a browser when the UI changes, both CI workflows (`pm2go` and `CI`) green on the head including `ci-ok` and `pm2go-ok` (`gh pr checks`; fix failures; CI is slower and more loaded than a laptop: no short fixed timeouts, fake clocks).
7. Rules: never mention Claude, Anthropic or any AI tool anywhere (commits, PR text, comments, branch names), no co-author trailers or generated-with lines, commits authored only by the repo owner's identity, clean up test processes (`pgrep -fl pm2go` empty), never touch directories outside the repo and temp dirs (use a temp data dir for local hubs).

## After the wave (coordinator)

Merge PRs one at a time when green and clean (separate command per PR, the auto-mode classifier blocks batch merges); expect `README.md` index conflicts after each merge and forward the merge instruction to the session. Then archive sessions, delete branches, worktrees and caches of closed refs, update `pm2go-project-report.md`, `pm2go-status.md`, roadmap issue #146 and regenerate the graph.
