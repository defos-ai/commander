package releaseworkflow

import (
	"bytes"
	"errors"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"
)

const runName = "Release agent ${{ inputs.version }} ${{ inputs.request_id }}"

const commitGuard = `if [ -n "$EXPECTED_COMMIT" ]; then
  test "$GITHUB_SHA" = "$EXPECTED_COMMIT"
fi`

type workflow struct {
	RunName string `yaml:"run-name"`
	On      map[string]struct {
		Inputs map[string]struct {
			Type     string `yaml:"type"`
			Required bool   `yaml:"required"`
		} `yaml:"inputs"`
	} `yaml:"on"`
	Jobs map[string]job `yaml:"jobs"`
}

type job struct {
	Needs           yaml.Node `yaml:"needs"`
	If              string    `yaml:"if"`
	ContinueOnError yaml.Node `yaml:"continue-on-error"`
	Steps           []step    `yaml:"steps"`
}

type step struct {
	Name            string            `yaml:"name"`
	Uses            string            `yaml:"uses"`
	Run             string            `yaml:"run"`
	If              string            `yaml:"if"`
	ContinueOnError yaml.Node         `yaml:"continue-on-error"`
	Env             map[string]string `yaml:"env"`
	With            map[string]string `yaml:"with"`
}

// It is a structural check, not a sandbox for arbitrary workflow code.
func Validate(data []byte) error {
	invalid := errors.New("make-release.yml must preserve the release dispatch inputs, request run-name, initial commit guard and prepare dependencies")
	// Rules short-circuit in this order; keep it when adding checks.
	value, decoded := decodeWorkflow(data)
	if !decoded || !hasDispatchInputs(value) || !hasReleaseJobs(value.Jobs) ||
		!hasCommitGuard(value.Jobs["prepare"]) || !jobsRequirePrepare(value.Jobs) {
		return invalid
	}
	return nil
}

// decodeWorkflow accepts one bounded YAML document with the request run-name.
func decodeWorkflow(data []byte) (workflow, bool) {
	var value workflow
	if len(data) == 0 || len(data) > 1<<20 {
		return value, false
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if decoder.Decode(&value) != nil || decoder.Decode(new(any)) != io.EOF || value.RunName != runName {
		return value, false
	}
	return value, true
}

func hasDispatchInputs(value workflow) bool {
	dispatch, exists := value.On["workflow_dispatch"]
	if !exists {
		return false
	}
	for _, name := range []string{"version", "expected_commit", "request_id"} {
		input, exists := dispatch.Inputs[name]
		if !exists || input.Type != "string" || input.Required != (name == "version") {
			return false
		}
	}
	return true
}

func hasReleaseJobs(jobs map[string]job) bool {
	for _, name := range []string{"prepare", "tests", "binaries", "image", "publish", "stable"} {
		if _, exists := jobs[name]; !exists {
			return false
		}
	}
	return true
}

// hasCommitGuard requires prepare to start, without dependencies, with the
// unconditional expected-commit check.
func hasCommitGuard(prepare job) bool {
	if prepare.Needs.Kind != 0 || len(prepare.Steps) == 0 {
		return false
	}
	guard := prepare.Steps[0]
	return guard.Name == "Verify requested commit" && guard.Uses == "" && guard.If == "" && guard.ContinueOnError.Kind == 0 &&
		len(guard.Env) == 1 && guard.Env["EXPECTED_COMMIT"] == "${{ inputs.expected_commit }}" &&
		strings.Join(strings.Fields(guard.Run), " ") == strings.Join(strings.Fields(commitGuard), " ")
}

func jobsRequirePrepare(jobs map[string]job) bool {
	dependencies := make(map[string]uint8, len(jobs))
	for name, job := range jobs {
		// A job-level condition or ignored error could bypass the prepare failure.
		if job.If != "" || job.ContinueOnError.Kind != 0 {
			return false
		}
		if name != "prepare" && !dependsOnPrepare(name, jobs, dependencies) {
			return false
		}
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, "actions/checkout@") && step.With["ref"] != "${{ github.sha }}" {
				return false
			}
		}
	}
	return true
}

func dependsOnPrepare(name string, jobs map[string]job, states map[string]uint8) bool {
	if name == "prepare" {
		return true
	}
	if states[name] != 0 {
		return states[name] == 2
	}
	value, exists := jobs[name]
	if !exists {
		return false
	}
	states[name] = 1
	var needs []string
	switch value.Needs.Kind {
	case yaml.ScalarNode:
		needs = []string{value.Needs.Value}
	case yaml.SequenceNode:
		if value.Needs.Decode(&needs) != nil {
			return false
		}
	default:
		return false
	}
	if len(needs) == 0 {
		return false
	}
	for _, dependency := range needs {
		if !dependsOnPrepare(dependency, jobs, states) {
			return false
		}
	}
	states[name] = 2
	return true
}
