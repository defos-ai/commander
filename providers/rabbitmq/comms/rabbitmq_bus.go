package comms

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/defos-ai/commander/framework/comms"
	"github.com/defos-ai/commander/framework/comms/messages"
	amqp "github.com/rabbitmq/amqp091-go"
)

var (
	ErrUnroutable      = errors.New("RabbitMQ message has no destination inbox")
	ErrPublishRejected = errors.New("RabbitMQ rejected publication")
)

type Options struct {
	Prefetch int
}

type RabbitMQBus struct {
	address   string
	prefetch  int
	publisher *publisher
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	subs      map[*subscription]struct{}
	closeOnce sync.Once
	closeErr  error

	outboundMu sync.Mutex
	outbound   *publisher // nil until the first outbound message
}

var _ comms.Bus = (*RabbitMQBus)(nil)

func NewRabbitMQBus(ctx context.Context, address string, options Options) (*RabbitMQBus, error) {
	if ctx == nil {
		return nil, errors.New("RabbitMQ bus requires a context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if options.Prefetch < 0 || options.Prefetch > 65535 {
		return nil, errors.New("RabbitMQ prefetch must be between 0 and 65535")
	}
	if options.Prefetch == 0 {
		options.Prefetch = 16
	}
	if err := validateAddress(address); err != nil {
		return nil, err
	}
	setup, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	lifetime, close := context.WithCancel(context.Background())
	publisher, err := openPublisher(setup, lifetime, address, declareTopology)
	if err != nil {
		close()
		return nil, err
	}
	return &RabbitMQBus{address: address, prefetch: options.Prefetch, publisher: publisher,
		ctx: lifetime, cancel: close, subs: make(map[*subscription]struct{})}, nil
}

func validateAddress(address string) error {
	uri, err := url.Parse(address)
	if err != nil || uri.Hostname() == "" || (uri.Scheme != "amqp" && uri.Scheme != "amqps") {
		return errors.New("RabbitMQ URL must use amqp:// or amqps:// with a hostname")
	}
	if _, err := amqp.ParseURI(address); err != nil {
		return errors.New("invalid RabbitMQ URL")
	}
	return nil
}

func (b *RabbitMQBus) Publish(ctx context.Context, topic string, message messages.Message) error {
	if err := validateTopic(topic); err != nil {
		return err
	}
	if err := message.Validate(); err != nil {
		return err
	}
	if len(message.Type) > 255 {
		return errors.New("RabbitMQ message type must be at most 255 bytes")
	}
	if !utf8.Valid(message.Payload) || !utf8.ValidString(string(message.Type)) {
		return errors.New("message text must be UTF-8")
	}
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return b.publisher.publish(ctx, Exchange, topic, amqp.Publishing{
		ContentType: "application/json", DeliveryMode: amqp.Persistent, Body: data,
		MessageId: message.ID, CorrelationId: message.CorrelationID, Type: string(message.Type), Timestamp: message.CreatedAt,
	})
}

func (b *RabbitMQBus) Close() error {
	b.closeOnce.Do(func() {
		b.cancel()
		b.mu.Lock()
		subs := make([]*subscription, 0, len(b.subs))
		for sub := range b.subs {
			subs = append(subs, sub)
		}
		b.mu.Unlock()
		for _, sub := range subs {
			b.closeErr = errors.Join(b.closeErr, sub.Close())
		}
		// A silent broker delays each of them, so they close together.
		outbound := make(chan error, 1)
		go func() { outbound <- b.closeOutbound() }()
		b.closeErr = errors.Join(b.closeErr, b.publisher.connection.close(), <-outbound)
	})
	return b.closeErr
}

func validateTopic(topic string) error {
	if topic == "" || strings.TrimSpace(topic) != topic || !utf8.ValidString(topic) || len(topic) > 255 {
		return errors.New("RabbitMQ topic must be nonblank UTF-8, at most 255 bytes, without surrounding whitespace")
	}
	return nil
}
