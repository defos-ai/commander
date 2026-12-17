package consumers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/defos-ai/commander/framework/comms"
	agentevents "github.com/defos-ai/commander/framework/comms/clients/agent/events"
	controllerevents "github.com/defos-ai/commander/framework/comms/clients/controller/events"
	"github.com/defos-ai/commander/framework/comms/messages"
	"github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/domain/secrets"
	"github.com/defos-ai/commander/framework/id"
)

type SecretDecryptor interface {
	Decrypt(secrets.Secret) ([]byte, error)
}

// SecretEventConsumer decrypts reserved snapshots only for broker delivery. Its caller
// serializes Consume and Reconcile with inventory observations on the owner loop.
// The bus remains a trusted deployment boundary. Agents may request shared names;
// declarations are readiness metadata, not authorization.
type SecretEventConsumer struct {
	Bus        comms.Bus
	Inventory  agents.AgentStore
	Secrets    secrets.SecretStore
	Requests   secrets.RequestStore
	Decryptor  SecretDecryptor
	Executions executions.ExecutionStore
	Operations operations.OperationStore
	transient  map[string]*transientDelivery
}

func (c *SecretEventConsumer) Consume(ctx context.Context, message messages.Message) error {
	switch message.Type {
	case controllerevents.SecretSyncRequested:
		return c.request(ctx, message)
	case controllerevents.SecretInstalled:
		return c.installed(ctx, message)
	case controllerevents.SecretTransientReceived:
		return c.transientReceived(ctx, message)
	case controllerevents.SecretRequestCanceled:
		return c.transientCanceled(ctx, message)
	default:
		return InvalidMessage(errors.New("unsupported secret event"))
	}
}

func (c *SecretEventConsumer) request(ctx context.Context, message messages.Message) error {
	payload, err := controllerevents.DecodeSecretSyncRequested(message)
	if err != nil {
		return InvalidMessage(err)
	}
	defer clear(payload.Default)
	request, now := payload.Request, time.Now().UTC()
	if request.RequestedAt.After(now.Add(maxAgentClockSkew)) {
		return InvalidMessage(errors.New("secret synchronization requires an agent request with a current timestamp"))
	}
	allowed, err := c.allowed(ctx, request, now)
	if err != nil {
		return err
	}
	if !allowed {
		return InvalidMessage(errors.New("secret request must match a live agent's registered type"))
	}
	if request.EffectiveType() == secrets.SecretTransient {
		return c.transientRequested(ctx, request)
	}
	if payload.Default != nil {
		if !now.Before(request.ExpiresAt) {
			return InvalidMessage(secrets.ErrRequestExpired)
		}
		previous, err := c.Requests.Get(ctx, request.ID)
		if err == nil {
			if !previous.MatchesRequest(request) {
				return InvalidMessage(secrets.ErrRequestConflict)
			}
			return c.deliver(ctx, previous, time.Now().UTC())
		}
		if !errors.Is(err, secrets.ErrUnknownRequest) {
			return err
		}
	}
	if err := c.Requests.Create(ctx, request); err != nil {
		return secretTransitionError(err)
	}
	if payload.Default != nil {
		if err := c.storeDefault(ctx, request, payload.Default); err != nil {
			return err
		}
	}
	record, err := c.Requests.Get(ctx, request.ID)
	if err != nil {
		return err
	}
	return c.deliver(ctx, record, time.Now().UTC())
}

// Reconcile retries durable pending deliveries after restart or a missed agent
// event. Missing values remain pending so supplying them later needs no new
// request. A delivery reserved for an old version is never replaced in place.
func (c *SecretEventConsumer) Reconcile(ctx context.Context) error {
	now := time.Now().UTC()
	for requestID, delivery := range c.transient {
		if delivery.receivedAt.IsZero() && !now.Before(delivery.message.ExpiresAt) {
			c.discardTransient(requestID)
		}
	}
	for requestID, delivery := range c.transient {
		if !delivery.receivedAt.IsZero() {
			record, err := c.Requests.Get(ctx, requestID)
			if err != nil {
				return err
			}
			if record.Request.Status == secrets.Pending {
				if err := c.Requests.FulfillTransient(ctx, requestID, delivery.message.ID, delivery.receivedAt); err != nil {
					return err
				}
			}
			c.discardTransient(requestID)
		}
	}
	records, err := c.Requests.ListPending(ctx)
	if err != nil {
		return err
	}
	for _, record := range records {
		if err := c.deliver(ctx, record, time.Now().UTC()); err != nil {
			return err
		}
	}
	return nil
}

func (c *SecretEventConsumer) deliver(ctx context.Context, record secrets.RequestRecord, now time.Time) error {
	if err := record.Validate(); err != nil {
		return fmt.Errorf("invalid saved secret request: %w", err)
	}
	request := record.Request
	if request.EffectiveType() == secrets.SecretTransient {
		return c.deliverTransient(ctx, record, now)
	}
	if due, err := c.reusableDeliveryDue(ctx, request, now); !due {
		return err
	}
	record, reserved, err := c.reserveDelivery(ctx, record, now)
	if err != nil || !reserved {
		return err
	}
	return c.sendDelivery(ctx, request, *record.Delivery)
}

// reusableDeliveryDue reports whether a reusable request should be delivered
// now. When it is not, the error is the result of any expiry transition.
func (c *SecretEventConsumer) reusableDeliveryDue(ctx context.Context, request secrets.Request, now time.Time) (bool, error) {
	if request.Status != secrets.Pending {
		return false, nil
	}
	if !now.Before(request.ExpiresAt) {
		return false, c.Requests.Expire(ctx, request.ID, now)
	}
	if request.EffectiveType() != secrets.SecretReusable || request.OperationID != "" {
		return false, nil
	}
	if now.Before(request.RequestedAt) {
		return false, nil
	}
	allowed, err := c.allowed(ctx, request, now)
	if err != nil || !allowed {
		return false, err
	}
	return true, nil
}

// reserveDelivery returns the record with a delivery that still matches the
// current secret, saving a new reservation when none exists. It reports false
// when there is nothing to send; the error is then the result of any transition.
func (c *SecretEventConsumer) reserveDelivery(ctx context.Context, record secrets.RequestRecord, now time.Time) (secrets.RequestRecord, bool, error) {
	request := record.Request
	secret, available, err := c.current(ctx, request.Key, now)
	if err != nil {
		return record, false, err
	}
	if record.Delivery != nil {
		if !deliveryCurrent(*record.Delivery, secret, available, now) {
			return record, false, c.Requests.Cancel(ctx, request.ID, now)
		}
		return record, true, nil
	}
	if !available {
		return record, false, nil
	}
	deadline := request.ExpiresAt
	if expires := secret.Metadata.ExpiresAt; !expires.IsZero() && expires.Before(deadline) {
		deadline = expires
	}
	delivery := secrets.Delivery{
		ID: id.MessageID(), RequestID: request.ID, AgentID: request.AgentID, Secret: secret,
		CreatedAt: time.Now().UTC(), ExpiresAt: deadline,
	}
	next, err := record.WithDelivery(delivery)
	if err != nil {
		return record, false, c.reservationError(ctx, request, secret, err)
	}
	// An uncertain save stops processing. Recovery rereads the record before
	// deciding whether the reserved delivery can be sent.
	if err := c.Requests.SaveDelivery(ctx, delivery); err != nil {
		return record, false, err
	}
	return next, true, nil
}

// reservationError explains a rejected reservation, treating expiry and an
// unavailable value as ordinary outcomes rather than failures.
func (c *SecretEventConsumer) reservationError(ctx context.Context, request secrets.Request, secret secrets.Secret, err error) error {
	now := time.Now().UTC()
	if !now.Before(request.ExpiresAt) {
		return c.Requests.Expire(ctx, request.ID, now)
	}
	if secrets.AvailabilityAt(&secret.Metadata, now) != secrets.Available {
		return nil
	}
	return err
}

// sendDelivery decrypts and publishes a reserved delivery. Storage and
// decryption can take time, so it rechecks validity and the latest value
// before sending; this is not a cross-store transaction with rotation.
func (c *SecretEventConsumer) sendDelivery(ctx context.Context, request secrets.Request, delivery secrets.Delivery) error {
	if c.Decryptor == nil {
		return errors.New("secret delivery requires a decryptor")
	}
	value, err := c.Decryptor.Decrypt(delivery.Secret.Clone())
	defer clear(value)
	if err != nil {
		return errors.New("cannot authenticate secret for delivery")
	}
	now := time.Now().UTC()
	if !now.Before(request.ExpiresAt) {
		return c.Requests.Expire(ctx, request.ID, now)
	}
	secret, available, err := c.current(ctx, request.Key, now)
	if err != nil {
		return err
	}
	if !deliveryCurrent(delivery, secret, available, now) {
		return c.Requests.Cancel(ctx, request.ID, now)
	}
	message, err := deliveryMessage(delivery, value)
	if err != nil {
		return err
	}
	return (agentevents.Client{Bus: c.Bus}).Publish(ctx, message)
}

// deliveryCurrent reports whether a reserved delivery still carries the
// available current secret version and has not expired.
func deliveryCurrent(delivery secrets.Delivery, secret secrets.Secret, available bool, now time.Time) bool {
	metadata := delivery.Secret.Metadata
	return available && metadata.ID == secret.Metadata.ID && metadata.Version == secret.Metadata.Version && now.Before(delivery.ExpiresAt)
}

func (c *SecretEventConsumer) installed(ctx context.Context, message messages.Message) error {
	payload, err := controllerevents.DecodeSecretInstalled(message)
	if err != nil {
		return InvalidMessage(err)
	}
	record, err := c.Requests.Get(ctx, payload.RequestID)
	if err != nil {
		return secretTransitionError(err)
	}
	now := time.Now().UTC()
	installation := secrets.Installation{
		ID: message.ID, RequestID: payload.RequestID, DeliveryID: message.CorrelationID,
		AgentID: message.AgentID, SecretID: payload.SecretID, SecretVersion: payload.SecretVersion,
		InstalledAt: message.CreatedAt,
	}
	// Check the complete evidence before any mutation or terminal replay. Exact
	// old acknowledgements remain historical facts after rotation or shutdown.
	if _, err := record.Acknowledge(installation, now); err != nil {
		return InvalidMessage(err)
	}
	if record.Request.Status == secrets.Fulfilled {
		return secretTransitionError(c.Requests.Acknowledge(ctx, installation, now))
	}
	allowed, err := c.allowed(ctx, record.Request, now)
	if err != nil {
		return err
	}
	if !allowed {
		return InvalidMessage(errors.New("secret installation must match a live agent's registered type"))
	}
	secret, available, err := c.current(ctx, record.Request.Key, now)
	if err != nil {
		return err
	}
	if !available || secret.Metadata.ID != payload.SecretID || secret.Metadata.Version != payload.SecretVersion {
		if err := c.Requests.Cancel(ctx, record.Request.ID, now); err != nil {
			return err
		}
		return InvalidMessage(errors.New("secret installation refers to a superseded or unavailable value"))
	}
	// The current-version read and this write are not a cross-store transaction.
	// Fulfillment is installation history, never ongoing agent readiness.
	return secretTransitionError(c.Requests.Acknowledge(ctx, installation, now))
}

func (c *SecretEventConsumer) allowed(ctx context.Context, request secrets.Request, now time.Time) (bool, error) {
	record, err := c.Inventory.Get(ctx, request.AgentID)
	if errors.Is(err, agents.ErrUnknownAgent) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	record = record.Snapshot(now)
	if record.ID != request.AgentID || record.Stale || record.Status == agents.AgentStopped || string(record.Type) != request.AgentType {
		return false, nil
	}
	return true, nil
}

func (c *SecretEventConsumer) current(ctx context.Context, key secrets.Key, now time.Time) (secrets.Secret, bool, error) {
	secret, err := c.Secrets.Get(ctx, key)
	if errors.Is(err, secrets.ErrUnknownSecret) {
		return secrets.Secret{}, false, nil
	}
	if err != nil {
		return secrets.Secret{}, false, err
	}
	if err := secret.Validate(); err != nil || secret.Metadata.Key != key {
		return secrets.Secret{}, false, errors.New("invalid saved encrypted secret")
	}
	return secret, !secret.Metadata.UpdatedAt.After(now) && secrets.AvailabilityAt(&secret.Metadata, now) == secrets.Available, nil
}

func deliveryMessage(delivery secrets.Delivery, value []byte) (messages.Message, error) {
	if value == nil {
		value = []byte{}
	}
	payload, err := json.Marshal(agentevents.SecretDelivery{Metadata: delivery.Secret.Metadata, Value: value})
	if err != nil {
		return messages.Message{}, err
	}
	return messages.Message{
		ID: delivery.ID, Type: agentevents.SecretDelivered, AgentID: delivery.AgentID,
		CorrelationID: delivery.RequestID, CreatedAt: delivery.CreatedAt, ExpiresAt: delivery.ExpiresAt,
		Payload: payload,
	}, nil
}

func secretTransitionError(err error) error {
	if errors.Is(err, secrets.ErrWriteUncertain) {
		return err
	}
	if errors.Is(err, secrets.ErrUnknownRequest) || errors.Is(err, secrets.ErrRequestConflict) || errors.Is(err, secrets.ErrRequestClosed) || errors.Is(err, secrets.ErrRequestExpired) {
		return InvalidMessage(err)
	}
	return err
}
