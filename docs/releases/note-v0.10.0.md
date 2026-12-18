# Release notes v0.10.0

## Commander v0.10.0

Run agent actions without a controller, discover the new validation agents, and
pick up two dependency security updates.

- `Agent.Work`, `Agent.Describe` and `Agent.DiscoverActions` accept an optional
  `Runtime`. `LocalRuntime` gives an action secrets, questions, logs,
  checkpoints and shared data from providers you supply, so you can test actions
  or build a development-only MCP server without RabbitMQ, storage or a
  controller. Actions still read only their declared secrets, and readiness in
  `Describe` follows the local secrets. Session actions still require Commander.
- The agent source list adds the private validation agents: `check-discovery`
  plus the `nuclei-check`, `metasploit-check` and `python-check` runners. MCP's
  `get_agent_sources` lists them; installing them needs `GITHUB_TOKEN`, and the
  runners need Docker, their engine image and an operator-managed egress network.
- The Admin UI build uses Vite 8.3.7 for
  [GHSA-p4f5-76q4-ffq7](https://github.com/advisories/GHSA-p4f5-76q4-ffq7), and
  its tests use `ws` 8.23.3 for
  [GHSA-37g9-w4hg-h9qr](https://github.com/advisories/GHSA-37g9-w4hg-h9qr).
  Both affect only development servers and tests, not the released Admin UI.
- CI now rejects new or growing Go functions over the cyclomatic and cognitive
  complexity limits, and large functions across all modules were split. Exported
  signatures and behavior are unchanged.

Upgrade needs no migration, and API, MCP and Admin clients need no changes.
Existing `Work`, `Describe` and `DiscoverActions` calls still compile. Code that
stores these methods as function values or matches them against an interface
must use the new variadic signatures.

[Run actions without a controller](https://github.com/defos-ai/commander/blob/v0.10.0/apps/agents/README.md#run-actions-without-a-controller) ·
[Full changelog](https://github.com/defos-ai/commander/compare/v0.9.2...v0.10.0)

## Commander builder agent v0.10.0

- Align Commander module requirements with v0.10.0.
- Keep existing workspace data and managed credentials. Builder behavior is
  unchanged from v0.9.2.

Package: `github.com/defos-ai/commander/apps/agents/builder@v0.10.0`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/builder/v0.10.0/apps/agents/builder/README.md)

## Commander spawner agent v0.10.0

- Align Commander module requirements with v0.10.0.
- Keep existing installation records and child-lifecycle handling. Spawner
  behavior is unchanged from v0.9.2.

Package: `github.com/defos-ai/commander/apps/agents/spawner@v0.10.0`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/spawner/v0.10.0/apps/agents/spawner/README.md)
