package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	builder "github.com/defos-ai/commander/apps/agents/builder"
	agents "github.com/defos-ai/commander/framework/agent"
	"github.com/defos-ai/commander/framework/agent/action"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/sessions"
	"github.com/defos-ai/commander/framework/host"
	"github.com/defos-ai/commander/framework/id"
)

const serviceName = "commander-" + string(builder.AgentType)

// Run installs no signal handlers; Main adds process-level shutdown handling.
func Run(ctx context.Context, args []string, stderr io.Writer) (result error) {
	if stderr == nil {
		stderr = io.Discard
	}
	configuration, err := parseConfig(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	logger, err := host.NewLogger(stderr, configuration.logLevel, configuration.logFormat)
	if err != nil {
		return err
	}
	agentID, err := resolveAgentID(configuration.agentID)
	if err != nil {
		return err
	}
	logger = logger.With("service", serviceName, "agent_type", builder.AgentType, "agent_id", agentID)
	defer func() {
		if result != nil && !cancellationOnly(result) {
			logger.Error("agent stopped with error", "error", result)
		} else {
			logger.Info("agent stopped")
		}
	}()
	dependencies, err := openDependencies(ctx, configuration)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, dependencies.Close()) }()
	actions, workspaces, err := selectActions(configuration, dependencies.ArtifactFileStore)
	if err != nil {
		return err
	}
	agent, err := builder.NewAgent(agents.AgentConfig{
		ID:                agentID,
		Actions:           actions,
		Sessions:          workspaces,
		ArtifactFileStore: dependencies.ArtifactFileStore,
		Logger:            logger,
		HeartbeatInterval: &configuration.heartbeatInterval,
		Secrets:           configuration.secrets,
	}, configuration.workspaceDir)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	logger.Info("agent starting", "heartbeat_interval", configuration.heartbeatInterval)
	return agent.Serve(ctx, dependencies.Bus, configuration.scope)
}

// resolveAgentID keeps a configured ID and otherwise generates a fresh one.
func resolveAgentID(configured string) (string, error) {
	if configured != "" {
		return configured, nil
	}
	return id.AgentID(string(builder.AgentType))
}

// selectActions builds the catalog unless actions were explicitly set empty,
// then keeps only explicitly named actions in the requested order. The
// workspace provider is returned whenever the catalog was built.
func selectActions(configuration config, store artifacts.ArtifactFileStore) ([]action.Executor, sessions.Provider, error) {
	actions := []action.Executor{}
	var workspaces sessions.Provider
	if configuration.actionNames == nil || len(configuration.actionNames) > 0 {
		var err error
		actions, workspaces, err = builder.NewActions(configuration.workspaceDir, store, configuration.defaultVisibility)
		if err != nil {
			return nil, nil, err
		}
	}
	if configuration.actionNames == nil {
		return actions, workspaces, nil
	}
	selected := make([]action.Executor, 0, len(configuration.actionNames))
	for _, name := range configuration.actionNames {
		for _, instance := range actions {
			if instance.Action().Name == name {
				selected = append(selected, instance)
				break
			}
		}
	}
	return selected, workspaces, nil
}

func Main(args []string, stderr io.Writer) int {
	if stderr == nil {
		stderr = io.Discard
	}
	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// NotifyContext supplies a descriptive signal cause in newer Go versions.
	// Translate process signals at this boundary into ordinary cancellation,
	// without changing Run's handling of caller causes or joined cleanup errors.
	ctx, cancel := context.WithCancel(context.WithoutCancel(signalCtx))
	stopForwarding := context.AfterFunc(signalCtx, cancel)
	defer func() {
		stopForwarding()
		cancel()
	}()
	if err := Run(ctx, args, stderr); err != nil {
		if ctx.Err() != nil && cancellationOnly(err) {
			return 0
		}
		fmt.Fprintln(stderr, serviceName+":", err)
		return 1
	}
	return 0
}

// A signal is a normal shutdown only when it is the sole cause of failure.
// Joined persistence or transport errors must still fail the CLI.
func cancellationOnly(err error) bool {
	if err == context.Canceled {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !cancellationOnly(child) {
				return false
			}
		}
		return true
	}
	if inner := errors.Unwrap(err); inner != nil {
		return cancellationOnly(inner)
	}
	return false
}
