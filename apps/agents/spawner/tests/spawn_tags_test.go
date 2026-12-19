package packages_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/defos-ai/commander/apps/agents/spawner/actions"
	"github.com/defos-ai/commander/apps/agents/spawner/tests/fakes"
	"github.com/defos-ai/commander/apps/agents/spawner/tests/fixtures"
	"github.com/defos-ai/commander/framework/agent/action"
	"github.com/defos-ai/commander/framework/agent/packages"
)

func TestSpawnAgentTagProposesOneLaunchPerTaggedSource(t *testing.T) {
	ctx := action.WithExecution(t.Context(), fixtures.SourceApprovalExecution())
	launcher := fakes.NewActionLauncher(fakes.ActionLauncherConfig{Result: fixtures.SpawnResult()})
	reads := 0
	executor := fixtures.SpawnActionWithSources(t, launcher, fakes.SourceCatalog{List: fixtures.TaggedSources(), Reads: &reads})

	result, err := executor.Run(ctx, json.RawMessage(`{"tag":"validation","count":2}`))

	if err != nil || len(launcher.Calls()) != 0 || reads != 1 {
		t.Fatalf("tag launch must only read the sources once and launch nothing itself: %v calls=%d reads=%d", err, len(launcher.Calls()), reads)
	}
	var output struct {
		Tag     string `json:"tag"`
		Count   int    `json:"count"`
		Sources []struct {
			Name       string              `json:"name"`
			Package    string              `json:"package"`
			Visibility packages.Visibility `json:"visibility"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(result.Output, &output); err != nil || output.Tag != "validation" || output.Count != 2 ||
		len(output.Sources) != 2 || output.Sources[0].Name != "check-discovery" || output.Sources[1].Name != "python-check" {
		t.Fatalf("tag launch did not report its sorted source selection: %s, %v", result.Output, err)
	}
	want := []actions.SpawnAgentInput{
		{Package: "github.com/defos-ai/validation-agents/check-discovery-agent@stable", Visibility: packages.Public, Count: 2},
		{Package: "github.com/defos-ai/validation-agents/python-check-agent@stable", Visibility: packages.Private, Count: 2},
	}
	if len(result.NextActions) != len(want) {
		t.Fatalf("expected one proposal per tagged source: %+v", result.NextActions)
	}
	for i, proposal := range result.NextActions {
		var input actions.SpawnAgentInput
		if err := json.Unmarshal(proposal.Input, &input); err != nil || proposal.ActionName != actions.SpawnAgentName || !reflect.DeepEqual(input, want[i]) {
			t.Fatalf("proposal %d did not launch its source with listed visibility and count: %+v %s, %v", i, proposal, proposal.Input, err)
		}
	}
}

func TestSpawnAgentTagRejectsUnknownTagsAndAmbiguousInput(t *testing.T) {
	ctx := action.WithExecution(t.Context(), fixtures.SourceApprovalExecution())
	launcher := fakes.NewActionLauncher(fakes.ActionLauncherConfig{Result: fixtures.SpawnResult()})
	executor := fixtures.SpawnActionWithSources(t, launcher, fakes.SourceCatalog{List: fixtures.TaggedSources()})

	if _, err := executor.Run(ctx, json.RawMessage(`{"tag":"forensics"}`)); err == nil {
		t.Fatal("a tag without sources was accepted")
	}
	for _, input := range []string{
		`{}`, `{"tag":"validation","package":"github.com/defos-ai/commander-browser-agent"}`, `{"tag":"Validation"}`, `{"tag":""}`,
	} {
		if _, err := executor.Run(ctx, json.RawMessage(input)); err == nil {
			t.Fatalf("invalid spawn input was accepted: %s", input)
		}
	}
	unavailable := fixtures.SpawnActionWithSources(t, launcher, fakes.SourceCatalog{Err: errors.New("network detail")})
	if _, err := unavailable.Run(ctx, json.RawMessage(`{"tag":"validation"}`)); err == nil || err.Error() != "agent sources read failed" {
		t.Fatalf("source read failure leaked detail or was ignored: %v", err)
	}
	if len(launcher.Calls()) != 0 {
		t.Fatalf("rejected tag launches started agents: %d", len(launcher.Calls()))
	}
}
