# pm2go: run an app on the desktop of a logged-in user (`user_session`)

Windows only. Code: `common/usersession.go` (validation), `daemon/session.go` (rules, session choice), `daemon/session_windows.go` (token, start), `Proc.loop` (waiting for the login).

## Why

The pm2go service runs in session 0, which has no desktop. A script that drives a desktop program from there starts, but does not reach the program the user sees. The case that led to this is the Python package `MetaTrader5`: `mt5.initialize()` talks to `terminal64.exe` in the same session. `run_as` does not help: it changes the account, not the session.

## Using it

```json
{
  "name": "Meta Server",
  "script": "./main.py",
  "interpreter": "C:\\Python310\\python.exe",
  "user_session": "Administrator"
}
```

Command line: `pm2go start app.exe --user-session Administrator`. The value is an account in the forms of `run_as` (`user`, `.\user`, `CORP\user`, `user@domain`), or `"*"` for any logged-in user. Prefer the account name on a host where several people log in. No password is needed or stored.

## Behaviour

- **Nobody logged in**: the app shows `waiting-restart` with the error "... is not logged in; the app starts after the login". pm2go looks every 5 s. This does not count as a restart or a failed start. So after a reboot the app starts once the user logs in; for an unattended host, set up automatic logon in Windows.
- **RDP disconnect** keeps the session and the app. **Signing out** ends both; the app waits for the next login. With `autorestart: false` it stays stopped.
- Restarts wait at least 3 s, because during a sign-out the session still exists while programs in it already end; restarts at once would use up `max_restarts`.
- Several sessions of the user: one in use comes before a disconnected one, then the lowest id.
- The app gets the token that `WTSQueryUserToken` returns, the same rights as programs the user starts normally. With UAC that is the not elevated token. MetaTrader started with "Run as administrator" is then out of reach for the script.
- Per-user variables (`USERPROFILE`, `APPDATA`, ...) come from the user, as with `run_as`. `HKEY_CURRENT_USER` works, because the profile is loaded.
- A desktop program started this way shows its window. A console program gets no console window.
- `stop_command` runs in the session too, but its output is not part of the failure message. Ctrl+Break is sent by a helper in the same session.
- Not together with `run_as`, `uid`, `gid` or a monitor entry.

## Requirements

Only LocalSystem, the account of the service, may ask for the token of another user's session. A daemon started by hand works for its own session (the app starts the usual way) and refuses others with a clear error. The user must be able to read and run the program and its `cwd`; the log files are opened by the daemon and inherited.

## Design notes

- `os/exec` cannot set the desktop (`STARTUPINFO.lpDesktop`), so `startInSession` calls `CreateProcessAsUser` with `winsta0\default` and then sets `cmd.Process`. Suspended start, job object, `cmd.Wait` and adoption stay shared with all other apps.
- The Win32 documentation says that handles cannot be inherited across sessions and that a job holds processes of one session only. `TestWinUserSessionStartsOnTheDesktopOfTheUser` checks both, plus the desktop, the user and the graceful stop. It runs as SYSTEM in session 0 through a scheduled task in the Windows CI job, and that job fails when the test is skipped.
- An unknown account is an error at the start, not a wait: a typo must not look like "not logged in".
