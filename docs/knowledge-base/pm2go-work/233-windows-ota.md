# #233: OTA update of the pm2go binary on Windows

Status: PR open
Branch: feat/windows-ota
PR: (see the pull request list for this branch)
Issue: https://github.com/rpsoftech/GolangServers/issues/233
Size: medium | Lane: daemon, deploy, hub | Needs first: #225, #226 (merged)
Hot files: daemon/update.go, daemon/server.go (small), utility/deploy/components.go, hub/rollout.go. `common.AppConfig` untouched (#232).

Behaviour doc: [pm2go-ota.md](../pm2go-ota.md) section 9, [pm2go-windows.md](../pm2go-windows.md) "OTA on Windows".

## Decisions

- 2026-12-15: Windows uses the signed KV release (`windows/amd64` target added to the pm2go component), not the GitHub zip with `SHA256SUMS`. Why: one update mechanism; the signature plus sha256 chain is stronger than a checksum file; the hub cache and `update_apply` are already per os and arch, so rollouts offer a Windows host only its own asset. The issue text named zip and `SHA256SUMS`; `install.ps1` keeps that path.
- 2026-12-15: swap by two renames (`.prev`, then the staged `.new.exe`), restore by renaming the current exe to `.old` first. Why: a running exe can be renamed but not overwritten; a hard link (Linux) does not help.
- 2026-12-15: restart is exit code 1 under the service (`ErrServiceRestart`) after the normal clean shutdown; a console daemon starts a detached copy. Why: the SCM recovery action (5 s) restarts the service without a new mechanism, and the clean shutdown already clears the job flag so applications keep running.
- 2026-12-15: rollout start skips a host whose platform latest is known to be below the target. Why: versions are shared across targets, so a missing Windows build must not fail a rollout host by host.
- 2026-12-15: Windows is `windows/amd64` only. Why: the release zip and installer have no arm64 build.

## Log

- 2026-12-15: implemented on a Mac; Windows code checked with `GOOS=windows go vet`, run only in the Windows CI job.

## Handoff

Not run on a real Windows host: service restart by the SCM after an update, adoption after it, rollout to a Windows host. Release pipeline publishes `windows/amd64` on the next release of the pm2go component; nothing was published here.
