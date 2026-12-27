package mongo_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	"github.com/defos-ai/commander/providers/mongo/tests/fixtures"
)

func TestOutboundMongoStoreKeepsMessagesPendingUntilForwarded(t *testing.T) {
	database := fixtures.OpenOutboundDatabase(t)
	store := fixtures.OutboundStore(t, database)
	first, second := fixtures.OutboundMessage(id.New(), "recon-agent"), fixtures.OutboundMessage(id.New(), "validation-agent")

	for _, message := range []outbound.Message{first, second, first} {
		if err := store.Append(t.Context(), message); err != nil {
			t.Fatal(err)
		}
	}
	changed := first.Clone()
	changed.Data = []byte(`{"port":80}`)
	if err := store.Append(t.Context(), changed); !errors.Is(err, outbound.ErrConflict) {
		t.Fatalf("another message took an accepted ID: %v", err)
	}
	reopened := fixtures.OutboundStore(t, database)

	assertPending(t, reopened, nil, first, second)
	assertPending(t, reopened, []string{"recon-agent"}, second)
	if page, err := reopened.Pending(t.Context(), nil, 1); err != nil || len(page) != 1 {
		t.Fatalf("page ignored its limit: %+v, %v", page, err)
	}
	for range 2 {
		if err := reopened.MarkForwarded(t.Context(), first); err != nil {
			t.Fatal(err)
		}
	}
	if err := reopened.Append(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	assertPending(t, store, nil, second)
	if err := store.MarkForwarded(t.Context(), fixtures.OutboundMessage(first.TaskID, "recon-agent")); !errors.Is(err, outbound.ErrUnknownMessage) {
		t.Fatalf("an unknown message was marked as forwarded: %v", err)
	}
}

func TestOutboundMongoStoreKeepsTheFirstTimes(t *testing.T) {
	database := fixtures.OpenOutboundDatabase(t)
	store := fixtures.OutboundStore(t, database)
	message := fixtures.OutboundMessage(id.New(), "recon-agent")
	outcome := outbound.TaskOutcome{OperationID: message.OperationID, TaskID: message.TaskID, Status: operations.TaskSucceeded, EndedAt: message.ObservedAt}
	start := time.Now().Truncate(time.Millisecond)

	if err := errors.Join(store.Append(t.Context(), message), store.Finish(t.Context(), outcome)); err != nil {
		t.Fatal(err)
	}
	page, err := store.Pending(t.Context(), nil, 100)
	if err != nil || len(page) != 2 {
		t.Fatalf("got pending messages %+v, %v", page, err)
	}
	for _, saved := range page {
		before := fixtures.OutboundTimes(t, database, saved.ID)
		if before.SavedAt.Before(start) || before.SavedAt.After(time.Now()) || before.ForwardedAt != nil {
			t.Fatalf("got times %+v of a saved %s", before, saved.Type)
		}
		if err := store.MarkForwarded(t.Context(), saved); err != nil {
			t.Fatal(err)
		}
		first := fixtures.OutboundTimes(t, database, saved.ID)
		if first.ForwardedAt == nil || first.ForwardedAt.Before(before.SavedAt) || first.ForwardedAt.After(time.Now()) {
			t.Fatalf("got times %+v of a forwarded %s", first, saved.Type)
		}
		time.Sleep(5 * time.Millisecond) // MongoDB keeps milliseconds
		if err := store.MarkForwarded(t.Context(), saved); err != nil {
			t.Fatal(err)
		}
		if saved.ID == message.ID {
			if err := store.Append(t.Context(), message); err != nil {
				t.Fatal(err)
			}
		}
		if repeated := fixtures.OutboundTimes(t, database, saved.ID); !repeated.SavedAt.Equal(before.SavedAt) || repeated.ForwardedAt == nil || !repeated.ForwardedAt.Equal(*first.ForwardedAt) {
			t.Fatalf("a repeat changed the times of %s from %+v to %+v", saved.Type, first, repeated)
		}
	}
	if err := store.Finish(t.Context(), outcome); err != nil {
		t.Fatal(err)
	}
	assertPending(t, store, nil)
}

func TestOutboundMongoTaskOutcomeCountsWhatWasAcceptedBeforeIt(t *testing.T) {
	database := fixtures.OpenOutboundDatabase(t)
	store := fixtures.OutboundStore(t, database)
	first := fixtures.OutboundMessage(id.New(), "recon-agent")
	second, late := fixtures.OutboundMessage(first.TaskID, "recon-agent"), fixtures.OutboundMessage(first.TaskID, "recon-agent")
	interrupted := outbound.TaskOutcome{OperationID: first.OperationID, TaskID: first.TaskID, Status: operations.TaskInterrupted, EndedAt: first.ObservedAt}
	succeeded, silent := interrupted, interrupted
	succeeded.Status, silent.TaskID = operations.TaskSucceeded, id.New()

	for _, message := range []outbound.Message{first, second} {
		if err := store.Append(t.Context(), message); err != nil {
			t.Fatal(err)
		}
	}
	for _, outcome := range []outbound.TaskOutcome{interrupted, interrupted, silent} {
		if err := store.Finish(t.Context(), outcome); err != nil {
			t.Fatal(err)
		}
	}
	reopened := fixtures.OutboundStore(t, database)
	if err := reopened.Append(t.Context(), late); !errors.Is(err, outbound.ErrTaskEnded) {
		t.Fatalf("a message was accepted after the count: %v", err)
	}
	if err := reopened.Append(t.Context(), first); err != nil {
		t.Fatalf("an accepted message can't be repeated after the count: %v", err)
	}
	if err := reopened.Finish(t.Context(), succeeded); err != nil {
		t.Fatal(err)
	}

	assertPending(t, reopened, []string{outbound.Commander}, first, second)
	assertOutcomes(t, reopened, map[string][]string{
		first.TaskID:  {`{"status":"interrupted","message_count":2}`, `{"status":"succeeded","message_count":2}`},
		silent.TaskID: {`{"status":"interrupted","message_count":0}`},
	})
}

func TestOutboundMongoTaskOutcomeCountsConcurrentMessages(t *testing.T) {
	database := fixtures.OpenOutboundDatabase(t)
	store := fixtures.OutboundStore(t, database)
	taskID, accepted := id.New(), atomic.Int64{}
	outcome := outbound.TaskOutcome{OperationID: id.New(), TaskID: taskID, Status: operations.TaskSucceeded, EndedAt: time.Now()}
	var group sync.WaitGroup

	for range 12 {
		group.Go(func() {
			switch err := store.Append(t.Context(), fixtures.OutboundMessage(taskID, "recon-agent")); {
			case err == nil:
				accepted.Add(1)
			case !errors.Is(err, outbound.ErrTaskEnded):
				t.Error(err)
			}
		})
	}
	group.Go(func() {
		if err := store.Finish(t.Context(), outcome); err != nil {
			t.Error(err)
		}
	})
	group.Wait()

	assertOutcomes(t, store, map[string][]string{taskID: {fmt.Sprintf(`{"status":"succeeded","message_count":%d}`, accepted.Load())}})
}

func TestOutboundMongoStoreRemembersWatchedOperations(t *testing.T) {
	database := fixtures.OpenOutboundDatabase(t)
	store := fixtures.OutboundStore(t, database)
	kept, settled := id.New(), id.New()

	for _, operationID := range []string{kept, settled, kept} {
		if err := store.Watch(t.Context(), operationID); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := store.Unwatch(t.Context(), settled); err != nil {
			t.Fatal(err)
		}
	}

	if watched, err := fixtures.OutboundStore(t, database).Watched(t.Context()); err != nil || !slices.Equal(watched, []string{kept}) {
		t.Fatalf("got watched operations %v, %v", watched, err)
	}
}

// assertOutcomes checks Commander's own messages by task and in the order of
// their outcomes' names.
func assertOutcomes(t *testing.T, store outbound.Store, want map[string][]string) {
	t.Helper()
	page, err := store.Pending(t.Context(), []string{"recon-agent"}, 100)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string][]string)
	for _, message := range page {
		got[message.TaskID] = append(got[message.TaskID], string(message.Data))
	}
	for _, messages := range got {
		slices.Sort(messages)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got task messages %v, want %v", got, want)
	}
}

func assertPending(t *testing.T, store outbound.Store, exceptAgentTypes []string, want ...outbound.Message) {
	t.Helper()
	page, err := store.Pending(t.Context(), exceptAgentTypes, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != len(want) {
		t.Fatalf("got %d pending messages, want %d", len(page), len(want))
	}
	for _, message := range want {
		if !slices.ContainsFunc(page, message.Equal) {
			t.Fatalf("message is not pending unchanged: %+v", message)
		}
	}
}
