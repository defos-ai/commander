// Package outbound forwards what agents report to consumers outside Commander.
package outbound

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/defos-ai/commander/framework/comms"
	"github.com/defos-ai/commander/framework/controller/workers"
	"github.com/defos-ai/commander/framework/domain/operations"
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
	// Operations says how tasks ended.
	Operations operations.OperationStore
	Logger     *slog.Logger
}

// Worker saves accepted messages and Commander's own about tasks that ended. It
// forwards everything saved, including what an earlier controller left, at least
// once.
type Worker struct {
	lifecycle *workers.Lifecycle
	store     outbound.Store
	publisher comms.OutboundPublisher
	logger    *slog.Logger
	saved     chan struct{}
	outcomes  *outcomes
	announced map[string]bool // agent types logged as without a consumer; owned by run
}

func New(ctx context.Context, deps Dependencies) *Worker {
	worker := &Worker{
		lifecycle: workers.NewLifecycle(ctx), store: deps.Store, publisher: deps.Publisher, logger: deps.Logger,
		saved: make(chan struct{}, 1), announced: make(map[string]bool),
	}
	worker.outcomes = newOutcomes(deps, worker.wake)
	return worker
}

// forwards reports whether messages can leave Commander. Its own messages have no
// purpose otherwise.
func (w *Worker) forwards() bool { return w.store != nil && w.publisher != nil }

// Recover finds the operations whose tasks an earlier controller may not have
// reported as ended. It runs before any operation can start.
func (w *Worker) Recover(ctx context.Context) error {
	if !w.forwards() {
		return nil
	}
	if err := w.outcomes.recover(ctx); err != nil {
		return fmt.Errorf("load operations with unreported outcomes: %w", err)
	}
	return nil
}

// Watch makes sure that the end of each task is reported, whatever happens to
// this controller. Call it before the operation is saved.
func (w *Worker) Watch(ctx context.Context, operationID string) error {
	if !w.forwards() {
		return nil
	}
	return w.store.Watch(ctx, operationID)
}

// QueueOperationEvents observes confirmed saves without waiting for the outbound
// message store.
func (w *Worker) QueueOperationEvents(events []operations.Event) {
	if w.forwards() && slices.ContainsFunc(events, ends) {
		w.outcomes.queue(events[0].OperationID)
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
	w.wake()
	return nil
}

func (w *Worker) wake() {
	select {
	case w.saved <- struct{}{}:
	default:
	}
}

func (w *Worker) Run(ctx context.Context) error { return w.lifecycle.Run(ctx, w.run) }

func (w *Worker) Close(ctx context.Context) error { return w.lifecycle.Close(ctx) }

func (w *Worker) run(ctx context.Context) error {
	if !w.forwards() {
		<-ctx.Done()
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var observing sync.WaitGroup
	observing.Go(func() { w.outcomes.run(ctx) })
	err := w.forwardSaved(ctx)
	cancel()
	observing.Wait()
	return err
}

func (w *Worker) forwardSaved(ctx context.Context) error {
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
		case <-w.saved:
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
	// Shutting down before this is saved would only send the message again.
	saveCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer done()
	return w.store.MarkForwarded(saveCtx, message)
}

// announce logs once that messages of an agent type are only saved for now.
func (w *Worker) announce(agentType string) {
	if !w.announced[agentType] {
		w.announced[agentType] = true
		w.logger.Info("outbound messages wait for a consumer", "agent_type", agentType)
	}
}
