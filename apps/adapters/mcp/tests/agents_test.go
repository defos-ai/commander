package mcp_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/defos-ai/commander/apps/adapters/mcp/tests/fixtures"
	"github.com/defos-ai/commander/framework/domain/actions"
	"github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAgentsAndActions(t *testing.T) {
	a := fixtures.Connect(t)
	var list struct {
		Agents []agents.Agent `json:"agents"`
	}
	a.Call("list_agents", fixtures.Object{}, &list)
	var catalog struct {
		Actions []actions.Action `json:"actions"`
	}
	a.Call("list_actions", fixtures.Object{}, &catalog)
	expectedCatalog := map[string]bool{}
	var exampleID string
	for _, agent := range list.Agents {
		if agent.Stale {
			t.Fatalf("incomplete/stale agent: %+v", agent)
		}
		var names []string
		for _, action := range agent.Actions {
			names = append(names, action.Name)
			expectedCatalog[action.Name] = true
			if action.Name == "build-agent" || action.Name == "publish-agent" || action.Name == "release-agent" {
				secret := "OPENAI_API_KEY"
				if action.Name != "build-agent" {
					secret = "GITHUB_TOKEN"
				}
				if action.Status != actions.Unavailable || !slices.Equal(action.RequiredSecrets, []string{secret}) || len(action.MissingRequirements) != 1 || action.MissingRequirements[0].Kind != actions.SecretRequirement || action.MissingRequirements[0].Name != secret {
					t.Fatalf("builder tools must be installed while its managed key remains missing: %+v", action)
				}
			} else if action.Status != actions.Ready {
				t.Fatalf("Compose must prepare dependencies: %s: %+v", agent.ID, action)
			}
		}
		slices.Sort(names)
		if !slices.Equal(names, fixtures.ExpectedAgentActions(string(agent.Type))) {
			t.Fatalf("agent advertises the wrong capabilities: %+v", agent)
		}
		if agent.Type == "example-agent" {
			exampleID = agent.ID
		}
	}
	if len(catalog.Actions) != len(expectedCatalog) {
		t.Fatalf("catalog does not match registered capabilities: %+v", catalog)
	}
	for _, action := range catalog.Actions {
		if !expectedCatalog[action.Name] {
			t.Fatalf("catalog contains unadvertised action: %+v", action)
		}
	}
	var detail agents.Agent
	a.Call("describe_agent", fixtures.Object{"agent_id": exampleID}, &detail)
	if detail.ID != exampleID || detail.Status != agents.AgentReady {
		t.Fatalf("agent query lost identity or readiness: %+v", detail)
	}
	var action actions.Action
	a.Call("describe_action", fixtures.Object{"agent_id": detail.ID, "action_name": "write-hn-digest"}, &action)
	if len(action.InputSchema) == 0 || len(action.OutputSchema) == 0 || action.Status != actions.Ready {
		t.Fatalf("missing schema or readiness: %+v", action)
	}
	for _, query := range []struct {
		name string
		args fixtures.Object
	}{
		{"list_agents", fixtures.Object{}},
		{"list_actions", fixtures.Object{}},
		{"describe_agent", fixtures.Object{"agent_id": exampleID}},
		{"describe_action", fixtures.Object{"agent_id": exampleID, "action_name": "write-hn-digest"}},
	} {
		var raw json.RawMessage
		a.Call(query.name, query.args, &raw)
		if strings.Contains(string(raw), `"required_permissions"`) || strings.Contains(string(raw), `"granted_permissions"`) {
			t.Fatalf("%s still publishes application action permissions: %s", query.name, raw)
		}
	}

	tools, err := a.Session.ListTools(a.Context, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		switch tool.Name {
		case "run_action", "discover_actions":
			t.Errorf("direct agent execution is exposed to the model: %s", tool.Name)
		case "assign_task", "resolve_continuation":
			schema, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(schema), `"agent_id"`) {
				t.Errorf("%s allows the caller to select an agent: %s", tool.Name, schema)
			}
		}
	}
	for _, name := range []string{"run_action", "discover_actions"} {
		invalid := fixtures.OpenSession(t)
		_, err := invalid.Session.CallTool(invalid.Context, &mcp.CallToolParams{Name: name, Arguments: fixtures.Object{"agent_id": detail.ID}})
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "unknown tool") {
			t.Errorf("%s should be unavailable, got %v", name, err)
		}
	}

	var stopped struct {
		Agents []agents.Agent     `json:"agents"`
		Errors []agents.StopError `json:"errors"`
	}
	a.Call("stop_agent", fixtures.Object{"selector": fixtures.Object{"ids": []string{detail.ID}, "type": "spawner-agent"}}, &stopped)
	if stopped.Agents == nil || len(stopped.Agents) != 0 || len(stopped.Errors) != 1 ||
		stopped.Errors[0] != (agents.StopError{ID: detail.ID, Error: "agent_not_matched"}) {
		t.Fatalf("stop selector did not intersect the example ID with the different agent type: %+v", stopped)
	}
	var unchanged agents.Agent
	a.Call("describe_agent", fixtures.Object{"agent_id": detail.ID}, &unchanged)
	if unchanged.Status != agents.AgentReady || unchanged.StopCommandID != "" {
		t.Fatalf("nonmatching stop selector changed the example agent: %+v", unchanged)
	}

	op := a.Start("Agent query fixture")
	assertAgentSelectionRejected(t, "assign_task", fixtures.Object{"operation_id": op.ID, "agent_id": detail.ID, "action_name": "write-hn-digest", "input": fixtures.StoryBatch("Hacker News fixture")})
	if len(a.Get(op.ID).Tasks) != 0 {
		t.Fatal("rejected request created work")
	}
	assigned := a.Task(op.ID, "write-hn-digest", fixtures.StoryBatch("Hacker News fixture"))
	settled := a.Wait(op.ID, allTasksSucceeded)
	task := settled.Tasks[0]
	if task.ID != assigned.ID || task.AgentID == "" || task.Result == nil || len(task.Result.Output) == 0 {
		t.Fatalf("tracked action lost its executor or result: %+v", task)
	}
	knownAgent := false
	for _, agent := range list.Agents {
		knownAgent = knownAgent || agent.ID == task.AgentID && agent.Type == "example-agent"
	}
	if !knownAgent {
		t.Fatalf("controller selected an unannounced or incapable agent: %s", task.AgentID)
	}
	var idle agents.Agent
	a.Call("describe_agent", fixtures.Object{"agent_id": task.AgentID}, &idle)
	if idle.Status != agents.AgentReady || idle.Work != nil {
		t.Fatalf("completed action still reported as current work: %+v", idle)
	}
	var saved operations.Task
	a.Call("get_task", fixtures.Object{"operation_id": op.ID, "task_id": task.ID}, &saved)
	if saved.AgentID != task.AgentID {
		t.Fatalf("task query lost executor: %+v", saved)
	}
	a.Resolve(op.ID, *fixtures.ModelDecision(settled), []fixtures.Object{})
	a.Call("complete_operation", fixtures.Object{"operation_id": op.ID, "output": fixtures.Object{"summary": "Tracked action reviewed"}}, nil)
}

func assertAgentSelectionRejected(t *testing.T, name string, args fixtures.Object) {
	t.Helper()
	invalid := fixtures.OpenSession(t)
	_, err := invalid.Session.CallTool(invalid.Context, &mcp.CallToolParams{Name: name, Arguments: args})
	if err == nil || !strings.Contains(err.Error(), "agent_id") {
		t.Fatalf("%s should reject agent_id, got %v", name, err)
	}
}
