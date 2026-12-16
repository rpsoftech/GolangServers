# pm2go stop command (`stop_command`)

An app can be stopped by its own command instead of a signal, for example `nginx -s quit`, or the stop script of a Windows program that ignores Ctrl+Break. Issue #232. Code: `daemon/stopcmd.go`, validation in `common/stopcmd.go`, one field in `common.AppConfig`.

## Setting it

| Where | How |
|-------|-----|
| CLI | `pm2go start nginx --stop-command "nginx -s quit"` |
| Ecosystem file (JSON or YAML) | key `stop_command` of an app |
| Hub API | `config.stop_command` of the `start` command (`POST /api/servers/{name}/command`, role admin), see `openapi.yaml` |
| Hub dashboard | process page shows a "Stop command" row. The dashboard has no form that edits an app config (apps are started with the CLI, an ecosystem file or the API), so there is no form field to add |
| `pm2go describe` | row `stop command` |

The value is one command line. It runs through `sh -c` on Linux and macOS and through `cmd.exe /d /s /c` on Windows, the same way a `script` that holds spaces and no separate `args` does.

## What a stop does

Applies to `stop`, `restart`, `delete`, `kill`, `scale` down, the soft restarts (watch, cron, max memory) and the stop of a process that did not become ready in time.

1. With `stop_command`, the command runs first. No signal is sent while it succeeds.
2. If the command exits non-zero, cannot start, or cannot be run as the app's user, the normal signal follows at once (SIGTERM to the process group; CTRL_BREAK_EVENT on Windows). The failure and the first 2 KiB of its output go to the daemon's stderr.
3. `kill_timeout` (default 1600 ms) counts from the moment the stop starts, command included. When the process is still alive then, it is killed (SIGKILL to the group; Job Object on Windows). A command still running at that time is killed too.
4. A command that exits 0 but leaves the app running is not an error; the app is killed after `kill_timeout`. Give the app enough `kill_timeout` for the command to finish its work.

Without `stop_command` nothing changes.

## Environment of the command

Working directory is the app's `cwd`. Environment is the daemon environment, the app's `env`, and `PMGO_NAME`, `PMGO_ID`, `PMGO_INSTANCE_ID`, `PMGO_NAMESPACE` plus `PMGO_PID`, the pid of the process being stopped (use it for `kill -USR1 "$PMGO_PID"` or a taskkill). `env_file` is not read. With `uid` or `gid` set the command runs as that user (Linux).

## Validation

`stop_command` must not be blank, longer than 4096 characters, hold a NUL byte, or be set on a `monitor_only` or `monitor_service` entry (pm2go never stops those).

## Limits and decisions

- The command runs once per stopped instance, so a 3 instance app runs it three times, each with its own `PMGO_PID`.
- On Windows a command killed at the timeout leaves its own children (the Job Object holds only the app). Keep stop commands short lived.
- A process adopted after a daemon restart has the same `stop_command`, it is part of the saved config.
- Only the command's exit status counts as success, not whether the app is gone. The wait for the app is the existing `kill_timeout` wait, so no second timer exists.

## Tests

Linux (`daemon/stopcmd_test.go`): the command stops the app and no SIGTERM arrives, a failing command falls back to SIGTERM, a command that does nothing ends in a kill after `kill_timeout`, restart uses the command. Windows job (`daemon/stopcmd_windows_test.go`): the test binary acts as the stop command and ends an app that ignores Ctrl+Break, a failing command falls back to Ctrl+Break, a command that does nothing ends in a kill. Validator, ecosystem JSON and YAML key and CLI flag are covered in `common/stopcmd_test.go` and `cli/unit_test.go`.
