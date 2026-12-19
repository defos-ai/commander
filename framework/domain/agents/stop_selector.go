package agents

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/defos-ai/commander/framework/id"
)

// MaxStopSelectorIDs bounds one hand-picked stop request.
const MaxStopSelectorIDs = 100

// StopSelector filters are exact and intersect; IDs matches any listed agent,
// while an agent must carry every listed tag. A single agent is a one-entry IDs.
type StopSelector struct {
	IDs      []string  `json:"ids,omitempty"`
	Tags     []string  `json:"tags,omitempty"`
	Type     AgentType `json:"type,omitempty"`
	Version  string    `json:"version,omitempty"`
	Hostname string    `json:"hostname,omitempty"`
}

func (selector StopSelector) Validate() error {
	if selector.IDs == nil && selector.Tags == nil && selector.Type == "" && selector.Version == "" && selector.Hostname == "" {
		return errors.New("agent selector requires ids, tags, type, version or hostname")
	}
	if selector.Tags != nil && len(selector.Tags) == 0 {
		return errors.New("agent selector tags must list at least one tag")
	}
	if err := ValidateTags(selector.Tags); err != nil {
		return err
	}
	if err := selector.validateIDs(); err != nil {
		return err
	}
	if selector.Type != "" && !id.ValidType(string(selector.Type)) {
		return errors.New("invalid agent selector type")
	}
	if err := (ServerInfo{Hostname: selector.Hostname}).Validate(); err != nil {
		return err
	}
	return ValidateVersion(selector.Version)
}

func (selector StopSelector) validateIDs() error {
	if selector.IDs == nil {
		return nil
	}
	if len(selector.IDs) == 0 || len(selector.IDs) > MaxStopSelectorIDs {
		return errors.New("agent selector ids must list 1 to 100 agents")
	}
	seen := make(map[string]bool, len(selector.IDs))
	for _, agentID := range selector.IDs {
		if !id.ValidAgent(agentID) {
			return errors.New("invalid agent selector ids entry")
		}
		if seen[agentID] {
			return errors.New("agent selector ids must be unique")
		}
		seen[agentID] = true
	}
	return nil
}

func (selector StopSelector) Matches(agent Agent) bool {
	return (selector.IDs == nil || slices.Contains(selector.IDs, agent.ID)) &&
		hasTags(agent.Tags, selector.Tags) &&
		(selector.Type == "" || selector.Type == agent.Type) &&
		(selector.Version == "" || selector.Version == agent.Version) &&
		(selector.Hostname == "" || selector.Hostname == agent.Server.Hostname)
}

func hasTags(agentTags, required []string) bool {
	for _, tag := range required {
		if !slices.Contains(agentTags, tag) {
			return false
		}
	}
	return true
}

func (selector *StopSelector) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return errors.New("agent selector must be an object")
	}
	var next StopSelector
	for name, raw := range fields {
		if err := next.decodeField(name, raw); err != nil {
			return err
		}
	}
	if err := next.Validate(); err != nil {
		return err
	}
	*selector = next
	return nil
}

func (selector *StopSelector) decodeField(name string, raw json.RawMessage) error {
	if name == "ids" || name == "tags" {
		var values []string
		if err := json.Unmarshal(raw, &values); err != nil || values == nil {
			return errors.New("agent selector " + name + " must be an array of strings")
		}
		if name == "ids" {
			selector.IDs = values
		} else {
			selector.Tags = values
		}
		return nil
	}
	var value *string
	if err := json.Unmarshal(raw, &value); err != nil || value == nil || *value == "" {
		return errors.New("supplied agent selector fields must be nonempty strings")
	}
	switch name {
	case "type":
		selector.Type = AgentType(*value)
	case "version":
		selector.Version = *value
	case "hostname":
		selector.Hostname = *value
	default:
		return errors.New("unknown agent selector field")
	}
	return nil
}
