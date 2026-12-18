package agent

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/defos-ai/commander/framework/agent/action"
	agentevents "github.com/defos-ai/commander/framework/comms/clients/agent/events"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
	secretmodel "github.com/defos-ai/commander/framework/domain/secrets"
	"github.com/defos-ai/commander/framework/id"
)

// SecretConfig enables declared and on-demand secrets for this agent type.
// Zero durations use a one-minute lease, thirty-second refresh and five-second retry.
type SecretConfig struct {
	RequestTTL      time.Duration
	RefreshInterval time.Duration
	RetryInterval   time.Duration
}

type secretRuntime struct {
	mu        sync.Mutex
	config    SecretConfig
	agentID   string
	typeName  string
	entries   map[string]*secretEntry
	transient map[string]*transientSecretWait
	receipts  map[string]transientSecretReceipt
	dirty     uint64
	updated   uint64
	wake      chan struct{}
	changed   chan struct{}
	service   context.Context
}

type secretEntry struct {
	declared       bool
	waiters        int
	request        secretmodel.Request
	message        messages.Message
	delivery       messages.Message
	ack            messages.Message
	value          []byte
	metadata       secretmodel.Metadata
	installed      bool
	lease          time.Time
	defaultRequest bool
}

func newSecretRuntime(config *SecretConfig, agentID, typeName string, actions []action.Executor) (*secretRuntime, error) {
	if config == nil {
		return nil, nil
	}
	settings := *config
	if settings.RequestTTL == 0 {
		settings.RequestTTL = time.Minute
	}
	if settings.RefreshInterval == 0 {
		settings.RefreshInterval = 30 * time.Second
	}
	if settings.RetryInterval == 0 {
		settings.RetryInterval = 5 * time.Second
	}
	if settings.RequestTTL <= 0 || settings.RefreshInterval <= 0 || settings.RetryInterval <= 0 || settings.RefreshInterval >= settings.RequestTTL {
		return nil, errors.New("secret synchronization intervals must be positive and refresh must precede request expiry")
	}
	runtime := &secretRuntime{config: settings, agentID: agentID, typeName: typeName,
		entries: make(map[string]*secretEntry), transient: make(map[string]*transientSecretWait),
		receipts: make(map[string]transientSecretReceipt), wake: make(chan struct{}, 1), changed: make(chan struct{})}
	for _, executor := range actions {
		for _, name := range executor.Action().RequiredSecrets {
			runtime.entries[name] = &secretEntry{declared: true}
		}
	}
	return runtime, nil
}

// Formatting runtime internals must not traverse retained plaintext values.
func (*secretRuntime) String() string   { return "agent secrets (values redacted)" }
func (*secretRuntime) GoString() string { return "agent secrets (values redacted)" }

func (r *secretRuntime) clear() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, entry := range r.entries {
		clear(entry.value)
		clear(entry.delivery.Payload)
		clear(entry.message.Payload)
		if entry.declared {
			r.entries[name] = &secretEntry{declared: true}
		} else {
			delete(r.entries, name)
		}
	}
	for requestID, wait := range r.transient {
		clear(wait.value)
		delete(r.transient, requestID)
	}
	clear(r.receipts)
	r.dirty, r.updated = 0, 0
	r.service = nil
	r.broadcast()
}

func (r *secretRuntime) start(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.service = ctx
}

func (r *secretRuntime) request(ctx context.Context, waits *workSecretWaits, name string, defaultValue []byte) ([]byte, error) {
	if r == nil || waits == nil {
		return nil, action.ErrSecretUnavailable
	}
	execution := waits.context
	if err := secretmodel.ValidateName(name); err != nil {
		return nil, action.ErrSecretUnavailable
	}
	entry, service, value, err := r.joinSecretRequest(ctx, execution, name, defaultValue)
	if entry == nil {
		return value, err
	}
	defer r.leaveSecretRequest(entry)
	// Publishing a snapshot reads the secret cache; release its mutex first.
	done, err := waits.begin(ctx, name)
	if err != nil {
		return nil, err
	}
	defer done()
	r.notify()
	return r.awaitInstalledSecret(ctx, execution, service, entry)
}

// joinSecretRequest registers a waiter on the named entry and returns it with
// the service context. A nil entry means the call already finished with the
// returned value and error, without registering a waiter.
func (r *secretRuntime) joinSecretRequest(ctx, execution context.Context, name string, defaultValue []byte) (*secretEntry, context.Context, []byte, error) {
	r.mu.Lock()
	service := r.service
	if service == nil || service.Err() != nil || execution.Err() != nil || ctx.Err() != nil {
		r.mu.Unlock()
		if err := requestCanceled(ctx, execution, service); err != nil {
			return nil, nil, nil, err
		}
		return nil, nil, nil, action.ErrSecretUnavailable
	}
	entry := r.entries[name]
	if entry == nil {
		entry = &secretEntry{}
		r.entries[name] = entry
	}
	if entry.installed && time.Now().Before(entry.lease) {
		value := bytes.Clone(entry.value)
		r.mu.Unlock()
		value, err := valueUnlessCanceled(value, ctx, execution, service)
		return nil, nil, value, err
	}
	if err := r.renewSecretRequest(entry, name, defaultValue); err != nil {
		r.mu.Unlock()
		return nil, nil, nil, action.ErrSecretRequestUnsupported
	}
	entry.waiters++
	r.mu.Unlock()
	return entry, service, nil, nil
}

// renewSecretRequest runs under mu. It replaces the request when the installed
// lease has expired or a default value needs a current default request.
func (r *secretRuntime) renewSecretRequest(entry *secretEntry, name string, defaultValue []byte) error {
	now := time.Now().UTC()
	leaseExpired := entry.installed && !now.Before(entry.lease)
	if leaseExpired || defaultValue != nil && (!entry.defaultRequest || entry.message.ID == "" || !now.Before(entry.request.ExpiresAt)) {
		if err := r.prepareSecretRequest(entry, name, defaultValue, now); err != nil {
			return err
		}
		if leaseExpired {
			clear(entry.value)
			entry.value, entry.installed = nil, false
			if entry.declared {
				r.dirty++
			}
		}
	}
	return nil
}

func (r *secretRuntime) leaveSecretRequest(entry *secretEntry) {
	r.mu.Lock()
	entry.waiters--
	if entry.waiters == 0 && entry.defaultRequest && !entry.installed {
		clear(entry.message.Payload)
		entry.request, entry.message = secretmodel.Request{}, messages.Message{}
		entry.defaultRequest = false
	}
	r.mu.Unlock()
	r.notify()
}

func (r *secretRuntime) awaitInstalledSecret(ctx, execution, service context.Context, entry *secretEntry) ([]byte, error) {
	for {
		r.mu.Lock()
		if err := requestCanceled(ctx, execution, service); err != nil {
			r.mu.Unlock()
			return nil, err
		}
		if entry.installed && time.Now().Before(entry.lease) {
			value := bytes.Clone(entry.value)
			r.mu.Unlock()
			return valueUnlessCanceled(value, ctx, execution, service)
		}
		changed := r.changed
		r.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-execution.Done():
		case <-service.Done():
		case <-changed:
		}
	}
}

// valueUnlessCanceled clears a copied value when any context ended after the
// copy was taken, so a canceled caller never receives it.
func valueUnlessCanceled(value []byte, contexts ...context.Context) ([]byte, error) {
	if err := requestCanceled(contexts...); err != nil {
		clear(value)
		return nil, err
	}
	return value, nil
}

func requestCanceled(contexts ...context.Context) error {
	for _, ctx := range contexts {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

// broadcast wakes every waiter without stealing the synchronization loop's wake.
// The caller holds mu so checking a value and subscribing cannot miss a delivery.
func (r *secretRuntime) broadcast() {
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *secretRuntime) value(name string) ([]byte, error) {
	if r == nil {
		return nil, action.ErrSecretUnavailable
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[name]
	if entry == nil || !entry.installed || !time.Now().Before(entry.lease) {
		return nil, action.ErrSecretUnavailable
	}
	return bytes.Clone(entry.value), nil
}

func (r *secretRuntime) available(name string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[name]
	return entry != nil && entry.installed && time.Now().Before(entry.lease)
}

// secretAvailability reports declared secrets from local, when supplied, in
// place of controller-delivered values.
func (a *Agent) secretAvailability(local action.SecretProvider) func(string) bool {
	if local == nil {
		return a.secrets.available
	}
	return func(name string) bool { return localSecretAvailable(local, name) }
}

func (a *Agent) missingSecrets(definition actionmodel.Action, local action.SecretProvider) bool {
	available := a.secretAvailability(local)
	for _, name := range definition.RequiredSecrets {
		if !available(name) {
			return true
		}
	}
	return false
}

type scopedSecrets struct {
	runtime   *secretRuntime
	names     []string
	execution *workSecretWaits
}

func (provider scopedSecrets) Secret(name string) ([]byte, error) {
	if !slices.Contains(provider.names, name) {
		return nil, action.ErrSecretUnavailable
	}
	return provider.runtime.value(name)
}

func (provider scopedSecrets) RequestSecret(ctx context.Context, name string) ([]byte, error) {
	return provider.runtime.request(ctx, provider.execution, name, nil)
}

func (provider scopedSecrets) RequestSecretWithOptions(ctx context.Context, name string, options action.SecretRequestOptions) ([]byte, error) {
	switch options.Type {
	case "", action.SecretReusable:
		return provider.runtime.request(ctx, provider.execution, name, options.Default)
	case action.SecretTransient:
		if options.Default != nil {
			return nil, action.ErrSecretRequestUnsupported
		}
		return provider.runtime.requestTransient(ctx, provider.execution, name)
	default:
		return nil, action.ErrSecretRequestUnsupported
	}
}

func (a *Agent) secretContext(ctx context.Context, definition actionmodel.Action, waits *workSecretWaits) context.Context {
	provider := scopedSecrets{runtime: a.secrets, names: slices.Clone(definition.RequiredSecrets), execution: waits}
	return action.WithSecrets(ctx, provider)
}

func (a *Agent) describeAction(definition actionmodel.Action, local action.SecretProvider) actionmodel.Action {
	definition = definition.Clone()
	available := a.secretAvailability(local)
	for _, name := range definition.RequiredSecrets {
		if available(name) {
			continue
		}
		definition.Status = action.Unavailable
		if definition.StatusReason == "" {
			definition.StatusReason = "Required secrets are unavailable"
		}
		requirement := actionmodel.Requirement{Kind: actionmodel.SecretRequirement, Name: name}
		if !slices.Contains(definition.MissingRequirements, requirement) {
			definition.MissingRequirements = append(definition.MissingRequirements, requirement)
		}
	}
	return definition
}

// Uninstalled requests retain their identity until expiry. Installed values
// refresh periodically and remain usable only until their original lease ends.
func (r *secretRuntime) pending(now time.Time) ([]messages.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var outgoing []messages.Message
	for name, entry := range r.entries {
		var err error
		if outgoing, err = r.appendPendingSecret(outgoing, name, entry, now); err != nil {
			return nil, err
		}
	}
	outgoing = append(outgoing, r.pendingTransient(now)...)
	for index := range outgoing {
		outgoing[index].Payload = bytes.Clone(outgoing[index].Payload)
	}
	return outgoing, nil
}

// appendPendingSecret runs under mu and may remove the entry from r.entries.
func (r *secretRuntime) appendPendingSecret(outgoing []messages.Message, name string, entry *secretEntry, now time.Time) ([]messages.Message, error) {
	leaseExpired := r.expireSecretLease(entry, now)
	if !entry.declared && (entry.waiters == 0 || entry.installed) {
		return r.appendUndeclaredAck(outgoing, name, entry, now), nil
	}
	refresh := !now.Before(entry.request.RequestedAt.Add(r.config.RefreshInterval))
	if entry.defaultRequest && entry.installed && !refresh && now.Before(entry.request.ExpiresAt) {
		return appendSecretAck(outgoing, entry), nil
	}
	if entry.request.ID == "" || !now.Before(entry.request.ExpiresAt) || leaseExpired || entry.installed && refresh {
		if err := r.prepareSecretRequest(entry, name, nil, now); err != nil {
			return nil, err
		}
	}
	outgoing = append(outgoing, entry.message)
	return appendSecretAck(outgoing, entry), nil
}

// expireSecretLease runs under mu and reports whether the installed lease ended.
func (r *secretRuntime) expireSecretLease(entry *secretEntry, now time.Time) bool {
	leaseExpired := entry.installed && !now.Before(entry.lease)
	if leaseExpired {
		clear(entry.value)
		clear(entry.delivery.Payload)
		entry.value, entry.installed = nil, false
		if entry.declared {
			r.dirty++
		}
	}
	return leaseExpired
}

// appendUndeclaredAck runs under mu for an undeclared entry without active
// waiters, or one already installed, and removes it once request and lease end.
func (r *secretRuntime) appendUndeclaredAck(outgoing []messages.Message, name string, entry *secretEntry, now time.Time) []messages.Message {
	// Delivery acknowledgements outlive the caller that received a value.
	// Keep the installed request while its waiters wake; refreshing it here
	// could discard the acknowledgement before its first publication.
	if entry.ack.ID != "" && now.Before(entry.request.ExpiresAt) {
		outgoing = append(outgoing, entry.ack)
	}
	if !now.Before(entry.request.ExpiresAt) && !now.Before(entry.lease) {
		clear(entry.value)
		delete(r.entries, name)
	}
	return outgoing
}

func appendSecretAck(outgoing []messages.Message, entry *secretEntry) []messages.Message {
	if entry.ack.ID != "" {
		return append(outgoing, entry.ack)
	}
	return outgoing
}

func (r *secretRuntime) prepareSecretRequest(entry *secretEntry, name string, defaultValue []byte, now time.Time) error {
	request := secretmodel.Request{ID: id.New(), AgentID: r.agentID, AgentType: r.typeName,
		Key: secretmodel.Key{Name: name}, Status: secretmodel.Pending, RequestedAt: now, ExpiresAt: now.Add(r.config.RequestTTL)}
	message, err := controllerevents.NewSecretSyncRequested(request, defaultValue)
	if err != nil {
		return err
	}
	clear(entry.message.Payload)
	clear(entry.delivery.Payload)
	entry.request, entry.message, entry.delivery, entry.ack = request, message, messages.Message{}, messages.Message{}
	entry.defaultRequest = defaultValue != nil
	return nil
}

func (r *secretRuntime) install(message messages.Message, now time.Time) error {
	payload, err := agentevents.DecodeSecretDelivery(message)
	if err != nil {
		return errors.New("invalid secret delivery")
	}
	defer clear(payload.Value)
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, err := r.secretDeliveryEntry(message, payload, now)
	if err != nil {
		return err
	}
	if entry.delivery.ID != "" {
		if !sameSecretDelivery(entry.delivery, message) {
			return errors.New("conflicting secret delivery")
		}
		return nil
	}
	if entry.metadata.ID == payload.Metadata.ID && payload.Metadata.Version < entry.metadata.Version {
		return errors.New("secret delivery would restore an older version")
	}
	ack, err := controllerevents.NewSecretInstalled(message)
	if err != nil {
		return errors.New("secret delivery expired before installation")
	}
	changed := !entry.installed || entry.metadata.ID != payload.Metadata.ID || entry.metadata.Version != payload.Metadata.Version || !bytes.Equal(entry.value, payload.Value)
	clear(entry.value)
	entry.value, entry.metadata, entry.installed, entry.lease = bytes.Clone(payload.Value), payload.Metadata, true, message.ExpiresAt
	message.Payload = bytes.Clone(message.Payload)
	entry.delivery, entry.ack = message, ack
	if entry.defaultRequest {
		clear(entry.message.Payload)
		entry.message = messages.Message{}
	}
	if changed && entry.declared {
		r.dirty++
	}
	r.broadcast()
	r.notify()
	return nil
}

// secretDeliveryEntry runs under mu and returns the entry whose current request
// the delivery answers.
func (r *secretRuntime) secretDeliveryEntry(message messages.Message, payload agentevents.SecretDelivery, now time.Time) (*secretEntry, error) {
	entry := r.entries[payload.Metadata.Key.Name]
	if entry == nil || message.AgentID != r.agentID ||
		message.CorrelationID != entry.request.ID || now.Before(message.CreatedAt) || !now.Before(message.ExpiresAt) {
		return nil, errors.New("secret delivery does not match a current valid request")
	}
	if err := agentevents.ValidateSecretDeliveryRequest(message, entry.request); err != nil {
		return nil, errors.New("secret delivery does not match its request")
	}
	return entry, nil
}

// sameSecretDelivery reports whether a redelivery repeats the installed message.
func sameSecretDelivery(installed, message messages.Message) bool {
	return installed.ID == message.ID && bytes.Equal(installed.Payload, message.Payload) &&
		installed.CreatedAt.Equal(message.CreatedAt) && installed.ExpiresAt.Equal(message.ExpiresAt)
}

func (r *secretRuntime) notify() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (a *Agent) synchronizeSecrets(ctx context.Context, events controllerevents.Client) {
	ticker := time.NewTicker(a.secrets.config.RetryInterval)
	defer ticker.Stop()
	for {
		outgoing, err := a.secrets.pending(time.Now().UTC())
		if err != nil {
			a.config.Logger.Warn("secret synchronization could not prepare requests")
		}
		for _, message := range outgoing {
			publication, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := events.Publish(publication, message)
			cancel()
			clear(message.Payload)
			if err != nil && ctx.Err() == nil {
				a.config.Logger.Warn("secret synchronization publication failed")
			}
		}
		a.refreshSecretActions(ctx, events)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-a.secrets.wake:
		}
	}
}

func (a *Agent) refreshSecretActions(ctx context.Context, events controllerevents.Client) {
	a.secrets.mu.Lock()
	version, updated := a.secrets.dirty, a.secrets.updated
	a.secrets.mu.Unlock()
	if version == updated || (a.Status() != AgentReady && a.Status() != AgentUnavailable) {
		return
	}
	if err := a.claimAction(ctx, false); err != nil {
		return
	}
	defer func() { <-a.actionGate }()
	if err := a.discoverActions(ctx, a.state.Load().scope, true, nil); err != nil {
		return
	}
	if err := a.publishState(ctx, events, controllerevents.AgentUpdated, ""); err != nil {
		return
	}
	a.secrets.mu.Lock()
	a.secrets.updated = version
	a.secrets.mu.Unlock()
}
