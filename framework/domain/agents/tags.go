package agents

import (
	"errors"

	"github.com/defos-ai/commander/framework/id"
)

// MaxAgentTags bounds the groups one agent declares, such as "validation".
const MaxAgentTags = 16

// ValidateTags accepts up to MaxAgentTags unique lowercase names in the agent
// type format. Tags group agents for spawning and stopping; they grant nothing.
func ValidateTags(tags []string) error {
	if len(tags) > MaxAgentTags {
		return errors.New("agent tags must contain at most 16 entries")
	}
	seen := make(map[string]bool, len(tags))
	for _, tag := range tags {
		if !id.ValidType(tag) {
			return errors.New("agent tags must be lowercase names of letters, digits and single hyphens")
		}
		if seen[tag] {
			return errors.New("agent tags must be unique")
		}
		seen[tag] = true
	}
	return nil
}
