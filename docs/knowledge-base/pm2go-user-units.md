# pm2go user-level systemd units (`pm2go startup --user`)

Issue #138. For hosts where pm2go runs as a normal user without sudo. Code: `servers/pm2go/cli/startup_user.go` (the system path stays in `startup.go`, `renderUnit` delegates to `renderUnitMode(..., userMode)`).

## Commands

```bash
pm2go startup daemon --user [--enable-linger]   # write ~/.config/systemd/user/pm2go-daemon.service, enable --now
pm2go startup hub --user [hub flags]            # same for the hub
pm2go unstartup daemon --user                   # disable --now, delete the file, daemon-reload
pm2go startup status [daemon|hub] [--user]      # exists / enabled / active + last 10 journal lines
```

`XDG_CONFIG_HOME` (absolute path) replaces `~/.config` for the unit directory. Linux only: on other systems the command refuses before running anything.

## Unit content

Same as the system unit (`Restart=always`, `RestartSec=3`, `KillMode=process` for the daemon and `control-group` for the hub, `TimeoutStopSec=30`, `LimitNOFILE=65536`, `Environment=PMGO_HOME=...`) except: no `User=`, no `After=network-online.target` (not available to user managers), `WorkingDirectory=<home>`, `WantedBy=default.target`. The binary path is `os.Executable()` with symlinks resolved. A warning is printed when it lies under `/tmp`, `/var/tmp`, `/dev/shm`, `/run`, `os.TempDir()` or a `go-build` directory, because the unit would break when that file disappears. Golden files: `cli/testdata/unit_*.golden` (`go test ./servers/pm2go/cli -run Golden -update-golden` rewrites them).

## Lingering

A user manager starts at boot only when lingering is on. After installing, the command runs `loginctl show-user $USER -p Linger`. If it is off it prints that the units start only after login and how to fix it. With `--enable-linger` it runs `loginctl enable-linger $USER` itself; if that is refused (needs polkit rights) it prints a warning and the command to run as root. The install still succeeds.

## No user bus

Before writing anything the command runs `systemctl --user show-environment`. When that fails with "Failed to connect to bus" it prints the fix (`export XDG_RUNTIME_DIR=/run/user/$(id -u)`, `export DBUS_SESSION_BUS_ADDRESS=unix:path=$XDG_RUNTIME_DIR/bus`, lingering) and exits with an error, writing nothing. It never falls back to a system unit; run `sudo pm2go startup` for that on purpose. `unstartup --user` needs the bus too.

## OTA updates and restarts

The default update path replaces the binary at the unit's `ExecStart` path and `exec`s it in place: same pid, systemd sees no restart (as for system units, `pm2go-ota.md`). With `PMGO_SUPERVISED=1` the daemon exits 0 and `Restart=always` starts the new binary after 3 s; `KillMode=process` keeps the applications running. The unit must therefore point at the file the daemon can write (for example `~/.local/bin/pm2go`). The old-unit check in `daemon/update_unix.go` only reads the system unit path; user units made by this command always have `KillMode=process`.

## Verification

Unit rendering, flag handling, enable, disable, lingering on, off and forced, missing bus, temporary binary warning and status output are covered by unit tests with a fake runner (no real `systemctl`). A run on a real Linux host is recorded in the PR description (or stated as not run).
