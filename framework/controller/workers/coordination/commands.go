package coordination

import (
	"context"
	"errors"
	"fmt"
	"time"

	agentcommands "github.com/defos-ai/commander/framework/comms/clients/agent/commands"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain"
	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
	agentmodel "github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/internal/state"
)

const defaultCommandLifetime = 5 * time.Minute

type CommandFailure = executions.CommandFailure

func (c *Worker) DiscoverActions(ctx context.Context, agentID string, scope *agentmodel.DiscoveryScope) (agentmodel.Agent, error) {
	message, err := agentcommands.NewDiscoverActions(agentID, scope)
	if err != nil {
		return agentmodel.Agent{}, err
	}
	reply, err := c.command(ctx, message, controllerevents.AgentUpdated, false, nil)
	return reply.Record, err
}

// RunAction invokes exactly the caller-selected action. Request cancellation ends
// the wait; an already-published command may still start before its admission
// deadline. Claims and outcomes remain in the controller database, so reusing a
// task ID never dispatches again.
func (c *Worker) RunAction(ctx context.Context, agentID string, call actionmodel.ActionCall) (actionmodel.ActionOutput, error) {
	return c.runAction(ctx, agentID, call, nil)
}

func (c *Worker) runAction(ctx context.Context, agentID string, call actionmodel.ActionCall, dispatcher SessionDispatcher) (actionmodel.ActionOutput, error) {
	message, err := agentcommands.NewRunAction(agentID, call)
	if err != nil {
		return actionmodel.ActionOutput{}, err
	}
	reply, err := c.command(ctx, message, controllerevents.ActionSucceeded, false, dispatcher)
	if err != nil {
		return actionmodel.ActionOutput{}, err
	}
	output, err := c.actionResult(ctx, reply.Message, agentID, reply.Message.CorrelationID, call)
	return output, commandOutcomeError(agentcommands.RunAction, err)
}

type commandDispatch struct {
	pending *state.PendingCommand
	stored  *executions.Execution
}

func (c *Worker) command(ctx context.Context, message messages.Message, expected messages.MessageType, replay bool, dispatcher SessionDispatcher) (state.CommandReply, error) {
	if ctx == nil {
		return state.CommandReply{}, errors.New("command requires a context")
	}
	if err := ctx.Err(); err != nil {
		return state.CommandReply{}, err
	}
	if message.ExpiresAt.IsZero() {
		message.ExpiresAt, _ = ctx.Deadline()
		if message.ExpiresAt.IsZero() {
			message.ExpiresAt = message.CreatedAt.Add(defaultCommandLifetime)
		}
	}
	waiting, done := c.inventoryContext(ctx)
	defer done()
	dispatched, err := submit(waiting, c, func(ctx context.Context) (commandDispatch, error) {
		return c.dispatchCommand(ctx, waiting, message, expected, dispatcher)
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, state.ErrControllerClosed) {
			err = commandOutcomeError(message.Type, c.inventoryError(err))
		}
		return state.CommandReply{}, err
	}
	if dispatched.stored != nil {
		return c.resumeClaimedAction(waiting, *dispatched.stored, message, replay, dispatcher)
	}
	select {
	case reply := <-dispatched.pending.Reply:
		return reply, commandOutcomeError(message.Type, reply.Err)
	case <-waiting.Done():
		return state.CommandReply{}, commandOutcomeError(message.Type, c.inventoryError(waiting.Err()))
	}
}

func (c *Worker) dispatchCommand(ctx, waiting context.Context, message messages.Message, expected messages.MessageType, dispatcher SessionDispatcher) (commandDispatch, error) {
	agentID, kind := message.AgentID, message.Type
	if kind == agentcommands.RunAction {
		// Completed work remains usable after its agent has disappeared.
		stored, err := c.storedExecution(ctx, agentID, message.ID)
		if err != nil {
			return commandDispatch{}, err
		}
		if stored != nil {
			return commandDispatch{stored: stored}, nil
		}
	}
	if err := c.checkAgentAccepts(ctx, agentID, kind); err != nil {
		return commandDispatch{}, err
	}
	if _, exists := c.state.Pending[message.ID]; exists {
		return commandDispatch{}, errors.New("command is already awaiting a result")
	}
	if kind == agentcommands.RunAction {
		claimed, stored, err := c.claimRunAction(ctx, agentID, message, dispatcher)
		if err != nil {
			return commandDispatch{}, err
		}
		if stored != nil {
			return commandDispatch{stored: stored}, nil
		}
		message = claimed
	}
	return c.publishPending(ctx, waiting, agentID, kind, message, expected, dispatcher)
}

// storedExecution returns the saved claim for a run command, or nil when none exists.
func (c *Worker) storedExecution(ctx context.Context, agentID, commandID string) (*executions.Execution, error) {
	stored, err := c.executionStore.Get(ctx, agentID, commandID)
	if err == nil {
		return &stored, nil
	}
	if errors.Is(err, executions.ErrUnknownExecution) {
		return nil, nil
	}
	return nil, fmt.Errorf("read execution claim: %w", err)
}

// checkAgentAccepts reads the agent's live inventory and rejects commands it cannot take.
func (c *Worker) checkAgentAccepts(ctx context.Context, agentID string, kind messages.MessageType) error {
	record, err := c.inventory.Get(ctx, agentID)
	if err != nil {
		return fmt.Errorf("read agent inventory: %w", c.inventoryError(err))
	}
	record = c.state.Snapshot(record, time.Now().UTC())
	if record.Stale || !acceptsCommand(record.Status, kind) {
		return agentmodel.ErrAgentNotRunning
	}
	return nil
}

// acceptsCommand reports whether an agent in status may receive kind. Unavailable
// agents still take discovery and session controls; stopping agents only controls.
func acceptsCommand(status agentmodel.AgentStatus, kind messages.MessageType) bool {
	switch status {
	case agentmodel.AgentReady, agentmodel.AgentWorking:
		return true
	case agentmodel.AgentStopRequested:
		return kind == agentcommands.ControlSession
	case agentmodel.AgentUnavailable:
		return kind == agentcommands.DiscoverActions || kind == agentcommands.ControlSession
	default:
		return false
	}
}

// claimRunAction prepares a run command and durably claims it. It returns the
// existing execution instead when the command was already claimed.
func (c *Worker) claimRunAction(ctx context.Context, agentID string, message messages.Message, dispatcher SessionDispatcher) (messages.Message, *executions.Execution, error) {
	kind := message.Type
	message, call, err := prepareRunAction(ctx, message, dispatcher)
	if err != nil {
		return messages.Message{}, nil, err
	}
	stored, claimed, err := c.executionStore.Claim(ctx, message)
	if errors.Is(err, executions.ErrExecutionConflict) {
		stored, err = c.executionStore.Get(ctx, agentID, message.ID)
		claimed = false
	}
	if err != nil {
		err = fmt.Errorf("claim execution: %w", err)
		if call.Session != nil {
			err = commandOutcomeError(kind, err)
		}
		return messages.Message{}, nil, err
	}
	if !claimed {
		return messages.Message{}, &stored, nil
	}
	return stored.Command, nil, nil
}

// prepareRunAction lets the session dispatcher fix the command envelope and
// returns the call it carries. Without a dispatcher, session calls are refused.
func prepareRunAction(ctx context.Context, message messages.Message, dispatcher SessionDispatcher) (messages.Message, actionmodel.ActionCall, error) {
	kind := message.Type
	var call actionmodel.ActionCall
	if err := domain.Decode(message.Payload, &call); err != nil {
		return message, call, err
	}
	if dispatcher == nil {
		if call.Session != nil {
			return message, call, errors.New("session commands require coordinated preparation")
		}
		return message, call, nil
	}
	message, err := dispatcher.PrepareAction(ctx, message)
	if err != nil {
		return message, call, err
	}
	call = actionmodel.ActionCall{}
	if err := domain.Decode(message.Payload, &call); err != nil {
		return message, call, commandOutcomeError(kind, err)
	}
	return message, call, nil
}

// publishPending registers the reply wait before publishing, and removes it
// again when publication fails.
func (c *Worker) publishPending(ctx, waiting context.Context, agentID string, kind messages.MessageType, message messages.Message, expected messages.MessageType, dispatcher SessionDispatcher) (commandDispatch, error) {
	pending := &state.PendingCommand{Context: waiting, AgentID: agentID, OperationID: message.OperationID, TaskID: message.TaskID, Expected: expected, Reply: make(chan state.CommandReply, 1)}
	c.state.Pending[message.ID] = pending
	publish := (agentcommands.Client{Bus: c.bus}).Publish
	var err error
	if kind == agentcommands.RunAction && dispatcher != nil {
		err = dispatcher.Publish(ctx, message, publish)
	} else {
		err = publish(ctx, message)
	}
	if err != nil {
		delete(c.state.Pending, message.ID)
		// Publication may have committed before its confirmation was lost.
		return commandDispatch{}, commandOutcomeError(kind, err)
	}
	return commandDispatch{pending: pending}, nil
}

// awaitClaimedAction observes a previously dispatched command. Its durable claim
// never authorizes republishing, even if no result has arrived yet.
func (c *Worker) awaitClaimedAction(ctx context.Context, stored executions.Execution, requested messages.Message) (state.CommandReply, error) {
	if err := stored.Validate(); err != nil {
		return state.CommandReply{}, recoveryOutcomeError(err)
	}
	var call, original actionmodel.ActionCall
	if err := domain.Decode(requested.Payload, &call); err != nil {
		return state.CommandReply{}, err
	}
	if err := domain.Decode(stored.Command.Payload, &original); err != nil {
		return state.CommandReply{}, recoveryOutcomeError(err)
	}
	if stored.Command.ID != requested.ID || stored.Command.AgentID != requested.AgentID || (stored.Command.OperationID != requested.OperationID || stored.Command.TaskID != requested.TaskID) ||
		original.ActionName != call.ActionName || (original.OperationID != call.OperationID || original.TaskID != call.TaskID) || !sameActionInput(original.Input, call.Input) || !matchesRequestedSession(call.Session, original.Session) {
		return state.CommandReply{}, executions.ErrExecutionConflict
	}
	if stored.Result == nil {
		if _, err := c.recoverAction(ctx, requested.AgentID, requested.ID, call); err != nil {
			return state.CommandReply{}, err
		}
		var err error
		stored, err = c.executionStore.Get(ctx, requested.AgentID, requested.ID)
		if err != nil {
			return state.CommandReply{}, recoveryOutcomeError(err)
		}
	}
	if stored.Result == nil {
		return state.CommandReply{}, executions.ErrIndeterminate
	}
	return state.CommandReply{Message: *stored.Result}, nil
}

// Once dispatched, losing the reply does not prove that execution failed.
func commandOutcomeError(kind messages.MessageType, err error) error {
	if err == nil || kind != agentcommands.RunAction {
		return err
	}
	var failure *CommandFailure
	if errors.As(err, &failure) {
		return err
	}
	return errors.Join(executions.ErrIndeterminate, err)
}
