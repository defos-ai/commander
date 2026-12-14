package fakes

import (
	"context"
	"sync/atomic"

	"github.com/defos-ai/commander/framework/domain/executions"
)

// ReadCountingExecutions counts full record reads separately from completion checks.
type ReadCountingExecutions struct {
	*LifecycleExecutions
	gets, completions atomic.Int32
}

func NewReadCountingExecutions() *ReadCountingExecutions {
	return &ReadCountingExecutions{LifecycleExecutions: &LifecycleExecutions{}}
}

func (s *ReadCountingExecutions) Get(ctx context.Context, agentID, commandID string) (executions.Execution, error) {
	s.gets.Add(1)
	return s.LifecycleExecutions.Get(ctx, agentID, commandID)
}

func (s *ReadCountingExecutions) Completed(ctx context.Context, agentID, commandID string) (bool, error) {
	s.completions.Add(1)
	return s.LifecycleExecutions.Completed(ctx, agentID, commandID)
}

func (s *ReadCountingExecutions) Reads() (gets, completions int32) {
	return s.gets.Load(), s.completions.Load()
}
