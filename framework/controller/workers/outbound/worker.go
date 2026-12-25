// Package outbound forwards what agents report to consumers outside Commander.
package outbound

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/defos-ai/commander/framework/comms"
	"github.com/defos-ai/commander/framework/controller/workers"
	"github.com/defos-ai/commander/framework/domain/outbound"
)

const (
	pageSize = 100
	// noConsumerInterval is how long messages wait before the worker asks the bus
	// again whether somebody receives them.
	noConsumerInterval = 30 * time.Second
	failureInterval    = 5 * time.Second
)

type Dependencies struct {
	// Store is nil when the host doesn't accept outbound messages.
	Store outbound.Store
	// Publisher is nil when the bus has no consumers outside Commander.
	Publisher comms.OutboundPublisher
	Logger    *slog.Logger
}

// Worker saves accepted messages and forwards everything saved, including what
// an earlier controller left, at least once.
type Worker struct {
	lifecycle *workers.Lifecycle
	store     outbound.Store
	publisher comms.OutboundPublisher
	logger    *slog.Logger
	accepted  chan struct{}
	announced map[string]bool // agent types logged as without a consumer; owned by run
}

func New(ctx context.Context, deps Dependencies) *Worker {
	return &Worker{
		lifecycle: workers.NewLifecycle(ctx), store: deps.Store, publisher: deps.Publisher, logger: deps.Logger,
		accepted: make(chan struct{}, 1), announced: make(map[string]bool),
	}
}

// Accept returns once the message is saved. Run forwards it independently.
func (w *Worker) Accept(ctx context.Context, message outbound.Message) error {
	if w.store == nil {
		return outbound.ErrUnavailable
	}
	if err := w.store.Append(ctx, message); err != nil {
		return err
	}
	select {
	case w.accepted <- struct{}{}:
	default:
	}
	return nil
}

func (w *Worker) Run(ctx context.Context) error { return w.lifecycle.Run(ctx, w.run) }

func (w *Worker) Close(ctx context.Context) error { return w.lifecycle.Close(ctx) }

func (w *Worker) run(ctx context.Context) error {
	if w.store == nil || w.publisher == nil {
		<-ctx.Done()
		return nil
	}
	// Agent types without a consumer wait together, so that every new message
	// doesn't ask the bus about them again.
	var unreceived []string
	var askAgain <-chan time.Time
	for ctx.Err() == nil {
		skipped, err := w.forward(ctx, unreceived)
		if errors.Is(err, comms.ErrClosed) && ctx.Err() == nil {
			return fmt.Errorf("forward outbound messages: %w", err)
		}
		var tryAgain <-chan time.Time
		if err != nil && ctx.Err() == nil {
			w.logger.Warn("outbound messages wait for another try", "error", err.Error())
			tryAgain = time.After(failureInterval)
		}
		if len(skipped) != 0 && askAgain == nil {
			askAgain = time.After(noConsumerInterval)
		}
		unreceived = skipped
		select {
		case <-ctx.Done():
		case <-w.accepted:
		case <-tryAgain:
		case <-askAgain:
			unreceived, askAgain = nil, nil
		}
	}
	return nil
}

// forward publishes every saved message except those of the given agent types.
// It returns these types and any other whose messages nobody receives. A message
// that fails holds back the rest of its agent type only, and is returned as the
// error once the others are out.
func (w *Worker) forward(ctx context.Context, unreceived []string) ([]string, error) {
	unreceived = slices.Clone(unreceived)
	var failed []string
	var failures error
	for {
		page, err := w.store.Pending(ctx, slices.Concat(unreceived, failed), pageSize)
		if err != nil || len(page) == 0 {
			return unreceived, errors.Join(failures, err)
		}
		for _, message := range page {
			if slices.Contains(unreceived, message.AgentType) || slices.Contains(failed, message.AgentType) {
				continue
			}
			switch err := w.publish(ctx, message); {
			case errors.Is(err, comms.ErrNoConsumer):
				unreceived = append(unreceived, message.AgentType)
				w.announce(message.AgentType)
			case errors.Is(err, comms.ErrClosed) || ctx.Err() != nil:
				return unreceived, err
			case err != nil:
				failed = append(failed, message.AgentType)
				failures = errors.Join(failures, fmt.Errorf("message %s of %s: %w", message.ID, message.AgentType, err))
			}
		}
	}
}

func (w *Worker) publish(ctx context.Context, message outbound.Message) error {
	if err := w.publisher.PublishOutbound(ctx, message); err != nil {
		return err
	}
	return w.store.MarkForwarded(ctx, message)
}

// announce logs once that messages of an agent type are only saved for now.
func (w *Worker) announce(agentType string) {
	if !w.announced[agentType] {
		w.announced[agentType] = true
		w.logger.Info("outbound messages wait for a consumer", "agent_type", agentType)
	}
}
