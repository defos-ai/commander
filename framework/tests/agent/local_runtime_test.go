package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/defos-ai/commander/framework/agent"
	"github.com/defos-ai/commander/framework/agent/action"
	agentevents "github.com/defos-ai/commander/framework/comms/clients/agent/events"
	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/id"
	fakes "github.com/defos-ai/commander/framework/tests/fakes/agent"
	fixtures "github.com/defos-ai/commander/framework/tests/fixtures/agent"
)

func TestLocalRuntimeSuppliesControllerServicesToWork(t *testing.T) {
	logs := fakes.NewLogProvider(nil)
	runtime := &fakes.ClosingRuntime{LocalRuntime: agent.LocalRuntime{
		Questions: fakes.QuestionProvider(func(_ context.Context, key, _ string, _ []string) (operations.Question, error) {
			return operations.Question{Status: operations.QuestionAnswered, Key: key, Text: "Continue?",
				Options: []string{"Yes", "No"}, Answer: "Yes", AnsweredBy: operations.AnswerOperator}, nil
		}),
		Logs:        logs,
		Checkpoints: fakes.NewMemoryCheckpoints(),
		SharedData: fakes.SharedDataProvider(func(context.Context) (agentevents.SharedData, error) {
			return agentevents.SharedData{Source: agentevents.SharedDataSource{AgentID: "scanner-agent-00000001",
				CommandID: id.MessageID(), ActionName: "scan", OperationID: id.OperationID(), TaskID: id.TaskID()},
				Result: json.RawMessage(`{"target":"local"}`)}, nil
		}),
	}}
	var answer string
	var checkpoint, shared json.RawMessage
	worker := fixtures.LocalAgent(t, nil, func(ctx context.Context) error {
		question, err := action.Question(ctx, "confirm", "Continue?", "Yes", "No")
		if err != nil {
			return err
		}
		answer = question.Answer
		if err := action.Log(ctx, "scanning"); err != nil {
			return err
		}
		if err := action.SaveCheckpoint(ctx, "progress", json.RawMessage(`{"step":1}`)); err != nil {
			return err
		}
		if checkpoint, _, err = action.LoadCheckpoint(ctx, "progress"); err != nil {
			return err
		}
		data, err := action.ReceiveSharedData(ctx)
		shared = data.Result
		return err
	})

	_, err := worker.Work(t.Context(), agent.ActionCall{ActionName: fixtures.LocalActionName}, runtime)

	if err != nil {
		t.Fatal(err)
	}
	if answer != "Yes" || string(checkpoint) != `{"step":1}` || string(shared) != `{"target":"local"}` {
		t.Fatalf("action did not use local services: answer=%q checkpoint=%s shared=%s", answer, checkpoint, shared)
	}
	if calls := logs.Calls(); len(calls) != 1 || calls[0].Message != "scanning" {
		t.Fatalf("local logs = %+v", calls)
	}
	if len(runtime.Bound) != 1 || runtime.Closed() != 1 {
		t.Fatalf("runtime bound %d executions and closed %d", len(runtime.Bound), runtime.Closed())
	}
}

func TestLocalWorkGivesEachCallItsOwnCommandID(t *testing.T) {
	logs := fakes.NewLogProvider(nil)
	checkpoints := fakes.NewMemoryCheckpoints()
	runtime := &fakes.ClosingRuntime{LocalRuntime: agent.LocalRuntime{Logs: logs, Checkpoints: checkpoints}}
	var seen []string
	var resumed []bool
	worker := fixtures.LocalAgent(t, nil, func(ctx context.Context) error {
		execution, _ := action.ExecutionFromContext(ctx)
		seen = append(seen, execution.CommandID)
		_, found, err := action.LoadCheckpoint(ctx, "progress")
		if err != nil {
			return err
		}
		resumed = append(resumed, found)
		if err := action.SaveCheckpoint(ctx, "progress", json.RawMessage(`{"step":1}`)); err != nil {
			return err
		}
		return action.Log(ctx, "checked")
	})

	for range 2 {
		if _, err := worker.Work(t.Context(), agent.ActionCall{ActionName: fixtures.LocalActionName}, runtime); err != nil {
			t.Fatal(err)
		}
	}

	if len(seen) != 2 || !id.Valid(seen[0]) || !id.Valid(seen[1]) || seen[0] == seen[1] {
		t.Fatalf("command IDs = %q, want two distinct IDs", seen)
	}
	if len(runtime.Bound) != 2 || runtime.Bound[0].CommandID != seen[0] || runtime.Bound[1].CommandID != seen[1] {
		t.Fatalf("runtime bound %+v for command IDs %q", runtime.Bound, seen)
	}
	if resumed[0] || resumed[1] || len(checkpoints.CommandIDs()) != 2 {
		t.Fatalf("checkpoints shared across calls: resumed=%v keys=%q", resumed, checkpoints.CommandIDs())
	}
	calls := logs.Calls()
	for i, call := range calls {
		if execution, _ := action.ExecutionFromContext(call.Context); execution.CommandID != seen[i] {
			t.Fatalf("log %d command ID = %q, want %q", i, execution.CommandID, seen[i])
		}
	}
	if len(calls) != 2 {
		t.Fatalf("local logs = %+v", calls)
	}
}

func TestLocalSecretsAreLimitedToDeclaredNames(t *testing.T) {
	secrets := fakes.MapSecrets{"TOKEN": "local-token", "OTHER": "undeclared"}
	var token string
	var undeclared error
	worker := fixtures.LocalAgent(t, []string{"TOKEN"}, func(ctx context.Context) error {
		value, err := action.Secret(ctx, "TOKEN")
		if err != nil {
			return err
		}
		token = string(value)
		_, undeclared = action.Secret(ctx, "OTHER")
		return nil
	})

	_, err := worker.Work(t.Context(), agent.ActionCall{ActionName: fixtures.LocalActionName}, agent.LocalRuntime{Secrets: secrets})

	if err != nil {
		t.Fatal(err)
	}
	if token != "local-token" {
		t.Fatalf("declared secret = %q", token)
	}
	if !errors.Is(undeclared, action.ErrSecretUnavailable) {
		t.Fatalf("undeclared secret error = %v", undeclared)
	}
}

func TestLocalWorkRefusesActionMissingDeclaredSecrets(t *testing.T) {
	ran := false
	worker := fixtures.LocalAgent(t, []string{"TOKEN", "API_KEY"}, func(context.Context) error {
		ran = true
		return nil
	})

	_, err := worker.Work(t.Context(), agent.ActionCall{ActionName: fixtures.LocalActionName},
		agent.LocalRuntime{Secrets: fakes.MapSecrets{"TOKEN": "local-token"}})

	if !errors.Is(err, action.ErrSecretUnavailable) || !strings.Contains(err.Error(), "API_KEY") || strings.Contains(err.Error(), "local-token") {
		t.Fatalf("missing secret error = %v", err)
	}
	if ran {
		t.Fatal("action ran without its declared secrets")
	}
}

func TestDescribeReportsReadinessFromLocalSecrets(t *testing.T) {
	worker := fixtures.LocalAgent(t, []string{"TOKEN"}, func(context.Context) error { return nil })

	controller := worker.Describe().Actions[0]
	local := worker.Describe(agent.LocalRuntime{Secrets: fakes.MapSecrets{"TOKEN": "local-token"}}).Actions[0]
	missing := worker.Describe(agent.LocalRuntime{Secrets: fakes.MapSecrets{}}).Actions[0]

	if controller.Status != action.Unavailable {
		t.Fatalf("without a runtime, status = %q", controller.Status)
	}
	if local.Status != action.Ready || len(local.MissingRequirements) != 0 {
		t.Fatalf("with local secrets, status = %q missing = %+v", local.Status, local.MissingRequirements)
	}
	if missing.Status != action.Unavailable || len(missing.MissingRequirements) != 1 || missing.MissingRequirements[0].Name != "TOKEN" {
		t.Fatalf("with an empty runtime, status = %q missing = %+v", missing.Status, missing.MissingRequirements)
	}
}

func TestDiscoveryReadsLocalSecrets(t *testing.T) {
	executor := fakes.NewContextSecretAction(true)
	worker := fixtures.StateAgent(t, executor)
	runtime := agent.LocalRuntime{Secrets: fakes.MapSecrets{"TOKEN": "local-token"}}

	err := worker.DiscoverActions(t.Context(), nil, runtime)

	if err != nil {
		t.Fatal(err)
	}
	if status := worker.Describe(runtime).Actions[0].Status; status != action.Ready {
		t.Fatalf("discovered status = %q", status)
	}
	if _, err := worker.Work(t.Context(), agent.ActionCall{ActionName: "build"}, runtime); err != nil {
		t.Fatal(err)
	}
}
