package consumers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/defos-ai/commander/framework/comms"
	agentevents "github.com/defos-ai/commander/framework/comms/clients/agent/events"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
	agentmodel "github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/domain/outbound"
)

// OutboundMessages saves a message before it is forwarded. Repeating the same
// message succeeds.
type OutboundMessages interface {
	Accept(context.Context, outbound.Message) error
}

// OutboundConsumer checks what an agent reports about its task and confirms it
// once it is saved. Saved dispatch claims establish which task the agent runs.
type OutboundConsumer struct {
	Inventory  agentmodel.AgentStore
	Executions executions.ExecutionStore
	Operations operations.OperationStore
	Artifacts  artifacts.ArtifactStore
	Messages   OutboundMessages
	Bus        comms.Bus
}

func (c OutboundConsumer) Consume(ctx context.Context, message messages.Message) error {
	request, err := controllerevents.DecodeOutboundRequest(message)
	if err != nil {
		return InvalidMessage(err)
	}
	record, err := c.Executions.Get(ctx, message.AgentID, request.CommandID)
	if errors.Is(err, executions.ErrUnknownExecution) {
		return c.respond(ctx, message, agentevents.OutboundUnknownExecution)
	}
	if err != nil {
		return fmt.Errorf("read execution of outbound message: %w", err)
	}
	call, err := claimedActionCall(message, record)
	if err != nil {
		return err
	}
	if record.Result != nil {
		return c.respond(ctx, message, agentevents.OutboundTaskEnded)
	}
	task, err := c.Operations.GetTask(ctx, message.OperationID, message.TaskID)
	if err != nil {
		return fmt.Errorf("read task of outbound message: %w", err)
	}
	if task.Status != operations.TaskRunning || task.DeadlineAt != nil && !task.DeadlineAt.After(time.Now()) {
		return c.respond(ctx, message, agentevents.OutboundTaskEnded)
	}
	agent, err := c.Inventory.Get(ctx, message.AgentID)
	if errors.Is(err, agentmodel.ErrUnknownAgent) {
		// After a controller restart the inventory waits for the next heartbeat.
		// The delivery ends here without a reply: the agent repeats its request
		// until it gets one.
		return nil
	}
	if err != nil {
		return fmt.Errorf("read agent inventory for outbound message: %w", err)
	}
	if !slices.Contains(agent.MessageTypes, request.Type) {
		return c.respond(ctx, message, agentevents.OutboundUndeclaredType)
	}
	owner := artifacts.Owner{AgentID: message.AgentID, ActionName: call.ActionName, CommandID: request.CommandID}
	return c.accept(ctx, message, request, string(agent.Type), owner)
}

// accept saves the files' metadata, then the message that refers to them, and
// confirms both to the agent.
func (c OutboundConsumer) accept(ctx context.Context, message messages.Message, request controllerevents.OutboundRequest, agentType string, owner artifacts.Owner) error {
	outgoing := request.Message(message, agentType)
	if err := outgoing.Validate(); errors.Is(err, outbound.ErrTooLarge) {
		return c.respond(ctx, message, agentevents.OutboundTooLarge)
	} else if err != nil {
		return c.respond(ctx, message, agentevents.OutboundInvalid)
	}
	if artifact := request.Artifact; artifact != nil {
		if (artifacts.Owner{AgentID: artifact.AgentID, ActionName: artifact.ActionName, CommandID: artifact.CommandID}) != owner {
			return c.respond(ctx, message, agentevents.OutboundInvalid)
		}
		if err := c.Artifacts.Create(ctx, *artifact); errors.Is(err, artifacts.ErrArtifactConflict) {
			return c.respond(ctx, message, agentevents.OutboundInvalid)
		} else if err != nil {
			return fmt.Errorf("persist outbound message files: %w", err)
		}
	}
	switch err := c.Messages.Accept(ctx, outgoing); {
	case err == nil:
		return c.respond(ctx, message, "")
	case errors.Is(err, outbound.ErrUnavailable):
		return c.respond(ctx, message, agentevents.OutboundUnavailable)
	case errors.Is(err, outbound.ErrTaskEnded):
		return c.respond(ctx, message, agentevents.OutboundTaskEnded)
	case errors.Is(err, outbound.ErrConflict):
		return c.respond(ctx, message, agentevents.OutboundInvalid)
	default:
		return fmt.Errorf("persist outbound message: %w", err)
	}
}

func (c OutboundConsumer) respond(ctx context.Context, request messages.Message, code string) error {
	message, err := agentevents.NewOutboundResponse(request, agentevents.OutboundResponse{CommandID: request.CorrelationID, Error: code})
	if err != nil {
		return err
	}
	if err := (agentevents.Client{Bus: c.Bus}).Publish(ctx, message); err != nil {
		// An agent that still runs repeats its request. One that is gone must
		// not stop the others from reporting.
		return InvalidMessage(fmt.Errorf("reply to outbound request: %w", err))
	}
	return nil
}
