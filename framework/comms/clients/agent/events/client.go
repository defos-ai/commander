package events

import (
	"context"
	"errors"
	"fmt"

	"github.com/defos-ai/commander/framework/comms"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/id"
)

// Client uses a separate inbox so controller events can arrive during an action.
type Client struct {
	Bus comms.Bus
}

func (c Client) Publish(ctx context.Context, message messages.Message) error {
	if ctx == nil || c.Bus == nil {
		return errors.New("agent event client requires a context and bus")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := message.Validate(); err != nil {
		return err
	}
	if err := validatePublishedPayload(message); err != nil {
		return err
	}
	return c.Bus.Publish(ctx, messages.AgentEvents(message.AgentID), message)
}

// validatePublishedPayload decodes the typed payload for the message type.
func validatePublishedPayload(message messages.Message) error {
	switch message.Type {
	case ActionResultAccepted:
		if !id.Valid(message.CorrelationID) {
			return errors.New("result receipt requires a command UUID")
		}
		var receipt ResultReceipt
		if err := domain.Decode(message.Payload, &receipt); err != nil {
			return err
		}
	case SecretDelivered:
		payload, err := DecodeSecretDelivery(message)
		clear(payload.Value)
		if err != nil {
			return err
		}
	case SecretTransientResponded:
		payload, err := DecodeTransientSecretResponse(message)
		clear(payload.Value)
		if err != nil {
			return err
		}
	case DataShared:
		if _, err := DecodeSharedData(message); err != nil {
			return err
		}
	default:
		return validateExecutionReply(message)
	}
	return nil
}

// validateExecutionReply handles replies to a running action and rejects unknown types.
func validateExecutionReply(message messages.Message) error {
	switch message.Type {
	case CheckpointResponded:
		if _, err := DecodeCheckpointResponse(message); err != nil {
			return err
		}
	case OutboundResponded:
		if _, err := DecodeOutboundResponse(message); err != nil {
			return err
		}
	case QuestionResponded:
		if _, err := DecodeQuestionResponse(message); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported agent event type %q", message.Type)
	}
	return nil
}
