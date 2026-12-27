package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"

	"github.com/defos-ai/commander/framework/agent/action"
	agentevents "github.com/defos-ai/commander/framework/comms/clients/agent/events"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/domain/executions"
)

type checkpointClientKey struct{}

type checkpointClient = controllerRequests[agentevents.CheckpointResponse]

type executionCheckpoints struct {
	client      *checkpointClient
	lifetime    context.Context
	commandID   string
	operationID string
	taskID      string
}

func (r *executionCheckpoints) LoadCheckpoint(ctx context.Context, name string) (json.RawMessage, bool, error) {
	reply, err := r.request(ctx, name, controllerevents.CheckpointLoad, nil)
	if err != nil {
		return nil, false, err
	}
	if reply.Error == agentevents.CheckpointNotFound {
		return nil, false, nil
	}
	if err := checkpointError(reply.Error); err != nil {
		return nil, false, err
	}
	return bytes.Clone(reply.Data), true, nil
}

func (r *executionCheckpoints) SaveCheckpoint(ctx context.Context, name string, data json.RawMessage) error {
	reply, err := r.request(ctx, name, controllerevents.CheckpointSave, data)
	if err != nil {
		return err
	}
	return checkpointError(reply.Error)
}

func (r *executionCheckpoints) request(ctx context.Context, name, operation string, data json.RawMessage) (agentevents.CheckpointResponse, error) {
	request := controllerevents.CheckpointRequest{
		CommandID: r.commandID, Name: name, Operation: operation, Data: bytes.Clone(data),
	}
	message, err := controllerevents.NewCheckpointRequest(r.client.agentID, r.operationID, r.taskID, request)
	if err != nil {
		return agentevents.CheckpointResponse{}, err
	}
	return r.client.send(ctx, r.lifetime, message, func(response agentevents.CheckpointResponse) bool {
		return answersCheckpoint(request, response)
	})
}

func answersCheckpoint(request controllerevents.CheckpointRequest, response agentevents.CheckpointResponse) bool {
	if response.CommandID != request.CommandID || response.Name != request.Name {
		return false
	}
	if request.Operation != controllerevents.CheckpointSave {
		return true
	}
	if response.Error != "" {
		return response.Error != agentevents.CheckpointNotFound
	}
	return sameCheckpointData(response.Data, request.Data)
}

func checkpointError(code string) error {
	switch code {
	case "":
		return nil
	case agentevents.CheckpointConflict:
		return executions.ErrCheckpointConflict
	case agentevents.CheckpointCompleted:
		return executions.ErrExecutionCompleted
	case agentevents.CheckpointUnknownExecution:
		return executions.ErrUnknownExecution
	default:
		return action.ErrCheckpointRejected
	}
}

func sameCheckpointData(a, b json.RawMessage) bool {
	var left, right any
	decode := func(data json.RawMessage, value *any) error {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		return decoder.Decode(value)
	}
	return decode(a, &left) == nil && decode(b, &right) == nil && reflect.DeepEqual(left, right)
}

var _ action.CheckpointProvider = (*executionCheckpoints)(nil)
