package mongo_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	mongooutbound "github.com/defos-ai/commander/providers/mongo/outbound"
	"github.com/defos-ai/commander/providers/mongo/tests/fixtures"
)

func TestOutboundMongoStoreKeepsMessagesPendingUntilForwarded(t *testing.T) {
	database := fixtures.OpenStore(t, "outbound_messages")
	store, err := mongooutbound.NewOutboundMongoStore(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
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
	reopened, err := mongooutbound.NewOutboundMongoStore(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}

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
