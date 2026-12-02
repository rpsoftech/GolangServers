# pm2go add-server dialog and one-line agent install

Issue #195. An admin presses **Add server** on the Servers page, names the machine, and gets one command to run on the host. It installs pm2go (checksum verified), starts the agent as a systemd service and links the host to the hub. Code: `hub/api_install.go`, `hub/installscript/install.sh` (embedded copy), `packaging/install.sh` (`--hub`, `--key`, `--name`), UI `hub/ui/add-server.js`. Tests: `hub/api_install_test.go`, `hub/uitest/add-server.test.js`, `packaging/tests/test_install.sh`.

## Flow

1. Dialog (admin only; the button is not drawn for other roles) asks for the machine name, key expiry in days and whether to prefix `sudo`.
2. `POST /api/servers/add` `{machine, expires_days?, version?, sudo?}` creates a per-host agent key (`pm2go-agent-keys.md`) named and bound to the machine, and returns `{command, key, hub, info}` once.
3. The dialog shows the command with a Copy button. Closing it drops the text; the key cannot be shown again (create or rotate another).
4. On the host: `curl -fsSL '<hub>/install.sh' | sudo sh -s -- --hub '<hub>' --key '<key>' --name '<machine>'`.

The script downloads the release binary and `SHA256SUMS` from GitHub (`--version`, `--base-url` as before), verifies the hash, installs to `/usr/local/bin`, runs `pm2go startup daemon` (systemd unit, started now) and then `pm2go link --hub ... --key-stdin --name ...`, retrying link for up to 20 s while the service comes up. The host shows under Servers when the agent connects.

## Rules and decisions

- **Hub address**: `public_url` from the hub config when set, else scheme and host of the request (`https` when TLS or a trusted `X-Forwarded-Proto`). A value with characters outside a conservative set is refused (400) instead of quoted, so a forged `Host` header cannot inject shell. Every value in the command is also single-quoted.
- **Machine name**: `^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$` (same regexp in Go and JS; a test keeps them equal). Version: `pm2go-v1.2.3` style.
- **Role and audit**: admin, cookie session only (an API token is refused, like all key creation); CSRF applies. Audit action `server.add` with key id and expiry, never the key. The key itself also appears under Agent keys like any other key and can be revoked or rotated there.
- **`/install.sh` is public** and unauthenticated: it is the repository script and holds no secret. `Cache-Control: no-store`. The embedded copy must equal `packaging/install.sh` (`go:embed` cannot reach a parent directory); `TestInstallScriptCopyMatches` fails when they differ. Edit `packaging/install.sh`, then copy it over `hub/installscript/install.sh`.
- **Key on the command line**: the key is in the command the admin pastes, so it is visible in `ps` and shell history on that host while the command runs. The script hands it to `pm2go link` on stdin, so it is not on that process's command line. This is the same trade-off as other one-line installers; use a short expiry (for example 1 day) when that matters, or the manual `--key-file` flow in the operator guide.
- **Root**: `--hub` needs root (it installs a system service); the script stops early with a clear message otherwise. `PM2GO_SKIP_ROOT_CHECK=1` exists for the tests only. `--hub` cannot be combined with `--startup`.
- **Binary source**: the release on GitHub, not the hub. A hub without internet access needs `--base-url` (a directory with `SHA256SUMS` and `pm2go-linux-<arch>`) added to the command; version skew between hub and agent is shown on the server card.
- No migration, no new dependency, `go.mod` untouched.

## Verified

Unit tests for the route (roles, token refusal, validation, quoting, audit has no secret, the key connects and binds), the script with fake `curl`, `uname` and `pm2go` (sh, dash, bash), the JS helpers. Run by hand: real hub on loopback in a temp home, dialog in the browser pane (desktop and 375 px, dark and light, no console errors, no horizontal scroll), then the served script piped to `sh` with a fake release directory and a fake `pm2go` that dialled `/agent/ws` with the key: the hub answered 101.

Not verified: a clean Linux host with systemd and the real release binary (needs a published release containing this script's `link` flow); `sudo` behaviour; arm64.
