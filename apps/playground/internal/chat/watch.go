package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	bridge "github.com/defos-ai/commander/apps/playground/internal/mcp"
	"github.com/defos-ai/commander/framework/domain/secrets"
)

// watchState is what one watch goroutine last published for an operation.
type watchState struct {
	cursor        string
	updatedAt     time.Time
	progress      bridge.Progress
	missing       []secrets.Key
	fallback      []string
	first, failed bool
}

func (e *Engine) watch(id string) {
	s := watchState{first: true}
	for e.ctx.Err() == nil {
		ctx, cancel := context.WithTimeout(e.ctx, 40*time.Second)
		stop, err := e.pollOperation(ctx, id, &s)
		cancel()
		if stop {
			return
		}
		if err != nil {
			if !s.failed {
				e.emit(Event{Kind: "error", Text: "Operation updates unavailable for " + id + "; retrying in the background."})
			}
			s.failed = true
		}
		// Also avoids a busy loop against servers that return an empty page early.
		delay := 250 * time.Millisecond
		if s.failed {
			delay = 3 * time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-e.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// pollOperation waits for the next event page, then publishes the operation
// when it changed. stop reports that the engine closed or the operation settled.
func (e *Engine) pollOperation(ctx context.Context, id string, s *watchState) (stop bool, err error) {
	if err := e.advanceCursor(ctx, id, s); err != nil {
		return false, err
	}
	operation, err := e.commander.Operation(ctx, id)
	if err != nil {
		return false, err
	}
	currentMissing := operation.MissingSecrets()
	var currentFallback []string
	for _, question := range fallbackQuestions(operation, time.Now()) {
		currentFallback = append(currentFallback, question.ID)
	}
	if s.changed(operation, currentMissing, currentFallback) {
		select {
		case e.updates <- operation:
		case <-e.ctx.Done():
			return true, nil
		}
	}
	s.updatedAt = operation.UpdatedAt
	s.progress = operation.Progress
	s.missing = currentMissing
	s.fallback = currentFallback
	s.first = false
	if s.failed {
		e.emit(Event{Kind: "success", Text: "Operation updates resumed: " + id})
	}
	s.failed = false
	return operation.Settled(), nil
}

// advanceCursor keeps the previous cursor when the page cannot be read.
func (e *Engine) advanceCursor(ctx context.Context, id string, s *watchState) error {
	// Agent-reported waits can change without a saved operation event.
	waitSeconds := 2
	if s.first {
		waitSeconds = 0
	}
	args, _ := json.Marshal(map[string]any{"operation_id": id, "cursor": s.cursor, "wait_seconds": waitSeconds})
	result, err := e.commander.Call(ctx, "operation_events", args)
	if err == nil && result.IsError {
		err = fmt.Errorf("%s", result.Text)
	}
	if err != nil {
		return err
	}
	var page struct {
		Next string `json:"next_cursor"`
	}
	if err := json.Unmarshal(result.Data, &page); err != nil {
		return err
	}
	s.cursor = page.Next
	return nil
}

func (s *watchState) changed(operation bridge.Operation, missing []secrets.Key, fallback []string) bool {
	return s.first || !operation.UpdatedAt.Equal(s.updatedAt) || !sameProgress(operation.Progress, s.progress) ||
		!slices.Equal(missing, s.missing) || !slices.Equal(fallback, s.fallback) || s.failed
}

func sameProgress(a, b bridge.Progress) bool {
	return a.TotalTasks == b.TotalTasks && a.FinishedTasks == b.FinishedTasks &&
		a.PendingDecisions == b.PendingDecisions && a.PendingQuestions == b.PendingQuestions &&
		a.Settled == b.Settled && maps.Equal(a.TaskCounts, b.TaskCounts)
}
