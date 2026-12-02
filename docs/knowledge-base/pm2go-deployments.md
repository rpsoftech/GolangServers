# pm2go deployment tracking

Issue #96. pm2go shows which git revision each process runs, records when it changes, marks deployments on the charts and can send an `info` alert. Code: `common/gitinfo.go` (types, sanitizing), `daemon/gitinfo.go` (collection), `hub/deployments.go` (detection, API, alert rule), `hub/ui/deployments.js` (chip, markers, list), migration 3 in `hub/migrations.go`. Tests: `daemon/gitinfo_test.go`, `hub/deployments_test.go`, `common/gitinfo_test.go`.

## Collection (daemon)

For each app the daemon runs the `git` binary with the app's `cwd` as working directory (the daemon's own directory when `cwd` is empty): `rev-parse HEAD`, `rev-parse --abbrev-ref HEAD`, `log -1 --format=%s%n%an%n%ct`, `config --get remote.origin.url`, `status --porcelain --untracked-files=no`. The result is `ProcessInfo.Git` (`common.GitInfo`: revision, branch (`HEAD` when detached), subject, author, committed_at in unix ms, remote, dirty).

- **Safe by construction**: `-c core.hooksPath=<null device>`, `-c core.fsmonitor=false` (fsmonitor is a configured program that `status` would run), no credential helper, `GIT_TERMINAL_PROMPT=0`, empty askpass, `GIT_OPTIONAL_LOCKS=0`. None of these commands touches the network. One 10 s timeout covers the whole collection of a directory. A test proves a repository-configured fsmonitor program does not run.
- **Cache** per absolute `cwd` (`gitInfoCache`): `info()` never waits for git. A missing entry is collected in the background (the first snapshot may lack `git`), an entry older than 60 s is refreshed in the background and the old value is served meanwhile. `Proc.nextChild` (every start and restart) marks the directory stale, so a commit followed by `pm2go restart` shows the new revision within a second or two. An invalidation that arrives while a collection runs triggers one more run.
- **Quiet failure**: git missing, not a repository, no commit yet, missing directory: `Git` is nil, nothing is logged.
- **Dirty** means tracked files differ from HEAD. Untracked files are ignored on purpose (logs and build output next to the code would make every app dirty).

## Sanitizing

`common.SanitizeRemote` strips user info (also a token used as user name), query and fragment from URL remotes and a `user:password@` prefix from scp-style remotes; unparseable values are cut after the last `@`. The daemon sanitizes, and the hub sanitizes again on ingest (`GitInfo.Clean`, also caps subject, author, branch and revision lengths) before the snapshot is stored, so nothing an agent sends can leak credentials through `/api/servers`.

## Hub detection

`Registry.OnSnapshot` calls `observeDeployments` for each snapshot. Per `(server, process name)` the hub remembers the last revision:

- first sight: only a baseline is stored (table `deploy_baseline`, so it survives a hub restart); no deployment;
- a different non-empty revision: one row in `deployments(id, ts, server, name, revision, branch, subject, author, dirty, prev_revision)`, plus an `events` row of type `deploy` (reason `<sha7> <subject>`) so it shows in the server page's recent events, and the baseline moves on;
- same revision (dirty flipping, a second instance, git temporarily unavailable) changes nothing; a revision that vanishes and comes back is not a deployment;
- a deploy that happened while the hub was down is detected on the next snapshot because the baseline comes from the database.

`ts` is when the hub saw the new revision. Rows are pruned with the other data (`retention_days`).

## API

`GET /api/deployments?server=&name=&since=<unix ms>&limit=` (default 100, max 500), newest first. Minimum role **viewer** (read only). Metrics endpoint is unchanged. `GET /api/servers/{name}` carries `git` on each process.

## Alert rule type `deployment`

A normal rule (`type: "deployment"`, any level, `info` is the natural one, optional `process` and `server` filters, no threshold). It is true for a process while a deployment of it is less than `window_s` old (default 60 s), so it fires once per deployment and resolves after the window. A second deployment of the same process inside the window updates the detail but does not notify again. The message reads `deployed <sha7> on <branch>: <subject> (<author>)`. Not seeded by default: add it under Alerts. Set "Send a message when resolved" off, otherwise a "resolved" message follows.

## Dashboard

- Process table: a revision chip (short sha, branch, `dirty`) with the full details in its tooltip; `–` when unknown.
- Process page: revision, branch, commit, author and remote in the details block, a Deployments list, and amber dashed marker lines on the three charts (hover for sha, subject, author and time).
- Server page: Deployments list for the whole host and the same markers on the five host charts.
- Charts: `lineChart({ ..., marks: [{ t, label }] })`; marks outside the plotted time range are not drawn, so a deployment newer than the last stored metric point appears after the next point (at most about 10 s).

## Not done

- No rollback, diff link or "deployed by" user: `author` is the commit author, not who ran the restart.
- The remote is shown, not turned into a link to the commit.
- Only `origin`'s url is read; submodules and worktrees are not tracked separately.
