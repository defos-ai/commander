# Working on controller workers

[NewController](../controller.go) constructs admission and core lifetimes, then
owns worker startup and joining; each worker owns its cleanup.
[Assembly](../assembly.go) receives the existing host and `ControllerConfig`, builds
the list of [Worker](worker.go) instances and returns it without calling `Run` or
starting workers.
Workers never import the parent controller package or construct providers.
Dependency structs describe the stores and capabilities each worker consumes.
This package owns the common worker contract and shared [Lifecycle](lifecycle.go)
helper; implementation subpackages expose `Worker`, `Dependencies` and `New`.
If assembly fails, cancel both lifetimes and close every constructed worker,
including workers whose `Run` has not started. No runtime loop starts in assembly.

- [Commands](command/worker.go) owns adapter command and cancellation subscriptions,
  concurrent request handlers and their private request ledger. Subscribe after
  operation worker recovery and before readiness. Keep request ID/adapter/payload
  checks, cached replies and cancellation notices that overtake requests intact. The ledger
  owner must keep processing completions until both consumers join their handlers.
  Cancel before independently closing both subscriptions; `Close` joins Run and
  once-only subscription cleanup within the caller's deadline. Intake failures
  stop admission through the ordered shutdown path; they do not cancel core
  routing before the operation worker joins.
  Transient value submissions bypass the ordinary request ledger and retain no
  payload/hash for replay. Dispatch through the secret capability under the
  submitted deadline, return metadata only, and clear owned decoding buffers.
  Secret-request identity handles pending retries; closed requests remain closed.
- [Coordination](coordination/worker.go) owns the command mailbox, pending replies,
  inventory observation state, lease expiry and durable dispatch/recovery. Remote
  waits stay outside its owner loop. `submit` retains a buffered reply so caller
  cancellation does not block the owner or discard value-plus-error outcomes.
  Its stop reconciler retains controller-owned stop intent before publishing,
  reuses the saved command envelope without a caller-derived expiry, and retries
  after publication uncertainty or controller restart. Pending stops fence new
  work but preserve active-work observation and acceptance. A successful publish
  is throttled for one heartbeat interval; only a stopped observation confirms
  shutdown. Provider read failures during uncertainty fence controller admission.
  Selector stops capture matching IDs once inside this same owner, combine exact
  ID/type/version/hostname filters with AND, and save each intent without publishing in
  the acceptance loop. Return partial per-ID errors without inventing success.
  Later agent registrations are outside that captured set. Periodic stop
  publication shares one five-second budget for the entire reconciliation pass.
- [Events](event/worker.go) owns the subscription and handlers. Apply observations
  inside coordination before acknowledging a delivery. Fatal observation errors
  fence admission before releasing the mailbox; rejected messages and log write
  failures retain their existing recoverable behavior. Sharing follows acceptance.
  `Close` cancels first and starts subscription cleanup before joining `Run`.
  Run subscription cleanup once, independently of the caller's deadline; retries
  await the same cleanup and preserve its error.
- [Sessions](session/worker.go) owns one gate, admission caches, preparation,
  publication and retrying retained controls. Share this exact instance with the
  operation worker, events and dispatch. Keep remote control waits outside the session gate.
  Direct actions and operation tasks share reservation/binding preparation. The
  coordination executor fixes each command envelope before preparation, claims
  direct execution afterward and guards its first publication against closure.
  Existing direct claims remain observation-only; durable task redelivery retains
  its original identity and lifecycle checks.
  Follow the [session protocol](../../sessions/AGENTS.md) for changes.
- [Secrets](secret/worker.go) owns encrypted delivery handlers and its retry loop.
  Both event handling and reconciliation execute inside coordination; never
  recursively submit from an owner callback. Startup reconciliation runs before
  workers start. Fatal writes fence new commands before returning.
  Transient values remain in this component's memory, bound to an active execution
  and fixed request deadline. Startup closes saved transient waits. Clear values
  after receipt, cancellation, expiry or shutdown; retain receipt metadata only
  while confirming an uncertain write. Its private handler gate serializes final
  memory clearing with accepted callbacks. `ProvideTransient` copies caller bytes
  before admission and transfers independent ownership to the coordination callback.
- [Sharing](sharing/worker.go) owns its bounded queue and best-effort forwarding.
  Read accepted records and observe recipients through `AgentReader`; never
  mutate coordination state or change accepted execution outcomes on failure.
  Newly accepted operation events drive batch start, source-data and finish
  forwarding in that order through the same worker. Freeze eligible recipient
  executions and their policy-filtered producer IDs at a new batch start for
  lifecycle and result delivery; exclude every task in the producer group.
  Data retains its agent source and batch ID;
  lifecycle metadata identifies the controller and parent task. Finish requires
  known outcomes for the whole saved group, including unrouted members, while
  each recipient receives only its filtered membership and outcomes. Existing
  result/artifact/decision routes carry boundaries without new include values.
  Keep enrollment and forwarding state in memory: no publication records,
  late enrollment or recovery/history replay. Publication failure cannot turn a
  finish marker into proof that the recipient received every result.
  Preserve live routing of task-scoped answered decisions, including answers
  accepted after producer completion or batch finish. Batch finish certifies
  outcomes, not closure of future decision sharing. Controller restart loses
  batch enrollment even when a receiver remains running.
  Prune expired or finished recipients even if cleanup notifications are dropped.
  Retire settled batches only through the processed event head; a periodic sweep
  must not discard a batch whose finish notification is still queued.
- [Outbound](outbound/worker.go) saves what agents report to consumers outside
  Commander and forwards it at least once. `Accept` returns after the save, because
  the event consumer confirms the message to its agent next; forwarding never
  delays or changes that reply. Saved messages are the only queue: a pass reads
  what isn't marked as forwarded, so a restart needs no recovery of its own. Set
  aside agent types that nobody receives and ask the bus about them again every
  30 seconds; a message that fails holds back its own agent type only.
  Keep per-type retry deadlines across arrivals and check them between publications. Only a
  closed bus ends the controller. Without a store the worker refuses messages,
  and without a publisher it only saves them.
  [Outcomes](outbound/outcomes.go) saves Commander's own message for each task that
  ended. It reads the saved events of an operation, which are the only record of
  what ended: notifications from the operation worker just say when to look. An
  operation is watched in the outbound store from before it is saved until it is
  settled and a later read finds no more events; the other order would lose a task
  that ends in between. `Recover` runs before the controller accepts commands: it
  forgets watched operations that were never created and queues the others from
  their first event. Cancelling or failing an operation ends its queued tasks
  without an event for each. A failed save is tried again and never delays or
  changes the operation.
- [Operation worker](operation/worker.go) owns operation scheduling and recovery.
  Controller assembly supplies mandatory mission, operation and report stores, the same
  session worker, an explicit sharing capability and a typed coordination
  executor. Keep its catalog and execution paths independent of public host
  admission so accepted results can drain during shutdown. Assembly injects it
  into the command worker; hosts do not construct a second operation worker or
  command consumer.
  Optional task selectors filter queued candidates by hostname before strategy selection,
  intersect exact session ownership and never bypass readiness or capacity.
  Missing matches remain queued; other eligible tasks can proceed.
  Session preparation rechecks the chosen candidate before
  dispatch. Recovery observes the saved owner without reinterpreting selectors.
  Notify sharing after confirmed accepted operation transitions, using saved
  event identity rather than rebuilding groups from current continuation lists.
  Baseline recovered event history without forwarding it again.
  Interrupted-task observation backs off per task under `ObservationSchedule`; after
  `MaxAge` the next inconclusive observation fails the task without dispatching it.
  Coordination recovery validates the saved request once, then polls only
  `ExecutionStore.Completed` with backoff and wakes on `State.ResultSaved`;
  never poll the full record or wake on heartbeat-driven `Changed`.
  Scheduling is event-driven: operation updates, finished tasks and
  `AgentCatalog.Changed` wake a pass, and idle ticks read nothing. A pass lists
  agents and scopes once and skips settled operations; heartbeat timestamps
  alone do not reassess them. Queued tasks are rechecked every five seconds.

`coordination.Worker.Apply` scopes event and secret mutation to its owner loop.
Keep the supplied state inside that synchronous callback; events bind a local
consumer copy rather than retaining the state pointer. The command path keeps
its private typed submission helper to preserve value-plus-error replies.

The common contract includes blocking `Run(ctx)` and `Close(ctx)`.
The shared [lifecycle helper](lifecycle.go) owns single-use
Run admission, cancellation and joining for core workers. `Close` before `Run`
stops the worker permanently; concurrent Run/Close calls must not close completion
twice. Run errors retain the controller's fatal cause; cleanup errors return
through `Close`.

Keep the shutdown hook limited to lifecycle shutdown. Do not pass Controller or
a collection of host callbacks into workers. Cancel before releasing pending
callers so they see the original fatal cause. Retain the complete worker list
before starting any Run call. Shared admission cancellation can begin command and
operation worker draining together. Graceful shutdown joins command requests and
cleanup, then the operation worker, before canceling and closing core workers concurrently outside
owner callbacks. Coordination and events remain available during both drains.
Fatal core errors cancel core work immediately and fence pending callers
with their original cause. The caller's deadline bounds waiting, and retries await
the same cleanup.

Run isolated framework build, vet and race tests, downstream controller/API host
checks and the session E2Es after ownership or lifecycle changes. Extend retained
[lifecycle scenarios](../../tests/controller/lifecycle_test.go) for fatal admission
and bounded shutdown; avoid constructor-only worker tests.
