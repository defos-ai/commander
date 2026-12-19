# Release notes v0.11.0

## Commander v0.11.0

Group agents with tags, stop several agents in one request, and get accurate
descriptions of the validation runners.

- Agents can declare up to 16 tags, such as `validation`, in `AgentConfig.Tags`
  and `agent.yaml`. The controller saves them with the agent, and the API, MCP
  and Admin show them.
- The stop selector replaces `id` with `ids` (1–100 agent IDs) and adds `tags`,
  which match agents that declare every listed tag. Each listed ID that matches
  no current agent is reported as `agent_not_matched`. In Admin, check agents in
  the list and choose **Stop selected**, or enter a tag in **Stop agents**.
- Source list entries accept tags, and `get_agent_sources` returns and filters
  by them. The official list tags the recon, validation and fixer agents and
  drops the `cybersec` entry and entries whose repositories do not exist.
- Correction to the v0.10.0 notes: the `nuclei-check`, `metasploit-check` and
  `python-check` runners do not use a sandbox or an egress network. Since
  validation-agents v0.2.0 they run each check as a process inside their own
  container, not isolated from the runner's credentials, filesystem or network.
  Target admission limits which targets a check may name; it is not egress
  control. `get_agent_sources` now describes the runners accordingly.
- `Agent.Work` gives each call a fresh command ID, so actions that need their
  execution identity, such as for checkpoints or evidence, run with
  `LocalRuntime`. Actions and providers read it with
  `action.ExecutionFromContext`; key local checkpoints and logs by it.

Upgrade needs no migration. API and MCP clients that stop agents must send
`ids` instead of `id`. Upgrade Commander before deploying agents that declare
tags. The official source list already uses tags, so `get_agent_sources` fails
in v0.10.0 and earlier until you upgrade.

[Stop an instance or group](https://github.com/defos-ai/commander/blob/v0.11.0/docs/features/agents.md#stop-an-instance-or-group) ·
[Full changelog](https://github.com/defos-ai/commander/compare/v0.10.0...v0.11.0)

## Commander builder agent v0.11.0

- Align Commander module requirements with v0.11.0.
- Keep existing workspace data and managed credentials. Builder behavior is
  unchanged from v0.10.0.

Package: `github.com/defos-ai/commander/apps/agents/builder@v0.11.0`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/builder/v0.11.0/apps/agents/builder/README.md)

## Commander spawner agent v0.11.0

- `spawn-agent` accepts a `tag` instead of a `package`. It reads the source list
  once and proposes one launch for each tagged entry, with `count` applying to
  each, for example `{"tag":"validation","count":1}`.
- Align Commander module requirements with v0.11.0. Existing installation
  records and child-lifecycle handling are unchanged.

Package: `github.com/defos-ai/commander/apps/agents/spawner@v0.11.0`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/spawner/v0.11.0/apps/agents/spawner/README.md)
