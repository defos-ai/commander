package fakes

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"

	"github.com/defos-ai/commander/framework/agent"
	"github.com/defos-ai/commander/framework/agent/action"
	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
)

// MapSecrets serves fixed secret values; missing names are unavailable.
type MapSecrets map[string]string

func (s MapSecrets) Secret(name string) ([]byte, error) {
	value, ok := s[name]
	if !ok {
		return nil, action.ErrSecretUnavailable
	}
	return []byte(value), nil
}

type MemoryCheckpoints struct {
	mu     sync.Mutex
	values map[string]json.RawMessage
}

func NewMemoryCheckpoints() *MemoryCheckpoints {
	return &MemoryCheckpoints{values: make(map[string]json.RawMessage)}
}

func (c *MemoryCheckpoints) LoadCheckpoint(_ context.Context, key string) (json.RawMessage, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.values[key]
	return bytes.Clone(value), ok, nil
}

func (c *MemoryCheckpoints) SaveCheckpoint(_ context.Context, key string, value json.RawMessage) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values[key] = bytes.Clone(value)
	return nil
}

// ClosingRuntime records each binding and how many bound executions closed.
type ClosingRuntime struct {
	agent.LocalRuntime
	Bound  []action.Execution
	closed atomic.Int32
}

func (r *ClosingRuntime) Bind(ctx context.Context, execution action.Execution, definition actionmodel.Action) (agent.Services, error) {
	services, err := r.LocalRuntime.Bind(ctx, execution, definition)
	r.Bound = append(r.Bound, execution)
	services.Close = func() { r.closed.Add(1) }
	return services, err
}

func (r *ClosingRuntime) Closed() int { return int(r.closed.Load()) }
