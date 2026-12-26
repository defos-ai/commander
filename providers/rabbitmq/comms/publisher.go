package comms

import (
	"context"
	"errors"
	"fmt"

	"github.com/defos-ai/commander/framework/comms"
	amqp "github.com/rabbitmq/amqp091-go"
)

// publisher sends one mandatory message at a time on its own connection, so that
// returns and confirmations belong to the message that waits for them.
type publisher struct {
	lifetime   context.Context // of the bus
	connection *connection
	channel    *amqp.Channel
	returns    <-chan amqp.Return
	closes     <-chan *amqp.Error
	gate       chan struct{} // held until the broker settles the publication
}

// openPublisher declares what the publisher needs on its confirm-mode channel.
// The end of the lifetime releases callers; the bus closes the connection.
func openPublisher(setup, lifetime context.Context, address string, declare func(*amqp.Channel) error) (*publisher, error) {
	conn, err := connect(setup, address)
	if err != nil {
		return nil, err
	}
	stop := abortOnCancel(setup, conn.socket)
	defer stop()
	channel, err := conn.Channel()
	if err == nil {
		err = declare(channel)
	}
	if err == nil {
		err = channel.Confirm(false)
	}
	if err == nil {
		err = setup.Err()
	}
	if err != nil {
		_ = conn.close()
		return nil, transportError(setup, "initialize", err)
	}
	return &publisher{lifetime: lifetime, connection: conn, channel: channel, gate: make(chan struct{}, 1),
		returns: channel.NotifyReturn(make(chan amqp.Return, 1)), closes: channel.NotifyClose(make(chan *amqp.Error, 1))}, nil
}

// publish returns when its caller ends. The publication then keeps the gate until
// it is settled, so the next one can't take its return or confirmation.
func (p *publisher) publish(ctx context.Context, exchange, key string, message amqp.Publishing) error {
	if ctx == nil {
		return errors.New("RabbitMQ publication requires a context")
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	select {
	case p.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-p.lifetime.Done():
		return comms.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		<-p.gate
		return err
	}
	settled := make(chan error, 1)
	go func() {
		defer func() { <-p.gate }()
		settled <- p.send(exchange, key, message)
	}()
	select {
	case err := <-settled:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-p.lifetime.Done():
		return comms.ErrClosed
	}
}

// send runs under its own deadline, never its caller's: only a broker that settles
// nothing for that long costs the connection.
func (p *publisher) send(exchange, key string, message amqp.Publishing) error {
	if p.lifetime.Err() != nil || p.isClosed() {
		return p.closedError()
	}
	ctx, cancel := context.WithTimeout(context.Background(), operationTimeout)
	defer cancel()
	stop := abortOnCancel(ctx, p.connection.socket)
	defer stop()
	confirmation, err := p.channel.PublishWithDeferredConfirm(exchange, key, true, false, message)
	if err != nil {
		return transportError(ctx, "publish", err)
	}
	// Closing the connection, also at the deadline, resolves it as not confirmed.
	confirmed := confirmation.Wait()
	// RabbitMQ sends basic.return before its confirmation. amqp091-go places
	// the return in this buffered channel before resolving the confirmation.
	select {
	case _, open := <-p.returns:
		if open {
			return ErrUnroutable
		}
	default:
	}
	switch {
	case confirmed:
		return nil
	case p.isClosed():
		return p.closedError()
	default:
		return ErrPublishRejected
	}
}

func (p *publisher) isClosed() bool { return p.connection.IsClosed() || p.channel.IsClosed() }

// closedError includes the broker's reason when it hasn't been reported yet.
func (p *publisher) closedError() error {
	select {
	case reason := <-p.closes:
		if reason != nil {
			return &connectionError{operation: "publish", code: reason.Code, cause: comms.ErrClosed}
		}
	default:
	}
	return fmt.Errorf("RabbitMQ publish: %w", comms.ErrClosed)
}
