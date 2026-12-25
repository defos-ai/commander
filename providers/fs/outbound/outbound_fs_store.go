package outbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	"github.com/defos-ai/commander/providers/fs/internal/jsonfile"
)

// OutboundFsStore keeps every message in its own file and lists the messages of
// a task in one more. That list decides what is accepted and forwarded. Tasks
// that may have messages to forward leave a marker, so that finding them doesn't
// read every task ever run.
type OutboundFsStore struct{ root string }

var _ outbound.Store = (*OutboundFsStore)(nil)

type entry struct {
	MessageID string `json:"message_id"`
	AgentType string `json:"agent_type"`
	Forwarded bool   `json:"forwarded"`
}

func NewOutboundFsStore(root string) (*OutboundFsStore, error) {
	if root == "" {
		root = filepath.Join("state", "database")
	}
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("outbound message database root must not be blank")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	return &OutboundFsStore{root: filepath.Join(absolute, "outbound")}, nil
}

func (s *OutboundFsStore) Append(ctx context.Context, message outbound.Message) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if err := message.Validate(); err != nil {
		return err
	}
	return s.updateTask(ctx, message.TaskID, func(entries []entry) ([]entry, error) {
		// The message and the marker come first: the list never names a message
		// that can't be read or found.
		if err := s.saveMessage(ctx, message); err != nil {
			return nil, err
		}
		if position(entries, message.ID) >= 0 {
			return entries, nil
		}
		if err := s.markWaiting(message.TaskID); err != nil {
			return nil, err
		}
		return append(entries, entry{MessageID: message.ID, AgentType: message.AgentType}), nil
	})
}

func (s *OutboundFsStore) Pending(ctx context.Context, exceptAgentTypes []string, limit int) ([]outbound.Message, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if err := domain.ValidatePageLimit(limit); err != nil {
		return nil, err
	}
	tasks, err := s.waitingTasks()
	if err != nil {
		return nil, err
	}
	var page []outbound.Message
	for _, taskID := range tasks {
		entries, err := s.readTask(ctx, taskID)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.Forwarded || slices.Contains(exceptAgentTypes, entry.AgentType) {
				continue
			}
			message, err := s.readMessage(ctx, entry.MessageID)
			if err != nil {
				return nil, fmt.Errorf("read accepted outbound message: %w", err)
			}
			if page = append(page, message); len(page) == limit {
				return page, nil
			}
		}
	}
	return page, nil
}

func (s *OutboundFsStore) MarkForwarded(ctx context.Context, message outbound.Message) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if !id.Valid(message.ID) || !id.Valid(message.TaskID) {
		return errors.New("forwarded outbound message requires message and task UUIDs")
	}
	return s.updateTask(ctx, message.TaskID, func(entries []entry) ([]entry, error) {
		index := position(entries, message.ID)
		if index < 0 {
			return nil, outbound.ErrUnknownMessage
		}
		entries[index].Forwarded = true
		if slices.ContainsFunc(entries, func(entry entry) bool { return !entry.Forwarded }) {
			return entries, nil
		}
		// Every message of the task is out. If saving the list fails now, only a
		// repeat of this one is lost.
		if err := os.Remove(s.waitingPath(message.TaskID)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return entries, nil
	})
}

// updateTask changes one task's list under its lock. Confirming the directories
// first also confirms a message or marker that an interrupted call left there.
func (s *OutboundFsStore) updateTask(ctx context.Context, taskID string, change func([]entry) ([]entry, error)) error {
	for _, directory := range []string{"tasks", "messages", "waiting"} {
		if err := prepareDirectory(filepath.Join(s.root, directory)); err != nil {
			return err
		}
	}
	list, err := jsonfile.OpenContext(ctx, s.taskPath(taskID))
	if err != nil {
		return err
	}
	return list.Update(ctx, func(data []byte) ([]byte, error) {
		entries, err := decodeEntries(data)
		if err != nil {
			return nil, err
		}
		if entries, err = change(entries); err != nil {
			return nil, err
		}
		return json.Marshal(entries)
	})
}

func (s *OutboundFsStore) readTask(ctx context.Context, taskID string) ([]entry, error) {
	data, err := jsonfile.Read(ctx, s.taskPath(taskID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeEntries(data)
}

func (s *OutboundFsStore) saveMessage(ctx context.Context, message outbound.Message) error {
	encoded, err := message.Encode()
	if err != nil {
		return err
	}
	file, err := jsonfile.OpenContext(ctx, s.messagePath(message.ID))
	if err != nil {
		return err
	}
	return file.Update(ctx, func(data []byte) ([]byte, error) {
		if bytes.Equal(bytes.TrimSpace(data), []byte("[]")) {
			return slices.Concat([]byte("["), encoded, []byte("]")), nil
		}
		stored, err := decodeMessage(data, message.ID)
		if err != nil {
			return nil, err
		}
		if !stored.Equal(message) {
			return nil, outbound.ErrConflict
		}
		return data, nil
	})
}

func (s *OutboundFsStore) readMessage(ctx context.Context, messageID string) (outbound.Message, error) {
	data, err := jsonfile.Read(ctx, s.messagePath(messageID))
	if err != nil {
		return outbound.Message{}, err
	}
	return decodeMessage(data, messageID)
}

func (s *OutboundFsStore) markWaiting(taskID string) error {
	path := s.waitingPath(taskID)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return err
	}
	return jsonfile.PrepareDirectory(filepath.Dir(path))
}

func (s *OutboundFsStore) waitingTasks() ([]string, error) {
	markers, err := os.ReadDir(filepath.Join(s.root, "waiting"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	tasks := make([]string, 0, len(markers))
	for _, marker := range markers {
		if !id.Valid(marker.Name()) {
			return nil, fmt.Errorf("unexpected file %q among waiting outbound messages", marker.Name())
		}
		tasks = append(tasks, marker.Name())
	}
	return tasks, nil
}

func (s *OutboundFsStore) taskPath(taskID string) string {
	return filepath.Join(s.root, "tasks", taskID+".json")
}

func (s *OutboundFsStore) messagePath(messageID string) string {
	return filepath.Join(s.root, "messages", messageID+".json")
}

func (s *OutboundFsStore) waitingPath(taskID string) string {
	return filepath.Join(s.root, "waiting", taskID)
}

func position(entries []entry, messageID string) int {
	return slices.IndexFunc(entries, func(entry entry) bool { return entry.MessageID == messageID })
}

func decodeEntries(data []byte) ([]entry, error) {
	var entries []entry
	if err := decode(data, &entries); err != nil {
		return nil, fmt.Errorf("outbound messages of a task: %w", err)
	}
	for index, entry := range entries {
		if !id.Valid(entry.MessageID) || !id.ValidType(entry.AgentType) || position(entries, entry.MessageID) != index {
			return nil, errors.New("outbound messages of a task contain an invalid or repeated entry")
		}
	}
	return entries, nil
}

func decodeMessage(data []byte, messageID string) (outbound.Message, error) {
	var stored []outbound.Message
	if err := decode(data, &stored); err != nil {
		return outbound.Message{}, fmt.Errorf("outbound message record: %w", err)
	}
	if len(stored) != 1 || stored[0].ID != messageID {
		return outbound.Message{}, errors.New("outbound message record must contain the message it is named after")
	}
	if err := stored[0].Validate(); err != nil {
		return outbound.Message{}, fmt.Errorf("invalid stored outbound message: %w", err)
	}
	return stored[0], nil
}

func decode(data []byte, destination any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("must contain one JSON array")
	}
	return nil
}

func prepareDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && !info.IsDir() {
		return errors.New("outbound message directory must not be a symlink or file")
	}
	return jsonfile.PrepareDirectory(path)
}

func checkContext(ctx context.Context) error {
	if ctx == nil {
		return errors.New("outbound message database requires a context")
	}
	return ctx.Err()
}
