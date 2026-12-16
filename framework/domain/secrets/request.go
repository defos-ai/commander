package secrets

import (
	"errors"
	"time"

	"github.com/defos-ai/commander/framework/id"
)

type RequestStatus string

const (
	Pending        RequestStatus = "pending"
	Fulfilled      RequestStatus = "fulfilled"
	RequestExpired RequestStatus = "expired"
	Cancelled      RequestStatus = "cancelled"
)

var (
	ErrRequestClosed  = errors.New("secret request is already settled")
	ErrRequestExpired = errors.New("secret request has expired")
)

// Fulfillment records receipt, never successful use of the delivered value.
// Transient receipts identify only their delivery; reusable receipts also identify
// the managed secret version.
type Fulfillment struct {
	SecretID      string `json:"secret_id,omitempty"`
	SecretVersion uint64 `json:"secret_version,omitempty"`
	DeliveryID    string `json:"delivery_id"`
}

type Request struct {
	ID          string        `json:"id"`
	Key         Key           `json:"key"`
	Type        SecretType    `json:"type,omitempty"`
	AgentID     string        `json:"agent_id"`
	AgentType   string        `json:"agent_type"`
	OperationID string        `json:"operation_id,omitempty"`
	TaskID      string        `json:"task_id,omitempty"`
	CommandID   string        `json:"command_id,omitempty"`
	Status      RequestStatus `json:"status"`
	RequestedAt time.Time     `json:"requested_at"`
	ExpiresAt   time.Time     `json:"expires_at"`
	ResolvedAt  time.Time     `json:"resolved_at,omitzero"`
	Fulfillment *Fulfillment  `json:"fulfillment,omitempty"`
}

func (request Request) EffectiveType() SecretType {
	if request.Type == "" {
		return SecretReusable
	}
	return request.Type
}

func (request Request) Validate() error {
	if err := request.validateRecipient(); err != nil {
		return err
	}
	if !validTime(request.RequestedAt) || !validTime(request.ExpiresAt) || !request.ExpiresAt.After(request.RequestedAt) {
		return errors.New("secret request requires valid timestamps and a deadline after creation")
	}
	if request.Status == Pending {
		if !request.ResolvedAt.IsZero() || request.Fulfillment != nil {
			return errors.New("pending secret request must not have a resolution")
		}
		return nil
	}
	if err := request.validateSettlement(); err != nil {
		return err
	}
	return request.validateFulfillment()
}

// validateRecipient checks who the request is for, what it asks for and, for
// execution-scoped requests, which execution it belongs to.
func (request Request) validateRecipient() error {
	if !id.Valid(request.ID) || !id.ValidAgent(request.AgentID) || !id.ValidType(request.AgentType) {
		return errors.New("secret request requires a canonical UUID and valid recipient identity and type")
	}
	if err := request.Key.Validate(); err != nil {
		return err
	}
	kind := request.EffectiveType()
	if kind != SecretReusable && kind != SecretTransient {
		return errors.New("invalid secret request type")
	}
	if kind == SecretTransient || request.OperationID != "" || request.TaskID != "" || request.CommandID != "" {
		if !id.Valid(request.OperationID) || !id.Valid(request.TaskID) || !id.Valid(request.CommandID) {
			return errors.New("execution-scoped secret request requires canonical operation, task and command IDs")
		}
	}
	return nil
}

func (request Request) validateSettlement() error {
	if !validTime(request.ResolvedAt) || request.ResolvedAt.Before(request.RequestedAt) {
		return errors.New("settled secret request requires a resolution time at or after creation")
	}
	switch request.Status {
	case Fulfilled, Cancelled:
		if !request.ResolvedAt.Before(request.ExpiresAt) {
			return ErrRequestExpired
		}
	case RequestExpired:
		if request.ResolvedAt.Before(request.ExpiresAt) {
			return errors.New("secret request cannot expire before its deadline")
		}
	default:
		return errors.New("invalid secret request status")
	}
	return nil
}

func (request Request) validateFulfillment() error {
	value := request.Fulfillment
	if request.Status != Fulfilled {
		if value != nil {
			return errors.New("unfulfilled secret request must not have fulfillment data")
		}
		return nil
	}
	if value == nil || !id.Valid(value.DeliveryID) {
		return errors.New("fulfilled secret request requires its delivery ID")
	}
	if request.EffectiveType() == SecretTransient {
		if value.SecretID != "" || value.SecretVersion != 0 {
			return errors.New("transient fulfillment must not identify a reusable secret")
		}
		return nil
	}
	if !id.Valid(value.SecretID) || value.SecretVersion == 0 {
		return errors.New("reusable fulfillment requires secret identity and version")
	}
	return nil
}

// Fulfill applies an authenticated delivery acknowledgement. The caller must
// verify that the delivery belongs to this request/recipient and still matches
// the current stored secret. Merely supplying a secret must not call Fulfill.
// Replays of the same acknowledgement preserve the original settlement time.
func (request Request) Fulfill(secret Metadata, deliveryID string, now time.Time) (Request, error) {
	if err := request.Validate(); err != nil {
		return Request{}, err
	}
	if request.EffectiveType() != SecretReusable {
		return Request{}, errors.New("transient requests cannot use reusable secret fulfillment")
	}
	if err := secret.Validate(); err != nil {
		return Request{}, err
	}
	if secret.Key != request.Key || !id.Valid(deliveryID) {
		return Request{}, errors.New("secret fulfillment must match the requested key and identify its delivery")
	}
	fulfillment := Fulfillment{SecretID: secret.ID, SecretVersion: secret.Version, DeliveryID: deliveryID}
	if request.Status == Fulfilled && *request.Fulfillment == fulfillment {
		return request.Clone(), nil
	}
	if err := request.pendingAt(now); err != nil {
		return Request{}, err
	}
	if secret.UpdatedAt.After(now) || AvailabilityAt(&secret, now) != Available {
		return Request{}, errors.New("secret must be available at fulfillment time")
	}
	request.Status, request.ResolvedAt, request.Fulfillment = Fulfilled, now, &fulfillment
	return request, nil
}

func (request Request) FulfillTransient(deliveryID string, now time.Time) (Request, error) {
	if err := request.Validate(); err != nil {
		return Request{}, err
	}
	if request.EffectiveType() != SecretTransient {
		return Request{}, ErrRequestConflict
	}
	if !id.Valid(deliveryID) {
		return Request{}, errors.New("transient fulfillment requires a canonical delivery ID")
	}
	if request.Status == Fulfilled {
		if request.Fulfillment.DeliveryID != deliveryID {
			return Request{}, ErrRequestConflict
		}
		return request.Clone(), nil
	}
	if err := request.pendingAt(now); err != nil {
		return Request{}, err
	}
	request.Status, request.ResolvedAt = Fulfilled, now
	request.Fulfillment = &Fulfillment{DeliveryID: deliveryID}
	return request, nil
}

func (request Request) Cancel(now time.Time) (Request, error) {
	if err := request.Validate(); err != nil {
		return Request{}, err
	}
	if request.Status == Cancelled {
		return request.Clone(), nil
	}
	if err := request.pendingAt(now); err != nil {
		return Request{}, err
	}
	request.Status, request.ResolvedAt = Cancelled, now
	return request, nil
}

func (request Request) Expire(now time.Time) (Request, error) {
	if err := request.Validate(); err != nil {
		return Request{}, err
	}
	if request.Status == RequestExpired {
		return request.Clone(), nil
	}
	if request.Status != Pending {
		return Request{}, ErrRequestClosed
	}
	if !validTime(now) || now.Before(request.ExpiresAt) {
		return Request{}, errors.New("secret request deadline has not elapsed")
	}
	request.Status, request.ResolvedAt = RequestExpired, now
	return request, nil
}

func (request Request) Clone() Request {
	if request.Fulfillment != nil {
		value := *request.Fulfillment
		request.Fulfillment = &value
	}
	return request
}

func (request Request) pendingAt(now time.Time) error {
	if request.Status != Pending {
		return ErrRequestClosed
	}
	if !validTime(now) || now.Before(request.RequestedAt) {
		return errors.New("secret request transition requires a valid time at or after creation")
	}
	if !now.Before(request.ExpiresAt) {
		return ErrRequestExpired
	}
	return nil
}
