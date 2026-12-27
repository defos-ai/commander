package agent_test

import (
	"context"
	"errors"
	"github.com/defos-ai/commander/framework/id"
	fakes "github.com/defos-ai/commander/framework/tests/fakes/agent"
	fixtures "github.com/defos-ai/commander/framework/tests/fixtures/agent"
	"testing"
	"time"
)

func TestOutboundUploadEndsWithItsOwner(t *testing.T) {
	for _, owner := range []string{"action", "agent"} {
		t.Run(owner, func(t *testing.T) {
			files := fakes.NewBlockingOutboundFiles()
			send := fakes.NewDetachedOutboundSend()
			executor := fixtures.LoggingAction(t, send.Run)
			fixture := fixtures.StartOutboundAgent(t, executor, files)
			t.Cleanup(func() {
				fixture.Stop(t)
				cleanup, done := context.WithTimeout(context.Background(), 6*time.Second)
				defer done()
				if err := send.Join(cleanup); err != nil {
					t.Error(err)
				}
			})
			command := fixture.Command(t, id.New(), id.New())
			wait, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := files.AwaitStarted(wait); err != nil {
				t.Fatal(err)
			}

			if owner == "action" {
				send.Release()
				fixture.Outcome(t, command.ID)
			} else {
				fixture.Cancel()
			}
			wait, cancel = context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := send.Await(wait); !errors.Is(err, context.Canceled) {
				t.Fatalf("upload outlived its owner: %v", err)
			}

		})
	}
}
