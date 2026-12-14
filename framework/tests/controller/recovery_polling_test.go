package controller_test

import (
	"bytes"
	"testing"
	"time"

	agentcommands "github.com/defos-ai/commander/framework/comms/clients/agent/commands"
	"github.com/defos-ai/commander/framework/domain/actions"
	"github.com/defos-ai/commander/framework/id"
	fakes "github.com/defos-ai/commander/framework/tests/fakes/controller"
	fixtures "github.com/defos-ai/commander/framework/tests/fixtures/controller"
)

func TestRecoveryBacksOffProjectedPollsAndWakesOnSavedResult(t *testing.T) {
	fixture := fixtures.NewStoppingController(t)
	store := fakes.NewReadCountingExecutions()
	fixture.Config.ExecutionStore = store
	ctx, bus := fixture.Context, fixture.Bus
	c := fixture.Start(t)
	call := actions.ActionCall{ActionName: "inspect", Input: []byte(`{}`), OperationID: id.New(), TaskID: id.New()}
	type outcome struct {
		output actions.ActionOutput
		err    error
	}
	running := make(chan outcome, 1)
	go func() {
		output, err := c.RunAction(ctx, fixtures.AgentID, call)
		running <- outcome{output, err}
	}()
	command := fixtures.Receive(t, ctx, bus.Commands())
	if command.Type != agentcommands.RunAction {
		t.Fatalf("expected the original action, got %s", command.Type)
	}
	getsBefore, completionsBefore := store.Reads()
	recovering := make(chan outcome, 1)
	go func() {
		output, err := c.RecoverAction(ctx, fixtures.AgentID, call)
		recovering <- outcome{output, err}
	}()

	// Polls at about 0.25s, 0.75s and 1.75s; the next one is due near 3.75s.
	time.Sleep(1900 * time.Millisecond)
	getsWaiting, completionsWaiting := store.Reads()
	result := fixtures.SuccessfulOperationResult(t, command)
	if err := bus.Send(ctx, result); err != nil {
		t.Fatal(err)
	}
	if ack := fixtures.Receive(t, ctx, bus.Acknowledged()); ack != result.ID {
		t.Fatalf("result was not acknowledged: %s", ack)
	}
	saved := time.Now()
	recovered := fixtures.Receive(t, ctx, recovering)
	wakeDelay := time.Since(saved)

	if recovered.err != nil || !bytes.Equal(recovered.output.Output, []byte(`{"ok":true}`)) {
		t.Fatalf("recovery lost the saved result: %+v, %v", recovered.output, recovered.err)
	}
	if wakeDelay > time.Second {
		t.Fatalf("recovery waited %s for its backoff instead of waking on the saved result", wakeDelay)
	}
	if gets := getsWaiting - getsBefore; gets != 1 {
		t.Fatalf("recovery made %d full execution reads while waiting, want only the initial validation", gets)
	}
	if polls := completionsWaiting - completionsBefore; polls < 2 || polls > 4 {
		t.Fatalf("recovery made %d completion checks in 1.9s, want 2-4 with backoff", polls)
	}
	if dispatched := fixtures.Receive(t, ctx, running); dispatched.err != nil {
		t.Fatalf("the original caller lost its result: %v", dispatched.err)
	}
}
