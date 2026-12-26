package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/defos-ai/commander/framework/agent/consumers"
	"github.com/defos-ai/commander/framework/agent/environment"
	"github.com/defos-ai/commander/framework/comms"
	agentcommands "github.com/defos-ai/commander/framework/comms/clients/agent/commands"
	agentevents "github.com/defos-ai/commander/framework/comms/clients/agent/events"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
)

// Serve discovers dependencies, announces the agent, and consumes its own inbox.
// Agents publish state and periodic full inventory heartbeats through the
// controller event client. Stop commands finish after active work; context
// cancellation interrupts active actions. A later controller can discover this
// agent on its next heartbeat even if it missed startup.
func (a *Agent) Serve(ctx context.Context, bus comms.Bus, scope *environment.DiscoveryScope) (serveErr error) {
	if bus == nil {
		return errors.New("event bus is required")
	}
	events := controllerevents.Client{Bus: bus}
	if err := a.claimServing(ctx); err != nil {
		return err
	}
	ctx, endService := context.WithCancelCause(ctx)
	s := newService(ctx, a, events, endService)
	defer s.finish(ctx, &serveErr)
	a.secrets.clear()
	if err := s.subscribe(ctx, bus); err != nil {
		return err
	}
	s.outcomesDone = a.outcomes.Start(s.workers)
	s.startEventConsumer()
	if err := a.discover(ctx, scope, true, nil); err != nil {
		return err
	}
	// Control delivery must be ready before discovery can dispatch work or close.
	var err error
	s.sessionsDone, err = a.serveSessions(s.workers, bus, events, endService)
	if err != nil {
		return err
	}
	if err := a.publishState(ctx, events, controllerevents.AgentStarted, ""); err != nil {
		return err
	}
	s.startSecrets()
	a.config.Logger.Info("agent ready", "action_count", len(a.config.Actions))
	return s.serveCommands(ctx)
}

func (a *Agent) claimServing(ctx context.Context) error {
	return a.stateChange(ctx, func(next *agentState) error {
		if next.serving || next.status == AgentWorking || next.status == AgentDiscovering {
			return errors.New("agent is already serving or busy")
		}
		next.serving = true
		return nil
	}, nil)
}

// service is the state of one Serve call: its background workers, inbox
// subscriptions and the stop command that ends it. Fields are shared with the
// same goroutines that used Serve's local variables.
type service struct {
	agent       *Agent
	events      controllerevents.Client
	endService  context.CancelCauseFunc
	workers     context.Context
	stopWorkers context.CancelFunc

	checkpoints *checkpointClient
	outbound    *outboundClient
	questions   *questionClient
	logs        *logClient
	sharing     *sharedDataClient

	subscription      comms.Subscription
	eventSubscription comms.Subscription

	heartbeatDone chan struct{}
	resultsDone   chan struct{}
	eventsDone    chan struct{}
	outcomesDone  <-chan struct{}
	sessionsDone  <-chan struct{}
	secretsDone   chan struct{}

	stopCommandID       string
	stopAnnouncementErr error
	stopAcknowledged    bool
}

func newService(ctx context.Context, a *Agent, events controllerevents.Client, endService context.CancelCauseFunc) *service {
	workers, stopWorkers := context.WithCancel(ctx)
	return &service{
		agent: a, events: events, endService: endService, workers: workers, stopWorkers: stopWorkers,
		checkpoints: newControllerRequests(workers, a.ID(), events, 0, agentevents.DecodeCheckpointResponse),
		outbound:    newControllerRequests(workers, a.ID(), events, outboundRequestLimit, agentevents.DecodeOutboundResponse),
		questions:   &questionClient{agentID: a.ID(), service: workers, events: events, pending: make(map[string]questionWait)},
		logs:        &logClient{agentID: a.ID(), service: workers, events: events},
		sharing:     &sharedDataClient{agentID: a.ID(), service: workers},
	}
}

func (s *service) subscribe(ctx context.Context, bus comms.Bus) error {
	var err error
	s.subscription, err = bus.Subscribe(ctx, comms.Inbox{Topic: messages.AgentCommands(s.agent.ID()), Name: s.agent.ID(), Mode: comms.TransientExclusive})
	if err != nil {
		return err
	}
	s.eventSubscription, err = bus.Subscribe(ctx, comms.Inbox{Topic: messages.AgentEvents(s.agent.ID()), Name: s.agent.ID(), Mode: comms.TransientExclusive})
	return err
}

// startEventConsumer routes controller replies to their waiting clients and
// confirms accepted results; a consumer failure ends the service.
func (s *service) startEventConsumer() {
	a := s.agent
	s.eventsDone = make(chan struct{})
	confirmation := &consumers.ResultReceiptConsumer{
		AgentID: a.ID(), Outcomes: &a.outcomes, Logger: a.config.Logger,
	}
	eventConsumer := comms.Consumer{
		Subscription: s.eventSubscription, Logger: a.config.Logger,
		AfterAck: func(receipt messages.Message) {
			if receipt.Type != agentevents.ActionResultAccepted {
				return
			}
			if err := confirmation.AfterAck(s.workers, receipt); err != nil && s.workers.Err() == nil {
				s.endService(err)
			}
		},
	}
	go func() {
		defer close(s.eventsDone)
		err := eventConsumer.Consume(s.workers, func(ctx context.Context, message messages.Message) error {
			return s.routeEvent(ctx, message, confirmation)
		})
		if s.workers.Err() == nil {
			s.endService(err)
		}
	}()
}

// routeEvent delivers one controller event. Rejected deliveries are logged, not
// retried; anything else is a result receipt.
func (s *service) routeEvent(ctx context.Context, message messages.Message, confirmation *consumers.ResultReceiptConsumer) error {
	a := s.agent
	switch message.Type {
	case agentevents.DataShared:
		if err := s.sharing.receive(message); err != nil {
			a.config.Logger.Warn("shared data rejected", "message_id", message.ID, "reason", err.Error())
		}
	case agentevents.CheckpointResponded:
		s.checkpoints.receive(message)
	case agentevents.OutboundResponded:
		s.outbound.receive(message)
	case agentevents.QuestionResponded:
		s.questions.receive(message)
	case agentevents.SecretTransientResponded:
		if a.secrets != nil {
			if err := a.secrets.receiveTransient(message, time.Now().UTC()); err != nil {
				a.config.Logger.Warn("transient secret delivery rejected", "message_id", message.ID)
			}
		}
	case agentevents.SecretDelivered:
		if a.secrets != nil {
			if err := a.secrets.install(message, time.Now().UTC()); err != nil {
				a.config.Logger.Warn("secret delivery rejected", "message_id", message.ID)
			}
		}
	default:
		return confirmation.Consume(ctx, message)
	}
	return nil
}

func (s *service) startSecrets() {
	if s.agent.secrets == nil {
		return
	}
	s.agent.secrets.start(s.workers)
	s.secretsDone = make(chan struct{})
	go func() {
		defer close(s.secretsDone)
		s.agent.synchronizeSecrets(s.workers, s.events)
	}()
}

// serveCommands starts result retries and heartbeats, then consumes commands
// until the inbox closes, ctx ends or an acknowledged stop ends the service.
func (s *service) serveCommands(ctx context.Context) error {
	a := s.agent
	runtime := agentRuntime{agent: a, events: s.events, checkpoints: s.checkpoints, outbound: s.outbound, questions: s.questions, logs: s.logs, sharing: s.sharing, shutdown: s.shutdown}
	actionConsumer := consumers.ActionConsumer{
		Runtime: runtime, AgentID: a.ID(), Events: s.events, Logger: a.config.Logger, Outcomes: &a.outcomes,
	}
	s.startResultRetry(actionConsumer)
	s.startHeartbeat()
	commands := consumers.CommandConsumer{
		AgentID: a.ID(),
		Action:  actionConsumer,
		Discovery: consumers.DiscoveryConsumer{
			Runtime: runtime, AgentID: a.ID(), Events: s.events, Logger: a.config.Logger,
		},
		Stop: consumers.StopConsumer{
			Runtime: runtime, AgentID: a.ID(), Events: s.events, Logger: a.config.Logger, Outcomes: &a.outcomes,
		},
	}
	consumer := comms.Consumer{
		Subscription: s.subscription, Logger: a.config.Logger,
		ContinueOnError: continueAfterCommandError,
		AfterAck: func(command messages.Message) {
			if s.stopCommandID != "" && command.ID == s.stopCommandID {
				s.stopAcknowledged = true
				s.endService(nil)
			}
		},
	}
	err := consumer.Consume(ctx, commands.Consume)
	return s.commandsResult(ctx, err)
}

// continueAfterCommandError rejects artifact failures and conflicting commands
// while later independent commands can still be processed.
func continueAfterCommandError(command messages.Message, err error) bool {
	return command.Type == agentcommands.RunAction && !errors.Is(err, comms.ErrClosed)
}

// commandsResult maps the end of command consumption to Serve's result.
func (s *service) commandsResult(ctx context.Context, err error) error {
	if s.stopAcknowledged {
		return nil
	}
	if s.stopCommandID != "" && !errors.Is(s.stopAnnouncementErr, comms.ErrClosed) {
		// Preserve stop ACK failures, including a closed subscription.
		return err
	}
	if errors.Is(err, comms.ErrClosed) || errors.Is(context.Cause(ctx), comms.ErrClosed) {
		return nil
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

func (s *service) startResultRetry(actionConsumer consumers.ActionConsumer) {
	s.resultsDone = make(chan struct{})
	go func() {
		defer close(s.resultsDone)
		if err := actionConsumer.RetryResults(s.workers); s.workers.Err() == nil {
			s.endService(err)
		}
	}()
}

func (s *service) startHeartbeat() {
	if s.agent.heartbeatInterval <= 0 {
		return
	}
	s.heartbeatDone = make(chan struct{})
	go func() {
		defer close(s.heartbeatDone)
		ticker := time.NewTicker(s.agent.heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-s.workers.Done():
				return
			case <-ticker.C:
				if !s.sendHeartbeat() {
					return
				}
			}
		}
	}()
}

// sendHeartbeat publishes one heartbeat and reports whether to keep sending.
// A closed bus ends the service; other failures wait for the next tick.
func (s *service) sendHeartbeat() bool {
	a := s.agent
	if err := a.publishState(s.workers, s.events, controllerevents.AgentHeartbeat, ""); err != nil {
		if s.workers.Err() != nil {
			return false
		}
		if errors.Is(err, comms.ErrClosed) {
			s.endService(err)
			return false
		}
		a.config.Logger.Warn("heartbeat failed", "error_type", fmt.Sprintf("%T", err))
		return true
	}
	a.config.Logger.Debug("heartbeat sent", "status", a.Status())
	return true
}

// shutdown is the stop command's runtime hook.
func (s *service) shutdown(ctx context.Context, commandID string) error {
	s.stopCommandID = commandID
	s.stopBackground()
	// Finish shutdown before returning to the consumer for ACK. Announce
	// even after cancellation; the consumer still checks ctx before ACK.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	s.stopAnnouncementErr = s.announceStopped(cleanup, commandID)
	if s.stopAnnouncementErr != nil {
		return s.stopAnnouncementErr
	}
	return context.Cause(ctx)
}

// stopBackground cancels the workers and joins every one that started.
func (s *service) stopBackground() {
	s.stopWorkers()
	for _, done := range []<-chan struct{}{s.sessionsDone, s.heartbeatDone, s.resultsDone, s.eventsDone, s.outcomesDone, s.secretsDone} {
		if done != nil {
			<-done
		}
	}
}

func (s *service) announceStopped(ctx context.Context, commandID string) error {
	a := s.agent
	if closer, ok := a.config.Sessions.(interface{ Close() error }); ok {
		if err := closer.Close(); err != nil {
			return err
		}
	}

	return a.stateChange(ctx, func(next *agentState) error {
		next.status, next.work = AgentStopped, nil
		return nil
	}, func(ctx context.Context, snapshot AgentSnapshot) error {
		return s.events.State(ctx, controllerevents.AgentStopped, snapshot, commandID)
	})
}

// finish runs when Serve returns: it stops the workers, announces shutdown
// unless a stop command already did, then releases the service.
func (s *service) finish(ctx context.Context, serveErr *error) {
	s.endService(nil)
	s.stopBackground()
	s.agent.secrets.clear()
	// Keep the serving claim through the final announcement so a concurrent
	// restart cannot publish its startup ahead of this stopped snapshot.
	defer s.release(ctx, serveErr)
	if s.stopCommandID != "" {
		// The stop handler already attempted its final announcement.
		return
	}
	// Signals and failed startup still announce shutdown, without a command.
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.announceStopped(shutdown, ""); err != nil && !errors.Is(err, comms.ErrClosed) {
		*serveErr = errors.Join(*serveErr, err)
	}
}

// release closes both inbox subscriptions and gives up the serving claim.
func (s *service) release(ctx context.Context, serveErr *error) {
	for _, subscription := range []comms.Subscription{s.eventSubscription, s.subscription} {
		if subscription == nil {
			continue
		}
		if err := subscription.Close(); err != nil && !errors.Is(err, comms.ErrClosed) {
			*serveErr = errors.Join(*serveErr, err)
		}
	}
	*serveErr = errors.Join(*serveErr, s.agent.stateChange(context.WithoutCancel(ctx), func(next *agentState) error {
		next.serving = false
		return nil
	}, nil))
}

func (a *Agent) publishState(ctx context.Context, events controllerevents.Client, kind messages.MessageType, correlationID string) error {
	return a.stateChange(ctx, nil, func(ctx context.Context, snapshot AgentSnapshot) error {
		return events.State(ctx, kind, snapshot, correlationID)
	})
}
