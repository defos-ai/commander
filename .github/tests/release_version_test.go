package release_test

import (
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

var sharedAction = regexp.MustCompile(`^defos-ai/gh-actions/[a-z-]+@v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func TestCIReleaseRunsOnVersionTag(t *testing.T) {
	var release releaseWorkflow
	readCIYAML(t, "..", "workflows/make-release.yml", &release)
	inputs := release.On["workflow_dispatch"].Inputs
	version, exists := inputs["version"]
	if len(release.On) != 1 || len(inputs) != 1 || !exists || version.Type != "string" || !version.Required || version.Default == nil || *version.Default != "latest" {
		t.Fatal("Make release must have exactly one required string input, version, defaulting to latest")
	}
	resolve, prepare := release.Jobs["resolve"], release.Jobs["prepare"]
	if resolve.If != "github.ref_type == 'branch'" || !runsAction(resolve.Steps, "version-tags", "resolve") {
		t.Error("resolve must run only on a branch and resolve the version with the shared action")
	}
	if prepare.If != "github.ref_type == 'tag'" || prepare.Needs.Kind != 0 || len(prepare.Steps) == 0 ||
		prepare.Steps[0].Name != "Verify release tag" || prepare.Steps[0].If != "" ||
		prepare.Steps[0].Run != `test "$GITHUB_REF" = "refs/tags/$VERSION"` || prepare.Steps[0].Env["VERSION"] != "${{ inputs.version }}" {
		t.Error("prepare must run only on a tag and first verify that it is the version tag")
	}
	if !runsAction(prepare.Steps, "release-version", "source") {
		t.Error("prepare must block releases through the shared release-version source check")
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
		var workflow releaseWorkflow
		readCIYAML(t, "..", strings.TrimPrefix(file, "../"), &workflow)
		for name, job := range workflow.Jobs {
			for _, step := range job.Steps {
				if strings.HasPrefix(step.Uses, "defos-ai/gh-actions/") && !sharedAction.MatchString(step.Uses) {
					t.Errorf("%s job %s: pin %s to an exact version tag", file, name, step.Uses)
				}
			}
		}
	}
}

func runsAction(steps []releaseStep, action, command string) bool {
	return slices.ContainsFunc(steps, func(step releaseStep) bool {
		name, _, _ := strings.Cut(strings.TrimPrefix(step.Uses, "defos-ai/gh-actions/"), "@")
		return sharedAction.MatchString(step.Uses) && name == action && step.If == "" && step.With["command"] == command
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
