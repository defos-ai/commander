# Working on the RabbitMQ provider

Inherit [provider guidance](../AGENTS.md). This module implements `comms.Bus`
using AMQP 0-9-1. Keep broker behavior consistent with the
[consumer contract](../../framework/comms/README.md).

## Topology and publication

- Preserve exact topic routing through the durable direct `commander` exchange.
  [`QueueName`](comms/topology.go) derives stable identity from `(Topic, Name)`;
  excluding mode prevents silently changing durability for an existing identity.
- `TransientExclusive` uses exclusive, auto-delete queues; `DurableShared` uses
  retained durable classic queues with competing consumers. Declare subscriptions
  before publishing. Durable inboxes do not establish multi-controller ownership.
- Publications are persistent and mandatory. Keep publication serialized so returns
  and confirmations correlate correctly; return `ErrUnroutable` for a missing route.
  Broker confirmation says nothing about application acceptance.
- [`PublishOutbound`](comms/outbound.go) sends messages for systems outside Commander
  to the durable topic exchange `commander.outbound`. Commander declares no queue
  there: a mandatory publication without a queue returns `comms.ErrNoConsumer`, so
  the controller keeps the message. It has its own [publisher](comms/publisher.go):
  a connection that opens and declares the exchange with the first message, so that
  agents need no rights on it and a slow or refused message leaves commands and
  replies alone. Its loss is a retryable error and the next message connects again;
  return `comms.ErrClosed` only after the bus was closed, because it ends the
  controller. Consumers declare the exchange with the same settings.
- Close transient subscriptions by unbinding before closing their connection;
  queue deletion alone can leave subsequent publications negatively confirmed.
  Keep durable inbox bindings intact when their consumers stop.
- A caller that ends leaves its publication with an uncertain outcome, never a
  closed connection: the publication keeps its turn until the broker settles it, so
  late returns cannot attach to another one. Only a broker that settles nothing for
  30 seconds costs the connection. Do not add an automatic publish retry, or a
  reconnect for commands, that can execute a command twice.
- Preserve caller cancellation and the 30-second upper bound on setup, publication
  and settlement. Keep prefetch bounded; zero selects the default of 16.

## Delivery settlement

- Keep settlement state on each delivery. Repeating its chosen outcome is safe;
  choosing the opposite outcome returns `comms.ErrDeliverySettled`.
- On rejection, confirm publication to `commander.failed` before acknowledging the
  source delivery. Retain source topic/inbox/queue headers for inspection. A lost
  acknowledgement can produce duplicate failure records; do not promise exactly once.
- Malformed messages also go to the failure queue. Do not introduce an automatic
  retry/dead-letter loop. Agent command expiration remains an agent check, not TTL.
- Shutdown must unblock waiting consumers and close their connections. A host must
  recreate the bus and subscriptions after connection loss.

## Validation

Start the dedicated test broker in [README.md](README.md#development-and-testing)
and wait for health. From the repository root:

```sh
COMMANDER_TEST_RABBITMQ_URL='amqp://commander-test:commander-test-secret@127.0.0.1:5673/' \
  go test -race -count=1 -timeout=3m ./providers/rabbitmq/...
go vet ./providers/rabbitmq/...
```

Integration tests skip without `COMMANDER_TEST_RABBITMQ_URL`. Tests of withheld
confirmations and refusals use a [fake broker](tests/fakes/broker.go) and always run;
one waits for the 30-second limit. Use a dedicated
broker or virtual host because failure tests alter shared failed-queue bindings.
Stop the test broker even after failures. Exercise connection loss, cancellation,
unroutable publication and independent settlements when changing transport code.
See the [integration CI](../../.github/workflows/test-integration.yml).
