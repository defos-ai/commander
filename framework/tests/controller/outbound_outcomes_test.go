package controller_test

import (
	"testing"
	"testing/synctest"

	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/id"
	fakes "github.com/defos-ai/commander/framework/tests/fakes/controller"
	fixtures "github.com/defos-ai/commander/framework/tests/fixtures/controller"
)

func TestTaskThatEndsWhileItsOperationSettlesIsReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		history, database := fakes.NewOperationHistory(1), &fakes.OutboundDatabase{}
		task := history.Operation().Tasks[0].ID
		worker := fixtures.StartOutcomeWorker(t, database, history)
		if err := worker.Watch(t.Context(), history.Operation().ID); err != nil {
			t.Fatal(err)
		}
		history.Change(func(operation *operations.Operation) {
			operation.Tasks[0].Status = operations.TaskRunning
			if err := operation.Cancel(); err != nil {
				t.Error(err)
			}
		})
		// The controller stops before it can say that the task ended.
		history.OnNextRead(func(operation *operations.Operation) { finishTask(operation, 0) })

		worker.QueueOperationEvents(history.Operation().Events)
		synctest.Wait()

		if outcomes := database.Outcomes(); len(outcomes) != 1 || outcomes[0].TaskID != task || outcomes[0].Status != operations.TaskSucceeded {
			t.Fatalf("the end of the task got lost: %+v", outcomes)
		}
		assertWatched(t, database, 0)
	})
}

func TestEveryTaskOfALongFailedOperationIsReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const finished, queued = 230, 120
		history, database := fakes.NewOperationHistory(finished+queued), &fakes.OutboundDatabase{}
		history.Change(func(operation *operations.Operation) {
			for index := range finished {
				finishTask(operation, index)
			}
			if err := operation.Fail("The mission can't go on"); err != nil {
				t.Error(err)
			}
		})
		if err := database.Watch(t.Context(), history.Operation().ID); err != nil {
			t.Fatal(err)
		}

		fixtures.StartOutcomeWorker(t, database, history)
		synctest.Wait()

		count := make(map[operations.TaskStatus]int)
		for _, outcome := range database.Outcomes() {
			count[outcome.Status]++
		}
		if len(count) != 2 || count[operations.TaskSucceeded] != finished || count[operations.TaskCancelled] != queued {
			t.Fatalf("got outcomes %v", count)
		}
		assertWatched(t, database, 0)
	})
}

func TestOperationThatWasNeverCreatedIsForgottenAtTheNextStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		history, database := fakes.NewOperationHistory(1), &fakes.OutboundDatabase{}
		for _, operationID := range []string{id.New(), history.Operation().ID} {
			if err := database.Watch(t.Context(), operationID); err != nil {
				t.Fatal(err)
			}
		}

		fixtures.StartOutcomeWorker(t, database, history)
		synctest.Wait()

		assertWatched(t, database, 1)
	})
}

func finishTask(operation *operations.Operation, index int) {
	operation.Tasks[index].Status = operations.TaskSucceeded
	operation.AppendEvent(operations.TaskFinished, operation.Tasks[index].ID, "", "")
}

func assertWatched(t *testing.T, database *fakes.OutboundDatabase, want int) {
	t.Helper()
	watched, err := database.Watched(t.Context())
	if err != nil || len(watched) != want {
		t.Fatalf("got watched operations %v and error %v, want %d", watched, err, want)
	}
}
