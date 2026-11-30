# #171: Pin runner images, Windows job blocking, SDK aggregate check

Status: in progress
Branch: ci/runner-pins
PR: (set when opened)
Issue: https://github.com/rpsoftech/GolangServers/issues/171
Size: S | Lane: tooling | Needs first: none
Hot files: `.github/workflows/*`

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: pin `ubuntu-24.04` and `windows-2025` in every workflow. Why: moving `-latest` images broke the SDK workflow (#156).
- 2026-11-30: `tests on windows` is blocking and in `pm2go-ok`. Why: 14 consecutive green runs of the pm2go workflow (threshold 10).
- 2026-11-30: added `sdks-ok`, but branch protection must not require it (path-filtered workflow never reports on other PRs). Require `ci-ok` and `pm2go-ok`. Why: a required check that never runs blocks merges.

## Log

## Handoff

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
