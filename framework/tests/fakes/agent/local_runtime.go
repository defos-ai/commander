package fakes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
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

// MemoryCheckpoints keys values by the execution's command ID, as a controller
// scopes checkpoints to one command.
type MemoryCheckpoints struct {
	mu     sync.Mutex
	values map[checkpointKey]json.RawMessage
}

type checkpointKey struct{ commandID, name string }

func NewMemoryCheckpoints() *MemoryCheckpoints {
	return &MemoryCheckpoints{values: make(map[checkpointKey]json.RawMessage)}
}

func (c *MemoryCheckpoints) LoadCheckpoint(ctx context.Context, name string) (json.RawMessage, bool, error) {
	key, err := executionKey(ctx, name)
	if err != nil {
		return nil, false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.values[key]
	return bytes.Clone(value), ok, nil
}

func (c *MemoryCheckpoints) SaveCheckpoint(ctx context.Context, name string, value json.RawMessage) error {
	key, err := executionKey(ctx, name)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values[key] = bytes.Clone(value)
	return nil
}

// CommandIDs returns the distinct command IDs that saved checkpoints.
func (c *MemoryCheckpoints) CommandIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ids []string
	for key := range c.values {
		if !slices.Contains(ids, key.commandID) {
			ids = append(ids, key.commandID)
		}
	}
	return ids
}

func executionKey(ctx context.Context, name string) (checkpointKey, error) {
	execution, ok := action.ExecutionFromContext(ctx)
	if !ok || execution.CommandID == "" {
		return checkpointKey{}, errors.New("checkpoint outside an identified execution")
	}
	return checkpointKey{commandID: execution.CommandID, name: name}, nil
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
