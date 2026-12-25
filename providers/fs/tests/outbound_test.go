package providers_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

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

	for index := range sent {
		sent[index] = fixtures.OutboundMessage(taskID, "recon-agent")
		store := fixtures.OutboundStore(t, root)
		group.Go(func() {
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
	group.Wait()

	var waiting []outbound.Message
	for index, message := range sent {
		if index%2 != 0 {
			waiting = append(waiting, message)
		}
	}
	assertPending(t, fixtures.OutboundStore(t, root), nil, waiting...)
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
