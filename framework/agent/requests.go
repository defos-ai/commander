package agent

import (
	"context"
	"sync"
	"time"

	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
)

const (
	controllerRequestInterval = 500 * time.Millisecond
	controllerRequestTimeout  = 5 * time.Second
)

// controllerRequests repeats immutable requests to the controller until their
// reply arrives. A serving instance shares its event inbox across all of them:
// requests are registered before publication and removed when the caller exits.
type controllerRequests[Reply any] struct {
	agentID string
	service context.Context
	events  controllerevents.Client
	decode  func(messages.Message) (Reply, error)
	mu      sync.Mutex
	pending map[string]controllerRequest[Reply]
}

type controllerRequest[Reply any] struct {
	message messages.Message
	accepts func(Reply) bool
	reply   chan Reply
}

func newControllerRequests[Reply any](service context.Context, agentID string, events controllerevents.Client, decode func(messages.Message) (Reply, error)) *controllerRequests[Reply] {
	return &controllerRequests[Reply]{agentID: agentID, service: service, events: events, decode: decode, pending: make(map[string]controllerRequest[Reply])}
}

// send returns the first reply that accepts recognizes. It ends with the caller,
// the execution whose lifetime granted the capability, or the serving instance,
// also when the caller supplies a detached context.
func (r *controllerRequests[Reply]) send(caller, lifetime context.Context, message messages.Message, accepts func(Reply) bool) (Reply, error) {
	var none Reply
	ctx, cancel := r.requestContext(caller, lifetime)
	defer cancel()
	request := controllerRequest[Reply]{message: message, accepts: accepts, reply: make(chan Reply, 1)}
	r.mu.Lock()
	r.pending[message.ID] = request
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.pending, message.ID)
		r.mu.Unlock()
	}()
	ticker := time.NewTicker(controllerRequestInterval)
	defer ticker.Stop()
	for {
		// Check owners directly because AfterFunc cancellation is asynchronous.
		if err := requestCanceled(ctx, lifetime, r.service); err != nil {
			return none, err
		}
		publication, done := context.WithTimeout(ctx, controllerRequestTimeout)
		// An uncertain publication repeats only the identical request.
		_ = r.events.Publish(publication, message)
		done()
		select {
		case <-ctx.Done():
			return none, ctx.Err()
		case reply := <-request.reply:
			if err := requestCanceled(ctx, lifetime, r.service); err != nil {
				return none, err
			}
			return reply, nil
		case <-ticker.C:
		}
	}
}

func (r *controllerRequests[Reply]) requestContext(caller, lifetime context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(caller)
	stopExecution := context.AfterFunc(lifetime, cancel)
	stopService := context.AfterFunc(r.service, cancel)
	return ctx, func() { stopExecution(); stopService(); cancel() }
}

// receive hands a reply to the request it answers and ignores any other message.
func (r *controllerRequests[Reply]) receive(message messages.Message) {
	reply, err := r.decode(message)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	request, exists := r.pending[message.CorrelationID]
	if !exists || message.AgentID != r.agentID ||
		message.OperationID != request.message.OperationID || message.TaskID != request.message.TaskID || !request.accepts(reply) {
		return
	}
	select {
	case request.reply <- reply:
	default:
	}
}
