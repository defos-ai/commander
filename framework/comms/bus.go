package comms

import (
	"context"
	"errors"

	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain/outbound"
)

var (
	ErrClosed           = errors.New("message bus or subscription is closed")
	ErrDeliverySettled  = errors.New("delivery already settled with a different outcome")
	ErrInboxInUse       = errors.New("inbox already has an active consumer")
	ErrUnsupportedInbox = errors.New("inbox mode is not supported by this provider")
	ErrNoConsumer       = errors.New("no consumer outside Commander receives this topic")
)

// Delivery identifies one received copy independently of Message.ID. Ack confirms
// processing; Reject records failed processing. Repeating a successful settlement
// is harmless; attempting the opposite returns ErrDeliverySettled. Failed
// settlement may be retried. Retention and redelivery belong to the provider.
type Delivery interface {
	Message() messages.Message
	Ack(context.Context) error
	Reject(context.Context) error
}

// Subscription receives from an inbox. Next's context cancels one receive without
// invalidating earlier deliveries. Close ends consumption without acknowledging
// outstanding work or deleting a durable inbox.
type Subscription interface {
	Next(context.Context) (Delivery, error)
	Close() error
}

// Bus publishes to declared inboxes bound to an exact topic. Different inbox
// names receive independent copies. Subscribe declares an inbox and attaches a
// consumer; its context applies to creation only. Providers must reject modes
// they cannot implement with ErrUnsupportedInbox, never downgrade them.
type Bus interface {
	Publish(context.Context, string, messages.Message) error
	Subscribe(context.Context, Inbox) (Subscription, error)
	Close() error
}

// OutboundPublisher hands messages to consumers outside Commander, on the topic
// of their agent type. Success means the bus will keep the message for at least
// one consumer. ErrNoConsumer means that nobody receives the topic yet: the
// caller keeps the message. ErrClosed means that the bus was closed. Any other
// error leaves the outcome unknown, and repeating the message is safe. A bus
// without such consumers doesn't implement it.
type OutboundPublisher interface {
	PublishOutbound(context.Context, outbound.Message) error
}
