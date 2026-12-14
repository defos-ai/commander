# Release notes v0.9.2

## Commander v0.9.2

Stop the controller's operation scheduler from reading the agent inventory and
open operations from MongoDB on every tick.

- The scheduler now runs only when something can change a dispatch decision:
  a new task or result, a change in agent readiness or placement, or a
  5-second recheck while tasks are queued. An idle controller reads no agent
  inventory. Previously it listed every agent and reloaded each open operation
  and its scope records about 10 times per second, with or without queued work.
- Queued tasks still dispatch promptly: the scheduler wakes when the agent
  inventory changes, so a task waiting for an agent starts as soon as that
  agent becomes ready. Heartbeats that change only timestamps do not trigger
  a full pass.
- Inventory reads now follow agent activity: about one list per agent
  heartbeat (every 30 seconds per agent by default), plus one pass every
  5 seconds while tasks stay queued.

Upgrade the controller to reduce the reads. Saved state needs no migration, and
API, MCP and Admin clients need no changes. Custom `operation.AgentCatalog`
implementations must add `Changed() <-chan struct{}`, returning a channel that
closes after the inventory changes.

[Operations](https://github.com/defos-ai/commander/blob/v0.9.2/docs/features/operations.md) ·
[Full changelog](https://github.com/defos-ai/commander/compare/v0.9.1...v0.9.2)

## Commander builder agent v0.9.2

- Align Commander module requirements with v0.9.2.
- Keep existing workspace data and managed credentials. Builder behavior is
  unchanged from v0.9.1.

Package: `github.com/defos-ai/commander/apps/agents/builder@v0.9.2`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/builder/v0.9.2/apps/agents/builder/README.md)

## Commander spawner agent v0.9.2

- Align Commander module requirements with v0.9.2.
- Keep existing installation records and child-lifecycle handling. Spawner
  behavior is unchanged from v0.9.1.

Package: `github.com/defos-ai/commander/apps/agents/spawner@v0.9.2`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/spawner/v0.9.2/apps/agents/spawner/README.md)
