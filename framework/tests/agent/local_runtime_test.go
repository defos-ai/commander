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
