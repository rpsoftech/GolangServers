# pm2go operator guide

Issue #168. A tour of the dashboard, the three roles, how to set up alerts and how to set up Telegram. For when something breaks, use [pm2go-runbook.md](pm2go-runbook.md). Design: [pm2go.md](pm2go.md). Deployment: [pm2go-deploy.md](pm2go-deploy.md).

The screenshots were taken with the built-in browser from a hub built from this branch, running on a laptop with two agents (`laptop-1`, `laptop-2`), three demo processes (`web`, `demo`, and `crashy`, which crashes on purpose), a webhook channel and a Telegram channel with a fake token. The data is test data: the bot token and chat id are made up, the IP is a private address, no real secret is shown. Pages have a dark theme and a top bar; links you cannot use with your role are hidden.

## First sign-in

The first start of a new hub prints the admin password and one agent key to its output, once:

```
initial admin password (user admin, must be changed at first login): <16 hex characters>
agent key: pm2go_ak_... (name first-host, shown once; create more under Agent keys)
```

In the container read them with `docker compose logs hub`. Open the hub address, sign in as `admin`. The hub asks for a new password (8 characters or more) before anything else:

![Choose a new password](img/first-login.png)

Then link the first host with the printed key (see "Add a host" below). A lost admin password is reset on the hub machine with `pm2go hub --reset-admin`.

## Roles

| Role | Can do |
|------|--------|
| viewer | read servers, processes, logs, issues, alerts, silences, update status. Cannot see channels, users, audit log, or the secrets of agent keys |
| operator | viewer plus restart, reload, stop, scale and flush processes, set issue status, create and delete silences, check and apply a host update |
| admin | everything: start and delete processes, alert rules, channels, agent keys, users, settings, backups, forced updates and rollouts, audit log |

The Users page shows the same summary (below). `start` is admin only because it runs an arbitrary command as the daemon user on that host. Scripts use an API token (Account page) whose role is capped at the creator's role. The server checks the role on every request; hidden buttons are only a convenience. Full route list: [pm2go-accounts.md](pm2go-accounts.md).

## Page tour

### Servers

![Servers page](img/servers.png)

One card per host: online dot, address, tags, CPU, memory and disk bars, process counts. A banner above the cards lists firing alerts (here `crashy` is in a restart loop). A grey dot means the agent is not connected: see runbook section 1. Click a card for the server page.

### Server page

![Server page, charts](img/server.png)

CPU, memory, load, disk and network charts with a range selector (`1h` and longer), the host's agent version and uptime, and "Save process list" (the same as `pm2go save` on that host: the list `--resurrect` starts at boot).

![Server page, processes and events](img/server-processes.png)

Further down: the update card (version, channel, Check now, Update, Roll back, Policy: Linux hosts on a release channel only), the process table (status, health, git revision, pid, uptime, restarts, CPU, memory, and Restart, Reload, Stop, Delete), recent deployments (logged when a process starts on another git revision) and recent events (online, exit, waiting restart, stopped, with reason and exit code). Process pages, requests, traces and profiles hang off this page.

### Process page

![Process page](img/process.png)

One process (all instances): the configuration the daemon uses (script, working directory, autorestart, max restarts, memory limit, cron restart, watch, log files), per-process CPU and memory charts, restart, reload and scale buttons, a live log stream, flush, and, when the app uses an SDK, custom metrics, routes, traces and CPU or heap profiling. The "Restart all" button restarts every instance; "Reload" does a rolling restart.

### Issues

![Issues page](img/issues.png)

Error lines from process logs grouped by shape (see `pm2go.md`), with count, last seen and status. "lines" opens the matching log lines. Mark a group `resolved` or `ignored` (operator); the filter buttons show open, resolved, ignored or all.

### Logs

![Logs page](img/logs.png)

Stored history of process output, searchable by server, process, time range, text or `"exact phrase"`, stream, and "errors only", with "follow live" and "context" (the lines around a hit). The footer shows what is stored (lines, size, oldest line, retention, drop counters) and has "Retention..." and "Delete stored logs..." (admin). Stored lines can contain secrets your apps print, and viewers can read them. See runbook section 4 for sizes.

### Alerts

![Alerts page](img/alerts.png)

- **Active**: what fires now, with level, how long, and a Silence button. A `covered` chip marks a lower level alert hidden behind a higher one for the same target.
- **Silences**: maintenance windows. "Silence alerts" asks for a match (host, process, rule, level, all optional), a duration and a comment. While a silence matches, alerts still show here but nothing is sent. A banner shows on every page while a silence is in effect.
- **Rules**: 13 defaults (process crashed and gave up, restart loop, process CPU, server memory, CPU and disk, server offline, error burst and flood). Each has level, condition, scope (`* / *` is any host and process), repeat interval, and an "On" tick. Admins edit, delete and add rules ("New rule"). Below the rules: history of firing and resolved transitions and whether each was notified.

### Channels

![Channels page](img/channels.png)

Where alerts go: Telegram, Slack, webhook and email. Each channel has a minimum level, optional quiet hours, a last delivery result and "Send test". Tokens, URLs and passwords are never shown again after saving. Here the webhook works and the Telegram channel failed with `telegram 401: Unauthorized` (a fake token), which is how a bad token shows. See "Alerts setup" and "Telegram setup" below.

### Agent keys

![Agent keys page](img/agent-keys.png)

One key per host, shown once at creation, stored as a hash, bound to the machine name of its first connection. The table shows state (`active`, `retiring`, `expired`, `revoked`), machine, whether it is connected, last use, last IP, expiry. Rotate creates a new key and keeps the old one working for a grace period; Revoke disconnects the host at once. The legacy shared key of older installs shows here and can be disabled (it is disabled on new installs). Procedures: runbook section 7.

### Settings

![Settings page](img/settings.png)

- **Connect a server**: create a key and see the exact `pm2go link` command for it. The Servers page has an **Add server** button (admin) that gives one install-and-link command instead; see [pm2go-add-server.md](pm2go-add-server.md).
- **Alert notifications**: only a pointer to Channels and Alerts (Telegram and silences moved there).
- **Public status page**: off by default. Opt in processes or server groups, give each a public name, optional title and incident message. `/status` then shows only name, up or down, 30-day uptime and last incident time, without login. See `pm2go-status-page.md`.
- **Operations**: hub name (put in front of every notification, so staging and production can share a chat), heartbeat URL (a push monitor such as Uptime Kuma on another server; the hub pings it while healthy and the monitor alerts you when pings stop), interval and "ping when" (`healthy` or `always`).

![Settings page, backups](img/settings-backups.png)

- **Backups** (admin): last good backup and its age, "Back up now", the run list with Download, and the schedule (`daily HH:MM` or `every <duration>`), how many hours to keep every backup, when to warn about a stale backup, and an optional heartbeat URL pinged after each verified backup. Archives contain secrets: store them private and encrypted. See [pm2go-backup.md](pm2go-backup.md) and runbook section 6.
- A line at the end states how long metrics, events and alert history are kept (`retention_days`).

### Updates

![Updates page](img/updates.png)

The hub version, a table of hosts (version, channel, mode, state, newest available), "Look for new releases", and a staged rollout form: version, channel, canary host, batch size and soak time. The canary updates first and must stay connected for the soak time; the first failure stops the rollout. Hosts update from the signed release source themselves; the hub never sends a file. The hub itself is updated by pulling a new image (runbook section 8). A development build shows `dev` and `dev build` and cannot update itself.

### Users

![Users page](img/users.png)

Admins create accounts (temporary password, role), change roles, disable, reset a password, end sessions and delete. A new or reset password is temporary: the state shows `must change password` until the user signs in and changes it. Create one account per person.

### Audit

![Audit page](img/audit.png)

Sign-ins, commands, rule, channel, user, key, backup, retention and settings changes, with user, IP, target, detail and result. Filter by user, action, or "failures only". Failed agent key attempts (`agentkey.auth`) show here. Details name changed fields, never secrets. Rows are kept for the retention period.

### Account

![Account page](img/account.png)

Change your password, sign out everywhere else, and create API tokens (name, role cap, expiry in days; the secret is shown once). Use a token for scripts: `Authorization: Bearer pm2go_...`.

## Add a host

On the host (Linux for production; any OS for development):

```sh
pm2go start ./myapp --name myapp          # or: pm2go start ecosystem.json
pm2go save
sudo pm2go startup daemon                 # Linux: systemd unit that runs "pm2go daemon --resurrect"
umask 077; echo 'pm2go_ak_...' > ~/.pm2go-agent-key
pm2go link --hub https://pm2.example.com --key-file ~/.pm2go-agent-key --name <machine>
```

One command instead (admin): **Add server** on the Servers page creates a key and shows `curl -fsSL <hub>/install.sh | sudo sh -s -- --hub <hub> --key <key> --name <machine>`, which installs pm2go, starts the service and links the host (see [pm2go-add-server.md](pm2go-add-server.md)).

Create the key under Agent keys first and use one key per host. The host appears under Servers within seconds. Machine names are unique per hub.

## Alerts setup

1. **Create at least one channel** (Channels, "New channel"), set its minimum level, press "Send test", and check the message arrives. The same check from the hub machine: `pm2go hub test-alert`.
2. **Set the hub name** (Settings, Operations) so a message says which hub it came from: `[staging] CRITICAL ...`.
3. **Review the rules** (Alerts, Rules). Adjust thresholds and repeat intervals. A rule with no channel list goes to every enabled channel that allows its level; name channels in the rule to route a rule to one team.
4. **Quiet hours** per channel: start, end and time zone, and the lowest level that is still delivered inside the window (default critical).
5. **Silence for maintenance** (Alerts, "Silence alerts") instead of disabling rules.
6. **Add the backup rules** when you use scheduled backups: rule types `backup_stale` and `backup_failed` (hub wide, they are not seeded into existing installs).
7. **Add a dead man's switch** (Settings, Operations): the hub cannot alert about its own death. Point `heartbeat_url` at a push monitor on a different server.
8. **Test the whole chain** once: kill a managed process twice quickly (`kill -9 <pid>`), see the restart event, wait for the restart-loop rule (3 crashes in 5 minutes), and stop a daemon (`pm2go kill`) to see "Server offline" after about a minute. In the run the `crashy` process fired "Restart loop", "Restart loop (severe)" and "Error burst", and the webhook received each message.

Details and limits: [pm2go-alert-channels.md](pm2go-alert-channels.md).

## Telegram setup

Not run here: the Telegram steps outside pm2go (BotFather, chat id) were not done, because no real bot was used. Inside pm2go, the form, the failing delivery with a fake token and the retry behaviour were run.

1. In Telegram, talk to `@BotFather`, send `/newbot`, choose a name, and copy the bot token (`123456:ABC...`). Treat it like a password.
2. Add the bot to the chat or group that should get alerts, or start a private chat with it and send `/start`. A bot cannot write to a chat it has not joined or that never started it.
3. Find the chat id: send any message in that chat, then open `https://api.telegram.org/bot<token>/getUpdates` and read `chat.id` (a group id is negative, for example `-1001234567890`). Do this in a private window; the URL contains the token.
4. In the dashboard: Channels, "New channel", kind Telegram, name, bot token, chat id, minimum level (`warning` is a good start), optional quiet hours. Save, then "Send test". Success shows `ok` under Last delivery.
5. If it fails, the error is shown there: `telegram 401: Unauthorized` is a wrong token. Edit the channel, enter the token again and save. Leaving the token field empty keeps the stored token.

The bot token is stored encrypted in the hub database (key: `pm2go-secrets.md`) and is never returned by the API. The encrypted value is part of backup archives, the key is not. Delivery has a queue per channel, rate limit and retry, so a failing Telegram never delays a webhook (runbook section 2).
