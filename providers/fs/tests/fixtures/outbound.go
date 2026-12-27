package fixtures

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	fsoutbound "github.com/defos-ai/commander/providers/fs/outbound"
)

func OutboundStore(t *testing.T, root string) *fsoutbound.OutboundFsStore {
	t.Helper()
	store, err := fsoutbound.NewOutboundFsStore(root)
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

// RemoveOutboundBody simulates a missing accepted message on disk.
func RemoveOutboundBody(t *testing.T, root, messageID string) {
	t.Helper()
	if err := os.Remove(filepath.Join(root, "outbound", "messages", messageID+".json")); err != nil {
		t.Fatal(err)
	}
}

// RemoveOutboundAcceptanceTimes reproduces a task list written before the store
// recorded acceptance times. Its accepted messages and delivery state stay intact.
func RemoveOutboundAcceptanceTimes(t *testing.T, root, taskID string) {
	t.Helper()
	path := filepath.Join(root, "outbound", "tasks", taskID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		delete(entry, "accepted_at")
	}
	data, err = json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// CorruptOutboundTask replaces the last accepted entry with invalid metadata.
// Its restoration function retains the original list and message bodies.
func CorruptOutboundTask(t *testing.T, root, taskID, corruption string) func() {
	t.Helper()
	path := filepath.Join(root, "outbound", "tasks", taskID+".json")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(original, &entries); err != nil {
		t.Fatal(err)
	}
	last := entries[len(entries)-1]
	switch corruption {
	case "repeated message":
		last["message_id"] = entries[0]["message_id"]
	case "invalid message ID":
		last["message_id"] = "not-a-uuid"
	case "invalid agent type":
		last["agent_type"] = "../invalid"
	default:
		t.Fatalf("unknown corruption: %s", corruption)
	}
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// UnsafeOutboundTaskLock puts a symlink or directory at the persistent lock path.
func UnsafeOutboundTaskLock(t *testing.T, root, taskID, kind string) (string, string) {
	t.Helper()
	lock := filepath.Join(root, "outbound", "tasks", taskID+".json.lock")
	protected := filepath.Join(root, "untouched.json")
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(protected, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	switch kind {
	case "symlink":
		err = os.Symlink(protected, lock)
		if err != nil && runtime.GOOS == "windows" {
			t.Skipf("creating symlinks requires Windows developer mode or administrator rights: %v", err)
		}
	case "directory":
		err = os.Mkdir(lock, 0o700)
	default:
		t.Fatalf("unknown unsafe lock kind: %s", kind)
	}
	if err != nil {
		t.Fatal(err)
	}
	return lock, protected
}
