package coordination

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	agentcommands "github.com/defos-ai/commander/framework/comms/clients/agent/commands"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/controller/consumers"
	"github.com/defos-ai/commander/framework/domain"
	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
	agentmodel "github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/sessions"
)

// RecoverAction waits for an already-dispatched task's durable outcome. It never
// publishes a command: an uncertain execution must not silently run twice.
func (c *Worker) RecoverAction(ctx context.Context, agentID string, call actionmodel.ActionCall) (actionmodel.ActionOutput, error) {
	if ctx == nil {
		return actionmodel.ActionOutput{}, errors.New("action recovery requires a context")
	}
	if err := call.Validate(); err != nil {
		return actionmodel.ActionOutput{}, err
	}
	if call.TaskID == "" {
		return actionmodel.ActionOutput{}, errors.New("action recovery requires a task ID")
	}
	return c.recoverAction(ctx, agentID, call.TaskID, call)
}

// Recovery polls back off from recoveryPollInitial to recoveryPollMax. A newly
// saved result wakes every waiter early, so backoff only delays noticing an
// agent that stopped without reporting.
const (
	recoveryPollInitial = 250 * time.Millisecond
	recoveryPollMax     = 5 * time.Second
)

func (c *Worker) recoverAction(ctx context.Context, agentID, commandID string, call actionmodel.ActionCall) (actionmodel.ActionOutput, error) {
	if err := c.state.CheckOpen(); err != nil {
		return actionmodel.ActionOutput{}, errors.Join(err, c.state.Context.Err())
	}
	ctx, done := c.inventoryContext(ctx)
	defer done()
	// Capture the signal before each read, so a result saved in between still wakes the wait.
	saved := c.state.ResultSaved()
	// Validate the saved request once. Later polls only ask whether a result
	// exists and reload the full record when it does.
	if output, finished, err := c.executionResult(ctx, agentID, commandID, call); finished || err != nil {
		return output, err
	}
	delay := recoveryPollInitial
	var unavailableSince time.Time
	for {
		gone, err := c.recoveringAgentGone(ctx, agentID, &unavailableSince)
		if err != nil {
			return actionmodel.ActionOutput{}, err
		}
		if gone {
			// Completion and agent shutdown can race with the first read.
			output, finished, err := c.executionResult(ctx, agentID, commandID, call)
			if finished || err != nil {
				return output, err
			}
			return actionmodel.ActionOutput{}, errors.Join(executions.ErrIndeterminate, agentmodel.ErrAgentNotRunning)
		}
		delay, err = awaitRecoveryPoll(ctx, delay, saved)
		if err != nil {
			return actionmodel.ActionOutput{}, err
		}
		saved = c.state.ResultSaved()
		if output, finished, err := c.completedResult(ctx, agentID, commandID, call); finished || err != nil {
			return output, err
		}
	}
}

// recoveringAgentGone reports whether the agent has stopped or stayed unavailable
// for a full lease interval, tracking when it was first seen unavailable.
func (c *Worker) recoveringAgentGone(ctx context.Context, agentID string, unavailableSince *time.Time) (bool, error) {
	// A completed result remains usable even after its agent disappears.
	// Only inspect the lease after checking the durable execution record.
	agent, err := c.Agent(ctx, agentID)
	if err != nil && !errors.Is(err, agentmodel.ErrUnknownAgent) {
		return false, recoveryOutcomeError(err)
	}
	available := err == nil && !agent.Stale && (agent.Status == agentmodel.AgentReady || agent.Status == agentmodel.AgentWorking || agent.Status == agentmodel.AgentStopRequested)
	if available {
		*unavailableSince = time.Time{}
	} else if unavailableSince.IsZero() {
		*unavailableSince = time.Now()
	}
	// A long controller outage can expire a surviving agent's inventory
	// before its next heartbeat arrives. Give it one lease interval to
	// announce itself again, bounded by the original task's deadline.
	stopped := err == nil && agent.Status == agentmodel.AgentStopped
	return stopped || (!available && time.Since(*unavailableSince) >= c.state.HeartbeatTimeout), nil
}

// awaitRecoveryPoll waits for the poll delay, a saved result or cancellation,
// and returns the delay for the next poll.
func awaitRecoveryPoll(ctx context.Context, delay time.Duration, saved <-chan struct{}) (time.Duration, error) {
	timer := time.NewTimer(delay)
	select {
	case <-timer.C:
		return min(2*delay, recoveryPollMax), nil
	case <-saved:
		timer.Stop()
		return delay, nil
	case <-ctx.Done():
		timer.Stop()
		return delay, recoveryOutcomeError(ctx.Err())
	}
}

// completedResult loads the outcome only once the execution reports completion.
func (c *Worker) completedResult(ctx context.Context, agentID, commandID string, call actionmodel.ActionCall) (actionmodel.ActionOutput, bool, error) {
	completed, err := c.executionStore.Completed(ctx, agentID, commandID)
	if err != nil && !errors.Is(err, executions.ErrUnknownExecution) {
		return actionmodel.ActionOutput{}, false, recoveryOutcomeError(fmt.Errorf("read execution status: %w", err))
	}
	if !completed {
		return actionmodel.ActionOutput{}, false, nil
	}
	return c.executionResult(ctx, agentID, commandID, call)
}

func (c *Worker) executionResult(ctx context.Context, agentID, commandID string, call actionmodel.ActionCall) (actionmodel.ActionOutput, bool, error) {
	record, err := c.executionStore.Get(ctx, agentID, commandID)
	if errors.Is(err, executions.ErrUnknownExecution) {
		return actionmodel.ActionOutput{}, false, nil
	}
	if err != nil {
		return actionmodel.ActionOutput{}, false, recoveryOutcomeError(fmt.Errorf("read execution outcome: %w", err))
	}
	if err := record.Validate(); err != nil {
		return actionmodel.ActionOutput{}, false, recoveryOutcomeError(fmt.Errorf("invalid execution outcome: %w", err))
	}
	command := record.Command
	if !recoveredCommandMatches(command, agentID, commandID, call) {
		return actionmodel.ActionOutput{}, false, recoveryOutcomeError(errors.New("stored command does not match the recovering task"))
	}
	var storedCall actionmodel.ActionCall
	if err := domain.Decode(command.Payload, &storedCall); err != nil {
		return actionmodel.ActionOutput{}, false, recoveryOutcomeError(err)
	}
	if !sameActionCall(storedCall, call) {
		return actionmodel.ActionOutput{}, false, recoveryOutcomeError(errors.New("stored action request does not match the recovering task"))
	}
	if record.Result == nil {
		return actionmodel.ActionOutput{}, false, nil
	}
	output, err := c.actionResult(ctx, *record.Result, agentID, command.ID, call)
	var failure *CommandFailure
	if err == nil || errors.As(err, &failure) {
		return output, true, err
	}
	return output, true, recoveryOutcomeError(err)
}

func recoveredCommandMatches(command messages.Message, agentID, commandID string, call actionmodel.ActionCall) bool {
	return command.ID == commandID && command.AgentID == agentID && command.Type == agentcommands.RunAction && command.OperationID == call.OperationID && command.TaskID == call.TaskID
}

// sameActionCall reports whether a saved call requests the same action, task,
// input and (when requested) session binding as call.
func sameActionCall(stored, call actionmodel.ActionCall) bool {
	return stored.ActionName == call.ActionName && stored.OperationID == call.OperationID && stored.TaskID == call.TaskID && sameActionInput(stored.Input, call.Input) && matchesRequestedSession(call.Session, stored.Session)
}

func (c *Worker) actionResult(ctx context.Context, message messages.Message, agentID, commandID string, call actionmodel.ActionCall) (actionmodel.ActionOutput, error) {
	output, err := executions.DecodeActionResult(message, agentID, commandID, call)
	if err != nil {
		return actionmodel.ActionOutput{}, err
	}
	if err := (consumers.ArtifactConsumer{Store: c.artifactStore}).Consume(ctx, message); err != nil {
		return actionmodel.ActionOutput{}, err
	}
	return output, nil
}

func recoveryOutcomeError(err error) error {
	// Host shutdown leaves the task running so the next host can reconcile it.
	if errors.Is(err, context.Canceled) {
		return err
	}
	return errors.Join(executions.ErrIndeterminate, err)
}

func matchesRequestedSession(requested, accepted *sessions.Binding) bool {
	return requested == nil || accepted != nil && *requested == *accepted
}

func sameActionInput(left, right json.RawMessage) bool {
	if len(left) == 0 || len(right) == 0 {
		return len(left) == len(right)
	}
	var a, b any
	decodeLeft := json.NewDecoder(bytes.NewReader(left))
	decodeRight := json.NewDecoder(bytes.NewReader(right))
	decodeLeft.UseNumber()
	decodeRight.UseNumber()
	if decodeLeft.Decode(&a) != nil || decodeRight.Decode(&b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}
