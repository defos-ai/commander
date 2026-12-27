package fakes

import (
	"context"
	"sync"
	"time"

	"github.com/defos-ai/commander/framework/agent/action"
	"github.com/defos-ai/commander/framework/domain/artifacts"
)

type BlockingOutboundFiles struct {
	artifacts.ArtifactFileStore
	started chan struct{}
}

func NewBlockingOutboundFiles() *BlockingOutboundFiles {
	return &BlockingOutboundFiles{started: make(chan struct{}, 1)}
}
func (f *BlockingOutboundFiles) AwaitStarted(ctx context.Context) error {
	select {
	case <-f.started:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (f *BlockingOutboundFiles) Put(ctx context.Context, _ string, _ artifacts.FileSource) (artifacts.ArtifactFile, error) {
	f.started <- struct{}{}
	<-ctx.Done()
	return artifacts.ArtifactFile{}, ctx.Err()
}

// DetachedOutboundSend keeps an upload active until the action or agent ends.
type DetachedOutboundSend struct {
	release chan struct{}
	done    chan struct{}
	mu      sync.Mutex
	started bool
	err     error
}

func NewDetachedOutboundSend() *DetachedOutboundSend {
	return &DetachedOutboundSend{release: make(chan struct{}, 1), done: make(chan struct{})}
}
func (s *DetachedOutboundSend) Run(ctx context.Context) error {
	s.mu.Lock()
	s.started = true
	s.mu.Unlock()
	go func() {
		defer close(s.done)
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err := action.SendOutboundMessage(call, action.OutboundMessage{Type: "test.observed/v1", ObservedAt: time.Now(), Data: []byte("{}"), Files: []artifacts.FileSource{{Name: "report", Data: []byte("hello")}}})
		s.mu.Lock()
		s.err = err
		s.mu.Unlock()
	}()
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	return nil
}
func (s *DetachedOutboundSend) Release() {
	select {
	case s.release <- struct{}{}:
	default:
	}
}
func (s *DetachedOutboundSend) Await(ctx context.Context) error {
	select {
	case <-s.done:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *DetachedOutboundSend) Join(ctx context.Context) error {
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if !started {
		return nil
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
