package queries

import (
	"context"
	"errors"
	"fmt"

	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/domain/executions"
	"github.com/defos-ai/commander/framework/domain/operations"
	"github.com/defos-ai/commander/framework/id"
)

func (q Operations) ListLogs(ctx context.Context, criteria executions.LogQuery) ([]executions.Log, error) {
	if ctx == nil {
		return nil, errors.New("operation log query requires a context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !id.Valid(criteria.OperationID) {
		return nil, fmt.Errorf("%w: log operation ID must be a canonical UUID", domain.ErrInvalidInput)
	}
	if err := criteria.Validate(); err != nil {
		return nil, err
	}
	if q.Store == nil || q.Executions == nil {
		return nil, errors.New("operation log query requires operation and execution stores")
	}
	if err := q.verifyLogScope(ctx, criteria); err != nil {
		return nil, err
	}
	items, err := q.Executions.ListLogs(ctx, criteria)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if items == nil {
		items = []executions.Log{}
	}
	return items, nil
}

// verifyLogScope confirms the stored operation, and task when requested, still match the query.
func (q Operations) verifyLogScope(ctx context.Context, criteria executions.LogQuery) error {
	operation, err := q.Store.Get(ctx, criteria.OperationID)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if operation.ID != criteria.OperationID {
		return operations.ErrUnknownOperation
	}
	if criteria.TaskID != "" {
		task, err := q.Store.GetTask(ctx, criteria.OperationID, criteria.TaskID)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if task.ID != criteria.TaskID || task.OperationID != criteria.OperationID {
			return operations.ErrUnknownTask
		}
	}
	return nil
}
