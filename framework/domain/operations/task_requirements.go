package operations

import (
	"strings"
	"time"

	"github.com/defos-ai/commander/framework/domain/actions"
	"github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/id"
)

// AssessTaskRequirements projects a live wait for this exact saved execution.
// It does not change task state or extend the execution deadline. Callers must
// suppress this projection when the parent operation is terminal.
func AssessTaskRequirements(task Task, record agents.Agent, now time.Time) []actions.Requirement {
	if !runningBefore(task, now) || !reportsWork(task, record) {
		return nil
	}
	record = record.Snapshot(now)
	work := record.Work
	if record.Stale || record.Status != agents.AgentWorking && record.Status != agents.AgentStopRequested || work == nil ||
		work.OperationID != task.OperationID || work.TaskID != task.ID ||
		work.CommandID != task.CommandID || work.ActionName != task.ActionName {
		return nil
	}
	return secretRequirements(work.MissingRequirements)
}

// runningBefore reports whether task is a well-formed execution whose deadline is after now.
func runningBefore(task Task, now time.Time) bool {
	return task.Status == TaskRunning && task.DeadlineAt != nil && now.Before(*task.DeadlineAt) &&
		id.Valid(task.OperationID) && id.Valid(task.ID) && id.Valid(task.CommandID) &&
		id.ValidAgent(task.AgentID) && strings.TrimSpace(task.ActionName) != ""
}

// reportsWork reports whether record is the live, well-formed agent assigned to task.
func reportsWork(task Task, record agents.Agent) bool {
	if !id.ValidType(string(record.Type)) {
		return false
	}
	runtimeType, validID := id.RuntimeType(record.ID, id.Agent)
	return validID && runtimeType == strings.TrimSuffix(string(record.Type), "-agent") && !record.Stale && record.ID == task.AgentID
}

// secretRequirements keeps the first valid secret requirement of each name.
func secretRequirements(requirements []actions.Requirement) []actions.Requirement {
	var missing []actions.Requirement
	seen := make(map[string]bool)
	for _, requirement := range requirements {
		if requirement.Kind == actions.SecretRequirement && requirement.Validate() == nil && !seen[requirement.Name] {
			seen[requirement.Name] = true
			missing = append(missing, requirement)
		}
	}
	return missing
}
