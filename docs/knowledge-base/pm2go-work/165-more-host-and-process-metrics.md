# #165: Disk per mount, network per interface, fds, threads and IO metrics

Status: in progress
Branch: feat/host-process-metrics
PR: https://github.com/rpsoftech/GolangServers/pull/188
Issue: https://github.com/rpsoftech/GolangServers/issues/165
Size: M-L | Lane: daemon+hub | Needs first: none
Hot files: `common/types.go`, `hub/alerts.go`, UI charts

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: migration 16 holds mount_metrics, net_metrics and four proc_metrics columns; hub setting host_metrics.interval_s sets how often the hub stores samples, agent flag --sample-interval sets how often the daemon samples. Why: two separate costs, sampling is local and cheap, storing grows the database.
- 2026-11-30: alert rule types system_mount (new rule field mount) and proc_fds (max over instances). Why: fd limits are per process, a sum would hide one leaking instance.

## Log

- 2026-11-30: daemon sampler, hub storage (migration 16), alerts, API, dashboard and doc `pm2go-host-metrics.md` done. Windows laptop: two daemon and cli tests (unix socket, default dial) fail there on the base branch too, CI is the judge.

## Handoff

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Host metrics: disk per mount, network per interface, fds, threads and IO (#165) done, see `pm2go-host-metrics.md`.
