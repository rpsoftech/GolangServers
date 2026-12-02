# pm2go: health checks and start order between apps

Status: implemented (issue #130).

Before this, pm2go restarted an app only when it exited (or on `watch`, `cron_restart`, `max_memory_restart`). A hung app that kept running was never restarted or reported, and apps could not say "start after the database".

## Health checks

An app may have a `health_check` block (ecosystem JSON or YAML, dump file, `start` RPC). All times are milliseconds, like `kill_timeout`.

```yaml
apps:
  - name: api
    script: ./api
    health_check:
      type: http                       # http | tcp | command
      url: http://127.0.0.1:8080/healthz
      expect_status: "200-399"         # default; "204", "200-299,404"
      host: api.example.com            # optional Host header (virtual hosts)
      interval: 10000                  # default 10000
      timeout: 5000                    # default 5000
      retries: 3                       # consecutive failures before the action, default 3
      start_period: 15000              # grace after (ready) start, failures do not count
      action: restart                  # restart | alert (default) | none
      restart_cap: 5                   # health restarts per window, default 5
      restart_window: 600000           # default 10 minutes
```

| type | fields | passes when |
|------|--------|-------------|
| `http` | `url`, `host`, `expect_status` | a GET answers with an expected status (default 200 to 399) |
| `tcp` | `address` (`host:port`) | the connection opens |
| `command` | `command`, `args`, `shell` | exit code 0 |

### State

`ProcessInfo.Health` is `healthy`, `unhealthy` or `unknown`, and `health_detail` is the last failure (`status 503`, `timeout`, `exit status 1`, a short dial error). Both are empty when the app has no `health_check`. They travel in the normal snapshot, so the hub, `pm2go ls` (a `HEALTH` column, only when some app has a check), `pm2go describe` and the dashboard (health column and filter in the process table) show them.

- A process is `unknown` until a probe passes, while it is not `online` (including `launching` with `wait_ready`), and again after every restart.
- `start_period` counts from the moment the process is online (for `wait_ready` apps: from ready). Failures inside it are ignored; a success inside it makes the process healthy at once.
- After `retries` consecutive failures the state becomes `unhealthy`. One success makes it `healthy` again and resets the count.
- Every instance is its own process with its own state and probe. `PMGO_INSTANCE_ID` is in the environment of `command` checks if a check must differ per instance.

### Actions

- `alert` (default): state and a `health` event (`unhealthy`, `healthy` on recovery) are reported; the hub rule `proc_unhealthy` can alert on it. Nothing is restarted.
- `none`: only the state is kept (shown, usable by `depends_on` `healthy`); no events.
- `restart`: as `alert`, plus a soft restart with reason `health`. It counts in `restarts` like `max_memory` and never counts as unstable. The check has its own cap: at most `restart_cap` (5) restarts per `restart_window` (10 minutes). When the cap is used up, a `health` event with reason `restart_cap` is sent once, the app stays up and `unhealthy`, and it is not restarted again until restarts age out of the window. So a flapping app costs at most five restarts per window, never a loop.

### Rules that keep checks safe

- Checks run in the daemon, one goroutine per process, never in the supervisor. They end with the supervise loop's context, so `Stop`, `delete` and daemon shutdown never wait for a check: a hung probe is cancelled, a `command` check's process group is killed.
- At most 16 probes run at the same time in one daemon.
- `http`: only `http` and `https`; redirects are not followed (a 302 is the answer); at most 64 KiB of the body is read and thrown away; the body is never stored or reported, only the status code or a short error; no proxy.
- **SSRF hygiene**: `http` and `tcp` checks may only target loopback (`localhost`, `127.0.0.0/8`, `::1`). This is checked when the config is validated (start, ecosystem load) and again at connect time on the resolved address, so a name that resolves elsewhere is refused too. To check another host set `allow_remote: true` (documented risk: the daemon then connects to that host on behalf of the config's author).
- `command` runs without a shell (arguments are split on spaces, or given in `args`) unless `shell: true`. It runs as the daemon's user (not the app's `uid`), in the app's `cwd`, with the app's environment (daemon environment, `env_file`, `env`, `PMGO_*`), under the check `timeout`. Output is discarded; the result is only the exit code.

## Start order: `depends_on`

```yaml
  - name: web
    script: ./web
    depends_on:
      - db                              # condition online
      - name: cache
        condition: healthy              # online | healthy | ready
        timeout: 30000                  # default 60000
        on_timeout: start_anyway        # fail (default) | start_anyway
```

An entry is an app name or an object. Conditions:

- `online`: every instance of the dependency has status `online`.
- `ready`: for a dependency with `wait_ready` the status is `launching` until the app signals ready, so `online` already means ready; the condition name documents the intent. For a dependency without `wait_ready` it is the same as `online`.
- `healthy`: online and `health: healthy`. A dependency without `health_check` can never be healthy: the dependent fails at once with a clear message instead of waiting for the timeout.

### Where it applies

The wait is a gate at the start of the dependent's supervise loop, so it works for every way an app starts: `pm2go start <ecosystem>`, `resurrect` and boot, `restart`, `reload`, a single `pm2go start`. While it waits the process is `launching`, has no pid, and `error` says `waiting for db (online): status launching`. If the dependency does not meet the condition within `timeout`: `fail` makes the dependent `errored` with the reason `dependency_timeout` (and an event), `start_anyway` logs it and starts. `stop` during the wait ends it at once.

Order of work:

- `start <ecosystem>` and `resurrect` sort the apps so dependencies come first (also gives them lower ids). The gate still holds when apps are started in any other order.
- `reload all` reloads in levels: apps without dependencies first, then the apps that depend on them; apps of one level reload in parallel, each waiting to be stable before the next level starts.
- `restart all` (and any restart of several apps) stops in reverse order, dependents first, then starts in order; each start passes the gate.
- Only dependencies inside the selected set count for ordering; a dependency outside it is simply checked by the gate (normally already running).
- **Adoption**: after a daemon restart, processes taken over from the previous daemon are not held at the gate and are never restarted. `resurrect` starts only apps that are not known and orders only those.

### Cycles

An ecosystem file with a cycle is refused at load with `dependency cycle: a -> b -> c -> a`. `Manager.Start` also refuses a config that would close a cycle with apps that are already running. A dependency name that is not in the file is only a warning (it may be running already). Self dependency, a duplicate entry, an unknown `condition` or `on_timeout` and a negative `timeout` are validation errors.

## Hub

- Alert rule type `proc_unhealthy` (scope server and process, `duration_s`): fires when any instance of a matching app is `unhealthy` (same state machine as `proc_status`), resolves when none is. The alert detail carries the last failure.
- Event type `health` in the events list; `reason` is `unhealthy`, `healthy`, `restart` (a restart was asked) or `restart_cap`.
- The process table has a `Health` column and a filter (all, healthy, unhealthy, unknown, no health check).

## Code map

- `common/health.go`: `HealthCheck`, `Dependency`, validation, defaults, `StartOrder` (sort and cycle detection), `UnknownDependencies`.
- `daemon/health.go`: `healthMachine` (pure state machine, driven with made-up times in tests), `Proc.healthLoop`, probes.
- `daemon/order.go`: the gate (`awaitDependencies`), cycle check against the process table, `orderLevels` for reload and restart.
- Small additive edits: `Proc.Start` (starts the loop), `Proc.loop` (calls the gate), `Proc.info` (health fields), `Manager.Restart`, `Reload`, `Resurrect`, `validate`.

## Limits

- Health state is not stored in `state.json`; after a daemon restart adopted processes start as `unknown` and are probed again.
- A check cannot pass credentials or headers other than `Host`.
- `ready` is not a separate signal from `online`; it names the `wait_ready` case.
