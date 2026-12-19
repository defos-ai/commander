package missionsmcp

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/defos-ai/commander/framework/agent/packages"
	controllercommands "github.com/defos-ai/commander/framework/comms/clients/controller/commands"
	"github.com/defos-ai/commander/framework/domain"
	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
	agentmodel "github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/missions"
	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/domain/reports"
	"github.com/defos-ai/commander/framework/domain/sessions"
	frameworktesting "github.com/defos-ai/commander/framework/testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const artifactPrefix = "missions://artifacts/"

//go:embed assets/logo.png
var serverLogo []byte

type AgentRequest struct {
	AgentID string `json:"agent_id"`
}

func (r AgentRequest) Validate() error {
	if strings.TrimSpace(r.AgentID) == "" {
		return errors.New("agent_id must not be blank")
	}
	return nil
}

type ActionRequest struct {
	ActionName string `json:"action_name"`
	AgentID    string `json:"agent_id,omitempty"`
}

func (r ActionRequest) Validate() error {
	if strings.TrimSpace(r.ActionName) == "" {
		return errors.New("action_name must not be blank")
	}
	if r.AgentID != "" {
		return (AgentRequest{r.AgentID}).Validate()
	}
	return nil
}

type agentList struct {
	Agents []agentSummary `json:"agents"`
}

// Config supplies commands and stores independently. Mission writes update
// the catalog; queries read saved state independently of controller commands.
type Config struct {
	SessionStore      sessions.Store
	Operations        controllercommands.Operations
	AgentCommands     controllercommands.Controller
	AgentStore        agentmodel.AgentStore
	SourceClient      *packages.Client
	MissionStore      missions.MissionStore
	OperationStore    operations.OperationStore
	ExecutionStore    executions.ExecutionStore
	ReportStore       reports.ReportStore
	ArtifactStore     artifacts.ArtifactStore
	ArtifactFileStore artifacts.ArtifactFileStore
	ActionStore       actionmodel.ActionStore
	Logger            *slog.Logger
	// TestCleaner is exposed only when ENV=tests. Call between settled tests.
	TestCleaner frameworktesting.TestCleaner
}

func NewServer(config Config) (*mcp.Server, error) {
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	server := mcp.NewServer(&mcp.Implementation{
		Name: "commander-mcp", Version: "0.11.0",
		Icons: []mcp.Icon{{
			Source:   "data:image/png;base64," + base64.StdEncoding.EncodeToString(serverLogo),
			MIMEType: "image/png",
		}},
	}, &mcp.ServerOptions{
		Logger:       config.Logger,
		Instructions: "Check list_agents and action readiness before planning work. Use list_runtime_sessions to discover existing runtime sessions; optionally filter by scope_id or owner_agent_id, and check state, disposition and busy status before reuse. Use get_agent_sources to discover agents available to install; pass source as the package input and preserve visibility in the installation workflow described by the relevant agent. Direct GitHub URLs and references outside the source list follow the registered spawner source policy; the spawner resolves and saves the exact release during installation. Read relevant agents' responsibilities with describe_agent and action schemas with describe_action; follow the mission and agent guidance when capabilities are missing. When a required capability is not installed, use a separate installation operation following the registered installation mission and installer guidance. The waiting operation's preflight blocks every queued task, including installer actions. Keep the original operation open and resume its existing ID after registration and its preflight.ready. Queued work resumes automatically; inspect saved tasks before assigning more. Missing secrets, host configuration, unavailable session owners or capacity need their existing readiness/recovery paths, not reinstallation merely because preflight is false. Find a mission with list_missions; read describe_mission and relevant action schemas before starting. When the user asks you to run work and the mission, required input and scope are clear, call start_operation without asking for redundant confirmation. Operator completion policy governs finishing, not starting; honor explicit approval requirements for the requested work. Use create_mission when a new reusable definition is needed, then inspect it with describe_mission. To edit an existing mission, read describe_mission first, then submit the complete definition to update_mission with its unchanged unique name. Updates affect future operations only; active operations retain their original mission snapshots. Mission writes do not execute work or install agents. Use tracked operations; specify actions and input. Optional assign_task.selector.hostname narrows agents providing the action; the controller applies its selection strategy to eligible executors. Read list_agents server.hostname to target an execution host; never put placement in action input. start_operation, resolve_continuation, answer_question, complete_operation, fail_operation and cancel_operation return compact confirmations with id, status, progress and optional preflight or report_id. Read get_operation for saved state and questions, get_task for task results, and get_report for final output. Check preflight, follow mission policies, and resolve pending model continuations using current versions. Review failed-task recovery before ending the operation; ask before changing scope. ask_question is for active-operation decisions; general clarifications belong in chat. After asking, direct the operator to the operation's Questions section in Admin UI or Playground's Operator input panel. Use a configured Admin link when available; never invent its address. MCP answer submissions are recorded with model origin; operator answers use Playground or the authenticated API in Admin UI. Operators can answer immediately; model answers wait until fallback_at. The MCP client must schedule a fresh get_operation at or after fallback_at and answer only if still pending; no operation event or automatic model invocation is sent at that time. Unanswered questions stay pending, and time passing alone is not approval. Completion policy controls finalization, not ongoing work. After a scan or another finished task, continue requested work in the same nonterminal operation: resolve_continuation queues follow-ups and assign_task queues independent actions. Mission required_actions and optional_actions describe coverage, not an execution allowlist. Call complete_operation only to propose final output using output_schema and describe limitations; finished tasks alone do not require completion. With omitted/model completion policy it completes immediately. When policies.completion.decision_by is operator, it saves completion_draft and returns awaiting operator approval without a final report. Ask the operator to review or edit that output and choose Complete operation in Admin UI or use the authenticated HTTP API. A completion_draft does not pause work: continue requested actions without requiring operator completion first. Stop submitting identical output while awaiting review; read get_operation before changing it. MCP completion has model origin and cannot approve operator completion; question fallback never grants that approval. Completion accepts the final report and does not certify that every task succeeded. Terminal operations accept no new work or continuation decisions; get_report reads the saved report. Late execution results and artifacts can still arrive without changing the final status or report. Use progress.settled to distinguish final status from known task outcomes; interrupted outcomes remain unknown. Further work after a terminal operation needs a new operation; capability installation may use a separate operation while the original waits. Inspect saved state before retrying an ambiguous failure. When active preflight has no ready candidate and lists agent_type and missing_requirements of kind secret, direct the operator to Admin UI Secrets to supply the shared secret by name. One saved value serves all agents requesting that name. Never request secret values in chat, tool inputs or ask_question. Running tasks may also expose agent_type and missing_requirements from their live exact execution; use the same Admin Secrets handoff or Playground masked form. Task waits retain their execution deadline. Saving a secret is not readiness; check preflight or task requirements before assuming work can proceed. Read artifacts with resources/read. " + sessionGuidance,
	})
	registerSessions(server, config)
	if config.Logger != nil {
		server.AddReceivingMiddleware(requestLogging(config.Logger))
	}
	addTestTools(server, config)
	addActionTools(server, config)
	addAgentInventoryTools(server, config)
	addSourceTools(server, config)
	addAgentCommands(server, config)
	addArtifactResources(server, config)
	addOperationTools(server, config)
	return server, nil
}

func validateConfig(config Config) error {
	if config.Operations == nil || config.AgentStore == nil ||
		config.MissionStore == nil || config.OperationStore == nil || config.ExecutionStore == nil || config.ReportStore == nil ||
		config.ArtifactStore == nil || config.ArtifactFileStore == nil || config.ActionStore == nil {
		return errors.New("MCP requires operation commands and inventory, mission, operation, execution, report, artifact metadata, artifact file and action stores")
	}
	if config.SourceClient == nil {
		return errors.New("MCP requires an agent source client")
	}
	return nil
}

func addTestTools(server *mcp.Server, config Config) {
	if os.Getenv("ENV") == "tests" && config.TestCleaner != nil {
		addTool(server, "clean_up_state", "Clear settled test operations, reports and artifacts. Keeps catalogs, agents, delivery records, bus and host memory. Active work must finish first.", emptySchema,
			func(ctx context.Context, _ struct{}) (struct{}, error) {
				return struct{}{}, frameworktesting.CleanContext(ctx, config.TestCleaner)
			})
	}
}

func addActionTools(server *mcp.Server, config Config) {
	addTool(server, "list_actions", "List action names and descriptions. Use describe_action for schemas and list_agents for current availability.", emptySchema,
		func(ctx context.Context, _ struct{}) (struct {
			Actions []actionSummary `json:"actions"`
		}, error) {
			items, err := config.ActionStore.List(ctx)
			summaries := make([]actionSummary, 0, len(items))
			for _, item := range items {
				summaries = append(summaries, actionSummary{Name: item.Name, Description: item.Description, SessionMode: item.SessionMode})
			}
			return struct {
				Actions []actionSummary `json:"actions"`
			}{summaries}, err
		})
	addTool(server, "describe_action", "Read one action's full input/output schemas. With agent_id, returns that agent's advertised definition and readiness; otherwise returns catalog metadata.", actionSchema,
		func(ctx context.Context, request ActionRequest) (actionmodel.Action, error) {
			if request.AgentID == "" {
				return config.ActionStore.Get(ctx, request.ActionName)
			}
			agent, err := config.AgentStore.Get(ctx, request.AgentID)
			if err != nil {
				return actionmodel.Action{}, err
			}
			for _, action := range agent.Actions {
				if action.Name == request.ActionName {
					return action, nil
				}
			}
			return actionmodel.Action{}, fmt.Errorf("%w: %s on agent %s", actionmodel.ErrUnknownAction, request.ActionName, request.AgentID)
		})
}

func addAgentInventoryTools(server *mcp.Server, config Config) {
	addTool(server, "list_agents", "List agent IDs, reported package versions, tags, responsibilities, current work, hosts, freshness and action readiness without schemas. Unreported versions are omitted. Expired leases are stale. Use describe_action for schemas or describe_agent for full details and dependency installation guidance.", emptySchema,
		func(ctx context.Context, _ struct{}) (agentList, error) {
			agents, err := config.AgentStore.List(ctx)
			if err != nil {
				return agentList{}, err
			}
			now := time.Now().UTC()
			sort.Slice(agents, func(i, j int) bool { return agents[i].ID < agents[j].ID })
			summaries := make([]agentSummary, 0, len(agents))
			for _, agent := range agents {
				summaries = append(summaries, summarizeAgent(agent.Snapshot(now)))
			}
			return agentList{Agents: summaries}, nil
		})
	addTool(server, "describe_agent", "Inspect one announced agent, its reported package version, responsibilities, dependency installation guidance, current work, freshness and complete action catalog. Unreported package versions are omitted. Match executable missing_requirements to dependencies by exact name. Dependency versions are guidance, not installed-version observations or readiness evidence; prepare software for the execution host's platform.", agentSchema,
		func(ctx context.Context, request AgentRequest) (agentmodel.Agent, error) {
			record, err := config.AgentStore.Get(ctx, request.AgentID)
			if err != nil {
				return agentmodel.Agent{}, err
			}
			return record.Snapshot(time.Now().UTC()), nil
		})
}

func addTool[Input, Output any](server *mcp.Server, name, description, schema string, run func(context.Context, Input) (Output, error)) {
	server.AddTool(&mcp.Tool{Name: name, Description: description, InputSchema: json.RawMessage(schema)},
		func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			arguments := request.Params.Arguments
			if len(arguments) == 0 {
				arguments = json.RawMessage(`{}`)
			}
			var input Input
			if err := domain.Decode(arguments, &input); err != nil {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error()}
			}
			output, err := run(ctx, input)
			if err != nil {
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil
			}
			encoded, err := json.Marshal(output)
			if err != nil {
				return nil, fmt.Errorf("encode %s result: %w", name, err)
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}}}, nil
		})
}

const emptySchema = `{"type":"object","properties":{},"additionalProperties":false}`
const agentSchema = `{"type":"object","properties":{"agent_id":{"type":"string","minLength":1}},"required":["agent_id"],"additionalProperties":false}`
const actionSchema = `{"type":"object","properties":{"action_name":{"type":"string","minLength":1},"agent_id":{"type":"string","minLength":1}},"required":["action_name"],"additionalProperties":false}`
