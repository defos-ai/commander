package executions

import (
	"context"
	"errors"

	"github.com/defos-ai/commander/framework/domain/executions"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func (s *ExecutionMongoStore) ListLogs(ctx context.Context, query executions.LogQuery) ([]executions.Log, error) {
	if err := checkLogContext(ctx); err != nil {
		return nil, err
	}
	if err := query.Validate(); err != nil {
		return nil, err
	}
	var logs []executions.Log
	err := s.database.WithTransaction(ctx, func(tx context.Context) error {
		// The callback may retry; each attempt replaces the previous page.
		page, err := s.readLogPage(tx, query)
		logs = page
		return err
	})
	if err != nil {
		return nil, err
	}
	return logs, nil
}

// readLogPage returns a nonnil page bounded by the current ingestion head.
func (s *ExecutionMongoStore) readLogPage(tx context.Context, query executions.LogQuery) ([]executions.Log, error) {
	logs := []executions.Log{}
	head, err := s.readLogHead(tx)
	if err != nil {
		return logs, err
	}
	anchorPosition, err := s.readLogAnchor(tx, query, head)
	if err != nil {
		return logs, err
	}
	if head == 0 {
		return logs, nil
	}
	var documents []logDocument
	if err := s.database.Find(tx, logCollection, logFilter(query, head, anchorPosition), &documents,
		options.Find().SetSort(bson.D{{Key: "position", Value: logDirection(query)}}).SetLimit(int64(query.Limit)).
			SetCollation(&options.Collation{Locale: "simple"})); err != nil {
		return logs, err
	}
	return appendLogPage(logs, documents, query, head, anchorPosition)
}

// readLogAnchor returns the position of query.AfterLogID, or zero without one.
// The anchor must be visible at head and match the query filters.
func (s *ExecutionMongoStore) readLogAnchor(tx context.Context, query executions.LogQuery, head int64) (int64, error) {
	if query.AfterLogID == "" {
		return 0, nil
	}
	var anchor logDocument
	if err := s.database.GetByID(tx, logCollection, query.AfterLogID, &anchor); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return 0, executions.ErrUnknownLog
		}
		return 0, err
	}
	log, err := anchor.decode()
	if err != nil {
		return 0, err
	}
	if anchor.Position > head || !query.Matches(log) {
		return 0, executions.ErrUnknownLog
	}
	return anchor.Position, nil
}

func logFilter(query executions.LogQuery, head, anchorPosition int64) bson.M {
	position := bson.M{"$gt": int64(0), "$lte": head}
	if query.AfterLogID != "" {
		if query.Order == executions.LogOrderDescending {
			position["$lt"] = anchorPosition
		} else {
			position["$gt"] = anchorPosition
		}
	}
	filter := bson.M{"position": position}
	for _, field := range []struct{ name, value string }{
		{"operation_id", query.OperationID}, {"task_id", query.TaskID}, {"agent_id", query.AgentID}, {"action_name", query.ActionName},
	} {
		if field.value != "" {
			filter[field.name] = field.value
		}
	}
	return filter
}

func logDirection(query executions.LogQuery) int {
	if query.Order == executions.LogOrderDescending {
		return -1
	}
	return 1
}

// appendLogPage rejects stored documents that break the requested order,
// exceed head, or do not match the query filters.
func appendLogPage(logs []executions.Log, documents []logDocument, query executions.LogQuery, head, anchorPosition int64) ([]executions.Log, error) {
	descending := query.Order == executions.LogOrderDescending
	last := anchorPosition
	for _, document := range documents {
		log, err := document.decode()
		if err != nil {
			return logs, err
		}
		outOfOrder := document.Position <= last
		if descending {
			outOfOrder = last != 0 && document.Position >= last
		}
		if outOfOrder || document.Position > head || !query.Matches(log) {
			return logs, errors.New("stored execution log does not match its query position or filters")
		}
		logs = append(logs, log)
		last = document.Position
	}
	return logs, nil
}
