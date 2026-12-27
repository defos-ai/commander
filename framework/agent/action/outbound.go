package action

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/defos-ai/commander/framework/domain/artifacts"
)

var (
	// ErrOutboundUnavailable means that this execution has no task of an
	// operation, or that its controller does not accept outbound messages.
	// Agents that also work without them can treat it as nothing to report to.
	ErrOutboundUnavailable = errors.New("outbound messages require a running task and a controller that accepts them")
	ErrOutboundRejected    = errors.New("outbound message was rejected")
)

// OutboundMessage is one typed fact for systems outside Commander, such as a
// service that was observed. The agent declares Type in AgentConfig.MessageTypes.
type OutboundMessage struct {
	Type string
	// ObservedAt is when the agent saw what Data describes.
	ObservedAt time.Time
	// Data is a JSON object. Its message must not exceed outbound.MaxMessageSize.
	Data json.RawMessage
	// Files holds content too large for Data. Names must be unique. The agent
	// stores them in one artifact before it sends the message.
	Files []artifacts.FileSource
}

// OutboundProvider is scoped to one execution by the agent runtime. It never
// accepts caller-supplied message, agent, operation or task identities.
type OutboundProvider interface {
	SendOutboundMessage(context.Context, OutboundMessage) error
}

type outboundContextKey struct{}
type outboundContext struct{ provider OutboundProvider }

// WithOutbound injects an execution-scoped provider. Agent.Serve supplies it for
// tasks; nil removes any inherited provider.
func WithOutbound(ctx context.Context, provider OutboundProvider) context.Context {
	return context.WithValue(ctx, outboundContextKey{}, outboundContext{provider})
}

// SendOutboundMessage reports one fact while the action still runs. It returns once the
// controller has saved the message, which is then forwarded at least once. An
// error or cancellation may leave the outcome unknown; sending again creates
// another message. Messages must not contain secrets.
func SendOutboundMessage(ctx context.Context, message OutboundMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	scoped, _ := ctx.Value(outboundContextKey{}).(outboundContext)
	if scoped.provider == nil {
		return ErrOutboundUnavailable
	}
	message.Data, message.Files = bytes.Clone(message.Data), slices.Clone(message.Files)
	if err := scoped.provider.SendOutboundMessage(ctx, message); err != nil {
		return err
	}
	return ctx.Err()
}
