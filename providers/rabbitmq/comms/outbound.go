package comms

import (
	"context"
	"errors"
	"fmt"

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
	if ctx == nil {
		return errors.New("RabbitMQ publication requires a context")
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	publisher, err := b.outboundPublisher(ctx)
	if err != nil {
		return b.outboundError(err)
	}
	return b.outboundError(publisher.publish(ctx, OutboundExchange, messages.Outbound(message.AgentType), amqp.Publishing{
		ContentType: "application/json", DeliveryMode: amqp.Persistent, Body: data,
		MessageId: message.ID, Type: message.Type, Timestamp: message.ObservedAt,
	}))
}

// outboundPublisher connects for the first message and again after a loss. It is
// separate from the bus's publisher, so that consumers outside Commander can't
// delay or end commands, and agents need no permission for the exchange.
func (b *RabbitMQBus) outboundPublisher(ctx context.Context) (*publisher, error) {
	b.outboundMu.Lock()
	defer b.outboundMu.Unlock()
	if b.ctx.Err() != nil {
		return nil, comms.ErrClosed
	}
	if b.outbound != nil {
		if !b.outbound.isClosed() {
			return b.outbound, nil
		}
		_ = b.outbound.connection.close()
		b.outbound = nil
	}
	setup, cancel := context.WithCancel(ctx)
	defer cancel()
	stopBus := context.AfterFunc(b.ctx, cancel)
	defer stopBus()
	publisher, err := openPublisher(setup, b.ctx, b.address, func(channel *amqp.Channel) error {
		return channel.ExchangeDeclare(OutboundExchange, "topic", true, false, false, false, nil)
	})
	if err != nil {
		return nil, fmt.Errorf("open outbound connection: %w", err)
	}
	b.outbound = publisher
	return publisher, nil
}

// outboundError keeps comms.ErrClosed for the end of the bus: its owner stops
// then, while a lost outbound connection opens again with the next message.
func (b *RabbitMQBus) outboundError(err error) error {
	switch {
	case err == nil:
		return nil
	case b.ctx.Err() != nil:
		return comms.ErrClosed
	case errors.Is(err, ErrUnroutable):
		return comms.ErrNoConsumer
	case errors.Is(err, comms.ErrClosed):
		return fmt.Errorf("outbound connection lost: %s", err.Error())
	default:
		return err
	}
}

// closeOutbound runs after the bus ended, which also ends an opening connection.
func (b *RabbitMQBus) closeOutbound() error {
	b.outboundMu.Lock()
	defer b.outboundMu.Unlock()
	if b.outbound == nil {
		return nil
	}
	return b.outbound.connection.close()
}
