package rabbitmq_test

import (
	"errors"
	"testing"

	"github.com/defos-ai/commander/framework/comms"
	rabbitcomms "github.com/defos-ai/commander/providers/rabbitmq/comms"
	"github.com/defos-ai/commander/providers/rabbitmq/tests/fixtures"
	amqp "github.com/rabbitmq/amqp091-go"
)

func TestRabbitMQOutboundMessagesReachTheQueuesOfTheirAgentType(t *testing.T) {
	f := fixtures.NewBroker(t)
	bus := f.Bus(1)
	message := fixtures.OutboundMessage()

	// A message without a queue is not lost: its sender learns that it is still theirs.
	if err := bus.PublishOutbound(f.Context(), message); !errors.Is(err, comms.ErrNoConsumer) {
		t.Fatalf("a message that nobody receives was accepted: %v", err)
	}
	topic := "commander.outbound." + message.AgentType
	queue := f.OutboundQueue(topic)
	other := f.OutboundQueue("commander.outbound.other-agent")
	if err := bus.PublishOutbound(f.Context(), message); err != nil {
		t.Fatal(err)
	}

	delivery, found, err := f.Channel().Get(queue, true)
	if err != nil || !found {
		t.Fatalf("the queue of the agent type got nothing: %v", err)
	}
	want, err := message.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if string(delivery.Body) != string(want) || delivery.DeliveryMode != amqp.Persistent || delivery.ContentType != "application/json" ||
		delivery.MessageId != message.ID || delivery.Type != message.Type || delivery.RoutingKey != topic {
		t.Fatalf("the message changed on its way: %s %+v", delivery.Body, delivery)
	}
	if _, found, err := f.Channel().Get(other, true); err != nil || found {
		t.Fatalf("the queue of another agent type got the message: %v", err)
	}
}

func TestRabbitMQOutboundExchangeSurvivesItsPublisher(t *testing.T) {
	f := fixtures.NewBroker(t)
	bus := f.Bus(1)
	message := fixtures.OutboundMessage()
	if err := bus.PublishOutbound(f.Context(), message); !errors.Is(err, comms.ErrNoConsumer) {
		t.Fatal(err)
	}
	if err := bus.Close(); err != nil {
		t.Fatal(err)
	}

	queue := f.OutboundQueue("commander.outbound.*")
	if err := f.Bus(1).PublishOutbound(f.Context(), message); err != nil {
		t.Fatal(err)
	}

	if _, found, err := f.Channel().Get(queue, true); err != nil || !found {
		t.Fatalf("a consumer of every agent type got nothing: %v", err)
	}
	if err := f.Channel().ExchangeDeclarePassive(rabbitcomms.OutboundExchange, "topic", true, false, false, false, nil); err != nil {
		t.Fatalf("the exchange is not a durable topic exchange: %v", err)
	}
}
