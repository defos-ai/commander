package outbound

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/domain/outbound"
)

// outcomes saves one message for each outcome of a task. The events saved with
// an operation say which tasks ended, so an operation that is still watched after
// a restart is read again from its first event; the store ignores repetitions.
type outcomes struct {
	operations operations.OperationStore
	store      outbound.Store
	saved      func() // called after a message was saved
	logger     *slog.Logger
	changed    chan struct{}
	progress   map[string]progress // owned by run

	mu  sync.Mutex
	due map[string]struct{} // operations with new events
}

type progress struct {
	sequence uint64 // of the last event whose outcomes are saved
	ended    bool   // the operation ended, but some of its tasks may still run
}

func newOutcomes(deps Dependencies, saved func()) *outcomes {
	return &outcomes{
		operations: deps.Operations, store: deps.Store, saved: saved, logger: deps.Logger,
		changed: make(chan struct{}, 1), progress: make(map[string]progress), due: make(map[string]struct{}),
	}
}

func (o *outcomes) queue(operationIDs ...string) {
	o.mu.Lock()
	for _, operationID := range operationIDs {
		o.due[operationID] = struct{}{}
	}
	o.mu.Unlock()
	select {
	case o.changed <- struct{}{}:
	default:
	}
}

func (o *outcomes) take() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	due := slices.Collect(maps.Keys(o.due))
	clear(o.due)
	return due
}

func (o *outcomes) run(ctx context.Context) {
	var failed []string
	var tryAgain <-chan time.Time
	for ctx.Err() == nil {
		for _, operationID := range o.take() {
			if err := o.save(ctx, operationID); err != nil && ctx.Err() == nil {
				o.logger.Warn("task outcomes wait for another try", "operation_id", operationID, "error", err.Error())
				failed = append(failed, operationID)
			}
		}
		if len(failed) != 0 && tryAgain == nil {
			tryAgain = time.After(failureInterval)
		}
		select {
		case <-ctx.Done():
		case <-o.changed:
		case <-tryAgain:
			o.queue(failed...)
			failed, tryAgain = nil, nil
		}
	}
}

// recover queues the operations that an earlier controller still watched. It
// forgets those that were never created, while no client can create them again.
func (o *outcomes) recover(ctx context.Context) error {
	watched, err := o.store.Watched(ctx)
	if err != nil {
		return err
	}
	for _, operationID := range watched {
		_, err := o.operations.ListEvents(ctx, operationID, 0, 1)
		switch {
		case errors.Is(err, operations.ErrUnknownOperation):
			err = o.store.Unwatch(ctx, operationID)
		case err == nil:
			o.queue(operationID)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// save handles the operation's events since the last time. Once none of its tasks
// can end anymore, the operation isn't watched any longer.
func (o *outcomes) save(ctx context.Context, operationID string) error {
	settled := false
	for {
		events, err := o.operations.ListEvents(ctx, operationID, o.progress[operationID].sequence, pageSize)
		if err != nil {
			return err
		}
		// A task can end between reading the events and finding the operation
		// settled, so only events that are read afterwards show that all are saved.
		if settled && len(events) == 0 {
			return o.unwatch(ctx, operationID)
		}
		for _, event := range events {
			if err := o.saveOutcomes(ctx, event); err != nil {
				return err
			}
			ended := o.progress[operationID].ended || event.Status.Terminal()
			o.progress[operationID] = progress{sequence: event.Sequence, ended: ended}
		}
		if len(events) == pageSize {
			continue
		}
		if settled, err = o.settled(ctx, operationID); err != nil || !settled {
			return err
		}
	}
}

// endings holds the types of events that end tasks or their operation, and how
// to save the outcomes behind each. Completing an operation ends no task, but may
// be the last thing to happen in it.
var endings = map[operations.EventType]func(*outcomes, context.Context, operations.Event) error{
	operations.TaskFinished:         (*outcomes).taskFinished,
	operations.TaskInterruptedEvent: (*outcomes).taskInterrupted,
	operations.OperationCompleted:   func(*outcomes, context.Context, operations.Event) error { return nil },
	operations.OperationFailed:      (*outcomes).queuedTasksCancelled,
	operations.OperationCancelled:   (*outcomes).queuedTasksCancelled,
}

func ends(event operations.Event) bool { return endings[event.Type] != nil }

func (o *outcomes) saveOutcomes(ctx context.Context, event operations.Event) error {
	if !ends(event) {
		return nil
	}
	return endings[event.Type](o, ctx, event)
}

func (o *outcomes) taskFinished(ctx context.Context, event operations.Event) error {
	task, err := o.operations.GetTask(ctx, event.OperationID, event.TaskID)
	if err != nil {
		return err
	}
	return o.finish(ctx, event, task.ID, task.Status)
}

func (o *outcomes) taskInterrupted(ctx context.Context, event operations.Event) error {
	return o.finish(ctx, event, event.TaskID, operations.TaskInterrupted)
}

// queuedTasksCancelled is for the end of an operation, which cancels its queued
// tasks without an event for each.
func (o *outcomes) queuedTasksCancelled(ctx context.Context, event operations.Event) error {
	last := ""
	for {
		tasks, err := o.operations.ListTasks(ctx, event.OperationID, last, pageSize)
		if err != nil {
			return err
		}
		for _, task := range tasks {
			last = task.ID
			if task.Status != operations.TaskCancelled {
				continue
			}
			if err := o.finish(ctx, event, task.ID, task.Status); err != nil {
				return err
			}
		}
		if len(tasks) < pageSize {
			return nil
		}
	}
}

func (o *outcomes) finish(ctx context.Context, event operations.Event, taskID string, status operations.TaskStatus) error {
	outcome := outbound.TaskOutcome{OperationID: event.OperationID, TaskID: taskID, Status: status, EndedAt: event.CreatedAt}
	if err := o.store.Finish(ctx, outcome); err != nil {
		return err
	}
	o.saved()
	return nil
}

// settled reads the operation only once it ended, since it can be large.
func (o *outcomes) settled(ctx context.Context, operationID string) (bool, error) {
	if !o.progress[operationID].ended {
		return false, nil
	}
	operation, err := o.operations.Get(ctx, operationID)
	return err == nil && operation.AssessProgress(time.Now()).Settled, err
}

func (o *outcomes) unwatch(ctx context.Context, operationID string) error {
	if err := o.store.Unwatch(ctx, operationID); err != nil {
		return err
	}
	delete(o.progress, operationID)
	return nil
}
