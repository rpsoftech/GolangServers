# pm2go: run an app as another Windows account (`run_as`)

Issue #231. On Windows a pm2go app can run as a different account than the daemon, for example a dedicated local service account. Code: `common/runas.go` (account syntax, validation), `daemon/runas.go` (credential store, checks), `daemon/runas_windows.go` (DPAPI, logon, token), `cli/credential.go` (`pm2go credential`). Decisions: [pm2go-work/231-windows-run-as.md](pm2go-work/231-windows-run-as.md).

## Using it

```
pm2go credential set .\svcapp          # elevated shell; asks for the password twice, no echo
pm2go credential verify .\svcapp       # optional: logs the account on
pm2go start app.exe --run-as .\svcapp
```

Ecosystem file (JSON or YAML) and the hub `start` command take the key `run_as`. The value is an account name only:

| Form | Meaning |
|------|---------|
| `.\svcapp` or `svcapp` | local account of this machine |
| `CORP\deploy` | domain account (NetBIOS or DNS domain) |
| `deploy@corp.example.com` | user principal name |

`NT AUTHORITY\...` and `NT SERVICE\...` are refused: they have no password. A value that looks like `user:password` is refused with a pointer to `pm2go credential set`. The credential is looked up by the account name in lower case, so write the account the same way in `credential set` and in `run_as` (`.\svc` and `HOST\svc` are two entries).

`pm2go describe` shows `run as`, the dashboard shows "Run as". Both show the account name only.

## Where the password lives

- `%ProgramData%\pm2go\credentials\<hash>.cred`, one file per account: JSON with the account name and the base64 of the sealed password.
- Sealed with **DPAPI, machine scope** (`CRYPTPROTECT_LOCAL_MACHINE`), with `pm2go run_as v1` plus the account as extra entropy, so a file copied to another account's name does not open, and a file copied to another machine does not open at all.
- The directory gets a **protected DACL** with SYSTEM and Administrators only (full control). Standard users cannot list or read it. `credential set`, `rm` and `verify` therefore need an elevated shell; the service (LocalSystem) reads it.
- Machine scope means any administrator or SYSTEM process on the host can recover the password. That is the same boundary as an LSA secret or a service's own stored logon password; it is the price of a service that runs unattended. The aim is that the password is in none of the places that travel: the ecosystem file, `jlist`, `describe`, logs, the hub snapshot and database, config exports, the hub's backup, `ps`.
- The password is entered at a prompt. `--password-stdin` reads one line for scripts. No flag, environment variable or API route carries it, and there is no way to set it from the hub.

## What is stored where

| Place | Contains |
|-------|----------|
| `AppConfig` (`run_as`), state file, dump file, ecosystem file, `describe`, `jlist`, hub snapshot, hub exports | the account name |
| `credentials\*.cred` | account name and sealed password |
| daemon log, hub log, audit log | account name; logon errors never include the password |
| memory of the daemon | the password, for the logon only; the buffer is zeroed afterwards |

## How the child starts

1. Start checks (before anything is spawned, also for every app of an ecosystem file): the daemon is on Windows, `run_as` is well formed, a credential is stored. Otherwise the start fails with one error, for example `"api": run_as ".\svcapp": no stored credential ...: run `pm2go credential set .\svcapp` in an elevated shell`.
2. `LogonUser` with a **batch** logon (what the task scheduler uses); if the account lacks "Log on as a batch job", a **service** logon is tried. The error says what failed: wrong password, disabled, locked out, logon right missing, password expired.
3. The primary token goes into `SysProcAttr.Token`, so os/exec calls `CreateProcessAsUser`. The process is created suspended, put into its Job Object and resumed, as for any other app: the tree kill, `kill_timeout`, `__ctrlbreak` helper (CTRL_BREAK_EVENT), adoption and exit codes work as in [pm2go-windows.md](pm2go-windows.md).
4. Environment: the daemon environment, except the per-user variables (`USERPROFILE`, `APPDATA`, `LOCALAPPDATA`, `TEMP`, `TMP`, `USERNAME`, `USERDOMAIN`, `HOMEDRIVE`, `HOMEPATH`), which come from the account (`CreateEnvironmentBlock`). A key the app sets in `env` or `env_file` wins. The user profile is **not loaded**: `HKEY_CURRENT_USER` is not available to the app, and an account that never logged on interactively has no profile folder yet, so `USERPROFILE` is `C:\Users\Default` (verified in CI).
5. The log files stay opened by the daemon and are inherited by the child, so the account needs no right on `%ProgramData%\pm2go\logs`. The `cwd`, the program and its data must be readable and executable by the account; if not, the app exits at once with an access error.
6. The token is closed as soon as the process exists.

## Stop command

`stop_command` runs as the same account, with the same token path (`runStopCommand` applies the credential). After a daemon restart an adopted app has no credential in memory, so the stop resolves `run_as` again from the saved config; this also fixes the same gap for `uid` on Linux.

## Requirements and limits

- The daemon needs `SeAssignPrimaryTokenPrivilege` and `SeIncreaseQuotaPrivilege`. LocalSystem, the account of the pm2go service, has them. A daemon started by hand from an elevated administrator shell does not: the start fails with `A required privilege is not held by the client` plus a hint to run the daemon as the service. pm2go enables the privileges in its own token; it cannot add them.
- Job assignment, resume and the adoption checks open the child by pid. LocalSystem and elevated administrators are allowed to; if the assignment fails anyway, the existing fallback (walk the process tree on stop) applies.
- The CTRL_BREAK helper attaches to the console of a child of another account. If Windows refuses, the stop falls back to ending the tree at once, as it does for any undeliverable event (the stop command, when configured, runs first).
- The account must be able to log on as a batch job or a service. Group managed service accounts (no password), the built-in service accounts and smart-card accounts are not supported.
- GUI programs are not supported; use [`user_session`](pm2go-user-session.md) for them (no window station or desktop is set up for the account; `CREATE_NO_WINDOW` console programs, servers and scripts are the target).
- Changing the password of the account means running `pm2go credential set` again; apps that run keep running, the next start uses the new one. A password that expires makes the next restart fail with the logon error, which is shown in `describe` and the daemon log.
- `run_as` together with `uid` or `gid`, or on a `monitor_only` or `monitor_service` entry, is refused. On Linux and macOS a daemon refuses `run_as` with `run_as is only supported on Windows (use uid and gid on Linux)`; the hub accepts the key for any agent (it only checks the syntax), the agent decides.

## Tests

Every OS: account syntax and validation, ecosystem keys (`common/runas_test.go`); store round trip, binding to the account, damaged and moved files, refusals, start checks per OS, per-user environment merge, no password in config, info and errors, stop command of an adopted app (`daemon/runas_test.go`, `daemon/runas_stop_test.go`); CLI prompts, `--password-stdin`, no password flag, flag and describe row (`cli/credential_test.go`). Windows job (`daemon/runas_windows_test.go`): the real DPAPI store and its directory ACL; a logon with a wrong password; a real app started as a fresh local user (`net user`), checking who it runs as, the profile variables, the stop command's account, stop and restart. The last two skip with a stated reason when the runner cannot create users or does not hold the privilege.
