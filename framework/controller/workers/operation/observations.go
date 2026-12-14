package operation

import (
	"context"
	"fmt"
	"time"

	"github.com/defos-ai/commander/framework/domain/actions"
	"github.com/defos-ai/commander/framework/domain/operations"
)

const (
	taskObservationTimeout = 5 * time.Second
	maxTaskObservers       = 8
)

// ObservationSchedule bounds how long the worker watches interrupted tasks for a
// late result. Each inconclusive observation doubles the delay before the next.
type ObservationSchedule struct {
	// Interval follows the first inconclusive observation. Default: one second.
	Interval time.Duration
	// MaxInterval caps the growing delay. Default: five minutes.
	MaxInterval time.Duration
	// MaxAge counts from the interruption. The first inconclusive observation
	// after it fails the task; nothing is dispatched again. Default: 24 hours.
	MaxAge time.Duration
}

func (s ObservationSchedule) withDefaults() (ObservationSchedule, error) {
	if s.Interval < 0 || s.MaxInterval < 0 || s.MaxAge < 0 {
		return ObservationSchedule{}, fmt.Errorf("observation durations must not be negative")
	}
	if s.Interval == 0 {
		s.Interval = time.Second
	}
	if s.MaxInterval == 0 {
		s.MaxInterval = 5 * time.Minute
	}
	if s.MaxAge == 0 {
		s.MaxAge = 24 * time.Hour
	}
	s.MaxInterval = max(s.MaxInterval, s.Interval)
	return s, nil
}

// delay returns the wait after attempts inconclusive observations.
func (s ObservationSchedule) delay(attempts int) time.Duration {
	delay := s.Interval
	for range attempts - 1 {
		if delay >= s.MaxInterval/2 {
			return s.MaxInterval
		}
		delay *= 2
	}
	return delay
}

// expired reports whether observation has outlived MaxAge. Interrupted tasks
// always carry a deadline; FinishedAt records when the interruption was saved.
func (s ObservationSchedule) expired(task operations.Task, now time.Time) bool {
	interrupted := task.FinishedAt
	if interrupted == nil {
		interrupted = task.DeadlineAt
	}
	return interrupted != nil && now.Sub(*interrupted) >= s.MaxAge
}

type taskObservation struct {
	inFlight    bool
	attempts    int
	nextAttempt time.Time
}

// observeInterruptedTasks checks original executions independently of agent
// readiness and operation completion. It never authorizes a new dispatch.
func (r *Worker) observeInterruptedTasks() {
	if r.ctx.Err() != nil {
		return
	}
	if r.observations == nil {
		r.observations = make(map[string]taskObservation)
	}
	observers := 0
	for _, observation := range r.observations {
		if observation.inFlight {
			observers++
		}
	}
	now := time.Now()
	for _, state := range r.states {
		if state.err != nil {
			continue
		}
		for _, task := range state.operation.Tasks {
			if observers >= maxTaskObservers {
				return
			}
			if task.Status != operations.TaskInterrupted {
				continue
			}
			if _, pending := r.pendingResults[task.ID]; pending {
				continue
			}
			observation := r.observations[task.ID]
			if observation.inFlight || now.Before(observation.nextAttempt) {
				continue
			}
			r.observations[task.ID] = taskObservation{inFlight: true, attempts: observation.attempts}
			observers++
			r.workers++
			go r.observeTask(task.Clone())
		}
	}
}

func (r *Worker) observeTask(task operations.Task) {
	ctx, cancel := context.WithTimeout(r.ctx, taskObservationTimeout)
	defer cancel()
	call := actions.ActionCall{ActionName: task.ActionName, Input: task.Input,
		OperationID: task.OperationID, TaskID: task.ID}
	output, err := r.executor.RecoverAction(ctx, task.AgentID, call)
	r.results <- taskResult{task: task, output: output, err: err, observation: true}
}

// retryObservation schedules the next observation after an inconclusive one,
// or fails the task once its observation has expired.
func (r *Worker) retryObservation(task operations.Task, previous taskObservation, cause error) {
	now := time.Now()
	if r.ctx.Err() != nil || !r.observation.expired(task, now) {
		attempts := previous.attempts + 1
		r.observations[task.ID] = taskObservation{attempts: attempts, nextAttempt: now.Add(r.observation.delay(attempts))}
		return
	}
	s := r.states[task.OperationID]
	if s == nil || s.err != nil {
		return
	}
	r.logger.Warn("Interrupted task observation expired", "operation_id", task.OperationID, "task_id", task.ID, "agent_id", task.AgentID, "attempts", previous.attempts+1)
	// Failing records the unknown outcome without republishing the command:
	// the original execution may still finish, but it is never run twice.
	r.saveOutcome(s, operations.TaskResult{TaskID: task.ID, AgentID: task.AgentID, Status: operations.TaskFailed, FinishedAt: now.UTC(),
		Error: fmt.Sprintf("execution outcome still unknown after observing for %s; stopped observing without dispatching it again: %v", r.observation.MaxAge, cause)})
}
