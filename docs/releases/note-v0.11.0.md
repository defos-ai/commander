# Release notes v0.11.0

## Commander v0.11.0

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

## Commander builder agent v0.11.0

- Align Commander module requirements with v0.11.0.

Package: `github.com/defos-ai/commander/apps/agents/builder@v0.11.0`

## Commander spawner agent v0.11.0

- Align Commander module requirements with v0.11.0.

Package: `github.com/defos-ai/commander/apps/agents/spawner@v0.11.0`

