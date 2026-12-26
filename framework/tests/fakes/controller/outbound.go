package fakes

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/outbound"
)

// OutboundInventory knows at most one agent.
type OutboundInventory struct {
	agents.AgentStore
	agent *agents.Agent
}

func (s *OutboundInventory) Register(agent agents.Agent) {
	agent = agent.Clone()
	s.agent = &agent
}

func (s *OutboundInventory) Forget() { s.agent = nil }

func (s *OutboundInventory) Get(_ context.Context, agentID string) (agents.Agent, error) {
	if s.agent == nil || s.agent.ID != agentID {
		return agents.Agent{}, agents.ErrUnknownAgent
	}
	return s.agent.Clone(), nil
}

// OutboundState records in which order files and messages are saved.
type OutboundState struct {
	artifacts.ArtifactStore
	messages []outbound.Message
	files    []artifacts.Artifact
	order    []string
	failure  error
}

func (s *OutboundState) Create(_ context.Context, artifact artifacts.Artifact) error {
	index := slices.IndexFunc(s.files, func(saved artifacts.Artifact) bool { return saved.ID == artifact.ID })
	if index >= 0 && !s.files[index].Equal(artifact) {
		return artifacts.ErrArtifactConflict
	}
	if index < 0 {
		s.files = append(s.files, artifact.Clone())
	}
	s.order = append(s.order, "files")
	return nil
}

// Accept saves the message also when it fails, as a store with a lost reply.
func (s *OutboundState) Accept(_ context.Context, message outbound.Message) error {
	index := slices.IndexFunc(s.messages, func(saved outbound.Message) bool { return saved.ID == message.ID })
	if index >= 0 && !s.messages[index].Equal(message) {
		return outbound.ErrConflict
	}
	if index < 0 {
		s.messages = append(s.messages, message.Clone())
	}
	s.order = append(s.order, "message")
	return s.failure
}

func (s *OutboundState) Fail(err error) { s.failure = err }

func (s *OutboundState) Messages() []outbound.Message {
	messages := make([]outbound.Message, 0, len(s.messages))
	for _, message := range s.messages {
		messages = append(messages, message.Clone())
	}
	return messages
}

func (s *OutboundState) Order() []string { return slices.Clone(s.order) }

// OutboundDatabase keeps everything in memory. It accepts messages for tasks that
// ended too, since only the providers decide about that.
type OutboundDatabase struct {
	mu       sync.Mutex
	pending  []outbound.Message
	outcomes []outbound.TaskOutcome
	watched  []string
}

var _ outbound.Store = (*OutboundDatabase)(nil)

func (d *OutboundDatabase) Append(_ context.Context, message outbound.Message) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pending = append(d.pending, message.Clone())
	return nil
}

func (d *OutboundDatabase) Finish(_ context.Context, outcome outbound.TaskOutcome) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Contains(d.outcomes, outcome) {
		d.outcomes = append(d.outcomes, outcome)
	}
	return nil
}

// Outcomes lists what was saved about the end of tasks.
func (d *OutboundDatabase) Outcomes() []outbound.TaskOutcome {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.outcomes)
}

func (d *OutboundDatabase) Watch(_ context.Context, operationID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.watched = append(d.watched, operationID)
	return nil
}

func (d *OutboundDatabase) Unwatch(_ context.Context, operationID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.watched = slices.DeleteFunc(d.watched, func(watched string) bool { return watched == operationID })
	return nil
}

func (d *OutboundDatabase) Watched(context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.watched), nil
}

func (d *OutboundDatabase) Pending(_ context.Context, exceptAgentTypes []string, limit int) ([]outbound.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var page []outbound.Message
	pending := slices.Clone(d.pending)
	slices.SortFunc(pending, func(a, b outbound.Message) int { return strings.Compare(a.AgentType, b.AgentType) })
	for _, message := range pending {
		if len(page) < limit && !slices.Contains(exceptAgentTypes, message.AgentType) {
			page = append(page, message.Clone())
		}
	}
	return page, nil
}

func (d *OutboundDatabase) MarkForwarded(_ context.Context, message outbound.Message) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pending = slices.DeleteFunc(d.pending, func(saved outbound.Message) bool { return saved.ID == message.ID })
	return nil
}

// OutboundReceivers stands for the bus with one consumer for each agent type.
type OutboundReceivers struct {
	mu       sync.Mutex
	failures map[string]error
	attempts map[string]int
	received []string
}

func NewOutboundReceivers() *OutboundReceivers {
	return &OutboundReceivers{failures: make(map[string]error), attempts: make(map[string]int)}
}

// Answer makes every message of an agent type fail, or arrive without an error.
func (r *OutboundReceivers) Answer(agentType string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures[agentType] = err
}

func (r *OutboundReceivers) PublishOutbound(_ context.Context, message outbound.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts[message.AgentType]++
	if err := r.failures[message.AgentType]; err != nil {
		return err
	}
	r.received = append(r.received, message.ID)
	return nil
}

func (r *OutboundReceivers) Attempts(agentType string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attempts[agentType]
}

// Received lists the IDs of messages in the order of their arrival.
func (r *OutboundReceivers) Received() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.received)
}

// SlowOutboundReceiver delays successful publications while recon has no queue.
type SlowOutboundReceiver struct{ *OutboundReceivers }

func (r SlowOutboundReceiver) PublishOutbound(ctx context.Context, message outbound.Message) error {
	if message.AgentType != "recon-agent" {
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.OutboundReceivers.PublishOutbound(ctx, message)
}
