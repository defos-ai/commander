package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/defos-ai/commander/framework/comms"
	agentcommands "github.com/defos-ai/commander/framework/comms/clients/agent/commands"
	events "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/domain/sessions"
)

func (a *Agent) serveSessions(ctx context.Context, bus comms.Bus, publisher events.Client, stop context.CancelCauseFunc) (<-chan struct{}, error) {
	if a.config.Sessions == nil {
		return nil, nil
	}
	sub, err := bus.Subscribe(ctx, comms.Inbox{Topic: messages.AgentControls(a.ID()), Name: a.ID(), Mode: comms.TransientExclusive})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer sub.Close()
		var workers sync.WaitGroup
		workers.Add(1)
		go func() {
			defer workers.Done()
			a.consumeSessionControls(ctx, sub, publisher, stop)
		}()
		defer func() { cancel(); workers.Wait() }()
		a.announceSessionChanges(ctx, publisher, stop)
	}()
	return done, nil
}

func (a *Agent) consumeSessionControls(ctx context.Context, sub comms.Subscription, publisher events.Client, stop context.CancelCauseFunc) {
	consumer := comms.Consumer{Subscription: sub, Logger: a.config.Logger}
	if err := consumer.Consume(ctx, func(ctx context.Context, message messages.Message) error {
		return a.handleSessionControl(ctx, message, publisher)
	}); err != nil && ctx.Err() == nil {
		stop(err)
	}
}

// handleSessionControl applies one control and replies with the agent state, or
// with a command failure the controller correlates to the control message.
func (a *Agent) handleSessionControl(ctx context.Context, message messages.Message, publisher events.Client) error {
	request, err := a.decodeSessionControl(message)
	if err == nil {
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err = a.config.Sessions.Control(bounded, request)
		cancel()
	}
	if err != nil {
		reply, makeErr := messages.NewMessage(events.CommandFailed, a.ID(), events.CommandError{ErrorType: "session_control", Message: err.Error()})
		if makeErr != nil {
			return makeErr
		}
		reply.CorrelationID = message.ID
		return publisher.Publish(ctx, reply)
	}
	return a.publishState(ctx, publisher, events.AgentUpdated, message.ID)
}

// decodeSessionControl accepts only an unexpired, agent-addressed close or
// verification control for a session this agent owns.
func (a *Agent) decodeSessionControl(message messages.Message) (sessions.Control, error) {
	var request sessions.Control
	if err := message.Validate(); err != nil {
		return request, err
	}
	if message.AgentID != a.ID() || message.Type != agentcommands.ControlSession || (message.OperationID != "" || message.TaskID != "") {
		return request, errors.New("invalid session control envelope")
	}
	if err := domain.Decode(message.Payload, &request); err != nil {
		return request, err
	}
	if err := request.Validate(); err != nil {
		return request, err
	}
	if request.Method == "abandon" {
		return request, errors.New("abandonment is controller-owned")
	}
	if request.HasCreation() {
		if err := request.Claim().Validate(); err != nil {
			return request, err
		}
	}
	if request.OwnerAgentID != a.ID() {
		return request, errors.New("session owner mismatch")
	}
	if !message.ExpiresAt.IsZero() && !time.Now().Before(message.ExpiresAt) {
		return request, errors.New("session control expired")
	}
	return request, nil
}

// announceSessionChanges publishes agent state for each session change until
// the changes end or ctx is cancelled. A closed bus stops the service.
func (a *Agent) announceSessionChanges(ctx context.Context, publisher events.Client, stop context.CancelCauseFunc) {
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-a.config.Sessions.Changes():
			if !ok {
				return
			}
			if err := a.publishState(ctx, publisher, events.AgentUpdated, ""); err != nil {
				if ctx.Err() != nil {
					return
				}
				if errors.Is(err, comms.ErrClosed) {
					stop(err)
					return
				}
				a.config.Logger.Warn("session state announcement failed", "error_type", fmt.Sprintf("%T", err))
			}
		}
	}
}

// prepareSession validates framework ownership before action input validation or
// resource creation. The provider retains the claim for the agent's lifetime.
func (a *Agent) prepareSession(ctx context.Context, call ActionCall, commandID string, fromServer bool, mode string) error {
	if mode == "" {
		if call.Session != nil {
			return errors.New("unexpected session binding")
		}
		return nil
	}
	binding := call.Session
	if err := a.checkSessionBinding(binding, fromServer, mode); err != nil {
		return err
	}
	if binding.CommandID == commandID {
		if binding.Mode != sessions.Open || binding.TaskID != call.TaskID || binding.OperationID != call.OperationID {
			return errors.New("session creation does not belong to this execution")
		}
		return a.config.Sessions.Prepare(ctx, binding.Claim())
	}
	return a.checkExistingSession(binding)
}

// checkSessionBinding verifies that a framework dispatch bound this process to
// a session in the action's accepted mode.
func (a *Agent) checkSessionBinding(binding *sessions.Binding, fromServer bool, mode string) error {
	if mode != string(sessions.Open) && mode != string(sessions.Use) {
		return errors.New("invalid session action mode")
	}
	if !fromServer || binding == nil || a.config.Sessions == nil {
		return errors.New("session actions require a framework dispatch binding and provider")
	}
	if err := binding.Validate(); err != nil {
		return err
	}
	if binding.OwnerAgentID != a.ID() {
		return errors.New("session binding belongs to another process")
	}
	if mode != string(binding.Mode) {
		return errors.New("session binding disagrees with accepted action contract")
	}
	return nil
}

// checkExistingSession requires the first provider session with the bound
// reference to be usable, and connected for use bindings.
func (a *Agent) checkExistingSession(binding *sessions.Binding) error {
	for _, item := range a.config.Sessions.Snapshot() {
		if item.Reference == binding.Reference {
			if item.State == "closed" || item.State == "lost" || item.State == "failed" {
				return errors.New("session is not usable")
			}
			if binding.Mode == sessions.Use && item.State != "connected" {
				return errors.New("session is not verified and connected")
			}
			return nil
		}
	}
	return errors.New("unknown session binding")
}
