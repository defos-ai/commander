package api_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/defos-ai/commander/apps/adapters/api/tests/fakes"
	hostfixtures "github.com/defos-ai/commander/apps/adapters/api/tests/fixtures/host"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
)

func TestCommanderSaysHowManyMessagesAnEndedTaskSent(t *testing.T) {
	stack := hostfixtures.NewOutboundStack(t)

	twice := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`), Again: true})
	failing := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`), Fail: true})
	silent := stack.Report(t, fakes.Report{Type: "observation.other/v1", Data: json.RawMessage(`{}`)})
	running := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`), Hold: "after"})
	queued := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`)})
	stack.AwaitReceived(t, 4)
	stack.Cancel(t)

	assertFinished(t, stack.AwaitFinished(t, twice.ID, 1), `{"status":"succeeded","message_count":2}`)
	assertFinished(t, stack.AwaitFinished(t, failing.ID, 1), `{"status":"failed","message_count":1}`)
	assertFinished(t, stack.AwaitFinished(t, silent.ID, 1), `{"status":"succeeded","message_count":0}`)
	assertFinished(t, stack.AwaitFinished(t, queued.ID, 1), `{"status":"cancelled","message_count":0}`)
	if finished := stack.Consumer.Finished(); len(finished) != 4 {
		t.Fatalf("a task that still runs was reported as ended: %+v", finished)
	}
	stack.Reporter.Release()
	finished := stack.AwaitFinished(t, running.ID, 1)
	assertFinished(t, finished, `{"status":"succeeded","message_count":1}`)
	if message := finished[0]; !id.Valid(message.ID) || message.Type != "task.finished/v1" || message.AgentType != "commander" || message.AgentID != "commander" ||
		message.OperationID != running.OperationID || time.Since(message.ObservedAt) > time.Minute || len(message.Files) != 0 {
		t.Fatalf("Commander's message has another envelope: %+v", message)
	}
}

func TestTaskThatTimedOutSendsNothingAfterItsCount(t *testing.T) {
	stack := hostfixtures.NewOutboundStack(t)
	stack.StopController(t)
	stack.TaskTimeout = 2 * time.Second
	stack.StartController(t, stack.Store)

	task := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`), Hold: "after", Again: true})
	assertFinished(t, stack.AwaitFinished(t, task.ID, 1), `{"status":"interrupted","message_count":1}`)
	stack.Reporter.Release()
	finished := stack.AwaitFinished(t, task.ID, 2)

	assertFinished(t, finished, `{"status":"interrupted","message_count":1}`, `{"status":"succeeded","message_count":1}`)
	if !finished[1].ObservedAt.After(finished[0].ObservedAt) {
		t.Fatalf("the later outcome doesn't have the later time: %+v", finished)
	}
	if outcome := stack.LateOutcome(t, task.ID); outcome != outbound.ErrTaskEnded.Error() {
		t.Fatalf("a message after the count got %q", outcome)
	}
	if received := stack.Consumer.Received(); len(received) != 1 {
		t.Fatalf("a message arrived after the count: %+v", received)
	}
}

func TestTaskOutcomesSurviveARestart(t *testing.T) {
	stack := hostfixtures.NewOutboundStack(t)
	stack.StopController(t)
	stack.StartController(t, fakes.OutcomesLost{Store: stack.Store})

	done := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`)})
	running := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`), Hold: "after"})
	queued := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`)})
	stack.AwaitReceived(t, 2)
	stack.Cancel(t)
	stack.StopController(t)
	stack.StartController(t, stack.Store)
	stack.AwaitFinished(t, done.ID, 1)
	stack.AwaitFinished(t, queued.ID, 1)
	stack.StopController(t)
	stack.Reporter.Release()
	stack.StartController(t, stack.Store)
	stack.AwaitFinished(t, running.ID, 1)
	stack.Await(t, func() bool {
		watched, err := stack.Store.Watched(t.Context())
		return err == nil && len(watched) == 0
	})
	stack.StopController(t)

	assertFinished(t, stack.AwaitFinished(t, done.ID, 1), `{"status":"succeeded","message_count":1}`)
	assertFinished(t, stack.AwaitFinished(t, running.ID, 1), `{"status":"succeeded","message_count":1}`)
	assertFinished(t, stack.AwaitFinished(t, queued.ID, 1), `{"status":"cancelled","message_count":0}`)
}

func assertFinished(t *testing.T, finished []outbound.Message, want ...string) {
	t.Helper()
	var got []string
	for _, message := range finished {
		got = append(got, string(message.Data))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got task messages %v, want %v", got, want)
	}
}

func TestInterruptedTaskRefusesMessagesBeforeOutcomeReporting(t *testing.T) {
	for _, saveOnly := range []bool{false, true} {
		name := "delayed outcome"
		if saveOnly {
			name = "save only"
		}
		t.Run(name, func(t *testing.T) {
			stack := hostfixtures.NewOutboundStack(t)
			stack.StopController(t)
			stack.TaskTimeout = 2 * time.Second
			stack.SaveOnly = saveOnly
			stack.StartController(t, fakes.OutcomesLost{Store: stack.Store})
			task := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage("{}"), Hold: "after", Again: true})
			stack.Await(t, func() bool { return stack.Task(t, task.ID).Status == "interrupted" })

			stack.Reporter.Release()
			if got := stack.LateOutcome(t, task.ID); got != outbound.ErrTaskEnded.Error() {
				t.Fatalf("late message returned %q", got)
			}

			if saveOnly {
				page, err := stack.Store.Pending(t.Context(), nil, 100)
				if err != nil || len(page) != 1 {
					t.Fatalf("save-only store accepted a late message: %v %v", page, err)
				}
			} else {
				stack.StopController(t)
				stack.StartController(t, stack.Store)
				assertFinished(t, stack.AwaitFinished(t, task.ID, 2), `{"status":"interrupted","message_count":1}`, `{"status":"succeeded","message_count":1}`)
			}
		})
	}
}
