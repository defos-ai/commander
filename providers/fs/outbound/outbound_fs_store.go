package outbound

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	"github.com/defos-ai/commander/providers/fs/internal/jsonfile"
)

// OutboundFsStore keeps every message in its own file and lists the messages of
// a task in one more. That list decides what is accepted, counted and forwarded.
// Tasks that may have messages to forward leave a marker for the agent type, so
// that finding them doesn't read every task ever run.
type OutboundFsStore struct{ root string }

var _ outbound.Store = (*OutboundFsStore)(nil)

type entry struct {
	MessageID string `json:"message_id"`
	AgentType string `json:"agent_type"`
	Forwarded bool   `json:"forwarded"`
	// AcceptedAt is assigned by the store, not the reporting agent. Reopening or
	// repeating a message preserves its place ahead of newly accepted work.
	AcceptedAt time.Time `json:"accepted_at,omitzero"`
	// Outcome is set for Commander's own message about the end of the task.
	Outcome string `json:"outcome,omitempty"`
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
		if position(entries, message.ID) >= 0 {
			return entries, s.saveMessage(ctx, message)
		}
		if slices.ContainsFunc(entries, func(entry entry) bool { return entry.Outcome != "" }) {
			return nil, outbound.ErrTaskEnded
		}
		return s.add(ctx, entries, message, "")
	})
}

func (s *OutboundFsStore) Finish(ctx context.Context, outcome outbound.TaskOutcome) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if err := outcome.Validate(); err != nil {
		return err
	}
	return s.updateTask(ctx, outcome.TaskID, func(entries []entry) ([]entry, error) {
		accepted := 0
		for _, entry := range entries {
			if entry.Outcome == string(outcome.Status) {
				return entries, nil
			}
			if entry.Outcome == "" {
				accepted++
			}
		}
		message, err := outcome.Message(accepted)
		if err != nil {
			return nil, err
		}
		return s.add(ctx, entries, message, string(outcome.Status))
	})
}

// add saves the message and the marker before the list names them, so that it
// never names a message that can't be read or found.
func (s *OutboundFsStore) add(ctx context.Context, entries []entry, message outbound.Message, outcome string) ([]entry, error) {
	if err := s.saveMessage(ctx, message); err != nil {
		return nil, err
	}
	if err := mark(s.waitingPath(message.AgentType, message.TaskID)); err != nil {
		return nil, err
	}
	return append(entries, entry{MessageID: message.ID, AgentType: message.AgentType, Outcome: outcome, AcceptedAt: time.Now().UTC()}), nil
}

func (s *OutboundFsStore) Pending(ctx context.Context, exceptAgentTypes []string, limit int) ([]outbound.Message, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if err := domain.ValidatePageLimit(limit); err != nil {
		return nil, err
	}
	entries, err := s.pendingEntries(ctx, exceptAgentTypes, limit)
	if err != nil {
		return nil, err
	}
	var page []outbound.Message
	for _, entry := range entries {
		message, err := s.readMessage(ctx, entry.MessageID)
		if err != nil {
			return nil, fmt.Errorf("read accepted outbound message: %w", err)
		}
		page = append(page, message)
	}
	return page, nil
}

// pendingEntries keeps only the oldest page of metadata. It does not read any
// message body outside that page. Entries written before acceptance timestamps
// were recorded have zero times and drain before newly accepted work.
func (s *OutboundFsStore) pendingEntries(ctx context.Context, exceptAgentTypes []string, limit int) ([]entry, error) {
	agentTypes, err := names(filepath.Join(s.root, "waiting"), id.ValidType)
	if err != nil {
		return nil, err
	}
	var page []entry
	for _, agentType := range agentTypes {
		if slices.Contains(exceptAgentTypes, agentType) {
			continue
		}
		tasks, err := names(filepath.Join(s.root, "waiting", agentType), id.Valid)
		if err != nil {
			return nil, err
		}
		for _, taskID := range tasks {
			if page, err = s.appendWaiting(ctx, page, agentType, taskID, limit); err != nil {
				return nil, err
			}
		}
	}
	return page, nil
}

func (s *OutboundFsStore) appendWaiting(ctx context.Context, page []entry, agentType, taskID string, limit int) ([]entry, error) {
	entries, err := s.readTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Forwarded || entry.AgentType != agentType {
			continue
		}
		page = append(page, entry)
		slices.SortFunc(page, earlier)
		page = page[:min(len(page), limit)]
	}
	return page, nil
}

func earlier(a, b entry) int {
	return cmp.Or(a.AcceptedAt.Compare(b.AcceptedAt), strings.Compare(a.MessageID, b.MessageID))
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
		if slices.ContainsFunc(entries, func(entry entry) bool { return entry.AgentType == message.AgentType && !entry.Forwarded }) {
			return entries, nil
		}
		// Every message with this topic is out. If saving the list fails now, only
		// a repeat of this one is lost.
		return entries, unmark(s.waitingPath(message.AgentType, message.TaskID))
	})
}

func (s *OutboundFsStore) Watch(ctx context.Context, operationID string) error {
	if err := checkOperation(ctx, operationID); err != nil {
		return err
	}
	return mark(s.watchedPath(operationID))
}

func (s *OutboundFsStore) Unwatch(ctx context.Context, operationID string) error {
	if err := checkOperation(ctx, operationID); err != nil {
		return err
	}
	return unmark(s.watchedPath(operationID))
}

func (s *OutboundFsStore) Watched(ctx context.Context) ([]string, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	return names(filepath.Join(s.root, "operations"), id.Valid)
}

// updateTask changes one task's list under its lock.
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

func (s *OutboundFsStore) taskPath(taskID string) string {
	return filepath.Join(s.root, "tasks", taskID+".json")
}

func (s *OutboundFsStore) messagePath(messageID string) string {
	return filepath.Join(s.root, "messages", messageID+".json")
}

func (s *OutboundFsStore) waitingPath(agentType, taskID string) string {
	return filepath.Join(s.root, "waiting", agentType, taskID)
}

func (s *OutboundFsStore) watchedPath(operationID string) string {
	return filepath.Join(s.root, "operations", operationID)
}

func position(entries []entry, messageID string) int {
	return slices.IndexFunc(entries, func(entry entry) bool { return entry.MessageID == messageID })
}

func decodeEntries(data []byte) ([]entry, error) {
	var entries []entry
	if err := decode(data, &entries); err != nil {
		return nil, fmt.Errorf("outbound messages of a task: %w", err)
	}
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		_, repeated := seen[entry.MessageID]
		if !id.Valid(entry.MessageID) || !id.ValidType(entry.AgentType) || repeated {
			return nil, errors.New("outbound messages of a task contain an invalid or repeated entry")
		}
		seen[entry.MessageID] = struct{}{}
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

// mark leaves an empty file whose name is all it says. It confirms the file also
// when an interrupted call left it there.
func mark(path string) error {
	if err := prepareDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && !info.Mode().IsRegular() {
		return errors.New("outbound message marker must be a regular file")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return jsonfile.PrepareDirectory(filepath.Dir(path))
}

func unmark(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// names lists the entries of a directory that nothing else writes to.
func names(directory string, valid func(string) bool) ([]string, error) {
	entries, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !valid(entry.Name()) {
			return nil, fmt.Errorf("unexpected name %q in the outbound message database", entry.Name())
		}
		result = append(result, entry.Name())
	}
	return result, nil
}

func checkOperation(ctx context.Context, operationID string) error {
	if !id.Valid(operationID) {
		return errors.New("watched operation requires an operation UUID")
	}
	return checkContext(ctx)
}

func checkContext(ctx context.Context) error {
	if ctx == nil {
		return errors.New("outbound message database requires a context")
	}
	return ctx.Err()
}
