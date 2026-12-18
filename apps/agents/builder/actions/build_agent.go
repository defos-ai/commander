package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/defos-ai/commander/apps/agents/builder/internal/build"
	"github.com/defos-ai/commander/apps/agents/builder/internal/process"
	"github.com/defos-ai/commander/apps/agents/builder/internal/workspaces"
	"github.com/defos-ai/commander/framework/agent/action"
	"github.com/defos-ai/commander/framework/agent/environment"
	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/sessions"
)

const BuildAgentName = "build-agent"
const BuildAgentDescription = "Implement the requested Commander agent with Codex from explicit action contracts and instructions. Assign as a continuation of checkout-template or another task using its workspace session; the controller retains the binding and routes work to the owning builder. Each action needs a unique name, description, input/output object schemas and any required secret names. Run Go tests and build ./cmd, then verify registered actions, generated identity and release structure before returning its source archive and package metadata. Contract checks compare names, descriptions, schemas and required secret names without discovery or execution. Temporary assets verify manifest generation; this does not test Docker, six native platforms or GitHub Actions. Requires the managed OPENAI_API_KEY secret; never include keys in instructions or contracts. Does not publish or launch the agent."

type BuildAgentInput struct {
	Instructions string                   `json:"instructions"`
	Actions      []actionmodel.Definition `json:"actions"`
}

func (i BuildAgentInput) Validate() error {
	if !utf8.ValidString(i.Instructions) || strings.TrimSpace(i.Instructions) == "" || len(i.Instructions) > 32000 || strings.ContainsRune(i.Instructions, 0) {
		return errors.New("input requires nonblank instructions of at most 32000 bytes")
	}
	return build.ValidateActions(i.Actions)
}

type BuildAgentOutput struct {
	SessionScope string `json:"session_scope"`
	SessionID    string `json:"session_id"`
	WorkspaceID  string `json:"workspace_id"`
	SourceFiles  int    `json:"source_files"`
	AgentType    string `json:"agent_type"`
	ModulePath   string `json:"module_path"`
	Binary       string `json:"binary"`
}

type buildTools struct{ codex, goTool string }

type BuildAgent struct {
	*action.Base
	workspaces *workspaces.Provider
	tools      atomic.Pointer[buildTools]
}

func NewBuildAgent(provider *workspaces.Provider) (*BuildAgent, error) {
	if provider == nil {
		return nil, errors.New("workspace sessions are required")
	}
	output, err := action.SchemaFor[BuildAgentOutput]()
	if err != nil {
		return nil, err
	}
	return &BuildAgent{workspaces: provider, Base: action.NewBase(actionmodel.Action{
		SessionMode:     string(sessions.Use),
		Name:            BuildAgentName,
		Description:     BuildAgentDescription,
		RequiredSecrets: []string{"OPENAI_API_KEY"},
		InputSchema: json.RawMessage(`{
  "type":"object",
  "properties":{
    "instructions":{"type":"string","minLength":1,"maxLength":32000,"pattern":"\\S"},
    "actions":{
      "type":"array","minItems":1,"maxItems":100,
      "description":"Requested action contracts. Required secret names belong to the generated agent; supply no secret values.",
      "items":{
        "type":"object","additionalProperties":false,
        "properties":{
          "name":{"type":"string","maxLength":128,"pattern":"^[A-Za-z0-9][A-Za-z0-9._-]*$"},
          "description":{"type":"string","maxLength":8192,"pattern":"^\\S(?:[\\s\\S]*\\S)?$"},
          "required_secrets":{"type":["array","null"],"uniqueItems":true,"items":{"type":"string","maxLength":128,"pattern":"^[A-Za-z0-9_][A-Za-z0-9_.-]*$"}},
          "input_schema":{"type":"object","properties":{"type":{"const":"object"}},"required":["type"]},
          "output_schema":{"type":"object","properties":{"type":{"const":"object"}},"required":["type"]}
        },
        "required":["name","description","input_schema","output_schema"]
      }
    }
  },
  "required":["instructions","actions"],
  "additionalProperties":false
}`),
		OutputSchema: output,
	})}, nil
}

func (a *BuildAgent) Discover(ctx context.Context, env environment.Environment, scope *environment.DiscoveryScope) (action.Status, error) {
	a.tools.Store(nil)
	a.SetStatus(action.Unknown)
	if env == nil {
		env = &environment.Local{}
	}
	tools := &buildTools{}
	var missing []actionmodel.Requirement
	for _, tool := range []struct {
		name string
		path *string
	}{{"codex", &tools.codex}, {"go", &tools.goTool}} {
		path, err := env.FindExecutable(ctx, tool.name, scope)
		if err != nil {
			return action.Unknown, err
		}
		*tool.path = path
		if path == "" {
			missing = append(missing, actionmodel.Requirement{Kind: actionmodel.ExecutableRequirement, Name: tool.name})
		}
	}
	if err := ctx.Err(); err != nil {
		return action.Unknown, err
	}
	if len(missing) > 0 {
		a.SetUnavailable("Install Go 1.26.7+ and Codex CLI, then run discovery again", missing...)
		return action.Unavailable, nil
	}
	a.tools.Store(tools)
	a.SetStatus(action.Ready)
	return action.Ready, nil
}

func (a *BuildAgent) Run(ctx context.Context, raw json.RawMessage) (action.Result, error) {
	input, tools, err := a.prepare(ctx, raw)
	if err != nil {
		return action.Result{}, err
	}
	binding, err := action.UseSession(ctx)
	if err != nil {
		return action.Result{}, err
	}
	ctx, workspace, release, err := a.workspaces.Use(ctx, binding)
	if err != nil {
		return action.Result{}, err
	}
	defer release()
	source, err := workspace.Source()
	if err != nil {
		return action.Result{}, err
	}
	key, err := action.Secret(ctx, "OPENAI_API_KEY")
	if err != nil {
		return action.Result{}, err
	}
	defer clear(key)
	if len(key) == 0 || strings.ContainsAny(string(key), "\x00\r\n") {
		return action.Result{}, action.ErrSecretUnavailable
	}
	scratch, err := os.MkdirTemp(filepath.Dir(source), ".build-")
	if err != nil {
		return action.Result{}, errors.New("create temporary build directory failed")
	}
	defer os.RemoveAll(scratch)
	env, err := build.Environment(scratch, tools.codex, tools.goTool)
	if err != nil {
		return action.Result{}, err
	}
	job := buildJob{tools: tools, workspace: workspace, source: source, scratch: scratch, env: env, key: key, input: input}
	metadata, archive, count, err := job.run(ctx)
	if err != nil {
		return action.Result{}, err
	}
	result, err := action.JSONResult(BuildAgentOutput{
		SessionScope: binding.ScopeID, SessionID: binding.ID, WorkspaceID: workspace.ID, SourceFiles: count,
		AgentType: metadata.AgentType, ModulePath: metadata.ModulePath, Binary: metadata.Binary,
	})
	if err != nil {
		return action.Result{}, err
	}
	result.Artifacts = []action.Artifact{{Name: "Agent source", Files: []artifacts.FileSource{{Name: "source.tar.gz", MediaType: "application/gzip", Data: archive}}}}
	return result, nil
}

// prepare checks readiness and strict input before any session or secret is
// acquired. Tools that disappeared since discovery reset readiness.
func (a *BuildAgent) prepare(ctx context.Context, raw json.RawMessage) (BuildAgentInput, *buildTools, error) {
	if err := ctx.Err(); err != nil {
		return BuildAgentInput{}, nil, err
	}
	if err := a.Check(); err != nil {
		return BuildAgentInput{}, nil, err
	}
	var input BuildAgentInput
	if err := action.DecodeInput(raw, &input); err != nil {
		return BuildAgentInput{}, nil, err
	}
	if err := input.Validate(); err != nil {
		return BuildAgentInput{}, nil, err
	}
	tools := a.tools.Load()
	if tools == nil || !process.Available(tools.codex) || !process.Available(tools.goTool) {
		a.tools.Store(nil)
		a.SetStatus(action.Unknown)
		return BuildAgentInput{}, nil, errors.New("build tools changed; run discovery again")
	}
	return input, tools, nil
}

// buildJob holds one build's acquired workspace, scratch directory, clean
// environment and key; Run owns their release and cleanup.
type buildJob struct {
	tools     *buildTools
	workspace workspaces.Workspace
	source    string
	scratch   string
	env       []string
	key       []byte
	input     BuildAgentInput
}

func (j buildJob) run(ctx context.Context) (build.PackageMetadata, []byte, int, error) {
	if err := j.generate(ctx); err != nil {
		return build.PackageMetadata{}, nil, 0, err
	}
	metadata, err := j.verify(ctx)
	if err != nil {
		return build.PackageMetadata{}, nil, 0, err
	}
	var archive []byte
	var count int
	if err := action.RunWithProgress(ctx, "Source archive preparation", func() error {
		var archiveErr error
		archive, count, archiveErr = build.ArchiveSource(ctx, j.source, j.key)
		return archiveErr
	}); err != nil {
		return build.PackageMetadata{}, nil, 0, err
	}
	if err := ctx.Err(); err != nil {
		return build.PackageMetadata{}, nil, 0, err
	}
	return metadata, archive, count, nil
}

// generate runs Codex, then Go tests and build of the generated source.
func (j buildJob) generate(ctx context.Context) error {
	if err := action.RunWithProgress(ctx, "Codex generation", func() error {
		return build.RunCodex(ctx, j.tools.codex, j.source, j.scratch, j.env, j.key, j.input.Instructions, j.input.Actions)
	}); err != nil {
		return err
	}
	// Check the original directory again: generated files cannot redirect later
	// verification or artifact reads to another workspace through a symlink.
	if _, err := j.workspace.Source(); err != nil {
		return err
	}
	if err := action.RunWithProgress(ctx, "Go tests", func() error {
		return build.RunCommand(ctx, "Go tests", j.tools.goTool, j.source, j.env, nil, "test", "-count=1", "-timeout=2m", "./...")
	}); err != nil {
		return err
	}
	binary := filepath.Join(j.scratch, "agent")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if err := action.RunWithProgress(ctx, "Go build", func() error {
		return build.RunCommand(ctx, "Go build", j.tools.goTool, j.source, j.env, nil, "build", "-o", binary, "./cmd")
	}); err != nil {
		return err
	}
	if _, err := j.workspace.Source(); err != nil {
		return err
	}
	return nil
}

// verify checks release structure and registered actions, rechecking the
// workspace directory after each stage.
func (j buildJob) verify(ctx context.Context) (build.PackageMetadata, error) {
	var metadata build.PackageMetadata
	if err := action.RunWithProgress(ctx, "Release structure validation", func() error {
		var validationErr error
		metadata, validationErr = build.ValidateRelease(ctx, j.tools.goTool, j.source, j.scratch, j.env, j.input.Actions)
		return validationErr
	}); err != nil {
		return build.PackageMetadata{}, err
	}
	if _, err := j.workspace.Source(); err != nil {
		return build.PackageMetadata{}, err
	}
	if err := action.RunWithProgress(ctx, "Registered action validation", func() error {
		return build.ValidateRegistration(ctx, j.tools.goTool, j.source, j.scratch, j.env, metadata, j.input.Actions)
	}); err != nil {
		return build.PackageMetadata{}, err
	}
	if _, err := j.workspace.Source(); err != nil {
		return build.PackageMetadata{}, err
	}
	return metadata, nil
}
