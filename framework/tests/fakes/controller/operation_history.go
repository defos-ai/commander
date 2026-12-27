package fakes

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/id"
)

// OperationHistory is a database with one operation, whose tasks end when the
// test says so.
type OperationHistory struct {
	operations.OperationStore
	mu        sync.Mutex
	operation operations.Operation
	onRead    func(*operations.Operation)
}

var _ operations.OperationStore = (*OperationHistory)(nil)

func NewOperationHistory(tasks int) *OperationHistory {
	operation := operations.Operation{ID: id.New(), Status: operations.Running, CreatedAt: time.Now().UTC()}
	operation.AppendEvent(operations.OperationStarted, "", "", "")
	for range tasks {
		operation.Tasks = append(operation.Tasks, operations.Task{ID: id.New(), OperationID: operation.ID, Status: operations.TaskQueued})
	}
	return &OperationHistory{operation: operation}
}

// Change saves a change of the operation, like the operation worker does.
func (h *OperationHistory) Change(change func(*operations.Operation)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change(&h.operation)
}

// OnNextRead saves a change just before the whole operation is read once.
func (h *OperationHistory) OnNextRead(change func(*operations.Operation)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onRead = change
}

func (h *OperationHistory) Operation() operations.Operation {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.operation.Clone()
}

func (h *OperationHistory) Get(_ context.Context, operationID string) (operations.Operation, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if operationID != h.operation.ID {
		return operations.Operation{}, operations.ErrUnknownOperation
	}
	if change := h.onRead; change != nil {
		h.onRead = nil
		change(&h.operation)
	}
	return h.operation.Clone(), nil
}

func (h *OperationHistory) GetTask(_ context.Context, operationID, taskID string) (operations.Task, error) {
	tasks, err := h.ListTasks(context.Background(), operationID, "", 1000)
	index := slices.IndexFunc(tasks, func(task operations.Task) bool { return task.ID == taskID })
	if err != nil || index < 0 {
		return operations.Task{}, operations.ErrUnknownTask
	}
	return tasks[index], nil
}

func (h *OperationHistory) ListTasks(_ context.Context, operationID, afterTaskID string, limit int) ([]operations.Task, error) {
	operation := h.Operation()
	if operationID != operation.ID {
		return nil, operations.ErrUnknownOperation
	}
	after := slices.IndexFunc(operation.Tasks, func(task operations.Task) bool { return task.ID == afterTaskID }) + 1
	return operation.Tasks[after:min(after+limit, len(operation.Tasks))], nil
}

func (h *OperationHistory) ListEvents(_ context.Context, operationID string, afterSequence uint64, limit int) ([]operations.Event, error) {
	operation := h.Operation()
	if operationID != operation.ID {
		return nil, operations.ErrUnknownOperation
	}
	events := operation.Events
	for len(events) > 0 && events[0].Sequence <= afterSequence {
		events = events[1:]
	}
	return events[:min(limit, len(events))], nil
}
