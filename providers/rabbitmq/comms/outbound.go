package comms

import (
	"context"
	"errors"

	"github.com/defos-ai/commander/framework/comms"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain/outbound"
	amqp "github.com/rabbitmq/amqp091-go"
)

// OutboundExchange carries agents' messages to consumers outside Commander. They
// bind their own durable queues to it by topic. Commander has no queue here.
const OutboundExchange = "commander.outbound"

var _ comms.OutboundPublisher = (*RabbitMQBus)(nil)

func (b *RabbitMQBus) PublishOutbound(ctx context.Context, message outbound.Message) error {
	if err := message.Validate(); err != nil {
		return err
	}
	data, err := message.Encode()
	if err != nil {
		return err
	}
	if err := b.declareOutboundExchange(ctx); err != nil {
		return err
	}
	err = b.publish(ctx, OutboundExchange, messages.Outbound(message.AgentType), amqp.Publishing{
		ContentType: "application/json", DeliveryMode: amqp.Persistent, Body: data,
		MessageId: message.ID, Type: message.Type, Timestamp: message.ObservedAt,
	})
	if errors.Is(err, ErrUnroutable) {
		return comms.ErrNoConsumer
	}
	return err
}

// declareOutboundExchange runs before the first message only, so that agents,
// which share this bus implementation, need no permission for the exchange. Its
// own channel keeps a refused declaration from closing the publisher's.
func (b *RabbitMQBus) declareOutboundExchange(ctx context.Context) error {
	if ctx == nil {
		return errors.New("RabbitMQ publication requires a context")
	}
	b.outboundMu.Lock()
	defer b.outboundMu.Unlock()
	if b.outboundDeclared {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	stop := abortOnCancel(ctx, b.publisher.socket)
	defer stop()
	channel, err := b.publisher.Channel()
	if err != nil {
		return transportError(ctx, "open outbound channel", err)
	}
	if err := channel.ExchangeDeclare(OutboundExchange, "topic", true, false, false, false, nil); err != nil {
		return transportError(ctx, "declare outbound exchange", err)
	}
	b.outboundDeclared = true
	return transportError(ctx, "close outbound channel", channel.Close())
}
