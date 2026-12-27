package fixtures

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	mongooutbound "github.com/defos-ai/commander/providers/mongo/outbound"
	"github.com/defos-ai/commander/providers/mongo/store"
)

// OpenOutboundDatabase has no messages, tasks or watched operations.
func OpenOutboundDatabase(t *testing.T) *store.MongoStore {
	t.Helper()
	return OpenStore(t, "outbound_messages", "outbound_tasks", "outbound_operations")
}

func OutboundStore(t *testing.T, database *store.MongoStore) *mongooutbound.OutboundMongoStore {
	t.Helper()
	store, err := mongooutbound.NewOutboundMongoStore(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func OutboundMessage(taskID, agentType string) outbound.Message {
	return outbound.Message{ID: id.New(), Type: "service.observed/v1", AgentType: agentType, AgentID: agentType + "-00000001",
		OperationID: "7b1a0c4e-3f6d-4c52-9a55-0f2f9f2d7a11", TaskID: taskID, ObservedAt: time.Date(2026, 12, 25, 9, 30, 0, 123456789, time.UTC),
		Data: json.RawMessage(`{"port":443,"banner":"<nginx>"}`)}
}

// SavedTimes is when a message was saved and first forwarded.
type SavedTimes struct {
	SavedAt     time.Time  `bson:"saved_at"`
	ForwardedAt *time.Time `bson:"forwarded_at"`
}

func OutboundTimes(t *testing.T, database *store.MongoStore, messageID string) SavedTimes {
	t.Helper()
	var times SavedTimes
	if err := database.GetByID(t.Context(), "outbound_messages", messageID, &times); err != nil {
		t.Fatal(err)
	}
	return times
}
