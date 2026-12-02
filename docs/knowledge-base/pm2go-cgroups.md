# pm2go: cgroup v2 limits per app (Linux)

Status: implemented (issue #131).

`max_memory_restart` restarts an app after it grew too big, but nothing stops it before. Three optional app options now put the app and all its descendants into a cgroup v2 leaf with kernel enforced limits:

| Option | Example | cgroup file |
|--------|---------|-------------|
| `memory_limit` | `"512M"`, `"2G"`, `"1.5G"`, `536870912` | `memory.max` (and `memory.oom.group=1`) |
| `cpu_limit` | `1.5` (cores) | `cpu.max` = `150000 100000` |
| `pids_limit` | `200` | `pids.max` |

Sizes are powers of 1024 (`K`, `M`, `G`, `T`, also `MB`, `MiB`), or plain bytes. They work in JSON and YAML ecosystem files and in saved dumps; there are no start flags (the CLI start path belongs to the validate-first work, #145). Apps without limits are never touched.

```yaml
apps:
  - name: api
    script: ./api
    memory_limit: 512M
    cpu_limit: 1.5
    pids_limit: 300
```

## Decisions

- **Never ignore a limit.** When limits are configured and cgroup v2 is not usable, `start` (also `ecosystem`, `restart` with a new config and `--resurrect`) fails with the reason: not Linux, `/sys/fs/cgroup/cgroup.controllers` missing (cgroup v1), the controller not available in the daemon's cgroup, or the cgroup not writable. Parse errors (`memory_limit: "lots"`, `cpu_limit` below 0.01, negative `pids_limit`) fail the same way. The check is `cgroupPrecheck` in `Manager.validate`; the real setup happens again at every spawn, so a failure there shows in `ProcessInfo.Error` and follows the restart policy.
- **Layout.** The daemon reads its own cgroup from `/proc/self/cgroup` and uses `<base>/pm2go/<name>-<instance>` as the leaf (`common.SafeName`). It never writes in the root cgroup.
- **Controller delegation and the "no internal processes" rule.** A cgroup that has processes cannot enable controllers for its children. Before enabling the missing controllers in `<base>/cgroup.subtree_control` the daemon moves itself into the leaf `<base>/daemon`. A restarted daemon that already sits in `<base>/daemon` recognises it (the sibling `pm2go` directory exists) and keeps `<base>` as the base. Children without limits inherit the daemon's new leaf. Consequence: if processes other than the daemon already live in `<base>` (apps without limits started by an older daemon and adopted), enabling fails with `EBUSY`; the error says so. Fix: restart those apps (their next spawn lands in the daemon's leaf) or start the daemon in a delegated unit before any app runs.
- **Spawn into the cgroup.** `SysProcAttr.UseCgroupFD` and `CgroupFD` (`CLONE_INTO_CGROUP`) start the child inside the leaf, so there is no moment outside the limits. If the kernel refuses (before Linux 5.7) the spawn is repeated without it and the pid is written to `cgroup.procs` right after the start; there is a short window in that fallback.
- **Overlapping reload.** The old and the new child share the leaf (same limits). The leaf is counted and removed when the last child ended, never while the replacement runs.
- **Removal.** When the last child is gone the daemon reads the final counters, then removes the leaf (`rmdir`, retried for up to 5 s). Descendants that outlive their leader keep it busy; pm2go does not kill them (without cgroups they would also survive), the leaf stays and the next start reuses it. Stale limits of a reused leaf are reset when the new config has no such limit.
- **No `memory.high`.** The issue lists it as optional. `memory.high` throttles the app long before the kill and hides the real limit from the app's own view, so it is left out. The kernel `memory.max` is the one limit.
- **Adoption (daemon restart, #99).** An adopted child is found again by the deterministic leaf path. Its counters at that moment are the baseline, so hits that happened while the daemon was down are not reported as new. If the leaf does not exist (the app started before limits were added to its config) a warning is printed and the limits apply from the next start.
- **Reporting.** `ProcessInfo.Limits` has `memory_current`, `oom_kills`, `throttled`, `throttled_ms` and the leaf path. Counters are cumulative while the daemon supervises the process. The sampler reads the leaf every sample interval and once more when the child exits, before the exit event. New events: type `limit` with reason `oom_kill` (every new `oom_kill` in `memory.events`) and `cpu_throttled` (only the first throttling after a leaf was created, because throttling is frequent; the counters show the rest). An OOM kill ends the child, so the usual `exit` event and the restart policy follow. `pm2go describe` and the dashboard process page show the limits and the hits.
- **Windows and macOS.** `daemon/cgroup_other.go` reports "need Linux cgroup v2" for any configured limit; both still build and vet.

## Delegation with systemd

A cgroup is only writable for the daemon when systemd delegates it:

- System unit: `Delegate=yes`. `pm2go startup` writes it when the dump file (`pm2go save`) contains an app with a limit, or when `--delegate` is passed. Without limits the unit is unchanged. Only the daemon unit can get it, not the hub.
- User unit (`pm2go startup --user`): same rule. The user manager must itself have the controllers delegated by the system (`/etc/systemd/system/user@.service.d/delegate.conf` with `Delegate=cpu memory pids`); without it only the controllers that systemd delegates by default (`pids`) are available and the start error names the missing one.
- After changing an installed unit rerun `pm2go startup daemon --delegate` and `systemctl daemon-reload`, then restart the daemon.

## Where it lives

| Part | Code |
|------|------|
| Options, size parsing, validation, `LimitInfo` | `common/types.go`, `common/limits.go` |
| cgroup tree logic, injectable root (works on every OS) | `daemon/cgroup.go` |
| Linux defaults and `CLONE_INTO_CGROUP` | `daemon/cgroup_linux.go`; stubs `daemon/cgroup_other.go` |
| Proc glue: refs, events, adoption, info | `daemon/cgroup_proc.go`, small edits in `daemon/child.go` (`spawn`, `startInCgroup`), `proc.go`, `manager.go`, `adopt.go` |
| `Delegate=yes` | `cli/startup_delegate.go`, `cli/startup.go`, `cli/startup_user.go` |
| Display | `cli/format.go` (describe), `hub/ui/page-process.js` |

## Tests

- `common/limits_test.go`: size table, JSON and number forms, validation.
- `daemon/cgroup_test.go`: fake cgroup root (a temp directory with `cgroup.controllers`, a fake `/proc/self/cgroup`): values written, only configured limits written, daemon leaf and controllers, counters read back, base detection, error for missing controllers and missing cgroup v2.
- `daemon/cgroup_proc_test.go`: real child processes against the fake root: start refused without cgroups, pid written to `cgroup.procs`, limit events and counters, leaf removed on stop, restart and overlapping reload keep the leaf. No real cgroup is written.
- `daemon/cgroup_real_linux_test.go`: a memory hog killed inside a real limit, reported as `oom_kill`. It moves the test process into a cgroup leaf, so it runs only with `PM2GO_TEST_CGROUP=1` on a host with a writable cgroup v2 (root, or a scope started with `Delegate=yes`) and skips otherwise. CI runners do not delegate a cgroup to the test user, so it is skipped there.
- `cli/unit_test.go`: `renderUnitDelegate`, `needDelegate`.

## Known limits

- The real-cgroup path (spawn with `CLONE_INTO_CGROUP`, kernel OOM, `memory.events`) is covered only by the gated test; the fake root cannot show kernel behaviour.
- `memory.oom.group=1` kills all processes of the app together, so an app that forks workers loses all of them on one OOM kill.
- cgroup v1 and hybrid hosts are not supported (reported at start).
- Enabling controllers fails while other processes share the daemon's cgroup (see Decisions).
