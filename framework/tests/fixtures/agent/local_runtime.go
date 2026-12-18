package fixtures

import (
	"context"
	"testing"

	"github.com/defos-ai/commander/framework/agent"
	"github.com/defos-ai/commander/framework/agent/action"
	"github.com/defos-ai/commander/framework/domain/actions"
)

const LocalActionName = "local"

// LocalAgent returns a discovered agent with one action that declares secrets.
func LocalAgent(t *testing.T, requiredSecrets []string, run func(context.Context) error) *agent.Agent {
	t.Helper()
	executor, err := action.NewFunc(action.FuncConfig[struct{}, struct{}]{
		Action: actions.Action{Name: LocalActionName, RequiredSecrets: requiredSecrets},
		Run: func(ctx context.Context, _ struct{}) (struct{}, error) {
			return struct{}{}, run(ctx)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime := StateAgent(t, executor)
	if err := runtime.DiscoverActions(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	return runtime
}
