package sharing

import (
	"context"
	"errors"
	"slices"
	"time"

	agentevents "github.com/defos-ai/commander/framework/comms/clients/agent/events"
	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/domain/actions"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/missions/policies"
	"github.com/defos-ai/commander/framework/domain/operations"
)

func (w *Worker) forwardSharedDecision(ctx context.Context, source sharedData) error {
	if w.operationStore == nil || source.OperationID == "" || source.QuestionID == "" {
		return nil
	}
	op, ok, err := w.decisionOperation(ctx, source.OperationID)
	if err != nil || !ok {
		return err
	}
	question, task, ok, err := answeredTaskQuestion(op, source.QuestionID)
	if err != nil || !ok {
		return err
	}
	if ok, err := w.decisionDispatchSaved(ctx, task); err != nil || !ok {
		return err
	}
	update := agentevents.SharedData{BatchID: task.BatchID, Source: agentevents.SharedDataSource{
		AgentID: task.AgentID, CommandID: task.CommandID, ActionName: task.ActionName,
		OperationID: op.ID, TaskID: task.ID,
	}, Decision: &question}
	if err := update.Validate(); err != nil {
		return err
	}
	return w.forwardDecisionToTasks(ctx, op, task, update)
}

// decisionOperation returns the saved operation when its policies can share decisions.
func (w *Worker) decisionOperation(ctx context.Context, operationID string) (operations.Operation, bool, error) {
	op, err := w.operationStore.Get(ctx, operationID)
	if errors.Is(err, operations.ErrUnknownOperation) {
		return operations.Operation{}, false, nil
	}
	if err != nil {
		return operations.Operation{}, false, err
	}
	if op.ID != operationID {
		return operations.Operation{}, false, errors.New("shared decision operation does not match its saved scope")
	}
	if op.Status.Terminal() || op.Mission.Policies == nil || len(op.Mission.Policies.Sharing) == 0 {
		return operations.Operation{}, false, nil
	}
	if err := op.Mission.Policies.Validate(); err != nil {
		return operations.Operation{}, false, err
	}
	return op, true, nil
}

// answeredTaskQuestion returns a clone of the answered question and the saved
// task that asked it.
func answeredTaskQuestion(op operations.Operation, questionID string) (operations.Question, operations.Task, bool, error) {
	index := slices.IndexFunc(op.Questions, func(question operations.Question) bool { return question.ID == questionID })
	if index < 0 {
		return operations.Question{}, operations.Task{}, false, nil
	}
	question := op.Questions[index].Clone()
	if question.Status != operations.QuestionAnswered || question.TaskID == "" {
		return operations.Question{}, operations.Task{}, false, nil
	}
	index = slices.IndexFunc(op.Tasks, func(task operations.Task) bool { return task.ID == question.TaskID })
	if index < 0 {
		return operations.Question{}, operations.Task{}, false, nil
	}
	task := op.Tasks[index]
	if task.OperationID != op.ID || question.CommandID != "" && question.CommandID != task.CommandID {
		return operations.Question{}, operations.Task{}, false, errors.New("shared decision does not match its saved task dispatch")
	}
	return question, task, true, nil
}

// decisionDispatchSaved reports false without error when the asking task has no
// saved execution.
func (w *Worker) decisionDispatchSaved(ctx context.Context, task operations.Task) (bool, error) {
	claim, err := w.executionStore.Get(ctx, task.AgentID, task.CommandID)
	if errors.Is(err, executions.ErrUnknownExecution) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := claim.Validate(); err != nil {
		return false, err
	}
	var call actions.ActionCall
	if err := domain.Decode(claim.Command.Payload, &call); err != nil {
		return false, err
	}
	if !sharedTaskMatches(task, claim.Command, call) {
		return false, errors.New("shared decision does not match its saved execution")
	}
	return true, nil
}

func (w *Worker) forwardDecisionToTasks(ctx context.Context, op operations.Operation, producer operations.Task, update agentevents.SharedData) error {
	var forwardingErr error
	for _, recipient := range op.Tasks {
		if err := ctx.Err(); err != nil {
			return errors.Join(forwardingErr, err)
		}
		if recipient.ID == producer.ID || recipient.OperationID != op.ID || recipient.Status != operations.TaskRunning ||
			recipient.DeadlineAt == nil || !time.Now().Before(*recipient.DeadlineAt) ||
			!sharesDecision(op.Mission.Policies.Sharing, producer.ActionName, recipient.ActionName) {
			continue
		}
		forwardingErr = errors.Join(forwardingErr, w.publishSharedUpdate(ctx, recipient, update.Clone()))
	}
	return forwardingErr
}

func sharesDecision(policy policies.SharingPolicy, from, to string) bool {
	return slices.ContainsFunc(policy, func(route policies.SharingRoute) bool {
		return slices.Contains(route.FromActions, from) && slices.Contains(route.ToActions, to) && slices.Contains(route.Include, policies.ShareDecisions)
	})
}
