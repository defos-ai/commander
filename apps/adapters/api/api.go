package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/defos-ai/commander/apps/adapters/api/endpoints"
	agentendpoints "github.com/defos-ai/commander/apps/adapters/api/endpoints/agents"
	operationendpoints "github.com/defos-ai/commander/apps/adapters/api/endpoints/operations"
	secretendpoints "github.com/defos-ai/commander/apps/adapters/api/endpoints/secrets"
	controllercommands "github.com/defos-ai/commander/framework/comms/clients/controller/commands"
	"github.com/defos-ai/commander/framework/domain/actions"
	"github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/controllers"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/missions"
	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/domain/reports"
	"github.com/defos-ai/commander/framework/domain/secrets"
	"github.com/defos-ai/commander/framework/domain/sessions"
	secretservice "github.com/defos-ai/commander/framework/secrets"
	frameworktesting "github.com/defos-ai/commander/framework/testing"
)

type Config struct {
	SessionStore       sessions.Store
	Security           SecurityConfig
	Deployment         DeploymentConfig
	SwaggerEnabled     bool
	Operations         controllercommands.Operations
	AgentCommands      controllercommands.Controller
	MissionStore       missions.MissionStore
	OperationStore     operations.OperationStore
	ExecutionStore     executions.ExecutionStore
	AgentStore         agents.AgentStore
	ControllerStore    controllers.ControllerStore
	ActionStore        actions.ActionStore
	ReportStore        reports.ReportStore
	ArtifactStore      artifacts.ArtifactStore
	ArtifactFileStore  artifacts.ArtifactFileStore
	SecretService      *secretservice.Service
	SecretRequestStore secrets.RequestStore
	SecretRequests     controllercommands.SecretRequests
	TestCleaner        frameworktesting.TestCleaner
}

func NewHandler(config Config) (http.Handler, error) {
	security, err := newSecurity(config.Security)
	if err != nil {
		return nil, err
	}
	if err := config.Deployment.Validate(); err != nil {
		return nil, err
	}
	if err := config.validateStores(); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	about := config.Deployment.response()
	mux.HandleFunc("GET /aboutz", func(w http.ResponseWriter, _ *http.Request) {
		endpoints.WriteJSON(w, http.StatusOK, about)
	})
	registerResources(mux, config)
	if config.SwaggerEnabled {
		if err := registerDocumentation(mux); err != nil {
			return nil, err
		}
	}
	registerHealth(mux, config.MissionStore)
	return security.protect(mux), nil
}

func (c Config) validateStores() error {
	if c.Operations == nil || c.MissionStore == nil || c.OperationStore == nil || c.ExecutionStore == nil ||
		c.AgentStore == nil || c.ControllerStore == nil || c.ActionStore == nil || c.ReportStore == nil ||
		c.ArtifactStore == nil || c.ArtifactFileStore == nil {
		return errors.New("API requires controller commands and mission, operation, execution, agent, controller, action, report, artifact metadata and artifact file stores")
	}
	return nil
}

func registerResources(mux *http.ServeMux, config Config) {
	endpoints.RegisterMissions(mux, config.MissionStore)
	endpoints.RegisterActions(mux, config.ActionStore)
	agentendpoints.Register(mux, config.AgentStore)
	agentendpoints.RegisterCommands(mux, config.AgentCommands)
	endpoints.RegisterSessions(mux, config.SessionStore, config.AgentStore, config.Operations)
	endpoints.RegisterControllers(mux, config.ControllerStore)
	endpoints.RegisterReports(mux, config.ReportStore)
	endpoints.RegisterArtifacts(mux, config.ArtifactStore, config.ArtifactFileStore)
	operationendpoints.Register(mux, config.OperationStore, config.ReportStore, config.AgentStore, config.ExecutionStore, config.Operations)
	secretendpoints.Register(mux, config.SecretService)
	secretendpoints.RegisterRequests(mux, config.SecretService, config.SecretRequestStore, config.SecretRequests)
	if os.Getenv("ENV") == "tests" && config.TestCleaner != nil {
		endpoints.RegisterTestCleanup(mux, config.TestCleaner)
	}
}

func registerHealth(mux *http.ServeMux, store missions.MissionStore) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeHealth(w, http.StatusOK, "ok")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		// The bus has no health-check contract. This probe checks the metadata
		// database; it does not assert controller availability or file-store health.
		if _, err := store.List(ctx); err != nil {
			writeHealth(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		writeHealth(w, http.StatusOK, "ok")
	})
}

func writeHealth(w http.ResponseWriter, status int, value string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, "{\"status\":\""+value+"\"}\n")
}
