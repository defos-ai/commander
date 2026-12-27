package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/defos-ai/commander/framework/agent/action"
	agentevents "github.com/defos-ai/commander/framework/comms/clients/agent/events"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
)

type outboundClientKey struct{}

type outboundClient = controllerRequests[agentevents.OutboundResponse]

// executionOutbound sends the messages of one running task.
type executionOutbound struct {
	client    *outboundClient
	lifetime  context.Context
	agent     *Agent
	call      ActionCall
	commandID string
}

func (r *executionOutbound) SendOutboundMessage(ctx context.Context, message action.OutboundMessage) error {
	if err := requestCanceled(ctx, r.lifetime, r.client.service); err != nil {
		return err
	}
	if !slices.Contains(r.agent.config.MessageTypes, message.Type) {
		return fmt.Errorf("%w: add %q to AgentConfig.MessageTypes", outbound.ErrUndeclaredType, message.Type)
	}
	ctx, cancel := r.client.requestContext(ctx, r.lifetime)
	defer cancel()
	request := controllerevents.OutboundRequest{CommandID: r.commandID, Type: message.Type,
		ObservedAt: message.ObservedAt.UTC(), Data: message.Data}
	// Check the content before storing files, and the whole message with them.
	if err := r.validate(request); err != nil {
		return err
	}
	if len(message.Files) != 0 {
		artifact, err := r.storeFiles(ctx, message)
		if err != nil {
			return err
		}
		request.Artifact = &artifact
		if err := r.validate(request); err != nil {
			return err
		}
	}
	envelope, err := controllerevents.NewOutboundRequest(r.agent.ID(), r.call.OperationID, r.call.TaskID, request)
	if err != nil {
		return err
	}
	response, err := r.client.send(ctx, r.lifetime, envelope, func(response agentevents.OutboundResponse) bool {
		return response.CommandID == r.commandID
	})
	if err != nil {
		return err
	}
	return outboundError(response.Error)
}

// validate applies the checks of the controller to the message it would build.
func (r *executionOutbound) validate(request controllerevents.OutboundRequest) error {
	envelope := messages.Message{ID: id.MessageID(), AgentID: r.agent.ID(), OperationID: r.call.OperationID, TaskID: r.call.TaskID}
	return request.Message(envelope, string(r.agent.config.Type)).Validate()
}

func (r *executionOutbound) storeFiles(ctx context.Context, message action.OutboundMessage) (artifacts.Artifact, error) {
	names := make(map[string]bool, len(message.Files))
	for _, file := range message.Files {
		if names[file.Name] {
			return artifacts.Artifact{}, errors.New("outbound message files require unique names")
		}
		names[file.Name] = true
	}
	owner := artifacts.Owner{AgentID: r.agent.ID(), ActionName: r.call.ActionName, CommandID: r.commandID}
	artifact, err := r.agent.publishArtifact(ctx, action.Artifact{Name: message.Type, Files: message.Files}, owner)
	if err != nil {
		return artifacts.Artifact{}, fmt.Errorf("%w: store outbound message files: %w", errArtifactPersistence, err)
	}
	return artifact, nil
}

func outboundError(code string) error {
	switch code {
	case "":
		return nil
	case agentevents.OutboundUnavailable:
		return action.ErrOutboundUnavailable
	case agentevents.OutboundUnknownExecution:
		return executions.ErrUnknownExecution
	case agentevents.OutboundTaskEnded:
		return outbound.ErrTaskEnded
	case agentevents.OutboundUndeclaredType:
		return outbound.ErrUndeclaredType
	case agentevents.OutboundTooLarge:
		return outbound.ErrTooLarge
	default:
		return action.ErrOutboundRejected
	}
}

var _ action.OutboundProvider = (*executionOutbound)(nil)
