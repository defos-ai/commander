# Release notes vNEXT

## Commander vNEXT

Send what agents find to systems outside Commander while their tasks still run.

- Agents declare the types of messages they send in `AgentConfig.MessageTypes` and
  report typed facts with files through `action.SendMessage`. The controller accepts
  a message only from the agent that runs the task, checks its type and its limit of
  256 KiB, and saves it before it confirms it to the agent.
- With RabbitMQ, the controller forwards saved messages to the durable topic exchange
  `commander.outbound` on `commander.outbound.<agent type>`, at least once and also
  after restarts. A message that no queue receives stays saved and is tried again.
  The filesystem bus has no consumers outside Commander; messages are only saved.
- The API, MCP and Admin show the message types of each agent.

Upgrade needs no migration, and agents that send no messages need no change. The
controller creates the `commander.outbound` exchange with the first message; if its
broker user has restricted permissions, allow it to configure and write to that
exchange. Upgrade Commander before deploying agents that send messages.

[Outbound messages](https://github.com/defos-ai/commander/blob/vNEXT/docs/features/outbound-messages.md) ·
[Full changelog](https://github.com/defos-ai/commander/compare/v0.11.9...vNEXT)

## Commander builder agent vNEXT

- Align Commander module requirements with vNEXT. Existing workspace data and
  managed credentials are kept.

Package: `github.com/defos-ai/commander/apps/agents/builder@vNEXT`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/builder/vNEXT/apps/agents/builder/README.md)

## Commander spawner agent vNEXT

- Align Commander module requirements with vNEXT. Existing installation
  records and child-lifecycle handling are unchanged.

Package: `github.com/defos-ai/commander/apps/agents/spawner@vNEXT`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/spawner/vNEXT/apps/agents/spawner/README.md)
