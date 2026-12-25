package host

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/defos-ai/commander/framework/controller"
	fsactions "github.com/defos-ai/commander/providers/fs/actions"
	fsagents "github.com/defos-ai/commander/providers/fs/agents"
	fsartifacts "github.com/defos-ai/commander/providers/fs/artifacts"
	fsexecutions "github.com/defos-ai/commander/providers/fs/executions"
	fsmissions "github.com/defos-ai/commander/providers/fs/missions"
	fsoperations "github.com/defos-ai/commander/providers/fs/operations"
	fsreports "github.com/defos-ai/commander/providers/fs/reports"
)

// controllerConfig holds the stores every controller needs, on the same files as
// an API started with LocalArgs.
func controllerConfig(t *testing.T, root string) controller.ControllerConfig {
	t.Helper()
	database := filepath.Join(root, "database")
	config := controller.ControllerConfig{TaskTimeout: 20 * time.Second, LeaseSweepInterval: 30 * time.Millisecond}
	var err error
	config.MissionStore, err = fsmissions.NewMissionFsStore(database)
	require(t, err)
	config.OperationStore, err = fsoperations.NewOperationFsStore(database)
	require(t, err)
	config.ExecutionStore, err = fsexecutions.NewExecutionFsStore(database)
	require(t, err)
	config.AgentStore, err = fsagents.NewAgentFsStore(database)
	require(t, err)
	config.ActionStore, err = fsactions.NewActionFsStore(database)
	require(t, err)
	config.ArtifactStore, err = fsartifacts.NewArtifactFsStore(database)
	require(t, err)
	config.ReportStore, err = fsreports.NewReportFsStore(filepath.Join(root, "storage"))
	require(t, err)
	return config
}
