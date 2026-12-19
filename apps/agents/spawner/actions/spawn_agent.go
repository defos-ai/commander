package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/defos-ai/commander/apps/agents/spawner/internal/packageaccess"
	"github.com/defos-ai/commander/apps/agents/spawner/internal/readiness"
	downloads "github.com/defos-ai/commander/apps/agents/spawner/packages"
	"github.com/defos-ai/commander/apps/agents/spawner/runtimes"
	"github.com/defos-ai/commander/framework/agent/action"
	"github.com/defos-ai/commander/framework/agent/packages"
	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
	"github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/id"
)

const SpawnAgentName = "spawn-agent"
const SpawnAgentDescription = "Launch compatible agent releases; count defaults to 1 and must be between 1 and 100. Pass tag instead of package, such as validation, to launch every listed agent source declaring that tag: the result lists the selected sources and proposes one spawn-agent task per source with its listed visibility and the requested count. For count 1, wait for the assigned agent's registration and return its identity and per-action readiness without full schemas. Registration can succeed while actions have missing requirements. For larger counts, return the requested batch and propose one spawn-agent task per instance for controller dispatch; review child results for actual launches. Each launch has its own deadline, checkpoints and source approval. Use an exact version when all instances must use the same release. A source-list entry is not required. github.com/defos-ai sources proceed automatically. For other owners each running launch asks an installation question: operator first, model allowed after fallback_at. Yes resumes that execution; No prevents its launch. Answer the saved question rather than assigning replacement work. No approval ID or boolean belongs in input and no owner trust is saved. A GitHub URL, omitted version or @stable selects the promoted Latest release; exact @vMAJOR.MINOR.PATCH is also accepted. Each launch saves its resolved version for retries. Preserve the supplied repository visibility; private packages use the host's GITHUB_TOKEN or managed secrets, never tokens in input. The controller independently persists registration. Launch settings remain controlled by the spawner host. Read the spawner agent's responsibilities for the installation workflow."

// SourceCatalog reads the host-configured agent source list for tag launches.
type SourceCatalog interface {
	Sources(ctx context.Context) (packages.Sources, error)
}

// URLSourceCatalog reads the source list from a host-configured HTTPS URL.
type URLSourceCatalog struct {
	Client *packages.Client
	URL    string
}

func (c URLSourceCatalog) Sources(ctx context.Context) (packages.Sources, error) {
	return c.Client.LoadSources(ctx, c.URL)
}

// Spawner uses execution checkpoints for action launches. A retry observes the
// saved launch for the same command rather than starting another agent.
type Spawner interface {
	Spawn(ctx context.Context, requestID, reference string) (runtimes.Result, error)
}

type SpawnAgentInput struct {
	Package    string              `json:"package,omitempty"`
	Tag        string              `json:"tag,omitempty"`
	Visibility packages.Visibility `json:"visibility,omitempty"`
	Count      int                 `json:"count,omitempty"`
}

// taggedLaunch is one source selected by a tag launch.
type taggedLaunch struct {
	Name       string              `json:"name"`
	Package    string              `json:"package"`
	Visibility packages.Visibility `json:"visibility"`
}

func (input SpawnAgentInput) Validate() error {
	if input.Count < 1 || input.Count > 100 {
		return errors.New("count must be between 1 and 100")
	}
	if (input.Package == "") == (input.Tag == "") {
		return errors.New("supply exactly one of package or tag")
	}
	if input.Tag != "" {
		return agents.ValidateTags([]string{input.Tag})
	}
	if input.Visibility != packages.Public && input.Visibility != packages.Private {
		return errors.New("visibility must be public or private")
	}
	_, err := packages.ParseSelector(input.Package)
	return err
}

func NewSpawnAgent(launcher Spawner, catalog SourceCatalog) (*action.Func[SpawnAgentInput, map[string]any], error) {
	if launcher == nil {
		return nil, errors.New("agent launcher is required")
	}
	if catalog == nil {
		return nil, errors.New("agent source catalog is required")
	}
	return action.NewFunc(action.FuncConfig[SpawnAgentInput, map[string]any]{
		Action: actionmodel.Action{
			Name:        SpawnAgentName,
			Description: SpawnAgentDescription,
			InputSchema: json.RawMessage(`{
				"type":"object",
				"properties":{
					"tag":{"type":"string","minLength":1,"maxLength":63,"description":"Launch every agent source that declares this tag, such as validation, instead of one package. Each source becomes its own spawn-agent task with its listed visibility and the requested count."},
					"package":{"type":"string","description":"GitHub repository URL or github.com/owner/repository[/module/path], optionally followed by @stable or @vMAJOR.MINOR.PATCH; omitted version means stable. Owners outside defos-ai trigger an installation question from the running action."},
					"visibility":{"type":"string","enum":["public","private"],"default":"public","description":"GitHub repository visibility from the listed agent sources or operator; omitted means public. This does not grant access or change Docker image visibility."},
					"count":{"type":"integer","minimum":1,"maximum":100,"default":1,"description":"Number of instances requested. More than one proposes individual spawn-agent tasks for the controller; the limit applies to this request, not the deployment."}
				},
				"oneOf":[{"required":["package"]},{"required":["tag"]}],
				"additionalProperties":false
			}`),
			OutputSchema: json.RawMessage(`{
				"type":"object",
				"oneOf":[{
				"properties":{
					"agent_id":{"type":"string"},
					"agent_type":{"type":"string"},
					"package":{"type":"string"},
					"runtime":{"type":"string","enum":["native","docker","kubernetes"]},
					"runtime_details":{"type":"object"},
					"actions":{"type":"array","items":{
						"type":"object",
						"properties":{
							"name":{"type":"string"},
							"session_mode":{"type":"string","enum":["open","use"]},
							"status":{"type":"string","enum":["unknown","ready","unavailable"]},
							"status_reason":{"type":"string"},
							"missing_requirements":{"type":"array","items":{
								"type":"object",
								"properties":{
									"kind":{"type":"string","enum":["executable","configuration","secret"]},
									"name":{"type":"string"},
									"sensitive":{"type":"boolean"}
								},
								"required":["kind","name"],"additionalProperties":false
							}},
							"required_secrets":{"type":"array","items":{"type":"string"}}
						},
						"required":["name","status"],"additionalProperties":false
					}}
				},
				"required":["agent_id","agent_type","package","runtime","runtime_details","actions"],
				"oneOf":[
					{"properties":{"runtime":{"const":"native"},"runtime_details":{
						"properties":{"pid":{"type":"integer","minimum":1}},
						"required":["pid"],"additionalProperties":false
					}}},
					{"properties":{"runtime":{"const":"docker"},"runtime_details":{
						"properties":{"container_id":{"type":"string","minLength":1}},
						"required":["container_id"],"additionalProperties":false
					}}},
					{"properties":{"runtime":{"const":"kubernetes"},"runtime_details":{
						"properties":{
							"namespace":{"type":"string","minLength":1,"maxLength":63,"pattern":"^[a-z0-9]([-a-z0-9]*[a-z0-9])?$"},
							"pod_name":{"type":"string","minLength":1,"maxLength":253,"pattern":"^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$"},
							"pod_uid":{"type":"string","minLength":1}
						},
						"required":["namespace","pod_name","pod_uid"],"additionalProperties":false
					}}}
				],
				"additionalProperties":false
				},{
					"properties":{
						"package":{"type":"string"},
						"visibility":{"type":"string","enum":["public","private"]},
						"count":{"type":"integer","minimum":2,"maximum":100}
					},
					"required":["package","visibility","count"],
					"additionalProperties":false
				},{
					"properties":{
						"tag":{"type":"string"},
						"count":{"type":"integer","minimum":1,"maximum":100},
						"sources":{"type":"array","minItems":1,"items":{
							"type":"object",
							"properties":{
								"name":{"type":"string"},
								"package":{"type":"string"},
								"visibility":{"type":"string","enum":["public","private"]}
							},
							"required":["name","package","visibility"],"additionalProperties":false
						}}
					},
					"required":["tag","count","sources"],
					"additionalProperties":false
				}]
			}`),
		},
		NewInput: func() SpawnAgentInput { return SpawnAgentInput{Visibility: packages.Public, Count: 1} },
		Run: func(ctx context.Context, input SpawnAgentInput) (map[string]any, error) {
			requestID, err := spawnRequestID(ctx)
			if err != nil {
				return nil, err
			}
			if input.Tag != "" {
				return tagLaunches(ctx, catalog, input)
			}
			if input.Count > 1 {
				return map[string]any{"package": input.Package, "visibility": input.Visibility, "count": input.Count}, nil
			}
			result, err := spawnSingle(ctx, launcher, requestID, input)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"agent_id": result.AgentID, "agent_type": result.AgentType, "package": result.Package,
				"runtime": result.Runtime, "runtime_details": result.RuntimeDetails, "actions": readiness.SummarizeActions(result.Actions),
			}, nil
		},
		NextActions: func(_ context.Context, input SpawnAgentInput, output map[string]any) ([]action.NextAction, error) {
			if input.Tag != "" {
				return proposeTagLaunches(input, output)
			}
			if input.Count == 1 {
				return nil, nil
			}
			count := input.Count
			input.Count = 0 // Child requests use the default instead of expanding the batch again.
			data, err := json.Marshal(input)
			if err != nil {
				return nil, err
			}
			proposals := make([]action.NextAction, count)
			for i := range proposals {
				proposals[i] = action.NextAction{ActionName: SpawnAgentName, Input: data,
					Reason: fmt.Sprintf("Launch agent instance %d of %d", i+1, count)}
			}
			return proposals, nil
		},
	})
}

// tagLaunches captures the tagged sources once, so retries and children use
// the same selection even if the source list changes.
func tagLaunches(ctx context.Context, catalog SourceCatalog, input SpawnAgentInput) (map[string]any, error) {
	sources, err := catalog.Sources(ctx)
	if err != nil {
		return nil, errors.New("agent sources read failed")
	}
	entries := sources.Tagged(input.Tag)
	if len(entries) == 0 {
		return nil, fmt.Errorf("no agent sources declare tag %q", input.Tag)
	}
	launches := make([]taggedLaunch, len(entries))
	for i, entry := range entries {
		launches[i] = taggedLaunch{Name: entry.Name, Package: entry.Source, Visibility: entry.Visibility}
	}
	return map[string]any{"tag": input.Tag, "count": input.Count, "sources": launches}, nil
}

func proposeTagLaunches(input SpawnAgentInput, output map[string]any) ([]action.NextAction, error) {
	launches, ok := output["sources"].([]taggedLaunch)
	if !ok {
		return nil, errors.New("tag launch output is missing its sources")
	}
	proposals := make([]action.NextAction, len(launches))
	for i, launch := range launches {
		data, err := json.Marshal(SpawnAgentInput{Package: launch.Package, Visibility: launch.Visibility, Count: input.Count})
		if err != nil {
			return nil, err
		}
		proposals[i] = action.NextAction{ActionName: SpawnAgentName, Input: data,
			Reason: fmt.Sprintf("Launch %s for tag %s", launch.Name, input.Tag)}
	}
	return proposals, nil
}

func spawnSingle(ctx context.Context, launcher Spawner, requestID string, input SpawnAgentInput) (runtimes.Result, error) {
	ctx, err := downloads.AuthorizeSource(ctx, input.Package, input.Visibility)
	if err != nil {
		return runtimes.Result{}, err
	}
	ctx, token, err := packageaccess.Acquire(ctx, input.Visibility)
	if err != nil {
		return runtimes.Result{}, err
	}
	defer clear(token)
	if err := ctx.Err(); err != nil {
		return runtimes.Result{}, err
	}
	return launcher.Spawn(ctx, requestID, input.Package)
}

func spawnRequestID(ctx context.Context) (string, error) {
	execution, ok := action.ExecutionFromContext(ctx)
	if !ok || execution.CommandID == "" {
		return "", errors.New("spawn-agent requires a controller-dispatched execution")
	}
	if (execution.OperationID != "" || execution.TaskID != "") && (!id.Valid(execution.OperationID) || !id.Valid(execution.TaskID)) {
		return "", errors.New("spawn-agent execution identity requires operation and task UUIDs")
	}
	if !id.Valid(execution.CommandID) {
		return "", errors.New("spawn-agent command ID must be a UUID")
	}
	return "command:" + execution.CommandID, nil
}
