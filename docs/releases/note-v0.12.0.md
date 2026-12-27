# Release notes v0.12.0

## Commander v0.12.0

Send what agents find to systems outside Commander while their tasks still run.

- Agents declare the types of messages they send in `AgentConfig.MessageTypes` and
  report typed facts with files through `action.SendOutboundMessage`. The controller accepts
  a message only from the agent that runs the task, checks its type and its limit of
  256 KiB, and saves it before it confirms it to the agent.
- With RabbitMQ, the controller forwards saved messages to the durable topic exchange
  `commander.outbound` on `commander.outbound.<agent type>`, at least once and also
  after restarts. A message that no queue receives stays saved and is tried again.
  The filesystem bus has no consumers outside Commander; messages are only saved.
- When a task ends, Commander sends its status and the number of its messages as
  `task.finished/v1` on `commander.outbound.commander`, and accepts no more messages
  for it. Receivers know from it when they have everything a task sent.
- Concurrent first writes share one filesystem collection lock without transient
  missing-file errors on macOS.
- The API, MCP and Admin show the message types of each agent.
- MCP task pages identify their operation, including empty pages, so clients can
  read new continuation tasks immediately after the compact command confirmation.

Upgrade needs no migration, and agents that send no messages need no change. With
RabbitMQ, the controller keeps one small message for each task that ends, also when
no system receives them yet; the first one that does gets them all. Let running
operations end before the upgrade: after a restart, only operations started with
this release are checked for tasks whose end wasn't sent yet. The
controller creates the `commander.outbound` exchange with the first message; if its
broker user has restricted permissions, allow it to configure and write to that
exchange. No other user should be able to write there, so give agents another one.
Upgrade Commander before deploying agents that send messages.

Before going back to v0.11.9 with a filesystem database, stop the controller and
the agents that declare message types, and delete these agents' files
`agents/<agent ID>.json` in the database directory. v0.11.9 doesn't start with them
and refuses agents that declare message types.

[Outbound messages](https://github.com/defos-ai/commander/blob/v0.12.0/docs/features/outbound-messages.md) ·
[Full changelog](https://github.com/defos-ai/commander/compare/v0.11.9...v0.12.0)

## Commander builder agent v0.12.0

- Align Commander module requirements with v0.12.0. Existing workspace data and
  managed credentials are kept.

Package: `github.com/defos-ai/commander/apps/agents/builder@v0.12.0`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/builder/v0.12.0/apps/agents/builder/README.md)

## Commander spawner agent v0.12.0

- Align Commander module requirements with v0.12.0. Existing installation
  records and child-lifecycle handling are unchanged.

Package: `github.com/defos-ai/commander/apps/agents/spawner@v0.12.0`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/spawner/v0.12.0/apps/agents/spawner/README.md)
