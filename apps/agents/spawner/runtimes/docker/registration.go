package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/defos-ai/commander/apps/agents/spawner/runtimes"
	"github.com/defos-ai/commander/framework/comms"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain/actions"
	"github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/id"
)

type observation struct {
	agentID string
	done    chan struct{}
	result  runtimes.Result
	err     error
}

// Observe before Start and keep draining after an action stops waiting. A new
// spawner host subscribes anew and requires a fresh registration/heartbeat.
func (m *Manager) observe(saved record) (*observation, error) {
	if current := m.observations[saved.RequestID]; current != nil {
		return current, nil
	}
	subscription, err := m.config.Bus.Subscribe(m.ctx, comms.Inbox{Topic: messages.ControllerEvents(messages.DefaultControllerType), Name: "spawn-" + id.MessageID(), Mode: comms.TransientExclusive})
	if err != nil {
		return nil, err
	}
	current := &observation{agentID: saved.AgentID, done: make(chan struct{})}
	m.observations[saved.RequestID] = current
	go func() {
		current.result, current.err = m.readRegistration(subscription, saved)
		if err := subscription.Close(); err != nil && !errors.Is(err, comms.ErrClosed) {
			current.err = errors.Join(current.err, err)
		}
		close(current.done)
	}()
	return current, nil
}

func (m *Manager) awaitRegistration(ctx context.Context, current *observation) (runtimes.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, m.config.RegistrationTimeout)
	defer cancel()
	select {
	case <-ctx.Done():
		return runtimes.Result{}, fmt.Errorf("waiting for agent %s registration (retry observes this instance): %w", current.agentID, ctx.Err())
	case <-current.done:
		if current.err != nil {
			return runtimes.Result{}, current.err
		}
		result := current.result
		result.Actions = append([]actions.Action{}, result.Actions...)
		for i := range result.Actions {
			result.Actions[i] = result.Actions[i].Clone()
		}
		return result, nil
	}
}

func (m *Manager) readRegistration(subscription comms.Subscription, saved record) (runtimes.Result, error) {
	for {
		delivery, err := subscription.Next(m.ctx)
		if err != nil {
			return runtimes.Result{}, fmt.Errorf("observe agent %s registration: %w", saved.AgentID, err)
		}
		message := delivery.Message()
		if err := delivery.Ack(m.ctx); err != nil {
			return runtimes.Result{}, fmt.Errorf("acknowledge registration observation: %w", err)
		}
		if !isFreshRegistrationMessage(message, saved.AgentID) {
			continue
		}
		var snapshot agents.AgentSnapshot
		if json.Unmarshal(message.Payload, &snapshot) != nil {
			return runtimes.Result{}, errors.New("spawned agent published invalid registration")
		}
		if snapshot.ID != saved.AgentID || string(snapshot.Type) != saved.AgentType {
			return runtimes.Result{}, errors.New("registration does not match assigned agent ID and package type")
		}
		if snapshot.Status != agents.AgentReady && snapshot.Status != agents.AgentWorking {
			continue
		}
		if snapshot.Server.Validate() != nil {
			return runtimes.Result{}, errors.New("spawned agent published invalid server metadata")
		}
		if !validActionDefinitions(snapshot.Actions) {
			return runtimes.Result{}, errors.New("spawned agent published invalid action metadata")
		}
		return runtimes.Result{AgentID: saved.AgentID, AgentType: saved.AgentType, Package: saved.Package,
			Runtime: runtimes.RuntimeDocker, Actions: snapshot.Actions}, nil
	}
}

func validActionDefinitions(definitions []actions.Action) bool {
	seen := make(map[string]bool, len(definitions))
	for _, definition := range definitions {
		if definition.Validate() != nil || seen[definition.Name] || (definition.Status != actions.Ready && definition.Status != actions.Unavailable && definition.Status != actions.Unknown) {
			return false
		}
		seen[definition.Name] = true
	}
	return true
}

func isFreshRegistrationMessage(message messages.Message, agentID string) bool {
	if message.AgentID != agentID || (message.Type != messages.AgentStarted && message.Type != messages.AgentHeartbeat) {
		return false
	}
	return message.Validate() == nil && time.Since(message.CreatedAt) <= agents.DefaultHeartbeatTimeout
}
