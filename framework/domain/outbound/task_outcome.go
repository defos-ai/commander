package outbound

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/id"
)

const (
	// TaskFinishedType is the type of Commander's own message about a task that
	// ended. Agents can't declare it.
	TaskFinishedType = "task.finished/v1"
	// Commander is the agent type and the agent of Commander's own messages.
	Commander = "commander"
)

// TaskOutcome says how a task ended. A task whose outcome was unknown at first
// has another one once it is known.
type TaskOutcome struct {
	OperationID string
	TaskID      string
	Status      operations.TaskStatus
	EndedAt     time.Time
}

func (o TaskOutcome) Validate() error {
	if !id.Valid(o.OperationID) || !id.Valid(o.TaskID) || o.EndedAt.IsZero() {
		return errors.New("task outcome requires operation and task UUIDs and the time the task ended")
	}
	switch o.Status {
	case operations.TaskSucceeded, operations.TaskFailed, operations.TaskCancelled, operations.TaskInterrupted:
		return nil
	default:
		return errors.New("task outcome must be succeeded, failed, cancelled or interrupted")
	}
}

// Message tells systems outside Commander the outcome and how many messages of
// the task they get, so that they know when they have them all.
func (o TaskOutcome) Message(accepted int) (Message, error) {
	data, err := json.Marshal(struct {
		Status       operations.TaskStatus `json:"status"`
		MessageCount int                   `json:"message_count"`
	}{o.Status, accepted})
	if err != nil {
		return Message{}, err
	}
	return Message{ID: id.MessageID(), Type: TaskFinishedType, AgentType: Commander, AgentID: Commander,
		OperationID: o.OperationID, TaskID: o.TaskID, ObservedAt: o.EndedAt, Data: data}, nil
}
