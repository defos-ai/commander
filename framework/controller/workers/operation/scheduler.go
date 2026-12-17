package operation

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"time"

	actionmodel "github.com/defos-ai/commander/framework/domain/actions"
	agentmodel "github.com/defos-ai/commander/framework/domain/agents"
	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/domain/sessions"
	runtimeSessions "github.com/defos-ai/commander/framework/sessions"
)

func (r *Worker) signalScheduler() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// schedulerRecheck bounds how long queued tasks wait without any change
// signal, for example when a custom selector deferred its choice.
const schedulerRecheck = 5 * time.Second

// dispatchQueued runs a scheduling pass only when something may have changed:
// an operation update, a finished task, an inventory change or a due recheck.
// An idle controller therefore reads nothing from storage on its ticks.
func (r *Worker) dispatchQueued() {
	if r.ctx.Err() != nil {
		return
	}
	now := time.Now()
	recheck := now.Sub(r.lastSchedule) >= schedulerRecheck && r.hasQueued()
	if !r.inventoryChanged && !recheck && !r.unsettled() {
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	records, err := r.catalog.Agents(ctx)
	if err != nil {
		return
	}
	sort.Slice(records, func(i, j int) bool { return records[i].ID < records[j].ID })
	if r.ctx.Err() != nil {
		return
	}
	r.lastSchedule, r.inventoryChanged = now, false
	if recheck {
		r.unsettleQueued()
	}
	r.observeInventory(records)
	if !r.unsettled() {
		return
	}
	pass, ids := r.newSchedulingPass(records)
	for _, id := range ids {
		s := r.states[id]
		if s.settled {
			continue
		}
		settled := r.schedule(ctx, s, &pass)
		if ctx.Err() != nil {
			return
		}
		s.settled = settled
	}
}

// observeInventory unsettles every operation when the scheduling view changed.
func (r *Worker) observeInventory(records []agentmodel.Agent) {
	if view := schedulingView(records); !reflect.DeepEqual(view, r.inventory) {
		// Readiness, capacity, actions or ownership changed: reassess everything.
		r.inventory = view
		for _, s := range r.states {
			s.settled = false
		}
	}
}

// newSchedulingPass counts running tasks per agent and returns the operation
// IDs in scheduling order.
func (r *Worker) newSchedulingPass(records []agentmodel.Agent) (schedulingPass, []string) {
	pass := schedulingPass{records: records, used: map[string]int{}}
	ids := make([]string, 0, len(r.states))
	for id, s := range r.states {
		ids = append(ids, id)
		for _, task := range s.operation.Tasks {
			if task.Status == operations.TaskRunning {
				pass.used[task.AgentID]++
			}
		}
	}
	sort.Strings(ids)
	return pass, ids
}

// schedulingPass shares one inventory and session listing across a pass.
type schedulingPass struct {
	records      []agentmodel.Agent
	scopes       []sessions.Scope
	scopesLoaded bool
	used         map[string]int
}

func (r *Worker) scopes(ctx context.Context, pass *schedulingPass) ([]sessions.Scope, error) {
	if r.sessions == nil || pass.scopesLoaded {
		return pass.scopes, nil
	}
	scopes, err := r.sessions.ScopeRecords(ctx)
	if err != nil {
		return nil, err
	}
	pass.scopes, pass.scopesLoaded = scopes, true
	return scopes, nil
}

// schedule refreshes one operation's preflight and dispatches its eligible
// queued tasks. It returns false when the operation should be retried.
func (r *Worker) schedule(ctx context.Context, s *operationState, pass *schedulingPass) bool {
	if s.sessionPending {
		if err := r.reconcileSessions(ctx, s); err != nil {
			return false
		}
	}
	if active(s) != nil {
		return true
	}
	if err := r.refreshPreflight(ctx, s, pass); err != nil {
		return false
	}
	if s.operation.Preflight != nil && !s.operation.Preflight.Ready {
		return true
	}
	settled := true
	for _, task := range s.operation.Tasks {
		if task.Status != operations.TaskQueued || s.operation.BlockedByQuestion(task) {
			continue
		}
		agentID, err := r.selectTaskAgent(ctx, s, task, pass)
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			settled = false
			continue
		}
		if agentID == "" {
			continue
		}
		if !r.startSelectedTask(ctx, s, task, agentID, pass) {
			return false // Retry unsaved dispatch on the next tick.
		}
	}
	return settled
}

// selectTaskAgent selects an agent for task, logging failures unless the
// worker itself is closing.
func (r *Worker) selectTaskAgent(ctx context.Context, s *operationState, task operations.Task, pass *schedulingPass) (string, error) {
	agentID, err := r.selectAgent(ctx, s.operation, task, pass)
	if err != nil && r.ctx.Err() == nil {
		r.logger.Warn("Agent selection failed", "operation_id", s.operation.ID, "task_id", task.ID, "selector", r.selector.Name(), "error", err)
	}
	return agentID, err
}

// startSelectedTask saves the dispatch to the selected agent and starts the
// task. It returns false when the dispatch was not saved.
func (r *Worker) startSelectedTask(ctx context.Context, s *operationState, task operations.Task, agentID string, pass *schedulingPass) bool {
	next, binding, err := r.saveTaskDispatch(ctx, s.operation.ID, task.ID, agentID)
	if err := r.acceptUpdate(s, next, err); err != nil {
		return false
	}
	task = s.operation.Tasks[taskIndex(&s.operation, task.ID)]
	agentID = task.AgentID
	pass.used[agentID]++
	r.lastAgent = agentID
	call := actionmodel.ActionCall{Session: binding, ActionName: task.ActionName, Input: append([]byte(nil), task.Input...), OperationID: task.OperationID, TaskID: task.ID}
	r.workers++
	go r.runTask(task, call)
	return true
}

// saveTaskDispatch prepares the task's session binding when sessions are
// configured, or dispatches it directly in the operation store otherwise.
func (r *Worker) saveTaskDispatch(ctx context.Context, operationID, taskID, agentID string) (operations.Operation, *sessions.Binding, error) {
	if r.sessions != nil {
		prepared, err := r.sessions.Prepare(ctx, runtimeSessions.Assignment{OperationID: operationID, TaskID: taskID, Candidate: agentID, Timeout: r.taskTimeout})
		return prepared.Operation, prepared.Binding, err
	}
	startedAt := time.Now().UTC()
	next, err := r.store.DispatchTask(ctx, operationID, operations.TaskDispatch{TaskID: taskID, AgentID: agentID, StartedAt: startedAt, DeadlineAt: startedAt.Add(r.taskTimeout)})
	return next, nil, err
}

func (r *Worker) unsettled() bool {
	for _, s := range r.states {
		if !s.settled {
			return true
		}
	}
	return false
}

func (r *Worker) hasQueued() bool {
	for _, s := range r.states {
		for _, task := range s.operation.Tasks {
			if task.Status == operations.TaskQueued {
				return true
			}
		}
	}
	return false
}

// unsettleQueued retries operations whose queued tasks may now find capacity
// or a selector that previously deferred.
func (r *Worker) unsettleQueued() {
	for _, s := range r.states {
		for _, task := range s.operation.Tasks {
			if task.Status == operations.TaskQueued {
				s.settled = false
				break
			}
		}
	}
}

// schedulingView drops heartbeat timestamps, so routine heartbeats do not
// trigger a pass. Readiness, staleness, actions, work and sessions remain.
func schedulingView(records []agentmodel.Agent) []agentmodel.Agent {
	view := make([]agentmodel.Agent, len(records))
	for i, record := range records {
		record = record.Clone()
		record.ObservedAt, record.LastSeen, record.LastHeartbeat, record.LeaseExpiresAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}
		view[i] = record
	}
	return view
}

func (r *Worker) selectAgent(ctx context.Context, operation operations.Operation, task operations.Task, pass *schedulingPass) (string, error) {
	scopes, err := r.scopes(ctx, pass)
	if err != nil {
		return "", err
	}
	records := pass.records
	placement := operation.SessionPlacement(task, records, scopes)
	if placement.Reason != "" {
		return "", nil
	}
	owner := placement.OwnerAgentID
	selection := AgentSelection{PreviousAgentID: r.lastAgent}
	var eligible map[string]bool
	selection.Candidates, eligible = r.agentCandidates(task, owner, records, pass.used)
	if len(selection.Candidates) == 0 {
		return "", nil
	}
	selection.Task = task.Clone()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	agentID, err := r.selector.Select(ctx, selection)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if agentID != "" && !eligible[agentID] {
		return "", errors.New("agent selector returned an ineligible agent")
	}
	return agentID, nil
}

// agentCandidates lists ready agents with spare capacity, in inventory order,
// that match the task's owner, selector and action requirements.
func (r *Worker) agentCandidates(task operations.Task, owner string, records []agentmodel.Agent, used map[string]int) ([]AgentCandidate, map[string]bool) {
	var candidates []AgentCandidate
	eligible := make(map[string]bool)
	for _, record := range records {
		if owner != "" && record.ID != owner {
			continue
		}
		if task.Selector != nil && !task.Selector.Matches(record) {
			continue
		}
		if record.Stale || record.Status != agentmodel.AgentReady || used[record.ID] >= r.capacity {
			continue
		}
		if offersTaskAction(record, task) {
			eligible[record.ID] = true
			candidates = append(candidates, AgentCandidate{
				Agent: record.Clone(), RunningTasks: used[record.ID], Capacity: r.capacity,
			})
		}
	}
	return candidates, eligible
}

// offersTaskAction judges only the agent's first action named like the task's.
func offersTaskAction(record agentmodel.Agent, task operations.Task) bool {
	for _, action := range record.Actions {
		if action.Name == task.ActionName {
			return task.MatchesSessionMode(action.SessionMode) && operations.AssessAgentAction(record, action).Reason == ""
		}
	}
	return false
}
