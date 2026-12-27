package fixtures

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/defos-ai/commander/framework/agent"
	"github.com/defos-ai/commander/framework/agent/action"
	agentevents "github.com/defos-ai/commander/framework/comms/clients/agent/events"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/id"
)

// OutboundTask is a task that runs until its agent stops. Nobody answers its
// messages but the test.
type OutboundTask struct {
	agent *SecretAgent
	ctx   context.Context
}

func StartOutboundTask(t *testing.T) *OutboundTask {
	t.Helper()
	running := make(chan context.Context, 1)
	executor := CheckpointAction(t, func(ctx context.Context) error {
		running <- ctx
		<-ctx.Done()
		return ctx.Err()
	})
	agent := startExchangeAgent(t, time.Minute, agent.AgentConfig{Actions: []action.Executor{executor}, MessageTypes: []string{"test.observed/v1"}})
	agent.Command(t, "checkpoint", `{}`, id.New(), id.New())
	return &OutboundTask{agent: agent, ctx: <-running}
}

// Context is what the running action got.
func (f *OutboundTask) Context() context.Context { return f.ctx }

// Send reports one fact from the task and returns its later result.
func (f *OutboundTask) Send(ctx context.Context) <-chan error {
	result := make(chan error, 1)
	go func() {
		result <- action.SendOutboundMessage(ctx, action.OutboundMessage{Type: "test.observed/v1", ObservedAt: time.Now(), Data: []byte("{}")})
	}()
	return result
}

// Next waits for the next publication, also a repeated one.
func (f *OutboundTask) Next(t *testing.T) messages.Message {
	t.Helper()
	return f.agent.Next(t, controllerevents.OutboundRequested)
}

// Requests are the messages published so far, without their repeats.
func (f *OutboundTask) Requests() []messages.Message {
	var requests []messages.Message
	for _, message := range f.agent.History() {
		if message.Type == controllerevents.OutboundRequested && !slices.ContainsFunc(requests, func(seen messages.Message) bool { return seen.ID == message.ID }) {
			requests = append(requests, message)
		}
	}
	return requests
}

// Accept answers a request like a controller that saved it.
func (f *OutboundTask) Accept(t *testing.T, request messages.Message) {
	t.Helper()
	response, err := agentevents.NewOutboundResponse(request, agentevents.OutboundResponse{CommandID: request.CorrelationID})
	if err != nil {
		t.Fatal(err)
	}
	f.agent.Deliver(t, response)
}
