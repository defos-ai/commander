package outbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	"github.com/defos-ai/commander/providers/mongo/store"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	messages   = "outbound_messages"
	tasks      = "outbound_tasks"
	operations = "outbound_operations"
)

type OutboundMongoStore struct{ database *store.MongoStore }

var _ outbound.Store = (*OutboundMongoStore)(nil)

// The message stays in the bytes that are forwarded. The other fields are for
// queries. MarkForwarded adds forwarded_at, which nothing reads yet: with saved_at
// it lets old messages be removed later.
type messageDocument struct {
	ID        string    `bson:"_id"`
	TaskID    string    `bson:"task_id"`
	AgentType string    `bson:"agent_type"`
	Message   []byte    `bson:"message"`
	Forwarded bool      `bson:"forwarded"`
	SavedAt   time.Time `bson:"saved_at"`
}

// taskDocument is what every change for a task writes, so that a message is
// either counted in the task's outcome or refused.
type taskDocument struct {
	Accepted int      `bson:"accepted"`
	Outcomes []string `bson:"outcomes"`
}

func NewOutboundMongoStore(ctx context.Context, database *store.MongoStore) (*OutboundMongoStore, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if database == nil {
		return nil, errors.New("outbound message database is required")
	}
	if err := database.EnsureIndexes(ctx, messages, []mongo.IndexModel{{
		Keys:    bson.D{{Key: "forwarded", Value: 1}, {Key: "agent_type", Value: 1}},
		Options: options.Index().SetName("outbound_messages_to_forward").SetPartialFilterExpression(bson.M{"forwarded": false}),
	}}); err != nil {
		return nil, err
	}
	// Establish the other collection that transactions write to.
	if err := database.EnsureIndexes(ctx, tasks, []mongo.IndexModel{{Keys: bson.D{{Key: "_id", Value: 1}}}}); err != nil {
		return nil, err
	}
	return &OutboundMongoStore{database: database}, nil
}

func (s *OutboundMongoStore) Append(ctx context.Context, message outbound.Message) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if err := message.Validate(); err != nil {
		return err
	}
	document, err := encode(message)
	if err != nil {
		return err
	}
	return s.database.WithTransaction(ctx, func(tx context.Context) error {
		var stored messageDocument
		if err := s.database.GetByID(tx, messages, message.ID, &stored); err == nil {
			if !bytes.Equal(stored.Message, document.Message) {
				return outbound.ErrConflict
			}
			return nil
		} else if !errors.Is(err, mongo.ErrNoDocuments) {
			return err
		}
		task, err := s.task(tx, message.TaskID)
		if err != nil {
			return err
		}
		if len(task.Outcomes) != 0 {
			return outbound.ErrTaskEnded
		}
		if err := s.database.Insert(tx, messages, document); err != nil {
			return err
		}
		_, err = s.database.Upsert(tx, tasks, bson.M{"_id": message.TaskID}, bson.M{"$inc": bson.M{"accepted": 1}})
		return err
	})
}

func (s *OutboundMongoStore) Finish(ctx context.Context, outcome outbound.TaskOutcome) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if err := outcome.Validate(); err != nil {
		return err
	}
	return s.database.WithTransaction(ctx, func(tx context.Context) error {
		task, err := s.task(tx, outcome.TaskID)
		if err != nil || slices.Contains(task.Outcomes, string(outcome.Status)) {
			return err
		}
		message, err := outcome.Message(task.Accepted)
		if err != nil {
			return err
		}
		document, err := encode(message)
		if err != nil {
			return err
		}
		if err := s.database.Insert(tx, messages, document); err != nil {
			return err
		}
		_, err = s.database.Upsert(tx, tasks, bson.M{"_id": outcome.TaskID}, bson.M{"$push": bson.M{"outcomes": string(outcome.Status)}})
		return err
	})
}

// task is empty for a task that nothing is saved about.
func (s *OutboundMongoStore) task(ctx context.Context, taskID string) (taskDocument, error) {
	var task taskDocument
	err := s.database.GetByID(ctx, tasks, taskID, &task)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return taskDocument{}, nil
	}
	return task, err
}

func (s *OutboundMongoStore) Pending(ctx context.Context, exceptAgentTypes []string, limit int) ([]outbound.Message, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if err := domain.ValidatePageLimit(limit); err != nil {
		return nil, err
	}
	filter := bson.M{"forwarded": false}
	if len(exceptAgentTypes) != 0 {
		filter["agent_type"] = bson.M{"$nin": exceptAgentTypes}
	}
	var documents []messageDocument
	if err := s.database.Find(ctx, messages, filter, &documents, options.Find().SetLimit(int64(limit))); err != nil {
		return nil, err
	}
	page := make([]outbound.Message, 0, len(documents))
	for _, document := range documents {
		message, err := document.decode()
		if err != nil {
			return nil, err
		}
		page = append(page, message)
	}
	return page, nil
}

func (s *OutboundMongoStore) MarkForwarded(ctx context.Context, message outbound.Message) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if !id.Valid(message.ID) {
		return errors.New("forwarded outbound message requires a message UUID")
	}
	// A pipeline can keep the time of the first call.
	result, err := s.database.Update(ctx, messages, bson.M{"_id": message.ID}, mongo.Pipeline{{{Key: "$set", Value: bson.M{
		"forwarded": true, "forwarded_at": bson.M{"$ifNull": bson.A{"$forwarded_at", time.Now().UTC()}},
	}}}})
	if err != nil {
		return err
	}
	if result.MatchedCount == 0 {
		return outbound.ErrUnknownMessage
	}
	return nil
}

func (s *OutboundMongoStore) Watch(ctx context.Context, operationID string) error {
	if err := checkOperation(ctx, operationID); err != nil {
		return err
	}
	_, err := s.database.Upsert(ctx, operations, bson.M{"_id": operationID}, bson.M{"$setOnInsert": bson.M{"_id": operationID}})
	return err
}

func (s *OutboundMongoStore) Unwatch(ctx context.Context, operationID string) error {
	if err := checkOperation(ctx, operationID); err != nil {
		return err
	}
	_, err := s.database.Delete(ctx, operations, bson.M{"_id": operationID})
	return err
}

func (s *OutboundMongoStore) Watched(ctx context.Context) ([]string, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	var documents []struct {
		ID string `bson:"_id"`
	}
	if err := s.database.Find(ctx, operations, bson.M{}, &documents); err != nil {
		return nil, err
	}
	watched := make([]string, 0, len(documents))
	for _, document := range documents {
		watched = append(watched, document.ID)
	}
	return watched, nil
}

func encode(message outbound.Message) (messageDocument, error) {
	encoded, err := message.Encode()
	return messageDocument{ID: message.ID, TaskID: message.TaskID, AgentType: message.AgentType, Message: encoded, SavedAt: time.Now().UTC()}, err
}

func (document messageDocument) decode() (outbound.Message, error) {
	var message outbound.Message
	if err := json.Unmarshal(document.Message, &message); err != nil {
		return outbound.Message{}, fmt.Errorf("stored outbound message: %w", err)
	}
	if message.ID != document.ID || message.TaskID != document.TaskID || message.AgentType != document.AgentType {
		return outbound.Message{}, errors.New("stored outbound message does not match its record")
	}
	if err := message.Validate(); err != nil {
		return outbound.Message{}, fmt.Errorf("invalid stored outbound message: %w", err)
	}
	return message, nil
}

func checkContext(ctx context.Context) error {
	if ctx == nil {
		return errors.New("outbound message database requires a context")
	}
	return ctx.Err()
}

func checkOperation(ctx context.Context, operationID string) error {
	if !id.Valid(operationID) {
		return errors.New("watched operation requires an operation UUID")
	}
	return checkContext(ctx)
}
