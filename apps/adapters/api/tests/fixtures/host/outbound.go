package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/defos-ai/commander/apps/adapters/api/models"
	"github.com/defos-ai/commander/apps/adapters/api/tests/fakes"
	"github.com/defos-ai/commander/framework/agent"
	"github.com/defos-ai/commander/framework/agent/action"
	"github.com/defos-ai/commander/framework/controller"
	"github.com/defos-ai/commander/framework/domain/outbound"
	fsartifacts "github.com/defos-ai/commander/providers/fs/artifacts"
	fscomms "github.com/defos-ai/commander/providers/fs/comms"
	fsoutbound "github.com/defos-ai/commander/providers/fs/outbound"
)

const OutboundAgentID = "reporting-agent-00000001"

// OutboundStack runs an agent that reports to a consumer outside Commander. Its
// controller can stop and start again on the same state.
type OutboundStack struct {
	API           *API
	Reporter      *fakes.OutboundReporter
	Consumer      *fakes.OutboundConsumer
	Store         outbound.Store
	Context       context.Context
	SaveOnly      bool
	TaskTimeout   time.Duration // of the next controller
	cancel        context.CancelFunc
	root          string
	operationID   string
	controller    *controller.Controller
	controllerBus *fscomms.FsBus
	agentBus      *fscomms.FsBus
	agentDone     chan error
}

// NewOutboundStack starts an operation of a mission with the reporting action.
func NewOutboundStack(t *testing.T) *OutboundStack {
	t.Helper()
	fixture := New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	stack := &OutboundStack{Context: ctx, cancel: cancel, root: fixture.Root, TaskTimeout: 20 * time.Second,
		Reporter: fakes.NewOutboundReporter(), Consumer: &fakes.OutboundConsumer{}}
	t.Cleanup(func() { stack.close(t) })
	var err error
	stack.Store, err = fsoutbound.NewOutboundFsStore(filepath.Join(fixture.Root, "database"))
	require(t, err)
	stack.StartController(t, stack.Store)
	stack.API = Start(t, fixture.LocalArgs())
	stack.startAgent(t)
	mission := models.CreateMissionRequest{Name: "report-observations", Objectives: []string{"Report what the agent observes."},
		RequiredActions: []string{fakes.ReportAction}, InputSchema: json.RawMessage(`{}`), OutputSchema: json.RawMessage(`{}`)}
	stack.post(t, "/api/v1/missions", mission, nil)
	var operation models.OperationResponse
	stack.post(t, "/api/v1/operations", models.StartOperationRequest{MissionName: mission.Name, Input: json.RawMessage(`{}`)}, &operation)
	stack.operationID = operation.ID
	return stack
}

// StartController accepts messages only with a store for them.
func (s *OutboundStack) StartController(t *testing.T, store outbound.Store) {
	t.Helper()
	bus, err := fscomms.NewFsBus(filepath.Join(s.root, "bus"))
	require(t, err)
	s.controllerBus = bus
	config := controllerConfig(t, s.root)
	config.TaskTimeout = s.TaskTimeout
	if store != nil {
		config.OutboundStore = store
		if !s.SaveOnly {
			config.OutboundPublisher = s.Consumer
		}
	}
	s.controller, err = controller.NewController(s.Context, bus, config)
	require(t, err)
}

func (s *OutboundStack) StopController(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.controller.Close(ctx); err != nil {
		t.Errorf("reporting controller did not stop: %v", err)
	}
	s.controller = nil
	require(t, s.controllerBus.Close())
	s.controllerBus = nil
}

func (s *OutboundStack) startAgent(t *testing.T) {
	t.Helper()
	bus, err := fscomms.NewFsBus(filepath.Join(s.root, "bus"))
	require(t, err)
	s.agentBus = bus
	files, err := fsartifacts.NewArtifactFileFsStore(filepath.Join(s.root, "storage"))
	require(t, err)
	heartbeat := 100 * time.Millisecond
	runtime, err := agent.NewAgent(agent.AgentConfig{
		ID: OutboundAgentID, Type: "reporting-agent", MessageTypes: []string{fakes.ReportedType}, Actions: []action.Executor{s.Reporter},
		ArtifactFileStore: files, HeartbeatInterval: &heartbeat, Server: agent.ServerInfo{Hostname: "outbound-fixture", IPAddress: "127.0.0.1"},
	})
	require(t, err)
	s.agentDone = make(chan error, 1)
	go func() { s.agentDone <- runtime.Serve(s.Context, bus, nil) }()
	s.Await(t, func() bool { return s.Agent(t).Status == "ready" })
}

func (s *OutboundStack) Agent(t *testing.T) models.AgentResponse {
	t.Helper()
	response := s.API.Request(t, http.MethodGet, "/api/v1/agents/"+OutboundAgentID, Authenticate)
	var observed models.AgentResponse
	if response.Status == http.StatusOK {
		require(t, json.Unmarshal([]byte(response.Body), &observed))
	}
	return observed
}

// Report assigns a task that sends one message.
func (s *OutboundStack) Report(t *testing.T, report fakes.Report) models.TaskResponse {
	t.Helper()
	input, err := json.Marshal(report)
	require(t, err)
	var task models.TaskResponse
	s.post(t, "/api/v1/operations/"+s.operationID+"/tasks", models.AssignTaskRequest{ActionName: fakes.ReportAction, Input: input}, &task)
	return task
}

func (s *OutboundStack) Task(t *testing.T, taskID string) models.TaskResponse {
	t.Helper()
	var task models.TaskResponse
	response := s.API.Request(t, http.MethodGet, "/api/v1/operations/"+s.operationID+"/tasks/"+taskID, Authenticate)
	require(t, json.Unmarshal([]byte(response.Body), &task))
	return task
}

// Outcome waits for the task and returns the error that its action got.
func (s *OutboundStack) Outcome(t *testing.T, taskID string) string {
	t.Helper()
	var task models.TaskResponse
	s.Await(t, func() bool {
		task = s.Task(t, taskID)
		if task.Status == "failed" || task.Status == "interrupted" {
			t.Fatalf("reporting task ended early: %+v", task)
		}
		return task.Status == "succeeded"
	})
	return reported(t, task)
}

// LateOutcome is Outcome for a task that was interrupted before.
func (s *OutboundStack) LateOutcome(t *testing.T, taskID string) string {
	t.Helper()
	var task models.TaskResponse
	s.Await(t, func() bool {
		task = s.Task(t, taskID)
		return task.Status == "succeeded"
	})
	return reported(t, task)
}

func reported(t *testing.T, task models.TaskResponse) string {
	t.Helper()
	var outcome struct {
		Error string `json:"error"`
	}
	require(t, json.Unmarshal(task.Result.Output, &outcome))
	return outcome.Error
}

// Cancel ends the operation.
func (s *OutboundStack) Cancel(t *testing.T) {
	t.Helper()
	response := s.API.Request(t, http.MethodPost, "/api/v1/operations/"+s.operationID+"/cancel", Authenticate)
	if response.Status != http.StatusOK {
		t.Fatalf("cancel operation: %d %s", response.Status, response.Body)
	}
}

// AwaitFinished waits for Commander's own messages about a task.
func (s *OutboundStack) AwaitFinished(t *testing.T, taskID string, count int) []outbound.Message {
	t.Helper()
	var finished []outbound.Message
	s.Await(t, func() bool {
		finished = slices.DeleteFunc(s.Consumer.Finished(), func(message outbound.Message) bool { return message.TaskID != taskID })
		return len(finished) >= count
	})
	return finished
}

func (s *OutboundStack) AwaitReceived(t *testing.T, count int) []outbound.Message {
	t.Helper()
	s.Await(t, func() bool { return len(s.Consumer.Received()) >= count })
	return s.Consumer.Received()
}

func (s *OutboundStack) Await(t *testing.T, ready func() bool) {
	t.Helper()
	for !ready() {
		select {
		case <-time.After(10 * time.Millisecond):
		case <-s.Context.Done():
			t.Fatal("outbound fixture did not finish within its lifetime")
		}
	}
}

func (s *OutboundStack) post(t *testing.T, path string, body, result any) {
	t.Helper()
	data, err := json.Marshal(body)
	require(t, err)
	response := s.API.Request(t, http.MethodPost, path, Authenticate, SecretBody(string(data), "application/json"))
	if response.Status != http.StatusCreated {
		t.Fatalf("%s: %d %s", path, response.Status, response.Body)
	}
	if result != nil {
		require(t, json.Unmarshal([]byte(response.Body), result))
	}
}

func (s *OutboundStack) close(t *testing.T) {
	t.Helper()
	s.Reporter.Release()
	if s.API != nil {
		s.API.Stop(t)
	}
	s.cancel()
	if s.agentDone != nil {
		select {
		case err := <-s.agentDone:
			if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("reporting agent did not stop cleanly: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("reporting agent did not stop")
		}
		require(t, s.agentBus.Close())
	}
	if s.controller != nil {
		s.StopController(t)
	}
}

func require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
