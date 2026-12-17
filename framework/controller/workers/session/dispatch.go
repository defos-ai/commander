package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	commands "github.com/defos-ai/commander/framework/comms/clients/agent/commands"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain/actions"
	"github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/operations"
	model "github.com/defos-ai/commander/framework/domain/sessions"
	runtimeSessions "github.com/defos-ai/commander/framework/sessions"
)

func (w *Worker) Prepare(ctx context.Context, a runtimeSessions.Assignment) (runtimeSessions.PreparedDispatch, error) {
	if err := w.lock(ctx); err != nil {
		return runtimeSessions.PreparedDispatch{}, err
	}
	defer w.unlock()
	op, err := w.operations.Get(ctx, a.OperationID)
	if err != nil {
		return runtimeSessions.PreparedDispatch{}, err
	}
	task, err := w.operations.GetTask(ctx, a.OperationID, a.TaskID)
	if err != nil {
		return runtimeSessions.PreparedDispatch{}, err
	}
	if _, err := w.admit(ctx, task); err != nil {
		return runtimeSessions.PreparedDispatch{}, err
	}
	a.Candidate, err = w.placeCandidate(ctx, op, task, a.Candidate)
	if err != nil {
		return runtimeSessions.PreparedDispatch{}, err
	}
	if task.Status == operations.TaskQueued {
		dispatched, err := w.dispatchQueuedTask(ctx, op, task, a)
		if err != nil {
			return dispatched, err
		}
		op, task = dispatched.Operation, dispatched.Task
	}
	if op.Status.Terminal() || task.Status != operations.TaskRunning || task.DeadlineAt == nil || !time.Now().Before(*task.DeadlineAt) {
		return runtimeSessions.PreparedDispatch{}, operations.ErrOperationConflict
	}
	return w.claimDispatch(ctx, op, task)
}

// placeCandidate returns the agent that must run the task: its assigned agent,
// else the candidate. That agent must satisfy session placement and be able to run it.
func (w *Worker) placeCandidate(ctx context.Context, op operations.Operation, task operations.Task, candidate string) (string, error) {
	scopes, err := w.store.List(ctx)
	if err != nil {
		return "", err
	}
	records, err := w.agents.List(ctx)
	if err != nil {
		return "", err
	}
	for i := range records {
		records[i] = records[i].Snapshot(time.Now().UTC())
	}
	placement := op.SessionPlacement(task, records, scopes)
	if placement.Reason != "" {
		return "", errors.New(placement.Reason)
	}
	if task.AgentID != "" {
		candidate = task.AgentID
	}
	if placement.OwnerAgentID != "" && placement.OwnerAgentID != candidate {
		return "", fmt.Errorf("placement_conflict: requires %s", placement.OwnerAgentID)
	}
	return candidate, candidateAvailable(task, records, candidate)
}

// candidateAvailable requires a live candidate whose matching ready action has a
// compatible session mode; when several definitions match, the last one decides.
func candidateAvailable(task operations.Task, records []agents.Agent, candidate string) error {
	available := false
	for _, record := range records {
		if record.ID != candidate || record.Stale {
			continue
		}
		if task.Status == operations.TaskQueued && task.Selector != nil && !task.Selector.Matches(record) {
			return errors.New("agent_selector_mismatch")
		}
		for _, definition := range record.Actions {
			if definition.Name == task.ActionName && operations.AssessAgentAction(record, definition).Reason == "" {
				available = task.MatchesSessionMode(definition.SessionMode)
			}
		}
	}
	if !available {
		return errors.New("owner_unavailable")
	}
	return nil
}

// dispatchQueuedTask durably assigns a queued task to the candidate and rereads it.
// On failure the returned dispatch carries what is known for reconciliation.
func (w *Worker) dispatchQueuedTask(ctx context.Context, op operations.Operation, task operations.Task, a runtimeSessions.Assignment) (runtimeSessions.PreparedDispatch, error) {
	started := time.Now().UTC()
	if a.Timeout <= 0 {
		a.Timeout = operations.DefaultTaskTimeout
	}
	op, err := w.operations.DispatchTask(ctx, op.ID, operations.TaskDispatch{TaskID: task.ID, AgentID: a.Candidate, StartedAt: started, DeadlineAt: started.Add(a.Timeout)})
	if err != nil {
		return runtimeSessions.PreparedDispatch{Operation: op, Task: task}, err
	}
	task, err = w.operations.GetTask(ctx, op.ID, task.ID)
	if err != nil {
		return runtimeSessions.PreparedDispatch{Operation: op}, errors.Join(operations.ErrWriteUncertain, err)
	}
	return runtimeSessions.PreparedDispatch{Operation: op, Task: task}, nil
}

// claimDispatch prepares the session binding and claims the run command for a
// task whose dispatch is already durable.
func (w *Worker) claimDispatch(ctx context.Context, op operations.Operation, task operations.Task) (runtimeSessions.PreparedDispatch, error) {
	// Dispatch is now durable. Any later failure requires reconciliation, even
	// if the failing store reports a definite rejection. Never leave the operation worker
	// believing this task is still queued or allow selection of another owner.
	uncertain := func(err error) (runtimeSessions.PreparedDispatch, error) {
		return runtimeSessions.PreparedDispatch{Operation: op, Task: task}, errors.Join(operations.ErrWriteUncertain, err)
	}
	call := actions.ActionCall{ActionName: task.ActionName, Input: task.Input, OperationID: task.OperationID, TaskID: task.ID}
	binding, err := w.prepareBinding(ctx, task.AgentID, task.CommandID, call, task.SessionIntent)
	if err != nil {
		return uncertain(err)
	}
	call.Session = binding
	command, err := commands.NewRunAction(task.AgentID, call)
	if err != nil {
		return uncertain(err)
	}
	command.ExpiresAt = *task.DeadlineAt
	claimed, _, err := w.executions.Claim(ctx, command)
	if err != nil {
		return uncertain(err)
	}
	return runtimeSessions.PreparedDispatch{Operation: op, Task: task, Command: claimed.Command, Binding: binding}, nil
}

// Publish serializes the final binding check with close/abandon. The callback is
// a bounded broker publication, never an action/owner reply wait. Only a saved
// execution envelope can cross this seam; preparation must precede its claim.
func (w *Worker) Publish(ctx context.Context, command messages.Message, publish func(context.Context, messages.Message) error) error {
	if err := w.lock(ctx); err != nil {
		return err
	}
	defer w.unlock()
	stored, err := w.executions.Get(ctx, command.AgentID, command.ID)
	if err != nil {
		return err
	}
	var call actions.ActionCall
	if err := json.Unmarshal(stored.Command.Payload, &call); err != nil {
		return err
	}
	if call.Session != nil {
		scope, err := w.store.Get(ctx, call.Session.ScopeID)
		if err != nil {
			return err
		}
		r, err := scope.Find(call.Session.ID)
		if err != nil {
			return err
		}
		if err := r.Available(); err != nil {
			return err
		}
		if r.Binding(call.Session.Mode) != *call.Session {
			return model.ErrConflict
		}
	}
	if stored.Result != nil {
		return nil
	}
	return publish(ctx, stored.Command)
}
