# pm2go Linux verification in Docker

Issue #199. Several features had only been tested on macOS or with fakes. `servers/pm2go/verify/run.sh` runs them for real in Linux containers. Needs Docker with Linux containers (Docker Desktop on Windows works) and Go. It cross-compiles `pm2go` and a small test app (`verify/app`) on the host, and removes every container, network, volume and image it creates.

```
servers/pm2go/verify/run.sh [node|acme|systemd|all]
```

| Part | What it does | Time |
|------|--------------|------|
| `node` | Alpine node with `stress-ng`: shared socket and `wait_ready` (#98), `/proc` numbers against a known load, daemon restart (#99) | about 3 min |
| `acme` | compose file with Pebble 2.7.0 (digest pinned) and a hub with `--acme-domain hub.test` (#95) | about 1 min |
| `systemd` | Debian 12 with systemd as PID 1 (privileged, host cgroup namespace): `pm2go startup`, `systemctl restart`, `unstartup` | about 1 min |

CI: `.github/workflows/pm2go-linux-verify.yml` runs `acme` and `systemd` on pull requests that touch `servers/pm2go/verify/`, `hub/tls*.go` or `cli/startup*.go`, and `node` only by hand (workflow_dispatch), because the load checks need a quiet machine. The workflow is not a required check.

## Results (2026-12-01, Docker 29.10 on Windows 11, 12 CPUs, Linux engine)

All checks passed. No bug in pm2go was found; one gap was closed (see ACME).

**Shared socket and wait_ready**
- Two instances with `--listen :8101` hold the same listening socket as fd 3 (same socket inode in `/proc/<pid>/fd/3`).
- `pm2go reload` under 150 requests (one every 50 ms): 0 failed.
- With `wait_ready` the app is `launching` until it writes `ready`, the socket accepts connections while it is launching, then it goes `online`. An app that never signals does not become `online` (ends `errored`).

**`/proc` numbers**

| Load | Expected | Measured |
|------|----------|----------|
| one-core busy loop, process CPU | 100 % | 100.0 to 100.5 % |
| 100 MiB held and touched, process memory | about 100 MiB plus runtime | 106 MiB |
| `stress-ng --cpu 6` on 12 CPUs, host CPU | 50 % | 50.1 to 50.2 % |
| `stress-ng --vm 1 --vm-bytes 512M`, host memory used | +512 MiB | +525 to +590 MiB |
| 300 MiB `dd` to a volume, host disk used | +300 MiB | +300.004 MiB |
| download throttled to 8 MB/s, `eth0` receive rate | 8 MB/s | 8.5 MB/s |

**Daemon restart (#99)**: after `SIGTERM` and after `SIGKILL` of the daemon the child keeps running and keeps answering on the shared port; the new daemon adopts the same pid and shows it `online`; a restart after adoption starts a new pid on the same port (the socket was taken back with `pidfd_getfd`).

**ACME against Pebble**: the hub got a certificate for `hub.test` (issuer Pebble CA, SAN `hub.test`), served `/healthz` over TLS, redirected plain HTTP on `:80` with 308, refused an SNI name outside `--acme-domain`, and after a restart reused the cached certificate (Pebble's issue counter stayed at 1).

**`pm2go startup` in systemd**: the unit passes `systemd-analyze verify`, is enabled and active, has `KillMode=process` and no `ExecStop`; an app started through the unit's daemon survives `systemctl restart pm2go-daemon` with the same pid; `unstartup` removes the unit.

## What changed in the code

- The hub's ACME client could only talk to Let's Encrypt production, so Pebble (and the Let's Encrypt staging directory) could not be used. New `PMGO_ACME_DIRECTORY` (`hub/tls_acme_dir.go`, three lines in `hub/tls.go`, unit test) points it at another directory. The CA of that directory is trusted through `SSL_CERT_FILE`. Leaving it unset keeps the old behaviour.

## Observations (no bug)

- Inside a container the host metrics show the host: `pm2go_host_cpu_count` was 12 and memory total the machine's, not the container's cgroup limit. This matches `pm2go-host-metrics.md` (it reads `/proc`), but a hub or daemon in a limited container should not alert on host memory percent.
- The kernel does not balance `accept` between processes that share a listening socket. Over 60 requests only one of two instances answered in some runs. The check therefore compares socket inodes, not the spread of answers.

## Lessons for the scripts

- `docker cp` on Windows needs a Windows path or a path relative to the current directory; an MSYS `/tmp/...` path fails. Keep temporary files in the script's own directory (ignored by git).
- Alpine's busybox has no `httpd` applet (it is in `busybox-extras`); the Pebble image has no shell, so copy files out with `docker create` and `docker cp`.
- Pebble validates on ports 80 (HTTP-01) and 443 (TLS-ALPN-01) in `pebble-config.json` here, so the hub runs as root in its container.
- Host load numbers need tolerances (CPU +-15 points, memory 400 to 700 MiB for 512 MiB): other processes share the machine.

## Still manual

Real Telegram and a real reboot with the unit (#106). A systemd container is not a reboot: it does not prove that the unit starts at boot with the network up. The `node` checks were run on one machine; run them on the target distribution before relying on the numbers.
