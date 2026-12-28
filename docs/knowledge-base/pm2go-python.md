# Python apps under pm2go

Code: `servers/pm2go/daemon/launch.go`, used by `Proc.buildCmd`. Tests: `daemon/launch_test.go` (one runs a real Python; on the Windows CI runner a missing Python fails it).

## What pm2go does for a Python app

An app counts as Python when its interpreter, or its script, is `python`, `python3.x`, `pythonw`, `pypy` or `py`, or when the script ends in `.py` and has no interpreter.

- **Output at once**: `PYTHONUNBUFFERED=1`. Python buffers stdout in blocks when it is a file, so a long running script looked dead: status online, empty log.
- **UTF-8 output on Windows**: `PYTHONIOENCODING=utf-8`. Python writes a redirected stdout in the ANSI code page there, and `print` of a character outside it raises `UnicodeEncodeError`.
- Both are defaults. The shell environment, `env_file` and `env` override them. `pm2go env NAME` shows them.
- **Interpreter of a `.py` script** without `interpreter`: `python`, then `py`, then `python3` on Windows (its installer creates no `python3.exe`), `python3` then `python` elsewhere. A `...\Microsoft\WindowsApps\python.exe` alias, which may only open the Store (exit code 9009), is used only when nothing else is found.

## Which PATH finds the program

For every app (not only Python) and for command health checks, a bare program name is searched in the PATH of the app's environment first, then in the daemon's. The CLI validates with the user's PATH, but the daemon is often a service with the machine PATH only, so `"interpreter": "python"` passed validation and then failed to start when Python was installed for one user.

## Session 0: apps that need the desktop

The pm2go Windows service runs in session 0, which has no desktop. A script that drives a desktop program from there starts, but does not work with the program the user sees. The usual case is the `MetaTrader5` package: `mt5.initialize()` talks to `terminal64.exe`, which must run, logged in, in the same user session. Typical symptoms are `initialize()` returning `False`, an IPC timeout, or a second, hidden terminal. `run_as` does not help: it changes the account, not the session.

Until pm2go can start an app in a user's session, run the daemon in that session. In an elevated shell of the logged-in user: `pm2go delete all`, `pm2go unstartup`, then `pm2go start ecosystem.json`. The first call starts the daemon in this session. Disconnecting RDP keeps it running, signing out ends it, and it does not start at boot. Delete the apps first: a stopped service leaves them running in session 0 and the next daemon would adopt them. Not tried on a real Windows host.

## Graceful stop on Windows

The stop signal is Ctrl+Break, which Python delivers as `signal.SIGBREAK`, not as `KeyboardInterrupt`. Without a handler Python ends at once, without `finally` or `atexit`:

```python
import signal, sys
if hasattr(signal, "SIGBREAK"):
    signal.signal(signal.SIGBREAK, lambda *_: sys.exit(0))
```
