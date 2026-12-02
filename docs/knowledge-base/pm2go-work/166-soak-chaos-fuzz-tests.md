# #166: Soak and load tests, chaos tests, fuzz tests

Status: review
Branch: test/soak-chaos-fuzz
PR:
Issue: https://github.com/rpsoftech/GolangServers/issues/166
Size: L | Lane: tests | Needs first: none
Hot files: new test files only

## Decisions

- 2026-12-01: soak and chaos live in the e2e package under a build tag, so normal runs never compile them. Why: they take minutes and must not run on every PR.

Format: `- <date>: <decision>. Why: <reason>.`

## Log

- Fuzz targets: cli ParseInterspersed, common ecosystem JSON and YAML, hub Fingerprint; seeds are f.Add so they run in normal CI. 20 s of fuzzing each found nothing.
- Soak and chaos: build tag soak in e2e, workflow pm2go-soak.yml (schedule, dispatch, path filtered PR). Details and numbers in pm2go-load.md.
- Finding: agent reconnect backoff doubles across quick outages (1 s to 30 s cap); by design, documented, not changed.
- Not covered: protocol message fuzzing, black-hole network (needs a long fixed wait), Linux-only daemon checks (issue 199).

## Handoff

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
