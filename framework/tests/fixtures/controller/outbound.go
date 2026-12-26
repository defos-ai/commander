package fixtures

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/defos-ai/commander/framework/comms"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/controller/consumers"
	outboundworker "github.com/defos-ai/commander/framework/controller/workers/outbound"
	"github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	"github.com/defos-ai/commander/framework/internal/state"
	fakes "github.com/defos-ai/commander/framework/tests/fakes/controller"
)

const OutboundType = "service.observed/v1"

// Outbound is a controller's event consumer with one execution. Its agent
// declares OutboundType, and Commander's own type as no agent of this version can.
type Outbound struct {
	Agent      agents.Agent
	Consumer   consumers.EventConsumer
	Executions *fakes.CheckpointExecutions
	Inventory  *fakes.OutboundInventory
	State      *fakes.OutboundState
	Bus        *fakes.SecretPublishBus
	Files      artifacts.Artifact
}

func NewOutbound(t *testing.T) *Outbound {
	t.Helper()
	command, _, output := ArtifactResult(t)
	agent := agents.Agent{AgentSnapshot: agents.AgentSnapshot{ID: command.AgentID, Type: "fixture-agent", MessageTypes: []string{OutboundType, outbound.TaskFinishedType}}}
	fixture := &Outbound{
		Agent:      agent,
		Executions: fakes.NewCheckpointExecutions(executions.Execution{Command: command, StartedAt: command.CreatedAt}),
		Inventory:  &fakes.OutboundInventory{},
		State:      &fakes.OutboundState{}, Bus: &fakes.SecretPublishBus{}, Files: output.Artifacts[0],
	}
	fixture.Inventory.Register(agent)
	history := fakes.NewOperationHistory(0)
	history.Change(func(op *operations.Operation) {
		op.ID = command.OperationID
		op.Tasks = []operations.Task{{ID: command.TaskID, OperationID: command.OperationID, Status: operations.TaskRunning}}
	})
	fixture.Consumer = consumers.EventConsumer{Operations: history, Executions: fixture.Executions, Inventory: fixture.Inventory, Artifacts: fixture.State,
		Outbound: fixture.State, Bus: fixture.Bus, State: state.New(t.Context(), time.Hour)}
	return fixture
}

func (f *Outbound) Request(t *testing.T, change func(*messages.Message, *controllerevents.OutboundRequest)) messages.Message {
	t.Helper()
	command, files := f.Executions.Snapshot().Command, f.Files.Clone()
	envelope := messages.Message{AgentID: command.AgentID, OperationID: command.OperationID, TaskID: command.TaskID}
	request := controllerevents.OutboundRequest{CommandID: command.ID, Type: OutboundType, ObservedAt: time.Now().UTC(), Data: []byte(`{"port":443}`), Artifact: &files}
	if change != nil {
		change(&envelope, &request)
	}
	message, err := controllerevents.NewOutboundRequest(envelope.AgentID, envelope.OperationID, envelope.TaskID, request)
	if err != nil {
		t.Fatal(err)
	}
	return message
}

func OutboundMessage(agentType string) outbound.Message {
	return outbound.Message{ID: id.New(), Type: OutboundType, AgentType: agentType, AgentID: agentType + "-00000001",
		OperationID: id.New(), TaskID: id.New(), ObservedAt: time.Now().UTC(), Data: []byte(`{}`)}
}

// StartOutboundWorker forwards messages from an empty database.
func StartOutboundWorker(t *testing.T, publisher comms.OutboundPublisher) *outboundworker.Worker {
	t.Helper()
	return startOutboundWorker(t, outboundworker.Dependencies{Store: &fakes.OutboundDatabase{}, Publisher: publisher})
}

// StartOutcomeWorker reports how the tasks of one operation ended. It recovers
// what the database says about earlier controllers.
func StartOutcomeWorker(t *testing.T, database *fakes.OutboundDatabase, history *fakes.OperationHistory) *outboundworker.Worker {
	t.Helper()
	return startOutboundWorker(t, outboundworker.Dependencies{Store: database, Publisher: fakes.NewOutboundReceivers(), Operations: history})
}

func startOutboundWorker(t *testing.T, dependencies outboundworker.Dependencies) *outboundworker.Worker {
	t.Helper()
	dependencies.Logger = slog.New(slog.DiscardHandler)
	worker := outboundworker.New(t.Context(), dependencies)
	if err := worker.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- worker.Run(t.Context()) }()
	t.Cleanup(func() {
		if err := errors.Join(worker.Close(context.Background()), <-finished); err != nil {
			t.Errorf("outbound worker did not stop: %v", err)
		}
	})
	return worker
}
