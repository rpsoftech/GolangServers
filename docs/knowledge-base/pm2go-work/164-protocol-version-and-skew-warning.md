# #164: Protocol version in Hello and version skew warning

Status: done
Branch: feat/protocol-version
PR: https://github.com/rpsoftech/GolangServers/pull/180
Issue: https://github.com/rpsoftech/GolangServers/issues/164
Size: S | Lane: agent+hub | Needs first: none
Hot files: `common/proto.go`, `agent/agent.go`

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: No migration. The protocol lives in the stored hello JSON (`servers.hello`). Why: the hello is already persisted whole, so a new field costs nothing. Migration 17 stays unused.
- 2026-11-30: `Hello.Version` stays the build version; only `Protocol` is new. Why: the version is already the build number, a second field would duplicate it.
- 2026-11-30: `ProtocolVersion` = 2 and `MinAgentProtocol` = 2; a hello without the field means protocol 1. Why: every pre-field agent should show as outdated.
- 2026-11-30: New alert type `protocol_old` (info), default rule created by `ensureProtocolRule` at engine start (idempotent). Small additive edits in `hub/alerts.go` (constant, Validate case, observe case, NewEngine call); the alert page type list (`page-alerts.js`) is untouched to avoid a conflict with #136. Follow-up: add the type there.

## Log

- 2026-11-30: implemented proto field, agent, hub skew (version_skew.go), badge in `versionChip` (page-updates.js), tests, docs.

## Handoff

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- protocol version in Hello and version skew warning (#164)
