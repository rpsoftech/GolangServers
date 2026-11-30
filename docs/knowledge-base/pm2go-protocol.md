# pm2go: protocol version and version skew

Status: implemented (issue #164).

Agent and hub are separate binaries and OTA staged rollouts make different builds the normal case (`pm2go-ota.md`). The agent says which wire protocol it speaks in its first message, and the hub tells the operator when the two do not match.

## Fields

`common.Hello` (first message of every agent connection):

- `version`: the build version of the agent (the OTA release number, or `dev`). Unchanged, recorded per server as before.
- `protocol`: integer, `common.ProtocolVersion` of the agent build (omitted when 0). New and additive.

The hub stores the whole hello (`servers.hello`, JSON), so the protocol is persisted per server with no migration and survives a hub restart. An agent that does not send `protocol` (built before #164) counts as protocol 1.

## Compatibility rule

1. The hub never refuses a connection because of the protocol number. A hello with an unknown or missing `protocol` is accepted and the agent works as before.
2. Wire changes are additive: new optional JSON fields and new message types that a peer may ignore. These do **not** raise `ProtocolVersion`. Both sides ignore unknown fields and unknown message types.
3. `common.ProtocolVersion` is raised only for a change an older peer cannot ignore (a field changing meaning, a required field, a changed message order). Raise it in the same change as that wire change, and decide in the same change whether `hub.MinAgentProtocol` rises too.
4. `hub.MinAgentProtocol` is the oldest agent protocol the hub fully supports. It rises only when the hub drops support for the older behaviour. The first release with the field is protocol 2 and the minimum is 2, so every agent from before the field shows as outdated, which is the useful signal: those hosts should be updated.
5. A rollout that updates the hub first and the agents second is the supported order. An agent newer than the hub is allowed and flagged ("agent newer than hub") so the operator updates the hub.

## What the operator sees

- Servers list: `GET /api/servers` gains `protocol`, `skew` (`older`, `newer` or empty) and `skew_text`. The dashboard shows a badge next to the version chip: "protocol outdated" (hover text says what to do) or "agent newer than hub". No badge when compatible.
- Alert: rule type `protocol_old`, default rule "Agent protocol outdated" at level `info`, created at hub start when no `protocol_old` rule exists (new and existing hubs). It fires for an online host whose protocol is below the minimum and resolves when the host updates. It needs only the hello, not a snapshot. To silence it, disable the rule or add a silence; a deleted default is recreated at the next hub start only if no `protocol_old` rule is left.

## Code

- `servers/pm2go/common/proto.go`: `Hello.Protocol`, `ProtocolVersion`.
- `servers/pm2go/agent/agent.go`: fills `Protocol` in the hello.
- `servers/pm2go/hub/version_skew.go`: `MinAgentProtocol`, `ProtocolOf`, `skewOf`, `skewText`, the `protocol_old` observation and the default rule.
- `servers/pm2go/hub/ui/page-updates.js`: `versionChip` shows the badge.
- Tests: `hub/version_skew_test.go` (old agent hello without the field and new agent connect, summary, stored hello, alert), `agent/backlog_test.go` (hello carries the protocol), `hub/uitest/skew.test.js`.

## Not done

The alert rule editor in the dashboard does not list `protocol_old` as a type yet (the default rule is created by the hub; editing the type list is in `page-alerts.js`, which other work is changing). The rule can be disabled or deleted through the existing rule actions.
