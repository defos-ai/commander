package release_test

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type releaseStep struct {
	Name, Uses, If, Run string
	Env                 map[string]string
	With                map[string]string
}

type releaseJob struct {
	Needs yaml.Node
	If    string
	Uses  string
	Steps []releaseStep
}

type releaseWorkflow struct {
	On map[string]struct {
		Branches []string
		Inputs   map[string]struct {
			Type     string
			Required bool
			Default  *string
		}
	}
	Jobs map[string]releaseJob
}

// Release actions are local; Builder embeds the same files for generated agents.
const localActions = "./.github/actions/"

func TestCIReleaseRunsOnVersionTag(t *testing.T) {
	var release releaseWorkflow
	readCIYAML(t, "..", "workflows/make-release.yml", &release)
	inputs := release.On["workflow_dispatch"].Inputs
	version, exists := inputs["version"]
	if len(release.On) != 1 || len(inputs) != 1 || !exists || version.Type != "string" || version.Required || version.Default != nil && *version.Default != "" {
		t.Fatal("Make release must have exactly one optional string input, version, without a default")
	}
	resolve, prepare := release.Jobs["resolve"], release.Jobs["prepare"]
	if resolve.If != "github.ref_type == 'branch'" || !runsAction(resolve.Steps, "version-tags", "resolve") {
		t.Error("resolve must run only on a branch and resolve the version with the local action")
	}
	// resolve runs on the default branch, so no step of it may require a tag ref.
	defaultBranch := false
	for _, step := range resolve.Steps {
		if strings.Contains(step.Run, "refs/tags/") {
			t.Errorf("resolve step %q requires a tag, but resolve runs on a branch", step.Name)
		}
		defaultBranch = defaultBranch || step.Run == `test "$GITHUB_REF" = "refs/heads/$DEFAULT_BRANCH"` &&
			step.Env["DEFAULT_BRANCH"] == "${{ github.event.repository.default_branch }}"
	}
	if !defaultBranch {
		t.Error("resolve must require the default branch")
	}
	if prepare.If != "github.ref_type == 'tag'" || prepare.Needs.Kind != 0 || len(prepare.Steps) == 0 ||
		prepare.Steps[0].Name != "Verify release tag" || prepare.Steps[0].If != "" ||
		prepare.Steps[0].Run != `test "$GITHUB_REF" = "refs/tags/$VERSION"` || prepare.Steps[0].Env["VERSION"] != "${{ inputs.version }}" {
		t.Error("prepare must run only on a tag and first verify that it is the version tag")
	}
	if !runsAction(prepare.Steps, "release-version", "source") {
		t.Error("prepare must block releases through the local release-version source check")
	}
	for name := range release.Jobs {
		if name != "resolve" && !needsPrepare(t, release.Jobs, name, map[string]int{}) {
			t.Errorf("release job %s must depend on prepare", name)
		}
	}
	for name, job := range release.Jobs {
		if name != "resolve" && name != "prepare" && job.If != "" {
			t.Errorf("release job %s must not bypass prepare with a condition", name)
		}
	}

	var bump releaseWorkflow
	readCIYAML(t, "..", "workflows/bump-version.yml", &bump)
	if !slices.Equal(bump.On["push"].Branches, []string{"main"}) || !runsAction(bump.Jobs["tag"].Steps, "version-tags", "push") {
		t.Error("every push to main must get the next patch tag")
	}
}

func TestCIReleaseWorkflowsUseTagsOnly(t *testing.T) {
	files, err := filepath.Glob("../workflows/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatal("no workflows found")
	}
	versionDefault := regexp.MustCompile(`default: *['"]?v[0-9]+\.[0-9]+\.[0-9]+`)
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if versionDefault.MatchString(text) {
			t.Errorf("%s: workflow inputs must not default to a version", file)
		}
		if strings.Contains(text, "refs/heads/{0}") {
			t.Errorf("%s: release publishers must require the version tag, not a branch", file)
		}
	}
}

func TestCIReleaseActionsMatchBuilder(t *testing.T) {
	builder := "../../apps/agents/builder/internal/releaseworkflow/actions"
	for _, name := range []string{"version-tags/action.yml", "version-tags/version-tags.sh", "release-version/action.yml", "release-version/release-version.sh"} {
		local, err := os.ReadFile(filepath.Join("../actions", name))
		if err != nil {
			t.Fatal(err)
		}
		embedded, err := os.ReadFile(filepath.Join(builder, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(local, embedded) {
			t.Errorf(".github/actions/%s differs from Builder's copy for generated agents", name)
		}
	}
}

func runsAction(steps []releaseStep, action, command string) bool {
	return slices.ContainsFunc(steps, func(step releaseStep) bool {
		return step.Uses == localActions+action && step.If == "" && step.With["command"] == command
	})
}

// needsPrepare memoizes states: 1 visiting, 2 depends on prepare, 3 does not.
func needsPrepare(t *testing.T, jobs map[string]releaseJob, name string, states map[string]int) bool {
	t.Helper()
	if name == "prepare" {
		return true
	}
	if states[name] != 0 || name == "resolve" {
		return states[name] == 2
	}
	states[name] = 1
	result := needsPrepareDirect(t, jobs, name, states)
	states[name] = map[bool]int{true: 2, false: 3}[result]
	return result
}

func needsPrepareDirect(t *testing.T, jobs map[string]releaseJob, name string, states map[string]int) bool {
	var needs []string
	node := jobs[name].Needs
	switch node.Kind {
	case yaml.ScalarNode:
		needs = []string{node.Value}
	case yaml.SequenceNode:
		if err := node.Decode(&needs); err != nil {
			t.Fatal(err)
		}
	}
	return len(needs) > 0 && !slices.ContainsFunc(needs, func(dependency string) bool {
		return !needsPrepare(t, jobs, dependency, states)
	})
}
