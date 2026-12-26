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

// forwardSaved keeps retry deadlines across arrivals and checks them between
// publications, including while another agent type has a continuous backlog.
func (w *Worker) forwardSaved(ctx context.Context) error {
	deferred := make(map[string]retryMessage)
	for ctx.Err() == nil {
		excluded, delay, due := retrySchedule(deferred, time.Now())
		if due != nil {
			delete(deferred, due.AgentType)
			if err := w.forwardMessage(ctx, *due, deferred); err != nil {
				return err
			}
			continue
		}
		page, err := w.store.Pending(ctx, excluded, 1)
		if err != nil {
			w.logger.Warn("read outbound messages", "error", err.Error())
			delay = failureInterval
		} else if len(page) != 0 {
			if err := w.forwardMessage(ctx, page[0], deferred); err != nil {
				return err
			}
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
		case <-w.saved:
		case <-timer.C:
		}
		timer.Stop()
	}
	return nil
}

type retryMessage struct {
	message outbound.Message
	at      time.Time
}

// retrySchedule chooses the oldest due message independently of storage ordering.
func retrySchedule(deferred map[string]retryMessage, now time.Time) ([]string, time.Duration, *outbound.Message) {
	var excluded []string
	var due *outbound.Message
	var earliest time.Time
	delay := noConsumerInterval
	for agentType, retry := range deferred {
		excluded = append(excluded, agentType)
		if !retry.at.After(now) {
			if due == nil || retry.at.Before(earliest) {
				message := retry.message
				due, earliest = &message, retry.at
			}
		} else {
			delay = min(delay, retry.at.Sub(now))
		}
	}
	return excluded, delay, due
}

func (w *Worker) forwardMessage(ctx context.Context, message outbound.Message, deferred map[string]retryMessage) error {
	err := w.publish(ctx, message)
	switch {
	case errors.Is(err, comms.ErrClosed) && ctx.Err() == nil:
		return fmt.Errorf("forward outbound messages: %w", err)
	case errors.Is(err, comms.ErrNoConsumer):
		deferred[message.AgentType] = retryMessage{message: message.Clone(), at: time.Now().Add(noConsumerInterval)}
		w.announce(message.AgentType)
	case err != nil && ctx.Err() == nil:
		deferred[message.AgentType] = retryMessage{message: message.Clone(), at: time.Now().Add(failureInterval)}
		w.logger.Warn("outbound message waits for another try", "message_id", message.ID, "error", err.Error())
	}
	return nil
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
