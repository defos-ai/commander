package packages_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/defos-ai/commander/apps/agents/spawner/runtimes/kubernetes"
	"github.com/defos-ai/commander/apps/agents/spawner/tests/fixtures"
)

func TestKubernetesPodCarriesManifestAgentTypeLabel(t *testing.T) {
	fixture := fixtures.NewKubernetesManager(t)
	ctx, requestID, _ := fixtures.SpawnCheckpoints(t)

	result, err := fixture.Manager.Spawn(ctx, requestID, fixtures.Reference)

	if err != nil {
		t.Fatal(err)
	}
	if got := fixture.Client.Snapshot().Metadata.Labels[kubernetes.AgentTypeLabel]; got != "fixture-agent" || got != result.AgentType {
		t.Fatalf("Pod agent-type label = %q, want the manifest type %q", got, result.AgentType)
	}
}

func TestKubernetesRecoveryAdoptsPodLaunchedBeforeAgentTypeLabel(t *testing.T) {
	fixture := fixtures.NewKubernetesManager(t)
	ctx, requestID, journal := fixtures.SpawnCheckpoints(t)
	if _, err := fixture.Manager.Spawn(ctx, requestID, fixtures.Reference); err != nil {
		t.Fatal(err)
	}
	data, found, err := journal.LoadCheckpoint(ctx, "launch-intent")
	if err != nil || !found {
		t.Fatalf("missing intent: %v", err)
	}
	var intent struct {
		Pod struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		} `json:"pod"`
	}
	if err := json.Unmarshal(data, &intent); err != nil || intent.Pod.Metadata.Labels[kubernetes.AgentTypeLabel] != "fixture-agent" {
		t.Fatalf("intent lacks the agent-type label: %v", err)
	}
	unlabeled := bytes.Replace(data, []byte(`,"`+kubernetes.AgentTypeLabel+`":"fixture-agent"`), nil, 1)
	if bytes.Equal(unlabeled, data) {
		t.Fatal("could not remove the agent-type label from the saved intent")
	}
	data = unlabeled
	journal.ReplaceCheckpoint("launch-intent", data)
	fixture.Client.Change(func(pod *kubernetes.Pod) { delete(pod.Metadata.Labels, kubernetes.AgentTypeLabel) })
	restarted := fixtures.RestartKubernetesManager(t, fixture)
	fixture.Client.SetOnGet(func(pod kubernetes.Pod) {
		if err := fixtures.PublishKubernetesRegistration(t.Context(), fixture.Bus, pod, nil); err != nil {
			t.Error(err)
		}
	})

	result, err := restarted.Spawn(ctx, requestID, fixtures.Reference)

	if err != nil {
		t.Fatalf("upgrade rejected a Pod launched before the agent-type label: %v", err)
	}
	if result.AgentType != "fixture-agent" {
		t.Fatalf("recovered agent type = %q", result.AgentType)
	}
	if _, labeled := fixture.Client.Snapshot().Metadata.Labels[kubernetes.AgentTypeLabel]; labeled {
		t.Fatal("recovery relabeled an existing Pod")
	}
	assertKubernetesLaunchCounts(t, fixture.Client, 1, 1)
}
