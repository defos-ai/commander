package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/defos-ai/commander/framework/domain/sessions"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/defos-ai/commander/framework/agent/action"
	"github.com/defos-ai/commander/framework/agent/consumers"
	"github.com/defos-ai/commander/framework/agent/environment"
	"github.com/defos-ai/commander/framework/domain"
	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
	agentmodel "github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
)

type AgentConfig struct {
	Sessions sessions.Provider
	ID       string
	Type     AgentType
	Version  string
	// Server overrides host information. Missing fields use SERVER_IP_ADDRESS
	// and SERVER_HOSTNAME, then local discovery, once at construction.
	Server           ServerInfo
	Responsibilities []string
	// Tags group agents, for example "validation", so operators can spawn or
	// stop a group at once; see agentmodel.ValidateTags.
	Tags []string
	// MessageTypes lists the outbound messages that actions may send with
	// action.SendOutboundMessage; see outbound.ValidateTypes.
	MessageTypes      []string
	Dependencies      []agentmodel.Dependency
	Actions           []action.Executor
	PublicConfig      json.RawMessage
	Environment       environment.Environment
	Secrets           *SecretConfig
	ArtifactFileStore artifacts.ArtifactFileStore
	Logger            *slog.Logger
	// Nil uses thirty seconds; zero disables periodic announcements.
	HeartbeatInterval *time.Duration
}

// Agent owns an explicit action catalog and executes controller instructions.
// Give each agent its own action instances; actions contain discovery state.
type Agent struct {
	config            AgentConfig
	state             atomic.Pointer[agentState]
	heartbeatInterval time.Duration
	stateGate         chan struct{}
	actionGate        chan struct{}
	outcomes          consumers.Outcomes
	secrets           *secretRuntime
}

const DefaultHeartbeatInterval = 30 * time.Second

var errArtifactPersistence = actionmodel.ErrArtifactPersistence

func NewAgent(config AgentConfig) (*Agent, error) {
	if err := normalizeAgentIdentity(&config); err != nil {
		return nil, err
	}
	server, err := environment.ResolveHostInfo(environment.HostInfo{IPAddress: config.Server.IPAddress, Hostname: config.Server.Hostname})
	if err != nil {
		return nil, err
	}
	config.Server = ServerInfo{IPAddress: server.IPAddress, Hostname: server.Hostname}
	heartbeatInterval, err := resolveHeartbeatInterval(config.HeartbeatInterval)
	if err != nil {
		return nil, err
	}
	config.HeartbeatInterval = nil
	if err := agentmodel.ValidateDependencies(config.Dependencies); err != nil {
		return nil, err
	}
	if err := agentmodel.ValidateTags(config.Tags); err != nil {
		return nil, err
	}
	if err := outbound.ValidateTypes(config.MessageTypes); err != nil {
		return nil, err
	}
	if err := validateActionDefinitions(config.Actions); err != nil {
		return nil, err
	}
	if len(config.PublicConfig) == 0 {
		config.PublicConfig = json.RawMessage(`{}`)
	}
	if err := domain.ValidateObject(config.PublicConfig); err != nil {
		return nil, fmt.Errorf("public config: %w", err)
	}
	if config.Environment == nil {
		config.Environment = &environment.Local{}
	}
	if config.Logger == nil {
		config.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if config.ArtifactFileStore == nil {
		return nil, errors.New("artifact file store is required")
	}
	config.Actions = append([]action.Executor(nil), config.Actions...)
	config.Responsibilities = append([]string(nil), config.Responsibilities...)
	config.Tags = slices.Clone(config.Tags)
	config.MessageTypes = slices.Clone(config.MessageTypes)
	config.Dependencies = slices.Clone(config.Dependencies)
	config.PublicConfig = append(json.RawMessage(nil), config.PublicConfig...)
	secretRuntime, err := newSecretRuntime(config.Secrets, config.ID, string(config.Type), config.Actions)
	if err != nil {
		return nil, err
	}
	config.Secrets = nil
	a := &Agent{config: config, heartbeatInterval: heartbeatInterval, stateGate: make(chan struct{}, 1), actionGate: make(chan struct{}, 1), secrets: secretRuntime}
	a.state.Store(&agentState{status: AgentIdle})
	return a, nil
}

// normalizeAgentIdentity defaults the type and ID, then validates the type,
// version and that the ID belongs to the type.
func normalizeAgentIdentity(config *AgentConfig) error {
	if config.Type == "" {
		config.Type = GenericAgentType
	}
	if strings.TrimSpace(string(config.Type)) == "" {
		return errors.New("agent type must not be blank")
	}
	if !id.ValidType(string(config.Type)) {
		return errors.New("agent type must be valid")
	}
	if err := agentmodel.ValidateVersion(config.Version); err != nil {
		return err
	}
	if config.ID == "" {
		var err error
		config.ID, err = id.AgentID(string(config.Type))
		if err != nil {
			return err
		}
	}
	idType := strings.TrimSuffix(string(config.Type), "-agent")
	if kind, ok := id.RuntimeType(config.ID, id.Agent); !ok || kind != idType {
		return fmt.Errorf("agent ID must match %s-agent-<8 lowercase hex characters>", idType)
	}
	return nil
}

func resolveHeartbeatInterval(configured *time.Duration) (time.Duration, error) {
	heartbeatInterval := DefaultHeartbeatInterval
	if configured != nil {
		heartbeatInterval = *configured
	}
	if heartbeatInterval < 0 {
		return 0, errors.New("heartbeat interval must not be negative")
	}
	return heartbeatInterval, nil
}

func validateActionDefinitions(actions []action.Executor) error {
	seen := make(map[string]bool)
	for _, t := range actions {
		if t == nil {
			return errors.New("action must not be nil")
		}
		definition := t.Action()
		name := definition.Name
		if strings.TrimSpace(name) == "" || seen[name] {
			return errors.New("action names must be nonblank and unique within an agent")
		}
		seen[name] = true
		if err := definition.ValidateRequiredSecrets(); err != nil {
			return fmt.Errorf("action %q: %w", name, err)
		}
	}
	return nil
}

func (a *Agent) ID() string { return a.config.ID }

func (a *Agent) Status() AgentStatus {
	return a.state.Load().status
}

func (a *Agent) ArtifactFileStore() artifacts.ArtifactFileStore {
	return a.config.ArtifactFileStore
}

// Describe reports the agent and its actions. With a runtime that implements
// SecretSource, action readiness uses its secrets instead of controller-delivered
// ones; only the first runtime is used.
func (a *Agent) Describe(runtime ...Runtime) AgentSnapshot {
	local := runtimeSecrets(runtime)
	state := a.state.Load()
	description := AgentSnapshot{
		ID: a.ID(), Type: a.config.Type, Version: a.config.Version, Status: state.status,
		Work:             state.work.Clone(),
		Server:           a.config.Server,
		Responsibilities: append([]string(nil), a.config.Responsibilities...),
		Tags:             slices.Clone(a.config.Tags),
		MessageTypes:     slices.Clone(a.config.MessageTypes),
		Dependencies:     slices.Clone(a.config.Dependencies),
		DiscoveryScope:   state.scope.Clone(), Config: append(json.RawMessage(nil), a.config.PublicConfig...),
		Actions: make([]actionmodel.Action, 0, len(a.config.Actions)),
	}
	for _, instance := range a.config.Actions {
		description.Actions = append(description.Actions, a.describeAction(instance.Action(), local))
	}

	if a.config.Sessions != nil {
		description.Sessions = sessions.CloneAll(a.config.Sessions.Snapshot())
	}
	return description
}

// DiscoverActions refreshes presence. Missing actions do not block readiness.
// An optional runtime that implements SecretSource supplies discovery secrets.
func (a *Agent) DiscoverActions(ctx context.Context, scope *environment.DiscoveryScope, runtime ...Runtime) error {
	if len(runtime) > 1 {
		return errors.New("discovery accepts at most one runtime")
	}
	return a.discover(ctx, scope, false, runtimeSecrets(runtime))
}

func (a *Agent) discover(ctx context.Context, scope *environment.DiscoveryScope, fromServer bool, local action.SecretProvider) (discoveryErr error) {
	if err := a.claimAction(ctx, fromServer); err != nil {
		return err
	}
	defer func() { <-a.actionGate }()
	if err := consumers.CheckCommandDeadline(ctx); err != nil {
		return err
	}
	return a.discoverActions(ctx, scope, fromServer, local)
}

func (a *Agent) discoverActions(ctx context.Context, scope *environment.DiscoveryScope, fromServer bool, local action.SecretProvider) (discoveryErr error) {
	started := false
	discoveryErr = a.stateChange(ctx, func(next *agentState) error {
		if next.status == AgentDiscovering || next.status == AgentWorking || next.serving && !fromServer {
			return errors.New("agent is busy")
		}
		next.status, next.scope = AgentDiscovering, scope.Clone()
		started = true
		return nil
	}, nil)
	if started {
		defer func() {
			status := AgentReady
			if discoveryErr != nil {
				status = AgentUnavailable
			}
			discoveryErr = errors.Join(discoveryErr, a.finishState(ctx, status, nil))
		}()
	}
	if discoveryErr != nil {
		return discoveryErr
	}
	for _, t := range a.config.Actions {
		if discoveryErr = ctx.Err(); discoveryErr != nil {
			break
		}
		if discoveryErr = a.discoverAction(ctx, t, scope, local); discoveryErr != nil {
			break
		}
	}
	if discoveryErr == nil {
		discoveryErr = ctx.Err()
	}
	return discoveryErr
}

// discoverAction runs one action's discovery and rejects an invalid status.
func (a *Agent) discoverAction(ctx context.Context, t action.Executor, scope *environment.DiscoveryScope, local action.SecretProvider) error {
	status, err := t.Discover(a.localSecretContext(ctx, t.Action(), nil, local), a.config.Environment, scope.Clone())
	if errors.Is(err, action.ErrSecretUnavailable) && a.missingSecrets(t.Action(), local) {
		// Missing managed values are an action blocker. Keep serving so the
		// synchronization request can obtain them and rediscover this action.
		status, err = action.Unavailable, nil
	}
	if err != nil {
		a.config.Logger.Warn("action discovery failed", "action_name", t.Action().Name, "error_type", fmt.Sprintf("%T", err))
		return err
	}
	a.config.Logger.Debug("action discovered", "action_name", t.Action().Name, "status", status)
	if status != action.Ready && status != action.Unavailable {
		return fmt.Errorf("action %q returned invalid discovery status %q", t.Action().Name, status)
	}
	return nil
}

// Work executes one externally selected action without a controller. Serve uses
// the same execution and artifact path. Each call gets a fresh command ID, as a
// controller dispatch would, so the action, its artifacts and the runtime see
// one execution identity. An optional runtime supplies the controller services
// the action may use; without one they are unavailable. Work is refused while
// the agent serves.
func (a *Agent) Work(ctx context.Context, call ActionCall, runtime ...Runtime) (ActionOutput, error) {
	if len(runtime) > 1 {
		return ActionOutput{}, errors.New("work accepts at most one runtime")
	}
	var local Runtime
	if len(runtime) == 1 {
		local = runtime[0]
	}
	return a.work(ctx, call, id.MessageID(), local, false, nil)
}

func (a *Agent) work(ctx context.Context, call ActionCall, commandID string, runtime Runtime, fromServer bool, announce func(context.Context, AgentSnapshot) error) (output ActionOutput, workErr error) {
	if err := a.claimAction(ctx, fromServer); err != nil {
		return ActionOutput{}, err
	}
	defer func() { <-a.actionGate }()
	if err := consumers.CheckCommandDeadline(ctx); err != nil {
		return ActionOutput{}, err
	}
	startedAt := time.Now()
	logger := a.config.Logger.With("action_name", call.ActionName, "command_id", commandID)
	logger.Info("action started")
	defer func() {
		if workErr != nil {
			logger.Warn("action failed", "error_type", fmt.Sprintf("%T", workErr), "duration_ms", time.Since(startedAt).Milliseconds())
		} else {
			logger.Info("action completed", "duration_ms", time.Since(startedAt).Milliseconds(), "artifact_count", len(output.Artifacts))
		}
	}()
	if err := call.Validate(); err != nil {
		return ActionOutput{}, err
	}
	executionContext, endContext := startExecution(ctx, call, commandID, fromServer)
	defer endContext()
	started := false
	workErr = a.stateChange(ctx, func(next *agentState) error {
		if next.status != AgentReady || next.serving && !fromServer {
			return errors.New("agent must be ready and available before working")
		}
		next.status = AgentWorking
		next.work = &Work{OperationID: call.OperationID, TaskID: call.TaskID,
			ActionName: call.ActionName, CommandID: commandID}
		started = true
		return nil
	}, announce)
	if started {
		defer func() {
			if err := a.finishState(ctx, AgentReady, announce); err != nil {
				workErr = errors.Join(workErr, err)
				output = ActionOutput{}
			}
		}()
	}
	if workErr != nil {
		return ActionOutput{}, workErr
	}
	if err := ctx.Err(); err != nil {
		return ActionOutput{}, err
	}
	for _, t := range a.config.Actions {
		description := a.describeAction(t.Action(), nil)
		if description.Name == call.ActionName {
			run := actionRun{executor: t, description: description, call: call, commandID: commandID,
				runtime: runtime, fromServer: fromServer, announce: announce, endContext: endContext}
			return a.runAction(ctx, executionContext, run)
		}
	}
	return ActionOutput{}, fmt.Errorf("unknown action: %s", call.ActionName)
}

// startExecution binds the execution identity and, for server operation work, a
// shared-data inbox. The returned function ends the execution context and inbox.
func startExecution(ctx context.Context, call ActionCall, commandID string, fromServer bool) (context.Context, func()) {
	executionContext := action.WithExecution(ctx, action.Execution{CommandID: commandID, OperationID: call.OperationID, TaskID: call.TaskID})
	executionContext, cancelExecution := context.WithCancel(executionContext)
	var sharedDataProvider action.SharedDataProvider
	var inbox *executionDataInbox
	if fromServer && call.OperationID != "" {
		if client, ok := ctx.Value(sharedDataClientKey{}).(*sharedDataClient); ok && client != nil {
			// Bind before announcing work so the controller can deliver immediately.
			inbox = client.bind(executionContext, commandID, call.OperationID, call.TaskID)
			sharedDataProvider = inbox
		}
	}
	endContext := func() {
		cancelExecution()
		if inbox != nil {
			inbox.close()
		}
	}
	return action.WithSharedData(executionContext, sharedDataProvider), endContext
}

// actionRun is one started execution of a described action.
type actionRun struct {
	executor    action.Executor
	description actionmodel.Action
	call        ActionCall
	commandID   string
	runtime     Runtime
	fromServer  bool
	announce    func(context.Context, AgentSnapshot) error
	endContext  func()
}

// runAction prepares the session, runs the action with its execution providers
// and packages the output. The execution ends before the output is checked.
func (a *Agent) runAction(ctx, executionContext context.Context, run actionRun) (ActionOutput, error) {
	call, description := run.call, run.description
	if err := a.prepareSession(ctx, call, run.commandID, run.fromServer, description.SessionMode); err != nil {
		return ActionOutput{}, err
	}
	var local Services
	closeLocal := func() {}
	if !run.fromServer {
		var err error
		execution := action.Execution{CommandID: run.commandID, OperationID: call.OperationID, TaskID: call.TaskID}
		if local, closeLocal, err = bindLocal(executionContext, run.runtime, execution, run.executor.Action()); err != nil {
			return ActionOutput{}, err
		}
	}
	defer closeLocal()
	if err := checkReady(run.executor, description, local.Secrets); err != nil {
		return ActionOutput{}, err
	}
	input := append(json.RawMessage(nil), call.Input...)
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	executionContext = a.withExecutionProviders(ctx, executionContext, call, run.commandID, description.Name, run.fromServer, local)
	executionContext = action.WithSession(executionContext, call.Session)
	var waits *workSecretWaits
	if run.fromServer {
		waits = &workSecretWaits{agent: a, context: executionContext, commandID: run.commandID,
			announce: run.announce, counts: make(map[string]int)}
	}
	endExecution := func() {
		run.endContext()
		waits.finish()
		closeLocal()
	}
	defer endExecution()
	result, err := run.executor.Run(a.localSecretContext(executionContext, description, waits, local.Secrets), input)
	endExecution()
	if err != nil {
		return ActionOutput{}, err
	}
	if err := ctx.Err(); err != nil {
		return ActionOutput{}, err
	}
	if result.Session != nil && (call.Session == nil || result.Session.Reference != call.Session.Reference) {
		return ActionOutput{}, errors.New("action returned a session outside its execution binding")
	}
	return a.packageOutput(ctx, call.ActionName, result, run.commandID)
}

// withExecutionProviders sets the checkpoint, outbound, question and log providers. Server
// work uses the clients the serving agent placed in ctx, and missing clients
// leave providers nil. Standalone work uses only its local services.
func (a *Agent) withExecutionProviders(ctx, executionContext context.Context, call ActionCall, commandID, actionName string, fromServer bool, local Services) context.Context {
	if fromServer {
		local = a.serverProviders(ctx, executionContext, call, commandID, actionName)
	} else {
		executionContext = action.WithSharedData(executionContext, local.SharedData)
	}
	executionContext = action.WithCheckpoints(executionContext, local.Checkpoints)
	executionContext = action.WithOutbound(executionContext, local.Outbound)
	executionContext = action.WithQuestions(executionContext, local.Questions)
	return action.WithLogs(executionContext, local.Logs)
}

// serverProviders builds providers from the clients the serving agent placed in ctx.
func (a *Agent) serverProviders(ctx, executionContext context.Context, call ActionCall, commandID, actionName string) (services Services) {
	if client, ok := ctx.Value(checkpointClientKey{}).(*checkpointClient); ok && client != nil {
		services.Checkpoints = &executionCheckpoints{client: client, lifetime: executionContext, commandID: commandID, operationID: call.OperationID, taskID: call.TaskID}
	}
	if client, ok := ctx.Value(questionClientKey{}).(*questionClient); ok && client != nil {
		services.Questions = &executionQuestions{client: client, lifetime: executionContext, commandID: commandID, operationID: call.OperationID, taskID: call.TaskID,
			deadline: consumers.CommandDeadline(executionContext)}
	}
	if client, ok := ctx.Value(logClientKey{}).(*logClient); ok && client != nil {
		services.Logs = &executionLogs{client: client, lifetime: executionContext, commandID: commandID, operationID: call.OperationID, taskID: call.TaskID, actionName: actionName}
	}
	if client, ok := ctx.Value(outboundClientKey{}).(*outboundClient); ok && client != nil && call.TaskID != "" {
		services.Outbound = &executionOutbound{client: client, lifetime: executionContext, agent: a, call: call, commandID: commandID}
	}
	return services
}

func (a *Agent) packageOutput(ctx context.Context, name string, result action.Result, commandID string) (ActionOutput, error) {
	if err := domain.ValidateObject(result.Output); err != nil {
		return ActionOutput{}, fmt.Errorf("action output: %w", err)
	}
	if err := actionmodel.ValidateNextActions(result.NextActions); err != nil {
		return ActionOutput{}, err
	}
	output := ActionOutput{ActionName: name, Output: bytes.Clone(result.Output), NextActions: actionmodel.CloneNextActions(result.NextActions)}
	if result.Session != nil {
		v := result.Session.Clone()
		if v.OwnerAgentID != a.ID() {
			return ActionOutput{}, errors.New("session belongs to another agent")
		}
		output.Session = &v
	}
	owner := artifacts.Owner{AgentID: a.ID(), ActionName: name, CommandID: commandID}
	for _, attachment := range result.Artifacts {
		ref, err := a.publishArtifact(ctx, attachment, owner)
		if err != nil {
			return ActionOutput{}, fmt.Errorf("%w: store attachment: %w", errArtifactPersistence, err)
		}
		output.Artifacts = append(output.Artifacts, ref)
	}
	if err := ctx.Err(); err != nil {
		return ActionOutput{}, err
	}
	if err := output.Validate(); err != nil {
		return ActionOutput{}, fmt.Errorf("invalid stored result: %w", err)
	}
	return output, nil
}

func (a *Agent) publishArtifact(ctx context.Context, source action.Artifact, owner artifacts.Owner) (artifacts.Artifact, error) {
	record := artifacts.Artifact{ID: id.ArtifactID(), Name: source.Name, AgentID: owner.AgentID,
		ActionName: owner.ActionName, CommandID: owner.CommandID, CreatedAt: time.Now().UTC(), Files: []artifacts.ArtifactFile{}}
	if err := record.Validate(); err != nil {
		return artifacts.Artifact{}, err
	}
	for _, file := range source.Files {
		if err := file.Validate(); err != nil {
			return artifacts.Artifact{}, err
		}
	}
	for _, sourceFile := range source.Files {
		file, err := a.config.ArtifactFileStore.Put(ctx, record.ID, sourceFile)
		if err != nil {
			return artifacts.Artifact{}, err
		}
		record.Files = append(record.Files, file)
	}
	if err := record.Validate(); err != nil {
		return artifacts.Artifact{}, err
	}
	return record, nil
}
