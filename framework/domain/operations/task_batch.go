package operations

import (
	"fmt"

	"github.com/defos-ai/commander/framework/id"
)

func (o Operation) batchMembers() map[string][]Task {
	members := make(map[string][]Task)
	for _, task := range o.Tasks {
		if task.BatchID != "" {
			members[task.BatchID] = append(members[task.BatchID], task)
		}
	}
	return members
}

func batchSettled(members []Task) bool {
	if len(members) == 0 {
		return false
	}
	for _, task := range members {
		switch task.Status {
		case TaskSucceeded, TaskFailed, TaskCancelled:
		default:
			return false
		}
	}
	return true
}

func (o *Operation) appendBatchEvent(kind EventType, batchID, parentID, message string) {
	o.AppendEvent(kind, parentID, "", message)
	o.Events[len(o.Events)-1].BatchID = batchID
}

func (o *Operation) finishBatches() {
	members := o.batchMembers()
	if len(members) == 0 {
		return
	}
	finished := make(map[string]bool)
	for _, event := range o.Events {
		if event.Type == TaskBatchFinished {
			finished[event.BatchID] = true
		}
	}
	// Task membership survives later continuation decisions and their new child lists.
	for _, event := range o.Events {
		if event.Type == TaskBatchStarted && !finished[event.BatchID] && batchSettled(members[event.BatchID]) {
			o.appendBatchEvent(TaskBatchFinished, event.BatchID, event.TaskID, "Aggregation batch finished; all producer outcomes are known")
			finished[event.BatchID] = true
		}
	}
}

func (o Operation) validateBatches() error {
	members := o.batchMembers()
	events, err := o.collectBatchEvents(members)
	if err != nil {
		return err
	}
	for batchID, tasks := range members {
		if err := o.validateBatch(batchID, tasks, events); err != nil {
			return err
		}
	}
	return nil
}

// batchEvents holds each batch's start event and whether it has finished.
type batchEvents struct {
	started  map[string]Event
	finished map[string]bool
}

func (o Operation) collectBatchEvents(members map[string][]Task) (batchEvents, error) {
	parents := make(map[string]bool, len(o.Tasks))
	for _, task := range o.Tasks {
		parents[task.ID] = true
	}
	events := batchEvents{started: make(map[string]Event), finished: make(map[string]bool)}
	for _, event := range o.Events {
		if event.Type != TaskBatchStarted && event.Type != TaskBatchFinished {
			continue
		}
		if !id.Valid(event.BatchID) || event.OperationID != o.ID || event.CreatedAt.IsZero() || !parents[event.TaskID] {
			return batchEvents{}, fmt.Errorf("invalid batch event %d", event.Sequence)
		}
		if err := events.record(event, members[event.BatchID]); err != nil {
			return batchEvents{}, err
		}
	}
	return events, nil
}

func (events batchEvents) record(event Event, members []Task) error {
	previous, exists := events.started[event.BatchID]
	if event.Type == TaskBatchStarted {
		if exists || len(members) == 0 {
			return fmt.Errorf("duplicate or empty batch %s", event.BatchID)
		}
		events.started[event.BatchID] = event
		return nil
	}
	if !exists || events.finished[event.BatchID] || event.TaskID != previous.TaskID || event.Sequence <= previous.Sequence || !batchSettled(members) {
		return fmt.Errorf("invalid batch completion %s", event.BatchID)
	}
	events.finished[event.BatchID] = true
	return nil
}

func (o Operation) validateBatch(batchID string, tasks []Task, events batchEvents) error {
	start, exists := events.started[batchID]
	if !exists {
		return fmt.Errorf("batch %s has no start event", batchID)
	}
	for _, task := range tasks {
		if task.ID == start.TaskID || task.ParentTaskID != start.TaskID || task.OperationID != o.ID {
			return fmt.Errorf("batch %s contains unrelated task %s", batchID, task.ID)
		}
	}
	if batchSettled(tasks) && !events.finished[batchID] {
		return fmt.Errorf("settled batch %s has no finish event", batchID)
	}
	return nil
}
