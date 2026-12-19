package releaseworkflow

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const runName = "Release agent ${{ inputs.version }}"

const tagGuard = `test "$GITHUB_REF" = "refs/tags/$VERSION"`

// Shared release actions are pinned to an exact version tag of defos-ai/gh-actions.
const sharedActions = "defos-ai/gh-actions/"

var exactVersion = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

type workflow struct {
	RunName string `yaml:"run-name"`
	On      map[string]struct {
		Branches []string `yaml:"branches"`
		Inputs   map[string]struct {
			Type     string    `yaml:"type"`
			Required bool      `yaml:"required"`
			Default  yaml.Node `yaml:"default"`
		} `yaml:"inputs"`
	} `yaml:"on"`
	Jobs map[string]job `yaml:"jobs"`
}

type job struct {
	Needs           yaml.Node `yaml:"needs"`
	If              string    `yaml:"if"`
	ContinueOnError yaml.Node `yaml:"continue-on-error"`
	Uses            string    `yaml:"uses"`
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

// Validate checks make-release.yml. It is a structural check, not a sandbox
// for arbitrary workflow code.
func Validate(data []byte) error {
	invalid := errors.New("make-release.yml must preserve the single version input defaulting to latest, the version run-name, the branch resolve job, the tag-only prepare job starting with Verify release tag, the release-version source check and prepare dependencies")
	// Rules short-circuit in this order; keep it when adding checks.
	value, decoded := decodeWorkflow(data)
	if !decoded || value.RunName != runName || !hasDispatchInput(value) || !hasReleaseJobs(value.Jobs) ||
		!hasResolve(value.Jobs["resolve"]) || !hasTagGuard(value.Jobs["prepare"]) ||
		!jobsRequirePrepare(value.Jobs) || !pinsSharedActions(value.Jobs) {
		return invalid
	}
	return nil
}

// ValidateBump checks bump-version.yml: every push to main is tagged by the
// shared version-tags action.
func ValidateBump(data []byte) error {
	value, decoded := decodeWorkflow(data)
	push, exists := value.On["push"]
	if decoded && exists && len(value.On) == 1 && slices.Equal(push.Branches, []string{"main"}) &&
		pinsSharedActions(value.Jobs) && tagsPushes(value.Jobs) {
		return nil
	}
	return errors.New("bump-version.yml must tag every push to main with defos-ai/gh-actions/version-tags pinned to an exact version")
}

func tagsPushes(jobs map[string]job) bool {
	for _, job := range jobs {
		if job.If != "" || job.ContinueOnError.Kind != 0 {
			continue
		}
		for _, step := range job.Steps {
			if runsSharedAction(step, "version-tags", map[string]string{"command": "push"}) {
				return true
			}
		}
	}
	return false
}

// runsSharedAction reports whether step unconditionally runs the pinned shared
// action with exactly the given inputs.
func runsSharedAction(step step, action string, with map[string]string) bool {
	return sharedAction(step.Uses) == action && step.If == "" && step.ContinueOnError.Kind == 0 && maps.Equal(step.With, with)
}

// decodeWorkflow accepts one bounded YAML document.
func decodeWorkflow(data []byte) (workflow, bool) {
	var value workflow
	if len(data) == 0 || len(data) > 1<<20 {
		return value, false
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if decoder.Decode(&value) != nil || decoder.Decode(new(any)) != io.EOF {
		return value, false
	}
	return value, true
}

// hasDispatchInput requires exactly one input: version, defaulting to latest.
func hasDispatchInput(value workflow) bool {
	dispatch, exists := value.On["workflow_dispatch"]
	if !exists || len(dispatch.Inputs) != 1 {
		return false
	}
	input, exists := dispatch.Inputs["version"]
	return exists && input.Type == "string" && input.Required &&
		input.Default.Kind == yaml.ScalarNode && input.Default.Value == "latest"
}

func hasReleaseJobs(jobs map[string]job) bool {
	for _, name := range []string{"resolve", "prepare", "tests", "binaries", "image", "publish", "stable"} {
		if _, exists := jobs[name]; !exists {
			return false
		}
	}
	return true
}

// hasResolve requires the branch-only job that resolves the version with the
// shared version-tags action before starting the release on its tag.
func hasResolve(resolve job) bool {
	if resolve.If != "github.ref_type == 'branch'" || resolve.Needs.Kind != 0 || resolve.ContinueOnError.Kind != 0 {
		return false
	}
	return slices.ContainsFunc(resolve.Steps, func(step step) bool {
		return runsSharedAction(step, "version-tags", map[string]string{"command": "resolve", "version": "${{ inputs.version }}"})
	})
}

// hasTagGuard requires prepare to run only on tags, without dependencies,
// starting with the unconditional release tag check and running the shared
// source check.
func hasTagGuard(prepare job) bool {
	if prepare.If != "github.ref_type == 'tag'" || prepare.Needs.Kind != 0 || prepare.ContinueOnError.Kind != 0 ||
		len(prepare.Steps) == 0 || !isTagGuard(prepare.Steps[0]) {
		return false
	}
	return slices.ContainsFunc(prepare.Steps[1:], func(step step) bool {
		return runsSharedAction(step, "release-version", map[string]string{"command": "source", "version": "${{ inputs.version }}"})
	})
}

func isTagGuard(guard step) bool {
	return guard.Name == "Verify release tag" && guard.Uses == "" && guard.If == "" && guard.ContinueOnError.Kind == 0 &&
		len(guard.Env) == 1 && guard.Env["VERSION"] == "${{ inputs.version }}" &&
		strings.Join(strings.Fields(guard.Run), " ") == tagGuard
}

func jobsRequirePrepare(jobs map[string]job) bool {
	dependencies := make(map[string]uint8, len(jobs))
	for name, job := range jobs {
		if name == "resolve" {
			continue
		}
		// A job-level condition or ignored error could bypass the prepare failure.
		if name != "prepare" && (job.If != "" || job.ContinueOnError.Kind != 0 || !dependsOnPrepare(name, jobs, dependencies)) {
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
	// The resolve job never runs with the release, so nothing may wait for it.
	if !exists || name == "resolve" {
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

// pinsSharedActions requires every defos-ai/gh-actions reference to name an
// exact vMAJOR.MINOR.PATCH tag.
func pinsSharedActions(jobs map[string]job) bool {
	for _, job := range jobs {
		if strings.HasPrefix(job.Uses, sharedActions) {
			return false
		}
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, sharedActions) && sharedAction(step.Uses) == "" {
				return false
			}
		}
	}
	return true
}

// sharedAction returns the action name of a defos-ai/gh-actions/<name>@vX.Y.Z
// reference, or "" for anything else.
func sharedAction(uses string) string {
	reference, found := strings.CutPrefix(uses, sharedActions)
	if !found {
		return ""
	}
	name, version, found := strings.Cut(reference, "@")
	if !found || name == "" || strings.Contains(name, "/") || !exactVersion.MatchString(version) {
		return ""
	}
	return name
}
