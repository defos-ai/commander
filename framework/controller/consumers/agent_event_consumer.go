package consumers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain"
	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
	agentmodel "github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	"github.com/defos-ai/commander/framework/internal/state"
)

type AgentEventConsumer struct {
	Inventory agentmodel.AgentStore
	Actions   actionmodel.ActionStore
	State     *state.State
}

func (c AgentEventConsumer) Consume(ctx context.Context, message messages.Message) error {
	receivedAt := time.Now().UTC()
	if message.Type != controllerevents.CommandFailed {
		if fresh, err := c.admitFresh(message, receivedAt); !fresh {
			return err
		}
	}
	record, err := c.eventAgent(ctx, message)
	if err != nil {
		return err
	}
	var resultErr error
	changed := false
	switch message.Type {
	case controllerevents.AgentStarted, controllerevents.AgentHeartbeat, controllerevents.AgentUpdated, controllerevents.AgentStopped:
		var snapshot agentmodel.AgentSnapshot
		snapshot, resultErr = eventDescription(message)
		if resultErr == nil {
			record, changed, err = c.observe(ctx, record, snapshot, message, receivedAt)
			if errors.Is(err, agentmodel.ErrUnknownAgent) {
				// The store retained an expiry marker and rejected an older replay.
				return nil
			}
			if err != nil {
				return err
			}
		}
	case controllerevents.CommandFailed:
		resultErr = commandFailureReply(message)
	default:
		return InvalidMessage(fmt.Errorf("unsupported event type %q", message.Type))
	}
	if err := c.State.CheckOpen(); err != nil {
		return err
	}
	if changed {
		c.State.Notify()
	}
	var handlingErr error
	if resultErr != nil {
		handlingErr = InvalidMessage(resultErr)
	}
	handlingErr = c.replyPending(message, record, resultErr, handlingErr)
	if changed && message.Type == controllerevents.AgentStopped && record.Status == agentmodel.AgentStopped {
		c.State.FailAgent(message.AgentID, state.ErrAgentNotRunning)
	}
	return handlingErr
}

// admitFresh reports whether an agent event is recent enough to observe. A
// stale reply still releases the caller waiting for it.
func (c AgentEventConsumer) admitFresh(message messages.Message, receivedAt time.Time) (bool, error) {
	fresh, err := freshObservation(message.CreatedAt, receivedAt, c.State.HeartbeatTimeout)
	if err != nil {
		return false, InvalidMessage(err)
	}
	if !fresh {
		if pending, ok := c.State.Pending[message.CorrelationID]; ok && pending.AgentID == message.AgentID {
			delete(c.State.Pending, message.CorrelationID)
			pending.Reply <- state.CommandReply{Message: message, Err: errors.New("agent reply is older than the heartbeat timeout")}
		}
		return false, nil
	}
	return true, nil
}

// eventAgent reads the reporting agent. Only start and heartbeat events may
// introduce an agent that inventory does not know.
func (c AgentEventConsumer) eventAgent(ctx context.Context, message messages.Message) (agentmodel.Agent, error) {
	record, err := c.Inventory.Get(ctx, message.AgentID)
	if err != nil && !errors.Is(err, agentmodel.ErrUnknownAgent) {
		return agentmodel.Agent{}, fmt.Errorf("read agent inventory for event: %w", err)
	}
	missingAgent := errors.Is(err, agentmodel.ErrUnknownAgent)
	if missingAgent && message.Type != controllerevents.AgentStarted && message.Type != controllerevents.AgentHeartbeat {
		return agentmodel.Agent{}, InvalidMessage(errors.New("event refers to an unknown agent"))
	}
	return record, nil
}

// eventDescription validates the snapshot described by a lifecycle event.
func eventDescription(message messages.Message) (agentmodel.AgentSnapshot, error) {
	snapshot, err := descriptionReply(message)
	if err == nil && message.Type == controllerevents.AgentStopped && snapshot.Status != agentmodel.AgentStopped {
		err = errors.New("stopped event must describe a stopped agent")
	}
	return snapshot, err
}

func commandFailureReply(message messages.Message) error {
	var detail executions.CommandError
	if err := domain.Decode(message.Payload, &detail); err != nil {
		return err
	}
	if detail.ErrorType == "" || detail.Message == "" {
		return errors.New("command failure must contain an error type and message")
	}
	return nil
}

// replyPending completes the controller call waiting for this event, if any,
// and returns the handling error after checking the reply type.
func (c AgentEventConsumer) replyPending(message messages.Message, record agentmodel.Agent, resultErr, handlingErr error) error {
	pending, ok := c.State.Pending[message.CorrelationID]
	if !ok || pending.AgentID != message.AgentID {
		return handlingErr
	}
	if resultErr == nil {
		switch {
		case message.Type == controllerevents.CommandFailed:
			var detail executions.CommandError
			_ = domain.Decode(message.Payload, &detail)
			resultErr = &executions.CommandFailure{AgentID: message.AgentID, CommandID: message.CorrelationID, Detail: detail}
		case message.Type != pending.Expected:
			resultErr = fmt.Errorf("unexpected agent reply %q, expected %q", message.Type, pending.Expected)
			handlingErr = InvalidMessage(resultErr)
		}
	}
	delete(c.State.Pending, message.CorrelationID)
	pending.Reply <- state.CommandReply{Message: message, Record: c.State.Snapshot(record, time.Now().UTC()), Err: resultErr}
	return handlingErr
}

func (c AgentEventConsumer) observe(ctx context.Context, record agentmodel.Agent, snapshot agentmodel.AgentSnapshot, message messages.Message, receivedAt time.Time) (agentmodel.Agent, bool, error) {
	record, changed := c.mergeObservation(record, snapshot, message, receivedAt)
	if changed {
		var err error
		record, changed, err = c.persistObservation(ctx, record, message, receivedAt)
		if err != nil {
			return agentmodel.Agent{}, false, err
		}
	}
	if message.CreatedAt.Equal(record.ObservedAt) {
		if err := c.repairAnnouncedActions(ctx, record); err != nil {
			return agentmodel.Agent{}, false, err
		}
	}
	return record, changed || message.CreatedAt.Equal(record.ObservedAt), nil
}

// mergeObservation applies a newer snapshot and any heartbeat renewal to the
// record and reports whether either changed it.
func (c AgentEventConsumer) mergeObservation(record agentmodel.Agent, snapshot agentmodel.AgentSnapshot, message messages.Message, receivedAt time.Time) (agentmodel.Agent, bool) {
	newSnapshot := message.CreatedAt.After(record.ObservedAt)
	heartbeat := message.Type == controllerevents.AgentStarted || message.Type == controllerevents.AgentHeartbeat
	heartbeatAt := message.CreatedAt
	if heartbeatAt.After(receivedAt) {
		heartbeatAt = receivedAt
	}
	renew := heartbeat && heartbeatAt.After(record.LastHeartbeat) && (newSnapshot || record.Status != agentmodel.AgentStopped)
	if newSnapshot {
		if record.StopCommandID != "" && snapshot.Status != agentmodel.AgentStopped {
			snapshot.Status = agentmodel.AgentStopRequested
		}
		record.AgentSnapshot = snapshot
		record.ObservedAt, record.Stale = message.CreatedAt, false
	}
	if renew {
		// Liveness and snapshot ordering use independent source clocks. A
		// delayed heartbeat can renew the current snapshot without reverting it.
		record.LastHeartbeat = heartbeatAt
		record.LeaseExpiresAt = heartbeatAt.Add(c.State.HeartbeatTimeout)
		record.Stale = false
	}
	return record, newSnapshot || renew
}

// persistObservation saves a changed record. When the store holds a newer
// observation, it returns that record as unchanged.
func (c AgentEventConsumer) persistObservation(ctx context.Context, record agentmodel.Agent, message messages.Message, receivedAt time.Time) (agentmodel.Agent, bool, error) {
	if receivedAt.After(record.LastSeen) {
		record.LastSeen = receivedAt
	}
	if err := c.Inventory.Upsert(ctx, record); errors.Is(err, agentmodel.ErrStaleObservation) {
		current, err := c.Inventory.Get(ctx, message.AgentID)
		if err != nil {
			return agentmodel.Agent{}, false, err
		}
		return current, false, nil
	} else if err != nil {
		return agentmodel.Agent{}, false, fmt.Errorf("persist agent observation: %w", err)
	}
	return record, true, nil
}

// repairAnnouncedActions rewrites the catalog for the accepted observation.
// Repeating it can repair catalog writes that failed after inventory was
// saved. Callers must never replay older definitions.
func (c AgentEventConsumer) repairAnnouncedActions(ctx context.Context, record agentmodel.Agent) error {
	for _, entry := range record.Actions {
		entry.Status, entry.StatusReason = actionmodel.Unknown, ""
		entry.MissingRequirements = nil
		if err := c.Actions.Upsert(ctx, entry); err != nil {
			return fmt.Errorf("persist announced action %q: %w", entry.Name, err)
		}
	}
	return nil
}

func descriptionReply(message messages.Message) (agentmodel.AgentSnapshot, error) {
	if !utf8.Valid(message.Payload) {
		return agentmodel.AgentSnapshot{}, errors.New("agent description must be valid UTF-8 JSON")
	}
	var description agentmodel.AgentSnapshot
	if err := domain.Decode(message.Payload, &description); err != nil {
		return agentmodel.AgentSnapshot{}, err
	}
	if err := validateDescriptionIdentity(description, message.AgentID); err != nil {
		return agentmodel.AgentSnapshot{}, err
	}
	if err := validateDescriptionState(description); err != nil {
		return agentmodel.AgentSnapshot{}, err
	}
	seen, err := validateDescriptionActions(description.Actions)
	if err != nil {
		return agentmodel.AgentSnapshot{}, err
	}
	if err := validateWorkRequirements(description, seen); err != nil {
		return agentmodel.AgentSnapshot{}, err
	}
	return description, nil
}

func validateDescriptionIdentity(description agentmodel.AgentSnapshot, agentID string) error {
	if description.ID != agentID {
		return errors.New("agent description must identify the reporting agent")
	}
	if !id.ValidType(string(description.Type)) {
		return errors.New("agent description must declare a valid type")
	}
	kind, ok := id.RuntimeType(description.ID, id.Agent)
	if !ok || kind != strings.TrimSuffix(string(description.Type), "-agent") {
		return errors.New("agent ID must match its type")
	}
	if err := agentmodel.ValidateVersion(description.Version); err != nil {
		return err
	}
	return description.Server.Validate()
}

func validateDescriptionState(description agentmodel.AgentSnapshot) error {
	switch description.Status {
	case agentmodel.AgentIdle, agentmodel.AgentDiscovering, agentmodel.AgentReady, agentmodel.AgentWorking, agentmodel.AgentUnavailable, agentmodel.AgentStopped:
	default:
		return errors.New("agent description has an invalid status")
	}
	if err := agentmodel.ValidateDependencies(description.Dependencies); err != nil {
		return err
	}
	if err := agentmodel.ValidateTags(description.Tags); err != nil {
		return err
	}
	if err := outbound.ValidateTypes(description.MessageTypes); err != nil {
		return err
	}
	sessionIDs := map[string]bool{}
	for _, item := range description.Sessions {
		if err := item.Validate(); err != nil {
			return err
		}
		if item.OwnerAgentID != description.ID || sessionIDs[item.ID] {
			return errors.New("invalid session ownership")
		}
		sessionIDs[item.ID] = true
	}
	return nil
}

// validateDescriptionActions returns the set of announced action names.
func validateDescriptionActions(entries []actionmodel.Action) (map[string]bool, error) {
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if err := entry.Validate(); err != nil {
			return nil, fmt.Errorf("agent action %q: %w", entry.Name, err)
		}
		if strings.TrimSpace(entry.Name) == "" || seen[entry.Name] {
			return nil, errors.New("agent action names must be nonblank and unique")
		}
		seen[entry.Name] = true
		if entry.Status != actionmodel.Unknown && entry.Status != actionmodel.Ready && entry.Status != actionmodel.Unavailable {
			return nil, errors.New("agent action has an invalid status")
		}
	}
	return seen, nil
}

func validateWorkRequirements(snapshot agentmodel.AgentSnapshot, actions map[string]bool) error {
	work := snapshot.Work
	if work == nil || len(work.MissingRequirements) == 0 {
		return nil
	}
	if snapshot.Status != agentmodel.AgentWorking || !id.Valid(work.CommandID) || !actions[work.ActionName] {
		return errors.New("runtime requirements must identify an executing command and action")
	}
	if (work.OperationID != "" || work.TaskID != "") && (!id.Valid(work.OperationID) || !id.Valid(work.TaskID)) {
		return errors.New("runtime requirements require both operation and task UUIDs, or neither")
	}
	seen := make(map[actionmodel.Requirement]bool, len(work.MissingRequirements))
	for _, requirement := range work.MissingRequirements {
		if err := requirement.Validate(); err != nil {
			return fmt.Errorf("runtime requirement: %w", err)
		}
		if seen[requirement] {
			return errors.New("runtime requirements must be unique")
		}
		seen[requirement] = true
	}
	return nil
}
