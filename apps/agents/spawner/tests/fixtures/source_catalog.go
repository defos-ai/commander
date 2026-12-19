package fixtures

import "github.com/defos-ai/commander/framework/agent/packages"

// TaggedSources lists two validation sources, one private, and an untagged one.
func TaggedSources() packages.Sources {
	return packages.Sources{SchemaVersion: 1, Agents: map[string]packages.Entry{
		"python-check": {Description: "Runs Python checks.", Source: "github.com/defos-ai/validation-agents/python-check-agent@stable",
			Visibility: packages.Private, Tags: []string{"validation"}},
		"check-discovery": {Description: "Finds checks.", Source: "github.com/defos-ai/validation-agents/check-discovery-agent@stable",
			Visibility: packages.Public, Tags: []string{"validation", "discovery"}},
		"browser": {Description: "Browses.", Source: "github.com/defos-ai/commander-browser-agent@stable", Visibility: packages.Public},
	}}
}
