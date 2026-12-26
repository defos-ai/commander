package messages

import (
	"errors"

	"github.com/defos-ai/commander/framework/id"
)

const DefaultControllerType = "default"

func AgentControls(agentID string) string { return "agents." + agentID + ".controls" }

func AgentCommands(agentID string) string { return "agents." + agentID + ".commands" }

// AgentEvents is consumed independently so long-running commands cannot delay
// confirmation that earlier action outcomes have reached the controller database.
func AgentEvents(agentID string) string { return "agents." + agentID + ".events" }

func ControllerEvents(controllerType string) string {
	return "controllers." + controllerType + ".events"
}

func ValidateControllerType(controllerType string) error {
	if !id.ValidType(controllerType) {
		return errors.New("controller type must be a lowercase type slug")
	}
	return nil
}

func ControllerCommands(controllerType string) string {
	return "controllers." + controllerType + ".commands"
}
func ControllerCancellations(controllerType string) string {
	return "controllers." + controllerType + ".cancellations"
}

// Outbound is where consumers outside Commander receive what agents of one type
// report.
func Outbound(agentType string) string { return "commander.outbound." + agentType }

func AdapterReplies(adapterID string) string { return "adapters." + adapterID + ".replies" }
