# Release notes v0.9.1

## Commander v0.9.1

Stop the controller's interrupted-task recovery from polling MongoDB
continuously, and update a vulnerable compression dependency.

- Recovery of a task whose execution has no saved result now backs off from
  250 ms to 5 s between checks. It wakes as soon as any result is saved, so
  late results still settle promptly. Checks read only the execution's
  completion time and load the full record once a result exists. Previously
  each stuck task read the full execution record and agent inventory about
  17 times per second indefinitely.
- Observation of interrupted tasks backs off from 1 s to 5 minutes. After
  24 hours without a result, the next inconclusive check marks the task
  `failed` with an error that says its outcome is unknown. Commander still never
  dispatches an uncertain execution again; review the failed task before
  assigning replacement work.
- Update `github.com/klauspost/compress` to v1.20.5 for
  [GHSA-fpmh-frq8-7rj8](https://github.com/advisories/GHSA-fpmh-frq8-7rj8), a
  zstd decoding panic. Commander uses it only through the MongoDB driver's
  optional wire compression, which is not enabled by default.

Upgrade the controller to stop the polling. On the first check after
upgrading, tasks interrupted more than 24 hours earlier become `failed`.
Saved state needs no migration, and API, MCP and Admin clients need no changes.
Custom `executions.ExecutionStore` implementations must add
`Completed(ctx, agentID, commandID) (bool, error)`, returning
`executions.ErrUnknownExecution` for a missing execution.

[Operation recovery](https://github.com/defos-ai/commander/blob/v0.9.1/docs/features/operations.md) ·
[Full changelog](https://github.com/defos-ai/commander/compare/v0.9.0...v0.9.1)

## Commander builder agent v0.9.1

- Align Commander module requirements with v0.9.1.
- Keep existing workspace data and managed credentials. Builder behavior is
  unchanged from v0.9.0.

Package: `github.com/defos-ai/commander/apps/agents/builder@v0.9.1`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/builder/v0.9.1/apps/agents/builder/README.md)

## Commander spawner agent v0.9.1

- Align Commander module requirements with v0.9.1.
- Keep existing installation records and child-lifecycle handling. Spawner
  behavior is unchanged from v0.9.0.

Package: `github.com/defos-ai/commander/apps/agents/spawner@v0.9.1`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/spawner/v0.9.1/apps/agents/spawner/README.md)
