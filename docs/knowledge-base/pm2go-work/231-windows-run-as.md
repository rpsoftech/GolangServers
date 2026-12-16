# #231: run a pm2go app as another Windows account

Status: PR open
Branch: feat/windows-run-as
PR: (see the pull request list for this branch)
Issue: https://github.com/rpsoftech/GolangServers/issues/231
Size: medium | Lane: daemon, cli, common | Needs first: #226 (merged), #232 (merged)
Hot files: common/types.go (one field line), daemon/proc.go (none), daemon/winsup.go (one line), daemon/stopcmd.go, cli/commands.go (flag, verb), cli/format.go (row)

Behaviour doc: [pm2go-run-as.md](../pm2go-run-as.md), summary in [pm2go-windows.md](../pm2go-windows.md).

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-12-16: the config field is `run_as`, one string naming the account: `DOMAIN\user`, `.\user` (local), `user@domain` (UPN) or a bare `user` (local). The password is never a config field. Why: an ecosystem file is committed, copied, exported, shown by `describe` and sent to the hub as part of `AppConfig`; a name is not a secret, a password is.
- 2026-12-16: the password is stored on the host only, in `%ProgramData%\pm2go\credentials\`, one file per account, sealed with DPAPI in **machine scope** (`CRYPTPROTECT_LOCAL_MACHINE`) with the account name as extra entropy, in a directory whose DACL is protected and allows only SYSTEM and Administrators. Why: the service runs as LocalSystem and the operator sets the password from an elevated shell as a different identity, so DPAPI user scope would not open across the two. Machine scope opens for any local process, so the protection is the directory ACL (the same trust boundary as an LSA secret, whose readers are SYSTEM and administrators), and the blob is useless on another machine. An LSA secret was the alternative: it needs raw `Lsa*` calls with hand-made structures (x/sys has none) that cannot be tried on the Mac this was written on; rejected for risk, not for security. A file store behind a small seam (`credSealer`) can move to LSA later without a format change for callers.
- 2026-12-16: the password is entered only through the CLI: `pm2go credential set ACCOUNT` prompts twice without echo (`--password-stdin` for scripts). No flag takes the password, no environment variable, no hub or API route. `credential list` prints names only, `credential verify` tries a logon, `credential rm` deletes. Why: process lists, shell history, the hub and its audit log must never see it. The hub can set `run_as` (a name) in the `start` config, but cannot set the password: the host operator does.
- 2026-12-16: the child starts with `LogonUser` (batch logon, then service logon when batch is not granted) and the primary token goes into `SysProcAttr.Token`, which makes Go call `CreateProcessAsUser`. Why: the rest of the start path stays as it is: `CREATE_SUSPENDED`, assignment to the Job Object, resume, `CREATE_NEW_PROCESS_GROUP | CREATE_NO_WINDOW`, inherited log handles. So tree kill, kill timeout and the `__ctrlbreak` helper keep working unchanged. `CreateProcessWithLogonW` was rejected: Go cannot call it through `exec.Cmd`, it cannot create the process suspended through Go, and it hands over no inheritable log handles.
- 2026-12-16: the daemon needs `SeAssignPrimaryTokenPrivilege` and `SeIncreaseQuotaPrivilege`; LocalSystem (the service) has them, a plain elevated administrator does not. The daemon enables them in its own token before the start, and a missing privilege ends in one clear error that says to run the daemon as the service. Why: a Windows rule, not ours; documented instead of worked around.
- 2026-12-16: the log files stay opened by the daemon and are inherited by the child, so the account needs no access to the pm2go log directory (no chown or ACL edit). The `cwd`, the script and its data must be readable and runnable by the account: that is the operator's job, and the error names the account. Why: an inherited handle keeps the access it was opened with, and it keeps the copy-truncate rotation of #226 working.
- 2026-12-16: the environment of the child is the daemon environment except the per-user variables (`USERPROFILE`, `APPDATA`, `LOCALAPPDATA`, `TEMP`, `TMP`, `USERNAME`, `USERDOMAIN`, `HOMEDRIVE`, `HOMEPATH`), which come from the account's own block (`CreateEnvironmentBlock`); a key the app sets in `env` or `env_file` still wins. The user profile is not loaded (no `HKCU`). Why: a child that inherits the SYSTEM profile paths would write into the wrong profile.
- 2026-12-16: stop command: `runStopCommand` already applies `p.runAs`; on Windows that is now the same token path. A process adopted after a daemon restart has no `p.runAs`, so `requestStop` resolves the account again from the config (this also fixes the Linux uid case). Why: otherwise the stop command of an adopted app would run as the daemon, not as the app.
- 2026-12-16: validation: `common` checks the shape of `run_as` on every OS (also on the hub, which validates configs for any agent); it refuses `run_as` with `uid`/`gid`, on `monitor_only` and `monitor_service`, built-in service accounts (`NT AUTHORITY`, `NT SERVICE`: no password) and anything that looks like `user:password`. The daemon refuses `run_as` on non-Windows with one error that points to `uid` and `gid`, and on Windows checks at start (before anything spawns, also in ecosystem validate-first) that a credential exists. The `uid/gid` error on Windows now points to `run_as`. Why: a typo must fail at start, not at the first restart.
- 2026-12-16: secret masking: the only thing about the credential in `AppConfig`, `describe`, `jlist`, the hub snapshot, ecosystem files and exports is the account name. Error texts from the logon never include the password, and the password buffer is zeroed after the logon. A test feeds a known password through the store and the start path and searches every output for it. Why: "never appears in logs, describe, hub or exports" is the acceptance rule.
- 2026-12-16: no new dependency and no `go.mod` change (`golang.org/x/sys/windows` and `golang.org/x/term` are already required). `LogonUserW` is called through a lazy `advapi32` proc because x/sys has no wrapper.

## Log

- 2026-12-16: claimed the issue, read the docs and the Windows daemon code, branch `feat/windows-run-as` from `main` (includes #232 and #233).
- Written on a Mac: Windows code is checked with `GOOS=windows go vet`. See the PR for what ran only in CI.

## Handoff

Follow-ups: LSA secret store, loading the user profile (`LoadUserProfile`) for apps that need `HKCU`, a hub dashboard form for credentials (decided against: the hub must never hold a password), group managed service accounts (no password).

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #231 run as another Windows account.
