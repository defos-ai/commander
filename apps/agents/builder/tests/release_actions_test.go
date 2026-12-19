package builder_test

import (
	"strings"
	"testing"

	"github.com/defos-ai/commander/apps/agents/builder/internal/releaseworkflow"
)

func TestReleaseActionsMustBeUnmodified(t *testing.T) {
	names := releaseworkflow.ActionFiles()
	if len(names) != 4 {
		t.Fatalf("release actions = %v, want both actions with their scripts", names)
	}
	for _, name := range names {
		data, err := releaseworkflow.Actions.ReadFile(strings.TrimPrefix(name, ".github/"))
		if err != nil {
			t.Fatal(err)
		}
		if err := releaseworkflow.ValidateAction(name, data); err != nil {
			t.Errorf("unmodified %s rejected: %v", name, err)
		}
		if releaseworkflow.ValidateAction(name, append(data, "\nexit 0\n"...)) == nil {
			t.Errorf("modified %s accepted", name)
		}
	}
}
