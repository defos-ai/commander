package rabbitmq_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/defos-ai/commander/framework/comms"
	rabbitcomms "github.com/defos-ai/commander/providers/rabbitmq/comms"
	"github.com/defos-ai/commander/providers/rabbitmq/tests/fakes"
	"github.com/defos-ai/commander/providers/rabbitmq/tests/fixtures"
)

func TestCanceledPublicationLeavesTheBusUsable(t *testing.T) {
	broker := fakes.NewBroker(t)
	bus := fixtures.OpenBus(t, broker.URL())
	broker.Hold(rabbitcomms.Exchange)
	ctx, cancel := context.WithCancel(t.Context())
	canceled := publishCommand(t, ctx, bus)
	broker.AwaitPublication(t, rabbitcomms.Exchange)

	cancel()

	if err := await(t, canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled publication: %v", err)
	}
	// The broker can still return the abandoned message, so the next one waits.
	short, done := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer done()
	if err := await(t, publishCommand(t, short, bus)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("publication before the abandoned one was settled: %v", err)
	}
	broker.Settle(rabbitcomms.Exchange, true)
	if err := await(t, publishCommand(t, t.Context(), bus)); err != nil {
		t.Fatalf("publication after a canceled one: %v", err)
	}
}

func TestRefusedOutboundMessagesLeaveCommandsWorking(t *testing.T) {
	for name, refusal := range map[string]struct {
		method uint32
		code   uint16
	}{
		"no right to declare": {fakes.DeclareExchange, 403},
		"no right to write":   {fakes.PublishMessage, 403},
		"deleted exchange":    {fakes.PublishMessage, 404},
	} {
		t.Run(name, func(t *testing.T) {
			broker := fakes.NewBroker(t)
			bus := fixtures.OpenBus(t, broker.URL())
			if err := await(t, publishCommand(t, t.Context(), bus)); err != nil {
				t.Fatal(err)
			}
			if opened := broker.Opened(); opened != 1 {
				t.Fatalf("a bus without outbound messages opened %d connections", opened)
			}
			broker.Refuse(refusal.method, rabbitcomms.OutboundExchange, refusal.code)

			err := bus.PublishOutbound(t.Context(), fixtures.OutboundMessage())

			if err == nil || errors.Is(err, comms.ErrClosed) {
				t.Fatalf("a refused outbound message must be retryable: %v", err)
			}
			if code := fmt.Sprint(refusal.code); errors.Is(err, rabbitcomms.ErrPublishRejected) || !strings.Contains(err.Error(), code) {
				t.Fatalf("the error doesn't name the broker's reason %s: %v", code, err)
			}
			if err := await(t, publishCommand(t, t.Context(), bus)); err != nil {
				t.Fatalf("command after a refused outbound message: %v", err)
			}
			broker.Refuse(refusal.method, rabbitcomms.OutboundExchange, 0)
			if err := bus.PublishOutbound(t.Context(), fixtures.OutboundMessage()); err != nil {
				t.Fatalf("outbound message after the refusal ended: %v", err)
			}
		})
	}
}

// An agent ends on ErrClosed only, so a lost command connection must say so.
func TestRefusedCommandClosesTheBus(t *testing.T) {
	broker := fakes.NewBroker(t)
	bus := fixtures.OpenBus(t, broker.URL())
	broker.Refuse(fakes.PublishMessage, rabbitcomms.Exchange, 403)

	if err := await(t, publishCommand(t, t.Context(), bus)); !errors.Is(err, comms.ErrClosed) {
		t.Fatalf("refused command: %v", err)
	}
}

// The wait is the bus's own limit for a confirmation, 30 seconds.
func TestUnconfirmedOutboundMessageDelaysNoCommandAndReconnects(t *testing.T) {
	t.Parallel()
	broker := fakes.NewBroker(t)
	bus := fixtures.OpenBus(t, broker.URL())
	broker.Hold(rabbitcomms.OutboundExchange)
	unconfirmed := make(chan error, 1)
	go func() { unconfirmed <- bus.PublishOutbound(t.Context(), fixtures.OutboundMessage()) }()
	broker.AwaitPublication(t, rabbitcomms.OutboundExchange)

	if err := await(t, publishCommand(t, t.Context(), bus)); err != nil {
		t.Fatalf("command during an unconfirmed outbound message: %v", err)
	}
	select {
	case err := <-unconfirmed:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("unconfirmed outbound message: %v", err)
		}
	case <-time.After(35 * time.Second):
		t.Fatal("an outbound message waited for its confirmation without a limit")
	}

	broker.AwaitClosed(t, 1)
	broker.Settle(rabbitcomms.OutboundExchange, false)
	if err := bus.PublishOutbound(t.Context(), fixtures.OutboundMessage()); err != nil {
		t.Fatalf("outbound message after a lost connection: %v", err)
	}
	if err := await(t, publishCommand(t, t.Context(), bus)); err != nil {
		t.Fatalf("command after a lost outbound connection: %v", err)
	}
}

func TestBusCloseReleasesUnconfirmedPublications(t *testing.T) {
	broker := fakes.NewBroker(t)
	bus := fixtures.OpenBus(t, broker.URL())
	broker.Hold(rabbitcomms.Exchange)
	broker.Hold(rabbitcomms.OutboundExchange)
	command, message := publishCommand(t, t.Context(), bus), make(chan error, 1)
	broker.AwaitPublication(t, rabbitcomms.Exchange)
	go func() { message <- bus.PublishOutbound(t.Context(), fixtures.OutboundMessage()) }()
	broker.AwaitPublication(t, rabbitcomms.OutboundExchange)

	if err := bus.Close(); err != nil {
		t.Fatal(err)
	}

	for _, publication := range []<-chan error{command, message} {
		if err := await(t, publication); !errors.Is(err, comms.ErrClosed) {
			t.Fatalf("publication of a closed bus: %v", err)
		}
	}
	broker.AwaitClosed(t, 2)
	if err := bus.PublishOutbound(t.Context(), fixtures.OutboundMessage()); !errors.Is(err, comms.ErrClosed) {
		t.Fatalf("outbound message after close: %v", err)
	}
	if opened := broker.Opened(); opened != 2 {
		t.Fatalf("a closed bus connected again: %d connections", opened)
	}
}

func publishCommand(t *testing.T, ctx context.Context, bus comms.Bus) <-chan error {
	t.Helper()
	message, result := fixtures.Message(t), make(chan error, 1)
	go func() { result <- bus.Publish(ctx, "provider-test", message) }()
	return result
}

func await(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("publication did not return")
		return nil
	}
}
