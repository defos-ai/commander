package agent_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/defos-ai/commander/framework/agent"
	"github.com/defos-ai/commander/framework/agent/manifest"
	"github.com/defos-ai/commander/framework/agent/packages"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/controller/consumers"
	fixtures "github.com/defos-ai/commander/framework/tests/fixtures/agent"
)

func TestAgentTagsReachInventoryAndInvalidTagsAreRejected(t *testing.T) {
	fixture := fixtures.NewDependencyAgent(t, nil)
	if err := fixture.Runtime.DiscoverActions(fixture.Context, nil); err != nil {
		t.Fatal(err)
	}
	snapshot := fixture.Runtime.Describe()
	snapshot.Tags = []string{"validation", "nuclei"}
	accepted := fixture.Announce(t, controllerevents.AgentStarted, snapshot)

	if err := fixture.Consumer.Consume(fixture.Context, accepted); err != nil {
		t.Fatal(err)
	}

	stored, err := fixture.Inventory.Get(fixture.Context, fixture.Runtime.ID())
	if err != nil || !slices.Equal(stored.Tags, []string{"validation", "nuclei"}) {
		t.Fatalf("announced tags were not saved: %+v, %v", stored.Tags, err)
	}
	for _, tags := range [][]string{{"Validation"}, {"validation", "validation"}, {""}, make([]string, 17)} {
		snapshot.Tags = tags
		if err := fixture.Consumer.Consume(fixture.Context, fixture.Announce(t, controllerevents.AgentHeartbeat, snapshot)); !errors.Is(err, consumers.ErrInvalidMessage) {
			t.Fatalf("invalid announced tags were accepted: %q, %v", tags, err)
		}
		if _, err := agent.NewAgent(agent.AgentConfig{Type: "fixture", Tags: tags, Server: snapshot.Server}); err == nil {
			t.Fatalf("invalid configured tags were accepted: %q", tags)
		}
	}
	stored, err = fixture.Inventory.Get(fixture.Context, fixture.Runtime.ID())
	if err != nil || !slices.Equal(stored.Tags, []string{"validation", "nuclei"}) {
		t.Fatalf("rejected tags changed saved inventory: %+v, %v", stored.Tags, err)
	}
}

func TestAgentManifestPublishesTags(t *testing.T) {
	published := fixtures.DependencyManifest()
	published.Tags = []string{"validation"}

	data, err := manifest.Render(published)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := manifest.Parse(data, published.Version)

	if err != nil || !slices.Equal(resolved.Tags, published.Tags) {
		t.Fatalf("published tags did not survive resolution: %+v, %v", resolved.Tags, err)
	}
	published.Tags = []string{"Validation"}
	if _, err := manifest.Render(published); err == nil {
		t.Fatal("manifest accepted an invalid tag")
	}
}

func TestAgentSourcesSelectEntriesByTag(t *testing.T) {
	sources, err := packages.ParseSources([]byte(fixtures.TaggedSourcesYAML))
	if err != nil {
		t.Fatal(err)
	}

	tagged := sources.Tagged("validation")

	if len(tagged) != 2 || tagged[0].Name != "check-discovery" || tagged[1].Name != "python-check" ||
		tagged[1].Visibility != packages.Private || len(sources.Tagged("forensics")) != 0 {
		t.Fatalf("tag selection was wrong or unsorted: %+v", tagged)
	}
	for _, invalid := range fixtures.RejectedSourceTags() {
		if _, err := packages.ParseSources([]byte(invalid)); err == nil {
			t.Fatalf("invalid source tags were accepted:\n%s", invalid)
		}
	}
}
