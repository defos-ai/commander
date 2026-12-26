package missionsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	commands "github.com/defos-ai/commander/framework/comms/clients/controller/commands"
	"github.com/defos-ai/commander/framework/domain/missions"
	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/domain/reports"
	"github.com/defos-ai/commander/framework/queries"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type MissionRequest struct {
	MissionName string `json:"mission_name"`
}

func (r MissionRequest) Validate() error {
	if strings.TrimSpace(r.MissionName) == "" {
		return errors.New("mission_name must not be blank")
	}
	return nil
}

type missionListItem struct {
	Name       string   `json:"name"`
	Objectives []string `json:"objectives"`
}

type missionDeletionResult struct {
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
}

type OperationRequest struct {
	OperationID string `json:"operation_id"`
}

type TaskRequest struct {
	OperationRequest
	TaskID string `json:"task_id"`
}

// MCP input types reuse command fields. Validation runs in the command client so
// invalid domain input is returned as an action error, not a transport error.
type StartOperationRequest commands.StartOperationCommand
type AssignTaskRequest commands.AssignTaskCommand
type ResolveContinuationRequest commands.ResolveContinuationCommand
type AskQuestionRequest commands.AskQuestionCommand
type AnswerQuestionRequest struct {
	OperationID string `json:"operation_id"`
	QuestionID  string `json:"question_id"`
	Answer      string `json:"answer"`
}
type CompleteOperationRequest struct {
	OperationID string          `json:"operation_id"`
	Output      json.RawMessage `json:"output"`
}
type FailOperationRequest commands.FailOperationCommand
type OperationEventsRequest struct {
	OperationPageRequest
	WaitSeconds int `json:"wait_seconds,omitempty"`
}

func (r OperationEventsRequest) Validate() error {
	if err := r.OperationPageRequest.Validate(); err != nil {
		return err
	}
	if r.WaitSeconds < 0 || r.WaitSeconds > 30 {
		return errors.New("wait_seconds must be between 0 and 30")
	}
	return nil
}

type OperationEventsResult struct {
	Events     []operations.Event `json:"events"`
	NextCursor string             `json:"next_cursor"`
}

type OperationTasksResult struct {
	OperationID string        `json:"operation_id"`
	Tasks       []taskSummary `json:"tasks"`
	NextCursor  string        `json:"next_cursor"`
}

const sessionGuidance = "The controller assigns session identity and owner before dispatch. Open actions can start a new session; session-aware continuation actions inherit their direct parent's session. For independent work, assign_task.session_task_id reuses a finished session-aware task's saved session in the same operation, even after its continuation resolves. Use actions require one of these binding paths. Never put routing session IDs in action input or infer a latest session. Inspect runtime session state, ownership and readiness; close or abandon an existing claim explicitly before replacement."

func addOperationTools(server *mcp.Server, config Config) {
	execution := config.Operations
	query := queries.Operations{Store: config.OperationStore, Agents: config.AgentStore, Reports: config.ReportStore, Executions: config.ExecutionStore}
	addLogTools(server, query)
	addMissionTools(server, config)
	addTool(server, "start_operation", "Start a tracked operation from a registered mission when the user asks to run it and the scope and required input are clear. Do not ask for redundant confirmation; operator completion policy does not require approval to start. Honor explicit approval requirements for the requested work. Optionally supply operation_id as a canonical lowercase UUID to track it before the response arrives; otherwise one is generated. Existing IDs return a conflict; use get_operation to inspect them. Returns a compact confirmation with id, status, progress and preflight coverage: planning when ready, waiting when requirements are missing. Read get_operation for the full saved operation. Missing capabilities or readiness do not prevent creating a waiting operation. Preflight blocks every queued task until the mission's required_actions and queued optional actions are ready. If a required capability is not installed, use a separate installation operation following the registered mission and installer guidance; queuing installer actions here cannot unblock it. Keep this operation open and resume its existing ID after registration and a ready preflight. Queued work resumes automatically; inspect saved tasks before assigning more. Unscheduled optional actions do not block mission preflight.", objectSchema(map[string]any{"operation_id": map[string]any{"type": "string", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"}, "mission_name": stringProperty, "input": map[string]any{}}, "mission_name", "input"),
		func(ctx context.Context, request StartOperationRequest) (operationResult, error) {
			return commandOperation(execution.Start(ctx, commands.StartOperationCommand(request)))
		})
	addTool(server, "list_operations", "List operation IDs, mission names, inputs, status and progress (task counts, finished/total tasks, pending model decisions/questions and settlement). Use get_operation for results and decisions, or get_report for a final report.", emptySchema,
		func(ctx context.Context, _ struct{}) (struct {
			Operations []operationSummary `json:"operations"`
		}, error) {
			items, err := query.List(ctx, false)
			summaries := make([]operationSummary, 0, len(items))
			for _, item := range items {
				summaries = append(summaries, summarizeOperation(item))
			}
			return struct {
				Operations []operationSummary `json:"operations"`
			}{summaries}, err
		})
	addTool(server, "get_operation", "Read status, progress, preflight, tasks, results, continuations and question history. progress.finished_tasks counts succeeded, failed and cancelled tasks; interrupted tasks remain unfinished. progress.settled requires terminal status and all tasks finished; keep polling until settled even after cancellation or failure. Queued tasks remain unassigned. Session work routes to its recorded owner; inspect task preflight for owner availability and session requirements. In preflight, an action without ready_agent_ids is blocked; unavailable_agents explains candidate requirements, or is absent when no agent advertises the action. last_question is the latest pending question; remaining_questions counts other pending questions. Unanswered questions remain pending after fallback_at, when model answers become available. Schedule a fresh get_operation at or after fallback_at before answering; no operation event is emitted just because that time passes. Time passing alone does not release a linked continuation. Questions with command_id come from running actions: answer the existing question and let that execution resume; do not ask a duplicate or assign replacement work. Running tasks may include agent_type and missing_requirements from matching live execution. Supply secret values only through Admin Secrets or the Playground masked form; task deadlines continue. An interrupted task has an unknown execution outcome; inspect before assigning replacement work.", operationSchema,
		func(ctx context.Context, request OperationRequest) (operationDetail, error) {
			operation, err := query.Get(ctx, request.OperationID)
			return describeOperation(operation), err
		})
	addTool(server, "operation_tasks", "Read task summaries in assignment order, up to limit (default 100, max 1000). Pass next_cursor as cursor for the next page; an empty page keeps the cursor unchanged. Use get_task for input, results and proposed next actions.", operationPageSchema(false),
		func(ctx context.Context, request OperationPageRequest) (OperationTasksResult, error) {
			tasks, err := query.ListTasks(ctx, request.OperationID, request.Cursor, request.pageLimit())
			summaries := make([]taskSummary, 0, len(tasks))
			nextCursor := request.Cursor
			for _, task := range tasks {
				summaries = append(summaries, summarizeTask(task))
				nextCursor = task.ID
			}
			return OperationTasksResult{OperationID: request.OperationID, Tasks: summaries, NextCursor: nextCursor}, err
		})
	addTool(server, "get_task", "Read one task's saved selector, input, result, artifacts, error and full continuation. Requires both operation_id and task_id; use the continuation version when resolving its decision.", objectSchema(map[string]any{"operation_id": stringProperty, "task_id": stringProperty}, "operation_id", "task_id"),
		func(ctx context.Context, request TaskRequest) (taskDetail, error) {
			task, err := query.GetTask(ctx, request.OperationID, request.TaskID)
			return describeTask(task), err
		})
	addTool(server, "get_report", "Read a completed operation's report by operation_id. Use list_operations to find the ID; no operator question is needed.", operationSchema,
		func(ctx context.Context, request OperationRequest) (reports.Report, error) {
			return query.GetReport(ctx, request.OperationID)
		})
	addTool(server, "assign_task", "Queue an action task; the controller selects a ready agent with available capacity and routes session work to its recorded owner. Optional selector contains only an exact hostname filter; action_name defines the required capability. Omit it or use null for normal selection. No match leaves the task queued without fallback. Same-action continuations inherit the filter; different actions do not. Read server.hostname with list_agents and supply the filter here, never in action input. Returns immediately; inspect operation events for completion. Action input must match its advertised schema. Set session_task_id to reuse a finished task's session in this operation without changing its previous continuation. Available in nonterminal operations, including under operator completion policy or with a saved completion_draft; operator completion is not required to continue requested work. Existing question, readiness and session checks still apply. "+sessionGuidance, objectSchema(map[string]any{
		"operation_id": stringProperty,
		"selector": map[string]any{
			"description": "Optional exact hostname filter; omitted/null means unconstrained. The controller still enforces action compatibility, readiness, capacity and exact session ownership before choosing an executor.",
			"anyOf": []any{map[string]any{
				"type": "object", "additionalProperties": false, "required": []string{"hostname"},
				"properties": map[string]any{"hostname": map[string]any{"type": "string", "minLength": 1}},
			}, map[string]any{"type": "null"}},
		},
		"session_task_id": map[string]any{"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", "description": "Optional finished session-aware task in this operation whose saved session will be reused. The controller checks its exact owner and lifecycle; the previous continuation remains unchanged."},
		"action_name":     map[string]any{"type": "string", "minLength": 1, "description": "Action to execute, such as discover-pages."},
		"input":           map[string]any{"type": "object"},
	}, "operation_id", "action_name"),
		func(ctx context.Context, request AssignTaskRequest) (operations.Task, error) {
			return execution.Assign(ctx, commands.AssignTaskCommand(request))
		})
	addTool(server, "resolve_continuation", "Resolve a pending model continuation using its current version from get_task or get_operation. Supply the chosen actions, or an empty array to finish only that branch while keeping the operation open. Operator completion policy and a saved completion_draft do not block further actions. Records the decision and queues all child tasks atomically; repeated or stale decisions are rejected. The controller selects agents. After an operator answer, review their guidance before resolving. "+sessionGuidance, objectSchema(map[string]any{
		"operation_id": stringProperty, "task_id": stringProperty, "version": map[string]any{"type": "integer", "minimum": 1},
		"actions": map[string]any{"type": "array", "items": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"action_name": stringProperty, "input": map[string]any{"type": "object"}, "reason": stringProperty}, "required": []string{"action_name"}}},
	}, "operation_id", "task_id", "version", "actions"), func(ctx context.Context, request ResolveContinuationRequest) (operationResult, error) {
		return commandOperation(execution.Resolve(ctx, commands.ResolveContinuationCommand(request)))
	})
	addTool(server, "operation_events", "Read events in sequence order, up to limit (default 100, max 1000). Pass next_cursor as cursor for the next page; an empty page keeps the cursor unchanged. Optionally wait up to 30 seconds. Inspect tasks with get_task and questions with get_operation.", operationPageSchema(true),
		func(ctx context.Context, request OperationEventsRequest) (OperationEventsResult, error) {
			return listOperationEvents(ctx, query, request)
		})
	addTool(server, "ask_question", "Ask an operator decision for an active operation (up to 4 options or free text). General clarifications belong in chat. If a running action already asked a question, answer that saved question instead of asking another. After asking, direct the operator to the operation's Questions section in Admin UI or Playground's Operator input panel; never invent an Admin URL. Supply task_id/version to pause a continuation; otherwise it blocks new assignments. timeout_seconds defaults to a 120-second operator waiting window. Operators can answer immediately; model answers are allowed at or after fallback_at. The question stays pending until answered. The MCP client must schedule a fresh get_operation at or after fallback_at, then answer only if still pending; no deadline event or automatic model invocation is sent. Time passing alone never grants approval.", objectSchema(map[string]any{"task_id": stringProperty, "version": map[string]any{"type": "integer", "minimum": 1}, "operation_id": stringProperty, "text": stringProperty, "options": map[string]any{"type": "array", "maxItems": 4, "items": stringProperty}, "timeout_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 86400}}, "operation_id", "text"),
		func(ctx context.Context, request AskQuestionRequest) (operations.Question, error) {
			question, err := execution.Ask(ctx, commands.AskQuestionCommand(request))
			if errors.Is(err, operations.ErrFinished) {
				return question, fmt.Errorf("%w: ask clarifications in chat; read saved results or start a new operation for new work", err)
			}
			return question, err
		})
	addTool(server, "answer_question", "Record an answer submitted by the model through MCP. Model answers are accepted only at or after fallback_at; an earlier attempt returns question_operator_waiting with the saved cutoff when readable. Re-read get_operation at or after fallback_at and check the question is still pending before answering. A client must schedule this revisit; no operation event is emitted at the deadline. Operator answers use Playground's question panel or the authenticated API in Admin UI and remain available throughout. A question with command_id resumes its waiting action after answer delivery; do not assign a replacement task or resolve its continuation while it is still running. Other task-linked questions return the waiting continuation to the model for a decision.", objectSchema(map[string]any{"operation_id": stringProperty, "question_id": stringProperty, "answer": stringProperty}, "operation_id", "question_id", "answer"),
		func(ctx context.Context, request AnswerQuestionRequest) (operationResult, error) {
			operation, err := execution.Answer(ctx, commands.AnswerQuestionCommand{
				OperationID: request.OperationID, QuestionID: request.QuestionID, Answer: request.Answer,
				AnsweredBy: operations.AnswerModel,
			})
			return commandOperation(operation, questionAnswerError(ctx, query, request, err))
		})
	addTool(server, "complete_operation", "Propose final output when the operation is ready to end, after active tasks and questions are resolved. Finishing a scan or another task does not require completion; continue requested work in the same operation. Output must match output_schema; describe remaining limitations and unknown outcomes. With omitted/model policies.completion, saves a final report and completes immediately, returning report_id for get_report. With policies.completion.decision_by=operator, saves completion_draft and returns awaiting operator approval without creating a report. Read get_operation for that draft. Direct the operator to review or edit it and choose Complete operation in Admin UI or use the authenticated HTTP API; never invent an Admin URL. MCP has model origin and cannot approve operator completion; question fallback never grants that approval. While awaiting review, the operation remains open for assign_task and resolve_continuation; read get_operation instead of repeatedly submitting the same output. After an uncertain response, inspect saved state before another mutation.", objectSchema(map[string]any{"operation_id": stringProperty, "output": map[string]any{}}, "operation_id", "output"),
		func(ctx context.Context, request CompleteOperationRequest) (operationResult, error) {
			return completeOperation(ctx, execution, request)
		})
	addTool(server, "fail_operation", "End unrecoverable work, retaining results and the reason. Consider recovery or an operator decision first.", objectSchema(map[string]any{"operation_id": stringProperty, "reason": stringProperty}, "operation_id", "reason"),
		func(ctx context.Context, request FailOperationRequest) (operationResult, error) {
			return commandOperation(execution.Fail(ctx, commands.FailOperationCommand(request)))
		})
	addTool(server, "cancel_operation", "Prevent new tasks. Already dispatched work may still execute, and its results are retained until task timeout.", operationSchema,
		func(ctx context.Context, request OperationRequest) (operationResult, error) {
			return commandOperation(execution.Cancel(ctx, commands.CancelOperationCommand{OperationID: request.OperationID}))
		})
}

func addMissionTools(server *mcp.Server, config Config) {
	addTool(server, "list_missions", "List mission names and objectives. Use describe_mission for the selected mission's actions, policies and schemas before starting it.", emptySchema,
		func(ctx context.Context, _ struct{}) (struct {
			Missions []missionListItem `json:"missions"`
		}, error) {
			items, err := config.MissionStore.List(ctx)
			summaries := make([]missionListItem, 0, len(items))
			for _, item := range items {
				summaries = append(summaries, missionListItem{Name: item.Name, Objectives: item.Objectives})
			}
			return struct {
				Missions []missionListItem `json:"missions"`
			}{summaries}, err
		})
	addTool(server, "describe_mission", "Read one mission's required and optional actions, desired action_definitions, policies and input/output schemas. Definitions are contracts, not installed capabilities or readiness evidence. Unscheduled optional actions do not block mission preflight; queued optional actions participate in readiness checks. Valid proposals run automatically; policies.continuation.aggregate_results groups direct child results; policies.continuation.model_review requests model review. Does not execute work. "+sessionGuidance, objectSchema(map[string]any{"mission_name": stringProperty}, "mission_name"),
		func(ctx context.Context, request MissionRequest) (missions.Mission, error) {
			return config.MissionStore.Get(ctx, request.MissionName)
		})
	addTool(server, "create_mission", "Create a reusable mission from its full definition: name, objectives, input_schema, output_schema and optional action lists, action_definitions, policies. Objectives are an ordered, nonempty array of nonblank strings. Desired action definitions are metadata, not installed capabilities or readiness evidence. Uses shared mission validation; actions need not be installed. Returns the created definition. Existing names, including identical definitions, return a tool error and are never replaced. Requires no running controller and does not start work or install agents. Creation has a 10-second deadline and is not retried; after an uncertain failure, read describe_mission by name before retrying. Never include secret values in the definition.", missionDefinitionSchema(),
		func(ctx context.Context, request missions.Mission) (missions.Mission, error) {
			return createMission(ctx, config.MissionStore, request)
		})
	addTool(server, "update_mission", "Update an existing reusable mission using its complete definition. First read describe_mission; preserve its exact name and all fields that should remain. The name identifies the existing mission and cannot be renamed; unknown or concurrently deleted names return a tool error without creating anything. Objectives, required/optional/starting actions, action_definitions, policies and schemas can change. Uses the same shared validation as creation. Returns the updated definition. Existing operations retain their original mission snapshot; future operations use the update. Concurrent edits are last-write-wins. Requires no running controller, does not start work or install agents, has a 10-second deadline and is never retried automatically. After an uncertain failure, read describe_mission before retrying. Never include secret values in the definition.", missionDefinitionSchema(),
		func(ctx context.Context, request missions.Mission) (missions.Mission, error) {
			return updateMission(ctx, config.MissionStore, request)
		})
	addTool(server, "delete_mission", "Delete a reusable mission by its exact mission_name. Existing operations keep their saved mission definitions, work, reports and artifacts; deletion does not cancel them. Future operations cannot use the deleted definition. Requires no running controller. Unknown names return a tool error. Deletion has a 10-second deadline and is never retried automatically; after an uncertain failure, read describe_mission before retrying. A missing mission on readback means the definition is absent.", objectSchema(map[string]any{"mission_name": stringProperty}, "mission_name"),
		func(ctx context.Context, request MissionRequest) (missionDeletionResult, error) {
			return deleteMission(ctx, config.MissionStore, request)
		})
}

func createMission(ctx context.Context, store missions.MissionStore, request missions.Mission) (missions.Mission, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := store.Create(ctx, request)
	switch {
	case err == nil:
		return request.Clone(), nil
	case errors.Is(err, missions.ErrMissionExists):
		return missions.Mission{}, missions.ErrMissionExists
	case errors.Is(err, context.DeadlineExceeded):
		return missions.Mission{}, errors.New("mission creation timed out; read describe_mission before retrying")
	case errors.Is(err, context.Canceled):
		return missions.Mission{}, errors.New("mission creation canceled; read describe_mission before retrying")
	default:
		return missions.Mission{}, errors.New("mission creation failed; read describe_mission before retrying")
	}
}

func updateMission(ctx context.Context, store missions.MissionStore, request missions.Mission) (missions.Mission, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := store.Update(ctx, request)
	switch {
	case err == nil:
		return request.Clone(), nil
	case errors.Is(err, missions.ErrUnknownMission):
		return missions.Mission{}, missions.ErrUnknownMission
	case errors.Is(err, context.DeadlineExceeded):
		return missions.Mission{}, errors.New("mission update timed out; read describe_mission before retrying")
	case errors.Is(err, context.Canceled):
		return missions.Mission{}, errors.New("mission update canceled; read describe_mission before retrying")
	default:
		return missions.Mission{}, errors.New("mission update failed; read describe_mission before retrying")
	}
}

func deleteMission(ctx context.Context, store missions.MissionStore, request MissionRequest) (missionDeletionResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := store.Delete(ctx, request.MissionName)
	switch {
	case err == nil:
		return missionDeletionResult{Name: request.MissionName, Deleted: true}, nil
	case errors.Is(err, missions.ErrUnknownMission):
		return missionDeletionResult{}, missions.ErrUnknownMission
	case errors.Is(err, context.DeadlineExceeded):
		return missionDeletionResult{}, errors.New("mission deletion timed out; read describe_mission before retrying")
	case errors.Is(err, context.Canceled):
		return missionDeletionResult{}, errors.New("mission deletion canceled; read describe_mission before retrying")
	default:
		return missionDeletionResult{}, errors.New("mission deletion failed; read describe_mission before retrying")
	}
}

func listOperationEvents(ctx context.Context, query queries.Operations, request OperationEventsRequest) (OperationEventsResult, error) {
	var after uint64
	if request.Cursor != "" {
		var err error
		after, err = strconv.ParseUint(request.Cursor, 10, 64)
		if err != nil {
			return OperationEventsResult{}, errors.New("invalid event cursor")
		}
	}
	waitCtx := ctx
	if request.WaitSeconds > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, time.Duration(request.WaitSeconds)*time.Second)
		defer cancel()
	}
	events, err := query.ListEvents(waitCtx, request.OperationID, after, request.pageLimit(), request.WaitSeconds > 0)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		err = nil
	}
	if events == nil {
		events = []operations.Event{}
	}
	nextCursor := request.Cursor
	if len(events) > 0 {
		nextCursor = strconv.FormatUint(events[len(events)-1].Sequence, 10)
	}
	return OperationEventsResult{Events: events, NextCursor: nextCursor}, err
}

func completeOperation(ctx context.Context, execution commands.Operations, request CompleteOperationRequest) (operationResult, error) {
	operation, err := execution.Complete(ctx, commands.CompleteOperationCommand{
		OperationID: request.OperationID, Output: request.Output, CompletedBy: operations.CompletionModel,
	})
	result, err := commandOperation(operation, err)
	if err == nil && !operation.Status.Terminal() && len(operation.CompletionDraft) > 0 {
		result.Message = "Awaiting operator approval of completion_draft. The operation remains open: continue requested work with assign_task or resolve_continuation. Read get_operation for current state. To finish, the operator reviews or edits the draft and chooses Complete operation in Admin UI or uses the authenticated HTTP API."
	}
	return result, err
}

var stringProperty = map[string]any{"type": "string", "minLength": 1}
var operationSchema = objectSchema(map[string]any{"operation_id": stringProperty}, "operation_id")

func missionDefinitionSchema() string {
	nonblank := map[string]any{"type": "string", "pattern": `\S`}
	actionName := map[string]any{"type": "string", "pattern": `^\S(?:[\s\S]*\S)?$`}
	actionNames := map[string]any{"type": []string{"array", "null"}, "items": actionName, "uniqueItems": true}
	actionSchema := map[string]any{
		"type": "object", "required": []string{"type"},
		"properties":  map[string]any{"type": map[string]any{"const": "object"}},
		"description": "Locally resolvable JSON Schema explicitly declaring root type=object. External references are rejected.",
	}
	definition := objectSchema(map[string]any{
		"session_mode": map[string]any{"type": "string", "enum": []string{"", "open", "use"}},
		"name":         actionName,
		"description":  map[string]any{"type": []string{"string", "null"}},
		"required_secrets": map[string]any{
			"type": []string{"array", "null"}, "uniqueItems": true,
			"items":       map[string]any{"type": "string", "pattern": `^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`},
			"description": "Managed secret names, never secret values.",
		},
		"input_schema":  actionSchema,
		"output_schema": actionSchema,
	}, "name", "input_schema", "output_schema")
	sharing := objectSchema(map[string]any{
		"from_actions": map[string]any{"type": "array", "minItems": 1, "items": actionName, "uniqueItems": true},
		"to_actions":   map[string]any{"type": "array", "minItems": 1, "items": actionName, "uniqueItems": true},
		"include": map[string]any{
			"type": "array", "minItems": 1, "uniqueItems": true,
			"items": map[string]any{"type": "string", "enum": []string{"results", "artifacts", "decisions"}},
		},
	}, "from_actions", "to_actions", "include")
	return objectSchema(map[string]any{
		"name": map[string]any{
			"type": "string", "pattern": `\S`, "not": map[string]any{"enum": []string{".", ".."}},
			"description": "Nonblank exact mission name. Creation requires an unused name; updating requires the existing unchanged name.",
		},
		"policies": map[string]any{
			"type": []string{"object", "null"}, "additionalProperties": false,
			"properties": map[string]any{
				"completion": map[string]any{
					"type": []string{"object", "null"}, "additionalProperties": false,
					"required":    []string{"decision_by"},
					"properties":  map[string]any{"decision_by": map[string]any{"type": "string", "enum": []string{"model", "operator"}}},
					"description": "Optional mission-wide completion decision setting, retained in operation snapshots. Omitted or null defaults to model; a present object requires decision_by. Operator policy requires operator completion through Admin UI's Complete operation action or the authenticated HTTP API; MCP completion has model origin and cannot approve it.",
				},
				"continuation": map[string]any{
					"type": []string{"object", "null"}, "additionalProperties": false,
					"properties":  map[string]any{"aggregate_results": actionNames, "model_review": actionNames},
					"description": "Optional independent action-name lists. aggregate_results groups direct child results; model_review requires review of valid proposals instead of automatic continuation. Lists may overlap. Omitted, null or empty fields disable each override; failures and empty proposals still require review.",
				},
				"sharing": map[string]any{
					"type": []string{"array", "null"}, "items": json.RawMessage(sharing),
					"description": "Optional action-based sharing routes retained in operation snapshots. Omitted, null or empty sharing declares no routes. Source and recipient action names need not appear in required_actions or optional_actions; they do not start work or change preflight readiness. The controller forwards accepted results, artifact metadata and saved task-scoped answered questions to matching active actions in the same operation. Shared answers preserve their original scope and operator/model origin; operation-wide questions are excluded.",
				},
			},
			"description": "Optional continuation, completion and sharing policies. An empty object declares no policy overrides; completion defaults to model.",
		},
		"objectives": map[string]any{"type": "array", "minItems": 1, "items": nonblank,
			"description": "Ordered mission objectives; include at least one nonblank objective."},
		"required_actions": map[string]any{
			"type": []string{"array", "null"}, "items": actionName, "uniqueItems": true,
			"description": "Actions required for execution, including capabilities not installed yet.",
		},
		"optional_actions": actionNames,
		"action_definitions": map[string]any{
			"type": []string{"array", "null"}, "items": json.RawMessage(definition), "maxItems": 100,
			"description": "Desired contracts, unique by name and referenced by required_actions or optional_actions. Definitions do not install actions, grant secrets or satisfy readiness.",
		},
		"starting_actions": map[string]any{
			"type": []string{"array", "null"}, "items": actionName, "uniqueItems": true,
			"description": "Initial action guidance. Each name must appear in required_actions; saving a definition does not queue tasks.",
		},

		"input_schema":  map[string]any{"type": "object", "description": "Locally resolvable JSON Schema for mission input; {} allows any value. External references are rejected."},
		"output_schema": map[string]any{"type": "object", "description": "Locally resolvable JSON Schema for mission output; {} allows any value. External references are rejected."},
	}, "name", "objectives", "input_schema", "output_schema")
}

func objectSchema(properties map[string]any, required ...string) string {
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	data, err := json.Marshal(schema)
	if err != nil {
		panic(err)
	}
	return string(data)
}
