package fakes

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/defos-ai/commander/framework/agent/action"
	"github.com/defos-ai/commander/framework/comms"
	"github.com/defos-ai/commander/framework/domain/actions"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/domain/outbound"
)

const (
	ReportAction = "report-observation"
	ReportedType = "observation.seen/v1"
)

var ReportedAt = time.Date(2026, 12, 25, 9, 30, 0, 123456789, time.UTC)

// Report is what OutboundReporter sends, then returns the outcome of.
type Report struct {
	Type  string            `json:"type"`
	Data  json.RawMessage   `json:"data,omitempty"`
	Files map[string]string `json:"files,omitempty"`
	// Padding replaces Data with HTML of this length, more than a task's input can hold.
	Padding int `json:"padding,omitempty"`
	// Hold keeps the task running until Release, "before" or "after" the message.
	Hold string `json:"hold,omitempty"`
	// Again sends another message at the end, and its error becomes the outcome.
	Again bool `json:"again,omitempty"`
	Fail  bool `json:"fail,omitempty"`
}

type OutboundReporter struct {
	*action.Base
	release chan struct{}
	once    sync.Once
}

func NewOutboundReporter() *OutboundReporter {
	return &OutboundReporter{release: make(chan struct{}), Base: action.NewBase(actions.Action{Name: ReportAction,
		InputSchema: json.RawMessage(`{"type":"object"}`), OutputSchema: json.RawMessage(`{"type":"object"}`)})}
}

func (r *OutboundReporter) Run(ctx context.Context, input json.RawMessage) (action.Result, error) {
	var report Report
	if err := action.DecodeInput(input, &report); err != nil {
		return action.Result{}, err
	}
	if report.Padding != 0 {
		report.Data = json.RawMessage(`{"padding":"` + strings.Repeat("<", report.Padding) + `"}`)
	}
	message := action.OutboundMessage{Type: report.Type, ObservedAt: ReportedAt, Data: report.Data}
	for name, content := range report.Files {
		message.Files = append(message.Files, artifacts.FileSource{Name: name, MediaType: "text/plain", Data: []byte(content)})
	}
	if report.Hold == "before" {
		r.wait(ctx)
	}
	var outcome struct {
		Error string `json:"error,omitempty"`
	}
	if err := action.SendOutboundMessage(ctx, message); err != nil {
		outcome.Error = err.Error()
	}
	if report.Hold == "after" {
		r.wait(ctx)
	}
	if report.Again {
		if err := action.SendOutboundMessage(ctx, message); err != nil {
			outcome.Error = err.Error()
		}
	}
	if report.Fail {
		return action.Result{}, errors.New("fixture failed after its report")
	}
	return action.JSONResult(outcome)
}

func (r *OutboundReporter) wait(ctx context.Context) {
	select {
	case <-r.release:
	case <-ctx.Done():
	}
}

func (r *OutboundReporter) Release() { r.once.Do(func() { close(r.release) }) }

// OutboundConsumer stands for the bus and a consumer outside Commander.
type OutboundConsumer struct {
	mu       sync.Mutex
	absent   bool
	losing   bool
	attempts int
	received []outbound.Message
}

func (c *OutboundConsumer) PublishOutbound(ctx context.Context, message outbound.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.attempts++
	if c.absent {
		return comms.ErrNoConsumer
	}
	c.received = append(c.received, message.Clone())
	if c.losing {
		return errors.New("fixture lost the confirmation")
	}
	return nil
}

// Leave makes the consumer absent, and Arrive brings it back.
func (c *OutboundConsumer) Leave()  { c.set(func() { c.absent = true }) }
func (c *OutboundConsumer) Arrive() { c.set(func() { c.absent = false }) }

// LoseConfirmations receives messages without telling the sender.
func (c *OutboundConsumer) LoseConfirmations(losing bool) { c.set(func() { c.losing = losing }) }

func (c *OutboundConsumer) set(change func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change()
}

func (c *OutboundConsumer) Attempts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.attempts
}

// Received returns the agents' messages, and Finished Commander's own.
func (c *OutboundConsumer) Received() []outbound.Message { return c.from(false) }
func (c *OutboundConsumer) Finished() []outbound.Message { return c.from(true) }

func (c *OutboundConsumer) from(commander bool) []outbound.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	var received []outbound.Message
	for _, message := range c.received {
		if (message.AgentType == outbound.Commander) == commander {
			received = append(received, message.Clone())
		}
	}
	return received
}

// OutcomesLost is a database that a controller stops before reaching with the
// outcome of any task.
type OutcomesLost struct{ outbound.Store }

func (OutcomesLost) Finish(context.Context, outbound.TaskOutcome) error {
	return errors.New("fixture controller stopped before saving an outcome")
}
