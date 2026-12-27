package controller_test

import (
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/defos-ai/commander/framework/comms"
	fakes "github.com/defos-ai/commander/framework/tests/fakes/controller"
	fixtures "github.com/defos-ai/commander/framework/tests/fixtures/controller"
)

func TestOutboundMessagesReachAConsumerThatArrivesLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		receivers := fakes.NewOutboundReceivers()
		receivers.Answer("recon-agent", comms.ErrNoConsumer)
		worker := fixtures.StartOutboundWorker(t, receivers)
		first, second := fixtures.OutboundMessage("recon-agent"), fixtures.OutboundMessage("recon-agent")

		if err := errors.Join(worker.Accept(t.Context(), first), worker.Accept(t.Context(), second)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Second)
		if err := worker.Accept(t.Context(), fixtures.OutboundMessage("validation-agent")); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if attempts := receivers.Attempts("recon-agent"); attempts != 1 {
			t.Fatalf("the bus was asked %d times about an agent type without a consumer", attempts)
		}
		receivers.Answer("recon-agent", nil)
		time.Sleep(11 * time.Second)

		if received := receivers.Received(); !slices.Equal(received[1:], []string{first.ID, second.ID}) {
			t.Fatalf("the consumer did not get what waited for it: %v", received)
		}
	})
}

func TestOutboundMessageThatFailsHoldsBackItsAgentTypeOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		receivers := fakes.NewOutboundReceivers()
		receivers.Answer("recon-agent", errors.New("queue is full"))
		worker := fixtures.StartOutboundWorker(t, receivers)
		failing, other := fixtures.OutboundMessage("recon-agent"), fixtures.OutboundMessage("validation-agent")

		if err := errors.Join(worker.Accept(t.Context(), failing), worker.Accept(t.Context(), other)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if received := receivers.Received(); !slices.Equal(received, []string{other.ID}) {
			t.Fatalf("a failing message held back another agent type: %v", received)
		}
		receivers.Answer("recon-agent", nil)
		time.Sleep(6 * time.Second)

		if received := receivers.Received(); !slices.Equal(received, []string{other.ID, failing.ID}) {
			t.Fatalf("the failed message was not tried again: %v", received)
		}
	})
}

func TestOutboundRetriesWhileAnotherTypeHasABacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		receivers := fakes.NewOutboundReceivers()
		receivers.Answer("recon-agent", comms.ErrNoConsumer)
		worker := fixtures.StartOutboundWorker(t, fakes.SlowOutboundReceiver{OutboundReceivers: receivers})
		waiting := fixtures.OutboundMessage("recon-agent")
		if err := worker.Accept(t.Context(), waiting); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		for range 120 {
			if err := worker.Accept(t.Context(), fixtures.OutboundMessage("alpha-agent")); err != nil {
				t.Fatal(err)
			}
		}

		time.Sleep(20 * time.Second)
		receivers.Answer("recon-agent", nil)
		time.Sleep(12 * time.Second)
		synctest.Wait()

		if !slices.Contains(receivers.Received(), waiting.ID) {
			t.Fatal("retry waited for the other type's backlog")
		}
		if len(receivers.Received()) >= 121 {
			t.Fatal("backlog finished before the retry was checked")
		}
	})
}
