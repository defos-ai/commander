package workspaces

import (
	"context"
	"errors"
	"time"

	"github.com/defos-ai/commander/framework/domain/sessions"
)

func (p *Provider) Control(ctx context.Context, request sessions.Control) (sessions.Session, error) {
	if err := validateControl(request); err != nil {
		return sessions.Session{}, err
	}
	p.mu.Lock()
	item, err := p.controlRecord(ctx, request)
	if err != nil {
		p.mu.Unlock()
		return sessions.Session{}, err
	}
	if request.Method != "close" {
		observed, err := p.observeControl(item, request.Method)
		p.mu.Unlock()
		return observed, err
	}
	// Fence starts before waiting: an expired close must not reopen this claim.
	item.closing = true
	if item.cancel != nil {
		item.cancel()
	}
	done := item.done
	p.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return sessions.Session{}, ctx.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if item.session.State != "closed" {
		item.session.State, item.session.Busy = "closed", false
		p.changed(item)
	}
	return item.session.Clone(), nil
}

func validateControl(request sessions.Control) error {
	if err := request.Validate(); err != nil {
		return err
	}
	if request.Method == "abandon" {
		return errors.New("abandonment is controller-owned")
	}
	if request.HasCreation() {
		if err := request.Claim().Validate(); err != nil {
			return err
		}
	}
	return nil
}

// controlRecord finds the claimed record, creating one only for a close that
// carries its creation claim. The caller must hold p.mu.
func (p *Provider) controlRecord(ctx context.Context, request sessions.Control) (*record, error) {
	item := p.records[request.ID]
	if item == nil && request.Method == "close" && request.HasCreation() {
		item = newRecord(request.Claim())
		p.records[request.ID] = item
	}
	if item == nil {
		return nil, sessions.ErrUnknownSession
	}
	if item.claim.Reference != request.Reference || request.HasCreation() && item.claim != request.Claim() {
		return nil, sessions.ErrConflict
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return item, nil
}

// observeControl returns the session, first rechecking a connected workspace
// for verify. The caller must hold p.mu.
func (p *Provider) observeControl(item *record, method string) (sessions.Session, error) {
	if method == "verify" && !item.closing && item.session.State == "connected" {
		if _, err := item.workspace.Source(); err != nil {
			return sessions.Session{}, err
		}
		now := time.Now().UTC()
		item.session.VerifiedAt = &now
		p.changed(item)
	}
	return item.session.Clone(), nil
}

func (p *Provider) Close() error {
	p.mu.Lock()
	p.stopped = true
	var pending []<-chan struct{}
	for _, item := range p.records {
		if item.cancel != nil {
			item.cancel()
			pending = append(pending, item.done)
		}
	}
	p.mu.Unlock()
	for _, done := range pending {
		<-done
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, item := range p.records {
		if item.session.State != "closed" {
			item.session.State, item.session.Busy = "lost", false
			p.changed(item)
		}
	}
	return nil
}
