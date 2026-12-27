package providers_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	"github.com/defos-ai/commander/providers/fs/tests/fixtures"
)

func TestOutboundMessagesStayPendingUntilForwardedAcrossReopen(t *testing.T) {
	root := t.TempDir()
	store := fixtures.OutboundStore(t, root)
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
	reopened := fixtures.OutboundStore(t, root)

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

func TestOutboundOlderMessageIsNotOvertakenByNewTasksAcrossReopen(t *testing.T) {
	for _, laterType := range []string{"recon-agent", "alpha-agent"} {
		t.Run(laterType, func(t *testing.T) {
			root := t.TempDir()
			store := fixtures.OutboundStore(t, root)
			older := fixtures.OutboundMessage("f0000000-0000-4000-8000-000000000000", "recon-agent")
			// Source clocks do not determine when Commander accepted a message.
			older.ObservedAt = older.ObservedAt.Add(time.Hour)
			if err := store.Append(t.Context(), older); err != nil {
				t.Fatal(err)
			}
			var later []outbound.Message

			for range 4 {
				newer := fixtures.OutboundMessage("00000000-0000-4000-8000-000000000000", laterType)
				if err := store.Append(t.Context(), newer); err != nil {
					t.Fatal(err)
				}
				later = append(later, newer)
				if err := store.Append(t.Context(), older); err != nil {
					t.Fatal(err)
				}
				store = fixtures.OutboundStore(t, root)

				page, err := store.Pending(t.Context(), nil, 1)
				if err != nil || len(page) != 1 || !page[0].Equal(older) {
					t.Fatalf("new lower-sorted work overtook an accepted message: %v %v", page, err)
				}
			}
			if err := store.MarkForwarded(t.Context(), older); err != nil {
				t.Fatal(err)
			}
			assertPending(t, store, nil, later...)
		})
	}
}

func TestOutboundMessagesAcceptedBeforeTimestampsStillDrainFirst(t *testing.T) {
	root := t.TempDir()
	store := fixtures.OutboundStore(t, root)
	older := fixtures.OutboundMessage("f0000000-0000-4000-8000-000000000000", "recon-agent")
	if err := store.Append(t.Context(), older); err != nil {
		t.Fatal(err)
	}
	fixtures.RemoveOutboundAcceptanceTimes(t, root, older.TaskID)
	newer := fixtures.OutboundMessage("00000000-0000-4000-8000-000000000000", "alpha-agent")
	store = fixtures.OutboundStore(t, root)

	if err := store.Append(t.Context(), newer); err != nil {
		t.Fatal(err)
	}
	page, err := store.Pending(t.Context(), nil, 1)

	if err != nil || len(page) != 1 || !page[0].Equal(older) {
		t.Fatalf("previously accepted message did not retain priority: %v %v", page, err)
	}
	if err := store.MarkForwarded(t.Context(), older); err != nil {
		t.Fatal(err)
	}
	assertPending(t, store, nil, newer)
}

func TestOutboundMessageWithAnInterruptedAppendIsNotForwarded(t *testing.T) {
	root := t.TempDir()
	store, message := fixtures.OutboundStore(t, root), fixtures.OutboundMessage(id.New(), "recon-agent")
	if err := store.Append(t.Context(), message); err != nil {
		t.Fatal(err)
	}
	// The process stopped after the message and its marker, before the task's list.
	if err := os.Remove(filepath.Join(root, "outbound", "tasks", message.TaskID+".json")); err != nil {
		t.Fatal(err)
	}

	assertPending(t, store, nil)
	if err := store.Append(t.Context(), message); err != nil {
		t.Fatal(err)
	}

	assertPending(t, store, nil, message)
}

func TestOutboundMessagesOfOneTaskSerializeAcrossInstances(t *testing.T) {
	root, taskID := t.TempDir(), id.New()
	sent := make([]outbound.Message, 12)
	var group sync.WaitGroup
	start := make(chan struct{})

	for index := range sent {
		sent[index] = fixtures.OutboundMessage(taskID, "recon-agent")
		store := fixtures.OutboundStore(t, root)
		group.Go(func() {
			<-start
			if err := store.Append(t.Context(), sent[index]); err != nil {
				t.Error(err)
			}
			if index%2 == 0 {
				if err := store.MarkForwarded(t.Context(), sent[index]); err != nil {
					t.Error(err)
				}
			}
		})
	}
	close(start)
	group.Wait()

	var waiting []outbound.Message
	for index, message := range sent {
		if index%2 != 0 {
			waiting = append(waiting, message)
		}
	}
	assertPending(t, fixtures.OutboundStore(t, root), nil, waiting...)
}

func TestOutboundTaskOutcomeCountsWhatWasAcceptedBeforeIt(t *testing.T) {
	root := t.TempDir()
	store := fixtures.OutboundStore(t, root)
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
	reopened := fixtures.OutboundStore(t, root)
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

func TestOutboundTaskOutcomeCountsConcurrentMessages(t *testing.T) {
	store := fixtures.OutboundStore(t, t.TempDir())
	taskID, accepted := id.New(), atomic.Int64{}
	outcome := outbound.TaskOutcome{OperationID: id.New(), TaskID: taskID, Status: operations.TaskSucceeded, EndedAt: time.Now()}
	var group sync.WaitGroup
	start := make(chan struct{})

	for range 12 {
		group.Go(func() {
			<-start
			switch err := store.Append(t.Context(), fixtures.OutboundMessage(taskID, "recon-agent")); {
			case err == nil:
				accepted.Add(1)
			case !errors.Is(err, outbound.ErrTaskEnded):
				t.Error(err)
			}
		})
	}
	group.Go(func() {
		<-start
		if err := store.Finish(t.Context(), outcome); err != nil {
			t.Error(err)
		}
	})
	close(start)
	group.Wait()

	assertOutcomes(t, store, map[string][]string{taskID: {fmt.Sprintf(`{"status":"succeeded","message_count":%d}`, accepted.Load())}})
}

func TestOutboundStoreRemembersWatchedOperations(t *testing.T) {
	root := t.TempDir()
	store := fixtures.OutboundStore(t, root)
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

	if watched, err := fixtures.OutboundStore(t, root).Watched(t.Context()); err != nil || !slices.Equal(watched, []string{kept}) {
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

func TestOutboundPageDoesNotReadBeyondItsLimit(t *testing.T) {
	root := t.TempDir()
	store := fixtures.OutboundStore(t, root)
	first := fixtures.OutboundMessage(id.New(), "recon-agent")
	second := fixtures.OutboundMessage(first.TaskID, "recon-agent")
	for _, message := range []outbound.Message{first, second} {
		if err := store.Append(t.Context(), message); err != nil {
			t.Fatal(err)
		}
	}
	fixtures.RemoveOutboundBody(t, root, second.ID)

	page, err := store.Pending(t.Context(), nil, 1)

	if err != nil || len(page) != 1 || page[0].ID != first.ID {
		t.Fatalf("first page read a later body: %v %v", page, err)
	}
	if err := store.MarkForwarded(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pending(t.Context(), nil, 1); err == nil {
		t.Fatal("missing body was hidden when its page was reached")
	}
}

func TestOutboundCorruptTaskCannotBeDeliveredOrChangedUntilRestored(t *testing.T) {
	for _, corruption := range []string{"repeated message", "invalid message ID", "invalid agent type"} {
		t.Run(corruption, func(t *testing.T) {
			root := t.TempDir()
			store := fixtures.OutboundStore(t, root)
			first := fixtures.OutboundMessage(id.New(), "recon-agent")
			second := fixtures.OutboundMessage(first.TaskID, "recon-agent")
			for _, message := range []outbound.Message{first, second} {
				if err := store.Append(t.Context(), message); err != nil {
					t.Fatal(err)
				}
			}
			restore := fixtures.CorruptOutboundTask(t, root, first.TaskID, corruption)
			store = fixtures.OutboundStore(t, root)
			outcome := outbound.TaskOutcome{OperationID: first.OperationID, TaskID: first.TaskID,
				Status: operations.TaskSucceeded, EndedAt: first.ObservedAt.Add(time.Minute)}

			if _, err := store.Pending(t.Context(), nil, 1); err == nil {
				t.Fatal("corrupt accepted metadata was delivered")
			}
			if err := store.Append(t.Context(), fixtures.OutboundMessage(first.TaskID, "recon-agent")); err == nil {
				t.Fatal("a message was accepted into a corrupt task")
			}
			if err := store.MarkForwarded(t.Context(), first); err == nil {
				t.Fatal("a message in a corrupt task was marked as forwarded")
			}
			if err := store.Finish(t.Context(), outcome); err == nil {
				t.Fatal("a corrupt task reported its accepted count")
			}
			restore()

			assertPending(t, fixtures.OutboundStore(t, root), nil, first, second)
		})
	}
}

func TestOutboundUnsafeTaskLockIsRejectedBeforeAcceptance(t *testing.T) {
	for _, kind := range []string{"symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			store := fixtures.OutboundStore(t, root)
			message := fixtures.OutboundMessage(id.New(), "recon-agent")
			lock, protected := fixtures.UnsafeOutboundTaskLock(t, root, message.TaskID, kind)

			if err := store.Append(t.Context(), message); err == nil {
				t.Fatal("an unsafe task lock allowed message acceptance")
			}
			assertPending(t, store, nil)
			data, err := os.ReadFile(protected)
			if err != nil || string(data) != "untouched" {
				t.Fatalf("unsafe lock changed another file: %q, %v", data, err)
			}
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}
			if err := store.Append(t.Context(), message); err != nil {
				t.Fatal(err)
			}

			assertPending(t, fixtures.OutboundStore(t, root), nil, message)
		})
	}
}
