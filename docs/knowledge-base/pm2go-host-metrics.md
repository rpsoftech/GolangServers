# pm2go host and process metrics: mounts, interfaces, fds, threads, IO

Issue #165. The host sample (CPU, memory, load, one disk, one network total) gained per-mount disk usage and per-interface network counters. The process numbers (CPU, memory) gained open file descriptors, threads and disk IO. Linux only: the macOS and Windows daemons return no mounts, no interfaces and zero for the process numbers (the code builds and the tests run there).

## What is collected

| Where | Field | Source |
| --- | --- | --- |
| `SystemSample.Mounts` | `path`, `device`, `fs`, `total`, `used`, `pct` | `/proc/mounts` + `statfs` |
| `SystemSample.Nets` | `name`, `rx_bps`, `tx_bps`, `rx_errs`, `tx_errs` | `/proc/net/dev` (rates against the previous sample, errors are counters since boot) |
| `ProcessInfo` | `fds` | entries of `/proc/<pid>/fd`, summed over the process group |
| `ProcessInfo` | `threads` | `num_threads` of `/proc/<pid>/stat`, summed over the group |
| `ProcessInfo` | `io_read_bps`, `io_write_bps`, `io_read_bytes`, `io_write_bytes` | `read_bytes` and `write_bytes` of `/proc/<pid>/io` (storage layer, cached reads not counted) |

All fields are additive and `omitempty`; old agents and old hubs ignore them (no protocol version change, see `pm2go-protocol.md`). `fds` is 0 and the IO numbers are 0 when the daemon cannot read the process (another user without root); the dashboard then shows no chart for the process.

Code: `daemon/hostmetrics_proc.go` (parsing, no build tag, tested on every OS against a fake `/proc` and a fake clock), `daemon/sampler_proc.go` (wiring into the existing maths), `common/hostmetrics.go` (types and caps).

## Which mounts are reported

By default every real file system. Left out: pseudo and virtual file systems (`proc`, `sysfs`, `tmpfs`, `devtmpfs`, `cgroup*`, `overlay`, `squashfs`, ...), the mount points `/proc`, `/sys`, `/dev`, `/run`, `/snap`, `/boot/efi`, `/var/lib/docker`, `/var/lib/containers`, bind mounts of a block device that is already listed (the shortest path wins), and file systems with size 0.

- `pm2go daemon --mounts "/,/data*"`: allow list (shell globs). When set, only these mount points are reported, and they override every ignore rule (so `--mounts /dev/shm` reports tmpfs).
- `pm2go daemon --ignore-mounts "/mnt/*"`: more mount points to leave out, added to the built-in list.

Interfaces `lo`, `veth*`, `docker*`, `br-*`, `cni*`, `flannel*`, `cali*` and `virbr*` are not listed per interface (the existing total `net_rx_bps` / `net_tx_bps` is unchanged: every interface except `lo`).

## Sample interval and storage interval

Two separate settings, because sampling is local and cheap and storing grows the database:

- Agent: `pm2go daemon --sample-interval 5s` (default 2 s, allowed 1 s to 60 s, clamped). The daemon samples this often; the snapshot to the hub is sent every 2 s regardless and carries the latest sample.
- Hub: setting `host_metrics.interval_s` (dashboard: Settings, Host metrics; API `GET` and `PUT /api/settings/host-metrics`, admin to change). How often a snapshot of each server is written to the history tables: 0 or empty = 10 s, allowed 2 s to 3600 s. Applies without restart.

## Size and retention

- Snapshot: at most `common.MaxMounts` (16) mounts and `common.MaxIfaces` (16) interfaces. Worst case (100 character mount paths) the system sample is below 6 kB; each process adds at most about 170 bytes. Both are asserted in `daemon/hostmetrics_test.go`.
- Hub storage (migration 16): tables `mount_metrics` and `net_metrics` (at most 16 rows each per stored snapshot, the hub also caps what an agent sends) and the columns `fds`, `threads`, `io_r`, `io_w` of `proc_metrics`. They are deleted by `Store.Prune` with the same retention as the other metrics (`retention_days`). `TestHostMetricsStoredBoundedAndPruned` checks both.
- History API: `GET /api/servers/{name}/host-metrics?range=1h` returns `mounts` and `nets` per name; with `&proc=<name>` it returns `procs` (fds, threads, IO summed over the instances). Points are averaged into at most 240 buckets like `/metrics`.

## Alert rules

| Type | Fires when | Fields |
| --- | --- | --- |
| `system_mount` | used percent of a mount is above `threshold` for `duration_s` | `mount`: glob, empty or `*` = every mount; one alert per mount, the mount path is shown as the target |
| `proc_fds` | open file descriptors of the busiest instance of the app is above `threshold` for `duration_s` | `process` filter as for the other process rules |

`proc_fds` uses the maximum over instances, not the sum: a descriptor limit is per process, and a sum would hide one leaking instance behind healthy ones. Both rules resolve like the others (fake-clock tests in `hub/hostmetrics_test.go`).

## Dashboard

Server page: charts for disk per mount, network in and out per interface and network errors. Process page: open file descriptors, threads and disk IO. Alerts page: both rule types in the editor. Settings page: storing interval. Code: `hub/ui/host-metrics.js`.

## Prometheus

Daemon `--metrics-listen` (see `pm2go-metrics-endpoint.md`): `pm2go_host_mount_used_percent{mount}`, `pm2go_host_mount_total_bytes{mount}`, `pm2go_host_net_{receive,transmit}_bytes_per_second{interface}`, `pm2go_host_net_{receive,transmit}_errors_total{interface}`, `pm2go_process_open_fds`, `pm2go_process_threads`, `pm2go_process_io_{read,write}_bytes_total` (per instance).

Hub `/metrics`: `pm2go_server_mount_used_percent{server,mount}`, `pm2go_server_net_{receive,transmit}_bytes_per_second{server,interface}`, `pm2go_server_net_errors_total{server,interface,direction}`, `pm2go_process_open_fds_max{server,process}`.

Cardinality is bounded by the caps above and the existing process series caps.

## Verified and not verified

Verified: fake `/proc` tests (mounts, ignore and allow lists, bind mounts, caps, per-interface rates and counter resets, group sums, shrinking IO sum), alert tests with the fake clock, storage and prune tests, API tests, size bounds, and the dashboard in a browser against a seeded hub. Not verified: a real Linux host with many mounts, NFS hangs (a `statfs` on a stale NFS mount can block the sample; use `--ignore-mounts` for such mounts), cgroup or container hosts where `/proc/net/dev` shows the container namespace only.
