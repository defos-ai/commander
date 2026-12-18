package operations

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/defos-ai/commander/apps/adapters/api/endpoints"
	"github.com/defos-ai/commander/apps/adapters/api/mappings"
	"github.com/defos-ai/commander/apps/adapters/api/models"
	"github.com/defos-ai/commander/framework/comms"
	controllercommands "github.com/defos-ai/commander/framework/comms/clients/controller/commands"
	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/operations"
)

func registerCommands(mux *http.ServeMux, commands controllercommands.Operations) {
	mux.HandleFunc("POST /api/v1/operations", requestHandler(func(w http.ResponseWriter, r *http.Request) {
		var request models.StartOperationRequest
		if !endpoints.ReadJSON(w, r, &request, false) {
			return
		}
		command := mappings.ToStartOperationCommand(request)
		if command.Validate() != nil || !json.Valid(command.Input) {
			endpoints.WriteError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		operation, err := commands.Start(r.Context(), command)
		writeCommandResult(w, http.StatusCreated, "/api/v1/operations/"+operation.ID, mappings.ToOperationResponse(operation), err)
	}))
	mux.HandleFunc("POST /api/v1/operations/{operation_id}/tasks", requestHandler(func(w http.ResponseWriter, r *http.Request) {
		var request models.AssignTaskRequest
		if !endpoints.ReadJSON(w, r, &request, false) {
			return
		}
		command := mappings.ToAssignTaskCommand(r.PathValue("operation_id"), request)
		if err := command.Validate(); err != nil {
			endpoints.WriteError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		task, err := commands.Assign(r.Context(), command)
		location := "/api/v1/operations/" + command.OperationID + "/tasks/" + task.ID
		writeCommandResult(w, http.StatusCreated, location, mappings.ToTaskResponse(task), err)
	}))
	mux.HandleFunc("POST /api/v1/operations/{operation_id}/cancel", requestHandler(func(w http.ResponseWriter, r *http.Request) {
		var request models.CancelOperationRequest
		if !endpoints.ReadJSON(w, r, &request, true) {
			return
		}
		command := mappings.ToCancelOperationCommand(r.PathValue("operation_id"))
		operation, err := commands.Cancel(r.Context(), command)
		writeCommandResult(w, http.StatusOK, "", mappings.ToOperationResponse(operation), err)
	}))
	mux.HandleFunc("POST /api/v1/operations/{operation_id}/complete", requestHandler(func(w http.ResponseWriter, r *http.Request) {
		var request models.CompleteOperationRequest
		if !endpoints.ReadJSON(w, r, &request, false) {
			return
		}
		command := mappings.ToCompleteOperationCommand(r.PathValue("operation_id"), request)
		if err := command.Validate(); err != nil {
			endpoints.WriteError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		operation, err := commands.Complete(r.Context(), command)
		writeCommandResult(w, http.StatusOK, "", mappings.ToOperationResponse(operation), err)
	}))
	mux.HandleFunc("POST /api/v1/operations/{operation_id}/fail", requestHandler(func(w http.ResponseWriter, r *http.Request) {
		var request models.FailOperationRequest
		if !endpoints.ReadJSON(w, r, &request, false) {
			return
		}
		command := mappings.ToFailOperationCommand(r.PathValue("operation_id"), request)
		if err := command.Validate(); err != nil {
			endpoints.WriteError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		operation, err := commands.Fail(r.Context(), command)
		writeCommandResult(w, http.StatusOK, "", mappings.ToOperationResponse(operation), err)
	}))
}

// commandErrorResponses maps command errors to HTTP errors. Order matters:
// the first matching entry wins.
var commandErrorResponses = []struct {
	target error
	status int
	code   string
}{
	{executions.ErrIndeterminate, http.StatusServiceUnavailable, "command_outcome_unknown"},
	{operations.ErrWriteUncertain, http.StatusServiceUnavailable, "operation_write_uncertain"},
	{context.DeadlineExceeded, http.StatusGatewayTimeout, "request_timeout"},
	{context.Canceled, http.StatusServiceUnavailable, "request_canceled"},
	{domain.ErrControllerClosed, http.StatusServiceUnavailable, "controller_unavailable"},
	{operations.ErrClosed, http.StatusServiceUnavailable, "controller_unavailable"},
	{comms.ErrClosed, http.StatusServiceUnavailable, "controller_unavailable"},
	{operations.ErrOperationConflict, http.StatusConflict, "operation_conflict"},
	{operations.ErrFinished, http.StatusConflict, "operation_finished"},
	{operations.ErrCompletionOperatorRequired, http.StatusConflict, "completion_operator_required"},
	{operations.ErrActiveTasks, http.StatusConflict, "operation_active_tasks"},
	{operations.ErrUnresolvedWork, http.StatusConflict, "operation_unresolved_work"},
	{operations.ErrQuestionPending, http.StatusConflict, "question_pending"},
	{operations.ErrQuestionAnswered, http.StatusConflict, "question_answered"},
	{operations.ErrQuestionOperatorWaiting, http.StatusConflict, "question_operator_waiting"},
	{operations.ErrContinuationConflict, http.StatusConflict, "continuation_conflict"},
	{operations.ErrTaskLimitExceeded, http.StatusConflict, "task_limit_exceeded"},
	{operations.ErrUnknownQuestion, http.StatusNotFound, "question_not_found"},
	{domain.ErrInvalidInput, http.StatusUnprocessableEntity, "invalid_input"},
	{domain.ErrInvalidOutput, http.StatusUnprocessableEntity, "invalid_output"},
}

func writeCommandResult(w http.ResponseWriter, status int, location string, value any, err error) {
	if err == nil {
		if location != "" {
			w.Header().Set("Location", location)
		}
		endpoints.WriteJSON(w, status, value)
		return
	}
	for _, response := range commandErrorResponses {
		if errors.Is(err, response.target) {
			endpoints.WriteError(w, response.status, response.code)
			return
		}
	}
	endpoints.WriteQueryResult(w, nil, err)
}
