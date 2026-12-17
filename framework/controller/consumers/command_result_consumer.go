package consumers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/defos-ai/commander/framework/comms"
	agentevents "github.com/defos-ai/commander/framework/comms/clients/agent/events"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain"
	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
	agentmodel "github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/internal/state"
)

// CommandResultConsumer validates and persists action outcomes before confirming
// acceptance to the agent or completing a waiting controller call.
type CommandResultConsumer struct {
	Inventory  agentmodel.AgentStore
	Executions executions.ExecutionStore
	Artifacts  artifacts.ArtifactStore
	Bus        comms.Bus
	State      *state.State
}

func (c CommandResultConsumer) Consume(ctx context.Context, message messages.Message) error {
	receivedAt := time.Now().UTC()
	if message.CorrelationID == "" {
		return InvalidMessage(errors.New("command result must identify its command"))
	}
	stored, err := c.Executions.Get(ctx, message.AgentID, message.CorrelationID)
	if err == nil {
		return c.acceptActionResult(ctx, message, stored, receivedAt)
	}
	if !errors.Is(err, executions.ErrUnknownExecution) {
		return fmt.Errorf("read result execution: %w", err)
	}
	// A stop is durable controller intent rather than an action execution.
	if message.Type == controllerevents.CommandFailed {
		agent, err := c.Inventory.Get(ctx, message.AgentID)
		if err != nil && !errors.Is(err, agentmodel.ErrUnknownAgent) {
			return fmt.Errorf("read agent inventory for stop failure: %w", err)
		}
		if err == nil && agent.Status == agentmodel.AgentStopRequested && agent.StopCommandID == message.CorrelationID {
			return (AgentEventConsumer{Inventory: c.Inventory, State: c.State}).Consume(ctx, message)
		}
	}
	// Discovery failures require a matching pending command.
	pending, pendingExists := c.State.Pending[message.CorrelationID]
	if message.Type == controllerevents.ActionSucceeded || !pendingExists || pending.AgentID != message.AgentID || pending.Expected == controllerevents.ActionSucceeded {
		return InvalidMessage(errors.New("command result has no matching execution or pending command"))
	}
	return (AgentEventConsumer{Inventory: c.Inventory, State: c.State}).Consume(ctx, message)
}

// acceptActionResult uses the durable request as ownership evidence. Inventory
// may have expired while the controller was down and is not required to accept
// the result of a command this controller already dispatched.
func (c CommandResultConsumer) acceptActionResult(ctx context.Context, message messages.Message, stored executions.Execution, receivedAt time.Time) error {
	call, err := claimedActionCall(message, stored)
	if err != nil {
		return err
	}
	command := stored.Command
	_, resultErr := executions.DecodeActionResult(message, command.AgentID, command.ID, call)
	var failure *executions.CommandFailure
	if resultErr != nil && !errors.As(resultErr, &failure) {
		return InvalidMessage(resultErr)
	}

	// The database is the acknowledgement boundary. Neither the caller nor
	// the agent receives acceptance until the terminal result is durable.
	if err := c.persistActionResult(ctx, message); err != nil {
		return err
	}
	if stored.Result == nil {
		if c.State.CheckOpen() == nil {
			c.State.NotifyResult()
		}
		if err := c.observeActionCompletion(ctx, message, receivedAt); err != nil {
			return err
		}
	}
	receipt, err := agentevents.NewResultAccepted(message)
	if err != nil {
		return err
	}
	if err := (agentevents.Client{Bus: c.Bus}).Publish(ctx, receipt); err != nil {
		return fmt.Errorf("acknowledge durable action result: %w", err)
	}
	if err := c.State.CheckOpen(); err != nil {
		return err
	}
	c.replyPendingAction(command, message, resultErr)
	return nil
}

// claimedActionCall validates the saved execution claim against the result and
// returns the action request it dispatched.
func claimedActionCall(message messages.Message, stored executions.Execution) (actionmodel.ActionCall, error) {
	if err := stored.Validate(); err != nil {
		return actionmodel.ActionCall{}, fmt.Errorf("invalid execution claim: %w", err)
	}
	command := stored.Command
	if command.AgentID != message.AgentID || command.ID != message.CorrelationID || (command.OperationID != message.OperationID || command.TaskID != message.TaskID) {
		return actionmodel.ActionCall{}, InvalidMessage(errors.New("action result does not match its execution claim"))
	}
	var call actionmodel.ActionCall
	if err := domain.Decode(command.Payload, &call); err != nil {
		return actionmodel.ActionCall{}, fmt.Errorf("decode claimed action request: %w", err)
	}
	if err := call.Validate(); err != nil || (call.OperationID != command.OperationID || call.TaskID != command.TaskID) {
		return actionmodel.ActionCall{}, errors.New("invalid claimed action request")
	}
	return call, nil
}

// persistActionResult saves the terminal result and its artifact metadata.
func (c CommandResultConsumer) persistActionResult(ctx context.Context, message messages.Message) error {
	if err := c.Executions.Complete(ctx, message); err != nil {
		if errors.Is(err, executions.ErrExecutionConflict) || errors.Is(err, executions.ErrUnknownExecution) {
			return InvalidMessage(err)
		}
		return fmt.Errorf("persist action result: %w", err)
	}
	return (ArtifactConsumer{Store: c.Artifacts}).Consume(ctx, message)
}

func (c CommandResultConsumer) replyPendingAction(command messages.Message, message messages.Message, resultErr error) {
	pending, ok := c.State.Pending[command.ID]
	if !ok || pending.AgentID != command.AgentID || (pending.OperationID != command.OperationID || pending.TaskID != command.TaskID) || pending.Expected != controllerevents.ActionSucceeded {
		return
	}
	delete(c.State.Pending, command.ID)
	pending.Reply <- state.CommandReply{Message: message, Err: resultErr}
}

func (c CommandResultConsumer) observeActionCompletion(ctx context.Context, message messages.Message, receivedAt time.Time) error {
	record, err := c.Inventory.Get(ctx, message.AgentID)
	if errors.Is(err, agentmodel.ErrUnknownAgent) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read agent inventory for result: %w", err)
	}
	if !c.completesCurrentWork(record, message, receivedAt) {
		return nil
	}
	if record.Status != agentmodel.AgentStopRequested {
		record.Status = agentmodel.AgentReady
	}
	record.Work, record.LastSeen = nil, receivedAt
	record.ObservedAt = message.CreatedAt
	if err := c.Inventory.Upsert(ctx, record); errors.Is(err, agentmodel.ErrStaleObservation) {
		return nil
	} else if err != nil {
		return fmt.Errorf("persist agent completion: %w", err)
	}
	if c.State.CheckOpen() == nil {
		c.State.Notify()
	}
	return nil
}

// completesCurrentWork reports whether a result is a fresh observation that
// leaves the agent with no other action command in flight.
func (c CommandResultConsumer) completesCurrentWork(record agentmodel.Agent, message messages.Message, receivedAt time.Time) bool {
	// Result persistence remains valid even when its inventory observation is stale.
	fresh, timestampErr := freshObservation(message.CreatedAt, receivedAt, c.State.HeartbeatTimeout)
	if !fresh || timestampErr != nil || record.Status == agentmodel.AgentStopped || !message.CreatedAt.After(record.ObservedAt) ||
		record.Work != nil && record.Work.CommandID != message.CorrelationID {
		return false
	}
	for commandID, pending := range c.State.Pending {
		if commandID != message.CorrelationID && pending.AgentID == message.AgentID && pending.Expected == controllerevents.ActionSucceeded {
			return false
		}
	}
	return true
}
