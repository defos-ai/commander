# Release notes vNEXT

## Commander vNEXT

Label spawned Kubernetes Pods with their agent type.

- Every Kubernetes child Pod now carries the label
  `ai.defos.commander.agent-type`, set to its package manifest `type`, so a
  NetworkPolicy can admit one kind of agent, for example `inspector-agent`.

[Full changelog](https://github.com/defos-ai/commander/compare/v0.11.6...vNEXT)

## Commander builder agent vNEXT

- Align Commander module requirements with vNEXT. Existing workspace data and
  managed credentials are kept.

Package: `github.com/defos-ai/commander/apps/agents/builder@vNEXT`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/builder/vNEXT/apps/agents/builder/README.md)

## Commander spawner agent vNEXT

- Kubernetes child Pods are labeled `ai.defos.commander.agent-type` with the
  package manifest `type`. The spawner refuses a type that is not a valid label
  value. Pods launched by earlier versions keep running and are still
  recovered without the label; launch them again to get it.
- Align Commander module requirements with vNEXT. Existing installation
  records and child-lifecycle handling are unchanged.

Package: `github.com/defos-ai/commander/apps/agents/spawner@vNEXT`

[Usage and configuration](https://github.com/defos-ai/commander/blob/apps/agents/spawner/vNEXT/apps/agents/spawner/README.md)
