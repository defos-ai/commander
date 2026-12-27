package agent_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	fixtures "github.com/defos-ai/commander/framework/tests/fixtures/agent"
)

// outboundLimit is how many messages of one agent wait for the controller at once.
const outboundLimit = 8

func TestParallelOutboundMessagesTakeTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task := fixtures.StartOutboundTask(t)
		var results []<-chan error
		for range 64 {
			results = append(results, task.Send(task.Context()))
		}

		time.Sleep(time.Second)

		if requests := task.Requests(); len(requests) != outboundLimit {
			t.Fatalf("%d messages wait for a controller that doesn't answer, want %d", len(requests), outboundLimit)
		}
		for accepted := 0; accepted < len(results); {
			waiting := task.Requests()[accepted:]
			if len(waiting) == 0 || len(waiting) > outboundLimit {
				t.Fatalf("%d messages wait after %d were accepted", len(waiting), accepted)
			}
			for _, request := range waiting {
				task.Accept(t, request)
			}
			accepted += len(waiting)
			synctest.Wait()
		}
		for _, result := range results {
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestCanceledOutboundMessagesGiveUpTheirTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task := fixtures.StartOutboundTask(t)
		sending, cancelSending := context.WithCancel(task.Context())
		waiting, cancelWaiting := context.WithCancel(task.Context())
		defer cancelSending()
		defer cancelWaiting()
		for range outboundLimit {
			task.Send(sending)
		}
		synctest.Wait()
		canceled := task.Send(waiting)
		synctest.Wait()
		start := time.Now()

		cancelWaiting()

		if err := <-canceled; !errors.Is(err, context.Canceled) || time.Since(start) != 0 {
			t.Fatalf("a canceled message returned %v after %s", err, time.Since(start))
		}
		task.Send(task.Context())
		synctest.Wait()
		if requests := task.Requests(); len(requests) != outboundLimit {
			t.Fatalf("%d messages were published before a turn was free", len(requests))
		}
		cancelSending()
		synctest.Wait()
		if requests := task.Requests(); len(requests) != outboundLimit+1 {
			t.Fatalf("canceled messages kept their turns: %d were published", len(requests))
		}
	})
}

func TestUnansweredOutboundMessageRepeatsLessAndLessOften(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task := fixtures.StartOutboundTask(t)
		task.Send(task.Context())
		first, last := task.Next(t), time.Now()
		limits := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
		var intervals []time.Duration

		for range limits {
			if repeated := task.Next(t); repeated.ID != first.ID {
				t.Fatal("a repeat changed the message ID")
			}
			intervals = append(intervals, time.Since(last))
			last = time.Now()
		}

		for i, limit := range limits {
			if intervals[i] > limit || intervals[i] < limit/2 {
				t.Fatalf("repeats after %v, want at most %v and at least half of it", intervals, limits)
			}
		}
		if slices.Equal(intervals, limits) {
			t.Fatal("repeats of parallel messages are not spread")
		}
	})
}
