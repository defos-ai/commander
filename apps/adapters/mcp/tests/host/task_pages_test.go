package host_test

import (
	"testing"

	"github.com/defos-ai/commander/apps/adapters/mcp/tests/fixtures"
	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/id"
)

type taskPage struct {
	OperationID string            `json:"operation_id"`
	Tasks       []operations.Task `json:"tasks"`
	NextCursor  string            `json:"next_cursor"`
}

func TestTaskPagesIdentifyNewChildrenAfterCompactContinuation(t *testing.T) {
	a := fixtures.Host(t)
	var started fixtures.CommandReceipt
	a.Call("start_operation", fixtures.Object{"mission_name": "review", "input": fixtures.Object{}}, &started)
	root := a.Task(started.ID, "inspect", fixtures.Object{})
	ready := a.Wait(started.ID, func(op fixtures.OperationDetail) bool { return fixtures.ModelDecision(op) != nil })
	decision := fixtures.ModelDecision(ready)
	var receipt fixtures.CommandReceipt

	a.Call("resolve_continuation", fixtures.Object{
		"operation_id": started.ID, "task_id": root.ID, "version": decision.Continuation.Version,
		"actions": []fixtures.Object{
			{"action_name": "inspect", "input": fixtures.Object{"marker": "first-child"}},
			{"action_name": "inspect", "input": fixtures.Object{"marker": "second-child"}},
		},
	}, &receipt)
	var first taskPage
	a.Call("operation_tasks", fixtures.Object{"operation_id": started.ID, "cursor": root.ID, "limit": 1}, &first)

	if receipt.ID != started.ID || receipt.Progress.TotalTasks != 3 {
		t.Fatalf("continuation did not accept both children: %+v", receipt)
	}
	if first.OperationID != started.ID || len(first.Tasks) != 1 || first.Tasks[0].ID == root.ID || first.Tasks[0].ParentTaskID != root.ID || first.NextCursor != first.Tasks[0].ID {
		t.Fatalf("new child page has no authoritative operation or lost assignment order: %+v", first)
	}
	var second, empty taskPage
	a.Call("operation_tasks", fixtures.Object{"operation_id": started.ID, "cursor": first.NextCursor, "limit": 1}, &second)
	if second.OperationID != started.ID || len(second.Tasks) != 1 || second.Tasks[0].ID == first.Tasks[0].ID || second.Tasks[0].ParentTaskID != root.ID || second.NextCursor != second.Tasks[0].ID {
		t.Fatalf("second child page crossed operation or cursor boundaries: %+v", second)
	}
	a.Call("operation_tasks", fixtures.Object{"operation_id": started.ID, "cursor": second.NextCursor, "limit": 1}, &empty)
	if empty.OperationID != started.ID || empty.Tasks == nil || len(empty.Tasks) != 0 || empty.NextCursor != second.NextCursor {
		t.Fatalf("empty tail page lost its operation or cursor: %+v", empty)
	}
	var other fixtures.CommandReceipt
	a.Call("start_operation", fixtures.Object{"mission_name": "review", "input": fixtures.Object{}}, &other)
	otherTask := a.Task(other.ID, "inspect", fixtures.Object{})

	a.Fails("operation_tasks", fixtures.Object{"operation_id": id.OperationID()}, "unknown operation")
	a.Fails("operation_tasks", fixtures.Object{"operation_id": started.ID, "cursor": otherTask.ID}, "unknown task")
	a.Fails("operation_tasks", fixtures.Object{"operation_id": other.ID, "cursor": second.NextCursor}, "unknown task")
	a.Fails("operation_tasks", fixtures.Object{"operation_id": started.ID, "cursor": "invalid"}, "UUID")
	a.Call("cancel_operation", fixtures.Object{"operation_id": started.ID}, nil)
	a.Call("cancel_operation", fixtures.Object{"operation_id": other.ID}, nil)
}

func TestEmptyTaskPageIdentifiesAnOperationBeforeAnyAssignment(t *testing.T) {
	a := fixtures.Host(t)
	var started fixtures.CommandReceipt
	a.Call("start_operation", fixtures.Object{"mission_name": "review", "input": fixtures.Object{}}, &started)

	var page taskPage
	a.Call("operation_tasks", fixtures.Object{"operation_id": started.ID}, &page)

	if page.OperationID != started.ID || page.Tasks == nil || len(page.Tasks) != 0 || page.NextCursor != "" {
		t.Fatalf("new operation's empty task page lost its identity: %+v", page)
	}
	a.Call("cancel_operation", fixtures.Object{"operation_id": started.ID}, nil)
}
