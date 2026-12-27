package events

import (
	"errors"

	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/id"
)

const (
	OutboundResponded        = messages.OutboundResponded
	OutboundUnavailable      = "unavailable"
	OutboundUnknownExecution = "unknown_execution"
	OutboundTaskEnded        = "task_ended"
	OutboundUndeclaredType   = "undeclared_type"
	OutboundTooLarge         = "too_large"
	OutboundInvalid          = "invalid_message"
)

// OutboundResponse confirms that the controller saved a message for forwarding,
// or says with a fixed code why it did not. It does not confirm that a system
// outside Commander received the message.
type OutboundResponse struct {
	CommandID string `json:"command_id"`
	Error     string `json:"error,omitempty"`
}

func (response OutboundResponse) Validate() error {
	if !id.Valid(response.CommandID) {
		return errors.New("outbound response requires a command UUID")
	}
	switch response.Error {
	case "", OutboundUnavailable, OutboundUnknownExecution, OutboundTaskEnded, OutboundUndeclaredType, OutboundTooLarge, OutboundInvalid:
		return nil
	default:
		return errors.New("invalid outbound error code")
	}
}

// NewOutboundResponse prepares a reply after the controller has saved the
// message or rejected it. Construction alone does not confirm durability.
func NewOutboundResponse(request messages.Message, response OutboundResponse) (messages.Message, error) {
	if err := request.Validate(); err != nil {
		return messages.Message{}, err
	}
	if request.Type != messages.OutboundRequested || request.CorrelationID != response.CommandID {
		return messages.Message{}, errors.New("outbound response must match its request command")
	}
	message, err := messages.NewMessage(OutboundResponded, request.AgentID, response)
	if err != nil {
		return messages.Message{}, err
	}
	message.CorrelationID = request.ID
	message.OperationID, message.TaskID = request.OperationID, request.TaskID
	if _, err := DecodeOutboundResponse(message); err != nil {
		return messages.Message{}, err
	}
	return message, nil
}

func DecodeOutboundResponse(message messages.Message) (OutboundResponse, error) {
	if err := message.Validate(); err != nil {
		return OutboundResponse{}, err
	}
	if message.Type != OutboundResponded || !id.Valid(message.CorrelationID) || !message.ExpiresAt.IsZero() {
		return OutboundResponse{}, errors.New("outbound response requires its request correlation and no expiry")
	}
	var response OutboundResponse
	if err := domain.Decode(message.Payload, &response); err != nil {
		return OutboundResponse{}, errors.New("invalid outbound response")
	}
	return response, nil
}
