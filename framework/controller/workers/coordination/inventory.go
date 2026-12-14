package coordination

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	agentmodel "github.com/defos-ai/commander/framework/domain/agents"
)

// Changed closes after the next inventory change, including heartbeats.
func (c *Worker) Changed() <-chan struct{} { return c.state.Changed() }

// Agents returns independent snapshots sorted by ID. Expired records are removed
// by the lease registry; unconfirmed stop requests survive lease expiry.
func (c *Worker) Agents(ctx context.Context) ([]agentmodel.Agent, error) {
	if err := c.state.CheckOpen(); err != nil {
		return nil, err
	}
	ctx, done := c.inventoryContext(ctx)
	defer done()
	records, err := c.inventory.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list agent inventory: %w", c.inventoryError(err))
	}
	now := time.Now().UTC()
	result := make([]agentmodel.Agent, 0, len(records))
	for _, record := range records {
		result = append(result, c.state.Snapshot(record, now))
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

func (c *Worker) Agent(ctx context.Context, agentID string) (agentmodel.Agent, error) {
	if err := c.state.CheckOpen(); err != nil {
		return agentmodel.Agent{}, err
	}
	ctx, done := c.inventoryContext(ctx)
	defer done()
	record, err := c.inventory.Get(ctx, agentID)
	if err != nil {
		return agentmodel.Agent{}, fmt.Errorf("read agent inventory: %w", c.inventoryError(err))
	}
	return c.state.Snapshot(record, time.Now().UTC()), nil
}

// WaitForAgent waits for an independently hosted agent to announce that it can
// accept work. It does not start an agent, and cancellation only ends this wait.
func (c *Worker) WaitForAgent(ctx context.Context, agentID string) (agentmodel.Agent, error) {
	for {
		if err := ctx.Err(); err != nil {
			return agentmodel.Agent{}, err
		}
		changed := c.state.Changed()
		record, err := c.Agent(ctx, agentID)
		if err == nil && !record.Stale && (record.Status == agentmodel.AgentReady || record.Status == agentmodel.AgentWorking) {
			return record, nil
		}
		if err != nil && !errors.Is(err, agentmodel.ErrUnknownAgent) {
			return agentmodel.Agent{}, err
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return agentmodel.Agent{}, ctx.Err()
		case <-c.state.Context.Done():
			return agentmodel.Agent{}, c.state.ClosedError()
		}
	}
}

func (c *Worker) expireLeases() error {
	expired, err := c.leaseRegistry.Sweep(c.state.Context, time.Now().UTC())
	if len(expired) != 0 {
		for _, record := range expired {
			c.state.FailAgent(record.ID, agentmodel.ErrAgentNotRunning)
		}
		c.state.Notify()
	}
	return err
}

func (c *Worker) inventoryError(err error) error {
	if c.state.Context.Err() != nil && errors.Is(err, context.Canceled) {
		return c.state.ClosedError()
	}
	return err
}

// Inventory operations stop when either their caller or the controller ends.
func (c *Worker) inventoryContext(ctx context.Context) (context.Context, func()) {
	operation, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.state.Context, cancel)
	if c.state.Context.Err() != nil {
		cancel()
	}
	return operation, func() { stop(); cancel() }
}
