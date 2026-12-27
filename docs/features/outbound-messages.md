# Outbound messages

Send what an agent finds to systems outside Commander while its task still runs,
such as a platform that records every open port as soon as it is seen. Agents
report typed facts; Commander checks, saves and forwards them. Use
[data sharing](data-sharing.md) instead for agents of the same operation.

```mermaid
sequenceDiagram
    participant Agent
    participant Controller
    participant Bus as RabbitMQ
    participant Consumer as Your system

    Agent->>Controller: Type, time, data and files
    Note over Controller: Check the task, type and size, then save the message
    Controller->>Agent: Accepted, or the reason why not
    Controller->>Bus: commander.outbound.<agent type>
    Bus->>Consumer: Message in your durable queue
    Agent->>Controller: The task ends
    Controller->>Bus: commander.outbound.commander
    Bus->>Consumer: task.finished/v1 with the number of messages
```

## Send messages from an agent

Declare the types that the agent sends, then call `action.SendOutboundMessage` inside an
action:

```go
worker, err := agent.NewAgent(agent.AgentConfig{
	Type:         "recon-agent",
	MessageTypes: []string{"service.observed/v1"},
	// ...
})

err = action.SendOutboundMessage(ctx, action.OutboundMessage{
	Type:       "service.observed/v1",
	ObservedAt: time.Now(),
	Data:       json.RawMessage(`{"address":"203.0.113.10","port":443}`),
	Files:      []artifacts.FileSource{{Name: "response.txt", MediaType: "text/plain", Data: response}},
})
```

- A type is lowercase words joined by dots and hyphens, then a version, such as
  `service.observed/v1`. An agent declares at most 64 types of up to 128
  characters, except `task.finished/v1`, which Commander sends itself. The API, MCP
  and Admin show them with the agent.
- `Data` is one JSON object. A message holds at most 256 KiB, including its
  envelope. Put larger content in `Files`, with unique names of at most 200
  characters; the agent uploads them as one artifact first.
- `SendOutboundMessage` returns after the controller saved the message. It fails with
  `outbound.ErrUndeclaredType` or `outbound.ErrTooLarge`, with
  `outbound.ErrTaskEnded` after the task ended or timed out, and with
  `action.ErrOutboundUnavailable` outside a task of an operation.
- `outbound.ErrTaskEnded` can also follow a message that was saved, when its
  confirmation got lost before the task ended. Your system still receives it.
- While the controller restarts, the call waits and repeats the same request. A
  cancelled call leaves the outcome unknown; calling again sends another message.
- Keep secrets out of messages.

The agent never supplies identities. Commander fills in the message ID, agent,
operation and task, and accepts a message only from the agent that runs the task.

## Receive messages

Bind your own durable queue to the durable topic exchange `commander.outbound` of
the RabbitMQ broker in `BUS_URL`. The routing key is `commander.outbound.` and
the agent type, for example `commander.outbound.recon-agent`; bind
`commander.outbound.*` for every agent. Declare the exchange with the same
settings, so that your system can start before Commander.

```json
{
  "message_id": "0d0f7f0e-6f0c-4a43-9a44-0c4a4a1f8a55",
  "type": "service.observed/v1",
  "agent_type": "recon-agent",
  "agent": "recon-agent-1a2b3c4d",
  "operation_id": "3f1f3b1e-5a0e-4a8e-8b39-6a1f0f4f2c11",
  "task_id": "9b7f0a52-3f0e-4f6b-8f0a-2d5f5d1f7e22",
  "observed_at": "2026-12-25T09:30:00Z",
  "data": {"address": "203.0.113.10", "port": 443},
  "files": [
    {
      "artifact_id": "5a4a2c0e-8a34-4c39-9d0a-6f0f1b2c3d44",
      "file_id": "c7a4d7de-0a1b-4c5d-9e8f-7a6b5c4d3e2f",
      "name": "response.txt",
      "media_type": "text/plain",
      "size": 5120,
      "sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
    }
  ]
}
```

Download files through the [HTTP API](../../apps/adapters/api/README.md) with
their artifact and file IDs.

Your system can't tell who wrote a message to this exchange, so it trusts all of
them. Allow only the controller's broker user to write there, and give agents
another user.

### Know when a task sent everything

Messages can arrive late and in any order. When a task ends, Commander therefore
sends one of its own, on `commander.outbound.commander`:

```json
{
  "message_id": "e4c0b9a4-7d0c-4d6e-8a57-3b8f5f0f6b21",
  "type": "task.finished/v1",
  "agent_type": "commander",
  "agent": "commander",
  "operation_id": "3f1f3b1e-5a0e-4a8e-8b39-6a1f0f4f2c11",
  "task_id": "9b7f0a52-3f0e-4f6b-8f0a-2d5f5d1f7e22",
  "observed_at": "2026-12-25T09:41:12Z",
  "data": {"status": "succeeded", "message_count": 214},
  "files": []
}
```

- `status` is the task's status: `succeeded`, `failed`, `cancelled` for a task that
  never started, or `interrupted` for one that timed out or whose outcome is unknown.
- `message_count` is how many messages the task's agent sent, this one not among
  them. You have them all once you received that many different `message_id`s with
  the same `task_id`. It is 0 for a task that sent none.
- Commander accepts no message for a task after counting them, also when an agent
  still works on a task that timed out.
- The outcome of an interrupted task can still become known. Commander then sends
  another message with the final status and the same count; `observed_at` is later.

### Delivery

Messages survive restarts of Commander, RabbitMQ and your system:

- Commander keeps every message in its database, also after forwarding it. A
  message that no queue receives waits there and is tried again every 30 seconds
  and after a restart.
- Delivery is at least once and in no fixed order. Ignore a repeated
  `message_id`, and use `observed_at` to order facts.
- Commander's own messages also wait for a consumer, one for each task that ended.
  A consumer that arrives later gets them all.
- With a filesystem bus, agents' messages are only saved, and Commander sends none
  of its own. Agents work as usual.

Agents without `MessageTypes` and installations without a receiving system need
no change. Upgrade Commander before deploying an agent that declares
`MessageTypes`: an older controller refuses such an agent, so none of its actions
can run.
