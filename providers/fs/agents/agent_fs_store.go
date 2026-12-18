package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"time"

	agentmodel "github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/id"
	"github.com/defos-ai/commander/providers/fs/internal/jsonfile"
)

type AgentFsStore struct{ root string }

// An expired record remains only while its source observation can still arrive
// within the controller's lifecycle freshness window.
type inventoryRecord struct {
	agentmodel.Agent
	Expired bool `json:"expired,omitempty"`
}

var _ agentmodel.AgentStore = (*AgentFsStore)(nil)

func NewAgentFsStore(root string) (*AgentFsStore, error) {
	if root == "" {
		root = filepath.Join("state", "database")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(absolute, "agents", ".locks"), 0700); err != nil {
		return nil, err
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, err
	}
	s := &AgentFsStore{root: absolute}
	if _, err := s.List(context.Background()); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *AgentFsStore) directory() string {
	return filepath.Join(s.root, "agents")
}

func (s *AgentFsStore) locked(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	lock, err := jsonfile.NewContext(ctx, filepath.Join(s.directory(), ".locks", "inventory.json"))
	if err != nil {
		return err
	}
	completed := false
	err = lock.View(ctx, func([]byte) error {
		info, err := os.Lstat(s.directory())
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("agent inventory must be a directory, not a symlink")
		}
		err = fn()
		completed = err == nil
		return err
	})
	// A cancellation after a committed rename must not turn a successful
	// observation or expiry into a reported failure.
	if completed {
		return nil
	}
	return err
}

func (s *AgentFsStore) Upsert(ctx context.Context, record agentmodel.Agent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	record.StopCommandID, record.StopRequestedAt = "", time.Time{}
	if err := validateInventoryRecord(record); err != nil {
		return err
	}
	snapshot := record.Clone()
	return s.locked(ctx, func() error {
		stored, err := s.read(ctx, snapshot.ID)
		if err != nil && !errors.Is(err, agentmodel.ErrUnknownAgent) {
			return err
		}
		merged, err := mergeObservation(snapshot, stored, err == nil)
		if err != nil {
			return err
		}
		_, err = s.write(ctx, inventoryRecord{Agent: merged})
		return err
	})
}

// mergeObservation applies the saved stop intent and observation ordering to
// snapshot. stored is meaningful only when found.
func mergeObservation(snapshot agentmodel.Agent, stored inventoryRecord, found bool) (agentmodel.Agent, error) {
	if found {
		snapshot.StopCommandID, snapshot.StopRequestedAt = stored.StopCommandID, stored.StopRequestedAt
	}
	if snapshot.StopCommandID != "" && snapshot.Status != agentmodel.AgentStopped {
		snapshot.Status = agentmodel.AgentStopRequested
	} else if snapshot.Status == agentmodel.AgentStopRequested {
		return agentmodel.Agent{}, errors.New("observation cannot request an agent stop")
	}
	if !found || stored.ObservedAt.IsZero() || snapshot.ObservedAt.After(stored.ObservedAt) {
		return snapshot, nil
	}
	return renewLiveness(snapshot, stored)
}

// renewLiveness handles an observation no newer than the saved mark.
func renewLiveness(snapshot agentmodel.Agent, stored inventoryRecord) (agentmodel.Agent, error) {
	if stored.Expired || stored.Status == agentmodel.AgentStopped ||
		!snapshot.ObservedAt.Equal(stored.ObservedAt) || !snapshot.LastHeartbeat.After(stored.LastHeartbeat) ||
		!reflect.DeepEqual(snapshot.AgentSnapshot, stored.AgentSnapshot) {
		return agentmodel.Agent{}, agentmodel.ErrStaleObservation
	}
	// Equal marks may renew liveness only for the same public snapshot.
	// Keep the current snapshot and renew only its liveness metadata.
	renewed := stored.Agent.Clone()
	renewed.LastHeartbeat, renewed.LeaseExpiresAt = snapshot.LastHeartbeat, snapshot.LeaseExpiresAt
	if snapshot.LastSeen.After(renewed.LastSeen) {
		renewed.LastSeen = snapshot.LastSeen
	}
	renewed.Stale = false
	return renewed, nil
}

func (s *AgentFsStore) RequestStop(ctx context.Context, agentID, commandID string, requestedAt time.Time) (agentmodel.Agent, error) {
	if err := ctx.Err(); err != nil {
		return agentmodel.Agent{}, err
	}
	if err := agentmodel.ValidateStopRequest(commandID, requestedAt); err != nil {
		return agentmodel.Agent{}, err
	}
	if !id.ValidAgent(agentID) {
		return agentmodel.Agent{}, agentmodel.ErrUnknownAgent
	}
	var result agentmodel.Agent
	err := s.locked(ctx, func() error {
		stored, err := s.read(ctx, agentID)
		if err != nil {
			return err
		}
		if stored.Expired {
			return agentmodel.ErrUnknownAgent
		}
		if stored.StopCommandID == "" && stored.Status != agentmodel.AgentStopped {
			stored.StopCommandID, stored.StopRequestedAt, stored.Status = commandID, requestedAt, agentmodel.AgentStopRequested
			if _, err := s.write(ctx, stored); err != nil {
				return err
			}
		} else if stored.StopCommandID != "" && stored.Status != agentmodel.AgentStopped {
			// Confirm a prior publication whose directory sync may have failed.
			if err := syncInventoryDirectory(s.directory()); err != nil {
				return err
			}
		}
		result = stored.Agent.Clone()
		return nil
	})
	return result, err
}

func (s *AgentFsStore) Get(ctx context.Context, agentID string) (agentmodel.Agent, error) {
	if err := ctx.Err(); err != nil {
		return agentmodel.Agent{}, err
	}
	if !id.ValidAgent(agentID) {
		return agentmodel.Agent{}, agentmodel.ErrUnknownAgent
	}
	var result agentmodel.Agent
	err := s.locked(ctx, func() error {
		stored, err := s.read(ctx, agentID)
		if err != nil {
			return err
		}
		if stored.Expired {
			return agentmodel.ErrUnknownAgent
		}
		result = stored.Agent
		return nil
	})
	return result, err
}

func (s *AgentFsStore) List(ctx context.Context) ([]agentmodel.Agent, error) {
	result := []agentmodel.Agent{}
	err := s.locked(ctx, func() error {
		records, err := s.list(ctx)
		if err != nil {
			return err
		}
		for _, record := range records {
			if !record.Expired {
				result = append(result, record.Agent)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *AgentFsStore) list(ctx context.Context) ([]inventoryRecord, error) {
	records := []inventoryRecord{}
	entries, err := os.ReadDir(s.directory())
	if errors.Is(err, os.ErrNotExist) {
		return records, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		agentID := strings.TrimSuffix(entry.Name(), ".json")
		if !id.ValidAgent(agentID) {
			return nil, fmt.Errorf("invalid inventory record filename %q", entry.Name())
		}
		record, err := s.read(ctx, agentID)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].ID < records[j].ID })
	return records, nil
}

// DeleteExpired compares each current heartbeat while holding the same lock as
// Upsert. Recent observation marks survive as hidden tombstones until cutoff
// catches up; returned records became absent, even if a later write fails.
func (s *AgentFsStore) DeleteExpired(ctx context.Context, cutoff time.Time) ([]agentmodel.Agent, error) {
	deleted := []agentmodel.Agent{}
	err := s.locked(ctx, func() error {
		records, err := s.list(ctx)
		if err != nil {
			return err
		}
		removed := false
		for _, record := range records {
			if survivesExpiry(record, cutoff) {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			absent, fileRemoved, err := s.expireRecord(ctx, record, cutoff)
			if absent {
				deleted = append(deleted, record.Agent)
			}
			removed = removed || fileRemoved
			if err != nil {
				return err
			}
		}
		if removed {
			return syncInventoryDirectory(s.directory())
		}
		return nil
	})
	return deleted, err
}

func survivesExpiry(record inventoryRecord, cutoff time.Time) bool {
	if record.Status == agentmodel.AgentStopRequested {
		return true
	}
	return record.Expired && record.ObservedAt.After(cutoff) ||
		!record.Expired && !record.LastHeartbeat.IsZero() && record.LastHeartbeat.After(cutoff)
}

// expireRecord hides a live record whose observation mark is newer than cutoff
// and removes any other record file. absent reports a record that callers could
// see before; it holds after a committed tombstone even when err is set.
func (s *AgentFsStore) expireRecord(ctx context.Context, record inventoryRecord, cutoff time.Time) (absent, fileRemoved bool, err error) {
	if !record.Expired && record.ObservedAt.After(cutoff) {
		record.Expired = true
		committed, err := s.write(ctx, record)
		return committed, false, err
	}
	if err := os.Remove(filepath.Join(s.directory(), record.ID+".json")); err != nil {
		return false, false, err
	}
	return !record.Expired, true, nil
}

func (s *AgentFsStore) read(ctx context.Context, agentID string) (inventoryRecord, error) {
	if err := ctx.Err(); err != nil {
		return inventoryRecord{}, err
	}
	return readInventoryRecord(ctx, filepath.Join(s.directory(), agentID+".json"), agentID)
}

func readInventoryRecord(ctx context.Context, path, agentID string) (inventoryRecord, error) {
	if err := regularInventoryFile(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return inventoryRecord{}, agentmodel.ErrUnknownAgent
		}
		return inventoryRecord{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return inventoryRecord{}, err
	}
	var stored inventoryRecord
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&stored); err != nil {
		return inventoryRecord{}, fmt.Errorf("decode inventory record: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return inventoryRecord{}, errors.New("inventory file must contain exactly one record")
	}
	if err := validateInventoryRecord(stored.Agent); err != nil {
		return inventoryRecord{}, err
	}
	if stored.ID != agentID {
		return inventoryRecord{}, errors.New("inventory record identity does not match its path")
	}
	if err := ctx.Err(); err != nil {
		return inventoryRecord{}, err
	}
	return stored, nil
}

// write reports whether the rename committed, even if directory sync fails.
// Callers already read the existing observation under the inventory lock, so a
// replacement cannot conceal malformed records.
func (s *AgentFsStore) write(ctx context.Context, record inventoryRecord) (bool, error) {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return false, err
	}
	directory := s.directory()
	if err := os.MkdirAll(directory, 0700); err != nil {
		return false, err
	}
	file, err := os.CreateTemp(directory, "."+record.ID+"-*.tmp")
	if err != nil {
		return false, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(append(data, '\n')); err != nil {
		return false, err
	}
	if err := file.Sync(); err != nil {
		return false, err
	}
	if err := file.Close(); err != nil {
		return false, err
	}
	path := filepath.Join(directory, record.ID+".json")
	if err := regularInventoryFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return false, err
	}
	return true, syncInventoryDirectory(directory)
}

func regularInventoryFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("inventory record must be a regular file, not a symlink or directory")
	}
	return nil
}

func syncInventoryDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func validateInventoryRecord(record agentmodel.Agent) error {
	if !id.ValidAgent(record.ID) {
		return errors.New("invalid inventory agent ID")
	}
	if record.LastSeen.IsZero() {
		return errors.New("inventory observation must have a receipt timestamp")
	}
	if record.StopCommandID != "" || !record.StopRequestedAt.IsZero() {
		if err := agentmodel.ValidateStopRequest(record.StopCommandID, record.StopRequestedAt); err != nil {
			return fmt.Errorf("invalid stored agent stop request: %w", err)
		}
	}
	return record.Server.Validate()
}
