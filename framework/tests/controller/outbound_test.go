package controller_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	agentevents "github.com/defos-ai/commander/framework/comms/clients/agent/events"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/controller/consumers"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	fixtures "github.com/defos-ai/commander/framework/tests/fixtures/controller"
)

func TestControllerSavesOutboundMessageBeforeConfirmingIt(t *testing.T) {
	fixture := fixtures.NewOutbound(t)
	request := fixture.Request(t, nil)
	failure := errors.New("infrastructure unavailable")

	fixture.State.Fail(failure)
	err := fixture.Consumer.Consume(t.Context(), request)
	if !errors.Is(err, failure) || errors.Is(err, consumers.ErrInvalidMessage) || len(fixture.Bus.Messages()) != 0 {
		t.Fatalf("an uncertain write was confirmed or blamed on the agent: %v", err)
	}
	fixture.State.Fail(nil)
	for range 2 {
		if err := fixture.Consumer.Consume(t.Context(), request); err != nil {
			t.Fatal(err)
		}
		if response := outboundReply(t, fixture, request); response.Error != "" {
			t.Fatalf("the repeated request was refused: %s", response.Error)
		}
	}

	saved := fixture.State.Messages()
	if len(saved) != 1 || saved[0].ID != request.ID || saved[0].AgentType != "fixture-agent" || saved[0].AgentID != request.AgentID ||
		saved[0].OperationID != request.OperationID || saved[0].TaskID != request.TaskID || string(saved[0].Data) != `{"port":443}` {
		t.Fatalf("the controller changed or repeated the message: %+v", saved)
	}
	if !reflect.DeepEqual(saved[0].Files, outbound.Files(fixture.Files)) {
		t.Fatalf("the message does not point to its files: %+v", saved[0].Files)
	}
	if order := fixture.State.Order(); order[0] != "files" {
		t.Fatalf("a message was saved before the files it points to: %v", order)
	}
}

func TestControllerRefusesOutboundMessagesOfOtherTasks(t *testing.T) {
	for name, change := range map[string]func(*messages.Message, *controllerevents.OutboundRequest){
		"other agent": func(message *messages.Message, _ *controllerevents.OutboundRequest) {
			message.AgentID = "fixture-agent-ffffffff"
		},
		"other command":   func(_ *messages.Message, request *controllerevents.OutboundRequest) { request.CommandID = id.New() },
		"other task":      func(message *messages.Message, _ *controllerevents.OutboundRequest) { message.TaskID = id.New() },
		"other operation": func(message *messages.Message, _ *controllerevents.OutboundRequest) { message.OperationID = id.New() },
	} {
		t.Run(name, func(t *testing.T) {
			fixture := fixtures.NewOutbound(t)
			request := fixture.Request(t, change)

			err := fixture.Consumer.Consume(t.Context(), request)

			if errors.Is(err, consumers.ErrInvalidMessage) {
				if len(fixture.Bus.Messages()) != 0 {
					t.Fatal("a forged identity got a reply")
				}
			} else if response := outboundReply(t, fixture, request); err != nil || response.Error != agentevents.OutboundUnknownExecution {
				t.Fatalf("an unknown execution was not refused: %v %+v", err, response)
			}
			if len(fixture.State.Messages()) != 0 {
				t.Fatal("an agent reported for a task it does not run")
			}
		})
	}
}

func TestControllerChecksOutboundMessagesItself(t *testing.T) {
	for _, test := range []struct {
		name, want string
		change     func(*messages.Message, *controllerevents.OutboundRequest)
	}{
		{"undeclared type", agentevents.OutboundUndeclaredType, func(_ *messages.Message, request *controllerevents.OutboundRequest) {
			request.Type = "host.observed/v1"
		}},
		{"Commander's own type", agentevents.OutboundInvalid, func(_ *messages.Message, request *controllerevents.OutboundRequest) {
			request.Type = outbound.TaskFinishedType
		}},
		{"too large", agentevents.OutboundTooLarge, func(_ *messages.Message, request *controllerevents.OutboundRequest) {
			request.Data = []byte(`{"text":"` + strings.Repeat("x", outbound.MaxMessageSize) + `"}`)
		}},
		{"no object", agentevents.OutboundInvalid, func(_ *messages.Message, request *controllerevents.OutboundRequest) { request.Data = []byte(`[]`) }},
		{"no time", agentevents.OutboundInvalid, func(_ *messages.Message, request *controllerevents.OutboundRequest) { request.ObservedAt = time.Time{} }},
		{"files of another task", agentevents.OutboundInvalid, func(_ *messages.Message, request *controllerevents.OutboundRequest) {
			request.Artifact.CommandID = id.New()
		}},
		{"file name above the consumer limit", agentevents.OutboundInvalid, func(_ *messages.Message, request *controllerevents.OutboundRequest) {
			request.Artifact.Files[0].Name = strings.Repeat("é", 201)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := fixtures.NewOutbound(t)
			request := fixture.Request(t, test.change)

			err := fixture.Consumer.Consume(t.Context(), request)

			if response := outboundReply(t, fixture, request); err != nil || response.Error != test.want {
				t.Fatalf("got %v %+v, want %s", err, response, test.want)
			}
			if len(fixture.State.Order()) != 0 {
				t.Fatal("a refused message or its files were saved")
			}
		})
	}
}

func TestControllerRefusesOutboundMessagesOfEndedTasks(t *testing.T) {
	fixture := fixtures.NewOutbound(t)
	_, result, _ := fixtures.ArtifactResult(t)
	command, completed := fixture.Executions.Snapshot().Command, time.Now().UTC()
	result.AgentID, result.CorrelationID, result.OperationID, result.TaskID = command.AgentID, command.ID, command.OperationID, command.TaskID
	fixture.Executions.Change(func(record *executions.Execution) { record.Result, record.CompletedAt = &result, &completed })
	request := fixture.Request(t, nil)

	err := fixture.Consumer.Consume(t.Context(), request)

	if response := outboundReply(t, fixture, request); err != nil || response.Error != agentevents.OutboundTaskEnded || len(fixture.State.Messages()) != 0 {
		t.Fatalf("a message was accepted after its task ended: %v %+v", err, response)
	}
}

func TestControllerWaitsForTheAgentsNextHeartbeat(t *testing.T) {
	fixture := fixtures.NewOutbound(t)
	request := fixture.Request(t, nil)

	fixture.Inventory.Forget()
	if err := fixture.Consumer.Consume(t.Context(), request); err != nil || len(fixture.Bus.Messages()) != 0 {
		t.Fatalf("a restarted controller answered before it knew the agent: %v", err)
	}
	fixture.Inventory.Register(fixture.Agent)
	if err := fixture.Consumer.Consume(t.Context(), request); err != nil {
		t.Fatal(err)
	}

	if response := outboundReply(t, fixture, request); response.Error != "" || len(fixture.State.Messages()) != 1 {
		t.Fatalf("the repeated request was not accepted: %+v", response)
	}
}

// outboundReply returns the only reply since the last call.
func outboundReply(t *testing.T, fixture *fixtures.Outbound, request messages.Message) agentevents.OutboundResponse {
	t.Helper()
	sent := fixture.Bus.Messages()
	if len(sent) != 1 || sent[0].CorrelationID != request.ID || fixture.Bus.Topics()[0] != messages.AgentEvents(request.AgentID) {
		t.Fatalf("expected one reply to the request: %+v", sent)
	}
	response, err := agentevents.DecodeOutboundResponse(sent[0])
	if err != nil {
		t.Fatal(err)
	}
	fixture.Bus.Reset()
	return response
}
