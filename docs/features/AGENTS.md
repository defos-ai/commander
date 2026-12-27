# Working on feature guides

Inherit the [repository guidance](../../AGENTS.md). These guides explain how
operators use Commander; [README.md](README.md) is the feature index.

- Lead with the next useful action, then show a small example and the limits
  needed to operate safely. Keep each guide short and link related workflows.
- Put mission authoring and policy configuration in `missions.md`; put running,
  inspecting and settling work in `operations.md`. Questions, secrets, sessions
  and data sharing have their own guides. Avoid repeating their full workflows.
- `operations.md` owns optional executor filters and their task/continuation
  behavior. Keep the selector separate from action input and assigned agent ID;
  the controller still owns dispatch and exact session ownership.
- `agents.md` owns choosing a spawner and the operator stop-and-replace workflow.
  Keep package resolution in `../agent-packages.md` and deployment teardown in
  `../deployment.md`;
  reported versions, stop acceptance and confirmed shutdown remain distinct.
- Use current `policies.continuation`, `policies.completion` and
  `policies.sharing` shapes. Session-aware actions declare `open` or `use`.
  Root open calls receive controller-assigned identities;
  continuations inherit their direct parent's binding. Mission policies do not supply bindings.
  Mission edits affect future operations only.
- Keep component setup, flags and command references in component READMEs.
  Link implementation contracts, provider interfaces and checks in the relevant
  AGENTS files instead of copying them into feature guides.
- Preserve important boundaries: completion does not prove every task succeeded;
  a timeout does not prove work stopped; question fallback does not approve
  operator-controlled completion; secrets stay out of chat and question answers.
  Data sharing is live and best effort, without replay after receiver restart.
- `outbound-messages.md` owns the contract for systems outside Commander: the
  exchange, topics, envelope, limits and delivery guarantees. Keep it in step with
  [`outbound.Message`](../../framework/domain/outbound/message.go); consumers rely
  on every field. What a message type means belongs to the agents and their consumers,
  except `task.finished/v1`, which is Commander's own.
- Retain the existing session and sharing diagrams. Add diagrams only when they
  make a workflow clearer; do not use a diagram instead of actionable steps.
- When moving content, update incoming links and shorten the original to its
  remaining purpose. `../abstractions.md` is the glossary, not a second tutorial.

For documentation-only changes, check local links/anchors, JSON examples,
Markdown fences and README/AGENTS pairing. Application tests are unnecessary.
