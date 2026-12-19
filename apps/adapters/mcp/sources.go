package missionsmcp

import (
	"context"
	"errors"
	"slices"
	"sort"
	"time"

	"github.com/defos-ai/commander/framework/agent/packages"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type agentSource struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Source      string              `json:"source"`
	Visibility  packages.Visibility `json:"visibility"`
	Tags        []string            `json:"tags,omitempty"`
}

type agentSourcesInput struct {
	Tag string `json:"tag,omitempty"`
}

type agentSources struct {
	Sources []agentSource `json:"sources"`
}

func addSourceTools(server *mcp.Server, config Config) {
	addTool(server, "get_agent_sources", "Discover agents from Commander's public source list, including name, description, GitHub source reference and repository visibility. Pass source as the package input and preserve visibility in the installation workflow described by the relevant agent's responsibilities. The spawner resolves the release during installation. Direct GitHub URLs and references do not require source-list membership; follow the registered spawner source policy. Discovery does not verify release availability or grant permissions. Use list_agents for running agents and current readiness. Pass tag, such as validation, to list only that group; spawn-agent accepts the same tag to launch the whole group.", objectSchema(map[string]any{
		"tag": map[string]any{"type": "string", "minLength": 1, "maxLength": 63, "description": "Only sources declaring this exact tag."},
	}),
		func(ctx context.Context, input agentSourcesInput) (agentSources, error) {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			sources, err := config.SourceClient.LoadSources(ctx, packages.DefaultSourcesURL)
			if err != nil {
				switch {
				case errors.Is(err, context.DeadlineExceeded):
					return agentSources{}, errors.New("agent sources read timed out")
				case errors.Is(err, context.Canceled):
					return agentSources{}, errors.New("agent sources read canceled")
				default:
					return agentSources{}, errors.New("agent sources read failed")
				}
			}
			entries := make([]agentSource, 0, len(sources.Agents))
			for name, entry := range sources.Agents {
				if input.Tag != "" && !slices.Contains(entry.Tags, input.Tag) {
					continue
				}
				entries = append(entries, agentSource{Name: name, Description: entry.Description, Source: entry.Source, Visibility: entry.Visibility, Tags: slices.Clone(entry.Tags)})
			}
			sort.Slice(entries, func(i, j int) bool {
				if entries[i].Visibility != entries[j].Visibility {
					return entries[i].Visibility == packages.Public
				}
				if entries[i].Name != entries[j].Name {
					return entries[i].Name < entries[j].Name
				}
				return entries[i].Source < entries[j].Source
			})
			return agentSources{Sources: entries}, nil
		})
}
