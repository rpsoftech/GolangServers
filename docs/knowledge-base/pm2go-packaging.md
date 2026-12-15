# pm2go packaging

deb and rpm packages, a checksum-verifying install script and generated release notes for pm2go (issue #167). All code is in `servers/pm2go/packaging/`; CI is `.github/workflows/pm2go-packages.yml` (pull requests) and the `release` job of `.github/workflows/pm2go.yml` (tag `pm2go-v*`).

## Contents

| Path | Purpose |
|------|---------|
| `packaging/nfpm.yaml` | package definition: `/usr/bin/pm2go` (0755) and `/usr/share/doc/pm2go/README`; `VERSION`, `ARCH`, `BIN`, `README` come from the environment |
| `packaging/build.sh VERSION DISTDIR` | builds `pm2go_<v>_<arch>.deb` and `pm2go-<v>-1.<x86_64\|aarch64>.rpm` for amd64 and arm64 from the release binaries, then rewrites `SHA256SUMS` over binaries and packages |
| `packaging/install.sh` | POSIX sh installer: picks the asset for the CPU, downloads `SHA256SUMS` and the binary, refuses a missing entry or a mismatch, installs to `/usr/local/bin` (or `--dir`), optional `--startup [daemon\|hub]`, `--dry-run`, `--version`, `--base-url` |
| `packaging/release-notes.sh TAG [PREV]` | release notes from squash-merge titles `type(pm2go): title (#N)` between two `pm2go-v*` tags |
| `packaging/tests/` | `run.sh [sh\|dash\|bash]`, `lib.sh`, `test_install.sh`, `test_build.sh`, `test_notes.sh`, `fakes/` (curl, uname, nfpm) |

## How it runs

- **Pull requests** (`pm2go-packages`): a `changes` job (the shared detector, flag `pm2go`) skips the work when pm2go did not change. Jobs: `scripts` (shellcheck and the tests with sh, dash and bash) and `packages` (builds the binaries, runs `build.sh` with version `0.0.0-ci.g<sha7>`, checks the four packages with `dpkg-deb` and `rpm`, installs the amd64 deb on the runner and runs `pm2go version`, serves `dist/` on loopback and runs `install.sh` against it, including a tampered binary that must be refused). The packages and `SHA256SUMS` are uploaded as the artifact `pm2go-packages` (7 days). `pm2go-packages-ok` aggregates the jobs; skipped is fine.
- **Release** (tag `pm2go-v*`, built by the existing `release` job): after the binaries, `build.sh` adds the packages and the combined `SHA256SUMS`, `release-notes.sh` writes `RELEASE_NOTES.md`, and the release body uses it instead of GitHub's generated notes. The job now checks out the full history (`fetch-depth: 0`) because the notes read earlier tags. No session pushes tags: the release path was only checked with the tests and by reading, never run.

## Decisions and lessons

- **nfpm, not a Go dependency.** nfpm is installed in CI with `go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.46.3` from a temp directory, so `go.mod` and `go.sum` are untouched (a `go.mod` change releases every component). The version is pinned in `pm2go-packages.yml` and in the release job; change both together. Tests use a fake `nfpm`, so they need no network.
- **Package path `/usr/bin`, script path `/usr/local/bin`.** Package managers own `/usr/bin`; the script owns `/usr/local/bin`, which comes first in `PATH`. Having both installed means the script's copy wins; remove one. The package installs files only: no service is started or enabled, no maintainer scripts. `pm2go startup` writes the unit (root) and `pm2go unstartup` removes it; removing the package does not.
- **Version mapping.** Tag `pm2go-v1.2.3` gives package version `1.2.3`; the release number in the binary is still the tag (existing `-X ...cli.Version=${TAG}`). A pull request build uses `0.0.0-ci.g<sha7>` (nfpm turns the semver prerelease into `~` for deb and rpm), so a CI package sorts below any release.
- **One `SHA256SUMS`.** It lists the binaries and packages, sorted. `install.sh` reads only the line for its binary (`pm2go-linux-<arch>`), so the file with packages stays compatible with the older format.
- **Latest release lookup.** The monorepo shares releases with other components, so `install.sh` without `--version` walks `releases?per_page=100&page=N` (at most 10 pages, newest first) until it finds a `pm2go-v*` tag; an empty page ends the walk early. Failure names the number of pages searched and suggests `--version`. The fake curl serves `releases.json` for page 1, `releases-pN.json` for page N and an empty list after that.
- **Installer safety.** The binary is downloaded to a temp dir, verified, copied next to the target as `.pm2go.new` and renamed over `pm2go`: a mismatch leaves an existing install untouched, and a running binary is never overwritten in place. `curl` and a hash tool (`sha256sum` or `shasum`) are required; nothing else. The checksum protects against a corrupted or half-served download, not against a compromised release: both files come from the same place. A signature (cosign or similar) is not done.
- **Latest version.** Without `--version` the script reads the GitHub releases list and takes the first `pm2go-v*` tag, because `releases/latest` can point at another component's release in this monorepo. The list call is unauthenticated and rate limited: pass `--version` in scripts.
- **Release notes.** Only titles with scope `pm2go` and a `(#N)` suffix are listed (grouped Features, Fixes, Other changes); `PM2GO_NOTES_ALL=1` lists every scope. Commits pushed without a pull request do not appear. The range is the newest other `pm2go-v*` tag up to the tag, or all history for the first release.
- **Tests with fakes, as in `ops-kit/tests`.** `sha256sum` and `git` are real so checksums and the history range are really exercised; curl, uname and nfpm are fakes on `PATH`. The tests never touch the network or `/usr/local/bin` (`--dir` points at a temp dir) and use no timing.
- **Windows zip and `install.ps1` (#225).** The release job also builds `pm2go-<version>-windows-amd64.zip` (one file, `pm2go.exe`) and lists it in the same `SHA256SUMS`; `install.ps1` reads only that line. It is tested with fake downloads on a Windows runner (`pm2go-packages` job `powershell`), details and decisions in `pm2go-windows.md`. The hub serves the script at `/install.ps1` from an embedded copy (`hub/installscript/`) that a test keeps equal to `packaging/install.ps1`: copy it over after every edit.
- **Shellcheck.** Run by `pm2go-packages` (with `-s sh`, including tests and fakes) and by the `shellcheck` job of `ci.yml` (`servers/pm2go/packaging/*.sh`).

## Verification status

Verified locally: all shell tests with sh, dash and bash, shellcheck clean. Verified in CI only: nfpm install and real package builds, `dpkg-deb` and `rpm` inspection, `dpkg -i` and the install script against a served directory. Not verified: installing the rpm on a real RPM-based distribution, the release job (tag), release notes from real merge history, `install.sh --startup` as root on a real host, arm64 binaries run.

## Agent install flags (issue #195)

`install.sh --hub URL --key KEY [--name MACHINE]` installs, runs `pm2go startup daemon` and `pm2go link --key-stdin` (root needed, checked before the download). The hub serves the script at `/install.sh` from an embedded copy (`hub/installscript/install.sh`, kept identical by `TestInstallScriptCopyMatches`: edit this file, then copy it). See [pm2go-add-server.md](pm2go-add-server.md).
