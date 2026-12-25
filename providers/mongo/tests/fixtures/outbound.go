package fixtures

import (
	"encoding/json"
	"time"

	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
)

func OutboundMessage(taskID, agentType string) outbound.Message {
	return outbound.Message{ID: id.New(), Type: "service.observed/v1", AgentType: agentType, AgentID: agentType + "-00000001",
		OperationID: "7b1a0c4e-3f6d-4c52-9a55-0f2f9f2d7a11", TaskID: taskID, ObservedAt: time.Date(2026, 12, 25, 9, 30, 0, 123456789, time.UTC),
		Data: json.RawMessage(`{"port":443,"banner":"<nginx>"}`)}
}
