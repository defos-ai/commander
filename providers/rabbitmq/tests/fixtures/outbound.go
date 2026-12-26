package fixtures

import (
	"encoding/json"
	"time"

	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
)

// OutboundMessage is from an agent type of its own, so that tests sharing a
// broker don't receive each other's messages.
func OutboundMessage() outbound.Message {
	return outbound.Message{ID: id.New(), Type: "service.observed/v1", AgentType: "recon-" + id.New()[:8], AgentID: "recon-agent-00000001",
		OperationID: id.New(), TaskID: id.New(), ObservedAt: time.Date(2026, 12, 25, 9, 30, 0, 123456789, time.UTC),
		Data: json.RawMessage(`{"banner":"<nginx>"}`)}
}
