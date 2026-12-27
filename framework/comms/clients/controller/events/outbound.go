package events

import (
	"errors"
	"time"

	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
)

const OutboundRequested = messages.OutboundRequested

// maxOutboundRequestSize leaves room for the encoding of data at its limit. The
// controller checks the limit of the message itself.
const maxOutboundRequestSize = 2 * outbound.MaxMessageSize

// OutboundRequest reports one outbound message of a running execution. The
// request's envelope ID becomes the message ID, so repeating the request cannot
// create another message. Artifact holds the message's uploaded files.
type OutboundRequest struct {
	CommandID  string    `json:"command_id"`
	Type       string    `json:"type"`
	ObservedAt time.Time `json:"observed_at"`
	// Data travels as bytes: JSON inside a bus message gets its HTML characters
	// escaped, and could grow above the limit after the agent checked it.
	Data     []byte              `json:"data"`
	Artifact *artifacts.Artifact `json:"artifact,omitempty"`
}

func (request OutboundRequest) Validate() error {
	if !id.Valid(request.CommandID) {
		return errors.New("outbound request requires a command UUID")
	}
	if request.Artifact == nil {
		return nil
	}
	if len(request.Artifact.Files) == 0 {
		return errors.New("outbound request artifact requires files")
	}
	return request.Artifact.Validate()
}

// Message places the request in the envelope of the agent that made it.
func (request OutboundRequest) Message(envelope messages.Message, agentType string) outbound.Message {
	message := outbound.Message{ID: envelope.ID, Type: request.Type, AgentType: agentType, AgentID: envelope.AgentID,
		OperationID: envelope.OperationID, TaskID: envelope.TaskID, ObservedAt: request.ObservedAt, Data: request.Data}
	if request.Artifact != nil {
		message.Files = outbound.Files(*request.Artifact)
	}
	return message
}

func NewOutboundRequest(agentID, operationID, taskID string, request OutboundRequest) (messages.Message, error) {
	message, err := messages.NewMessage(OutboundRequested, agentID, request)
	if err != nil {
		return messages.Message{}, err
	}
	message.CorrelationID = request.CommandID
	message.OperationID, message.TaskID = operationID, taskID
	if _, err := DecodeOutboundRequest(message); err != nil {
		return messages.Message{}, err
	}
	return message, nil
}

// DecodeOutboundRequest validates wire shape only. The controller must match the
// agent and work against its saved command and check the message itself.
func DecodeOutboundRequest(message messages.Message) (OutboundRequest, error) {
	if len(message.Payload) > maxOutboundRequestSize {
		return OutboundRequest{}, errors.New("outbound request exceeds its size limit")
	}
	if err := message.Validate(); err != nil {
		return OutboundRequest{}, err
	}
	if message.Type != OutboundRequested || !id.Valid(message.CorrelationID) || message.TaskID == "" || !message.ExpiresAt.IsZero() {
		return OutboundRequest{}, errors.New("outbound request requires its command correlation, a task and no expiry")
	}
	var request OutboundRequest
	if err := domain.Decode(message.Payload, &request); err != nil {
		return OutboundRequest{}, errors.New("invalid outbound request")
	}
	if request.CommandID != message.CorrelationID {
		return OutboundRequest{}, errors.New("outbound request must match its command correlation")
	}
	return request, nil
}
