# #171: Pin runner images, Windows job blocking, SDK aggregate check

Status: done
Branch: ci/runner-pins
PR: https://github.com/rpsoftech/GolangServers/pull/173
Issue: https://github.com/rpsoftech/GolangServers/issues/171
Size: S | Lane: tooling | Needs first: none
Hot files: `.github/workflows/*`

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: pin `ubuntu-24.04` and `windows-2025` in every workflow. Why: moving `-latest` images broke the SDK workflow (#156).
- 2026-11-30: `tests on windows` is blocking and in `pm2go-ok`. Why: 14 consecutive green runs of the pm2go workflow (threshold 10).
- 2026-11-30: added `sdks-ok`, but branch protection must not require it (path-filtered workflow never reports on other PRs). Require `ci-ok` and `pm2go-ok`. Why: a required check that never runs blocks merges.

## Log

- 2026-11-30: docs-only demo: heavy jobs skipped, ci-ok and pm2go-ok green: https://github.com/rpsoftech/GolangServers/actions/runs/46385461743 and https://github.com/rpsoftech/GolangServers/actions/runs/46385461777 (test PR closed, branch deleted).
- 2026-11-30: ubuntu-24.04 ships shellcheck 0.9: two trap-called functions in ops-kit scripts needed `SC2317` next to `SC2329` in their disable comments.
- 2026-11-30: owner action: require ci-ok and pm2go-ok in branch protection of main (not sdks-ok, path filtered).

## Handoff

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
