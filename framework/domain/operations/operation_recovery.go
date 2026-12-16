package operations

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/defos-ai/commander/framework/id"
)

// Recover reconciles saved state without creating tasks or dispatching commands.
func (o *Operation) Recover(now time.Time) (bool, error) {
	if now.IsZero() {
		return false, errors.New("operation recovery requires a cutoff time")
	}
	if err := o.validateRecovery(); err != nil {
		return false, err
	}
	if o.Status.Terminal() && !slices.ContainsFunc(o.Tasks, Task.NeedsRecovery) {
		return false, nil
	}
	o.RefreshStatus()
	o.AppendEvent(OperationRecovered, "", "", "Operation restored; existing commands are observed without being dispatched again")
	o.UpdatedAt = time.Now().UTC()
	return true, nil
}

func (o Operation) validateRecovery() error {
	if o.Mission.Policies != nil {
		if err := o.Mission.Policies.Validate(); err != nil {
			return err
		}
	}
	if err := o.validateCompletionDraft(); err != nil {
		return err
	}
	switch o.Status {
	case Planning, Running, Waiting, Completed, Failed, Cancelled:
	default:
		return fmt.Errorf("invalid operation status %q", o.Status)
	}
	seen := make(map[string]bool)
	for _, task := range o.Tasks {
		if err := o.validateRecoveredTask(task, seen); err != nil {
			return err
		}
		seen[task.ID] = true
	}
	return o.validateBatches()
}

func (o Operation) validateCompletionDraft() error {
	if len(o.CompletionDraft) == 0 {
		return nil
	}
	if !o.RequiresCompletionApproval() || !utf8.Valid(o.CompletionDraft) || !json.Valid(o.CompletionDraft) {
		return errors.New("invalid completion draft")
	}
	return o.Mission.ValidateOutput(o.Input, o.CompletionDraft)
}

// validateRecoveredTask checks a saved task's identity; tasks that reached an
// agent must also carry a deadline, a dispatched status and a matching result.
func (o Operation) validateRecoveredTask(task Task, seen map[string]bool) error {
	undispatched := task.Status == TaskQueued || task.Status == TaskCancelled && task.DeadlineAt == nil
	if !id.Valid(task.ID) || (!undispatched || task.AgentID != "") && !id.ValidAgent(task.AgentID) || task.OperationID != o.ID || seen[task.ID] {
		return fmt.Errorf("invalid or duplicate task identity %q", task.ID)
	}
	if task.CommandID != task.ID {
		return fmt.Errorf("task %s has a mismatched command identity", task.ID)
	}
	if task.Selector != nil {
		if err := task.Selector.Validate(); err != nil {
			return fmt.Errorf("task %s selector: %w", task.ID, err)
		}
	}
	if undispatched {
		return nil
	}
	return validateDispatchedTask(task)
}

func validateDispatchedTask(task Task) error {
	if task.DeadlineAt == nil || task.DeadlineAt.IsZero() {
		return fmt.Errorf("task %s has no execution deadline", task.ID)
	}
	switch task.Status {
	case TaskRunning, TaskSucceeded, TaskFailed, TaskCancelled, TaskInterrupted:
	default:
		return fmt.Errorf("task %s has an invalid status", task.ID)
	}
	if task.Result == nil {
		return nil
	}
	if task.Result.ActionName != task.ActionName {
		return fmt.Errorf("task %s result belongs to another action", task.ID)
	}
	if err := validateAgentResult(task.AgentID, *task.Result); err != nil {
		return fmt.Errorf("task %s result: %w", task.ID, err)
	}
	return nil
}
