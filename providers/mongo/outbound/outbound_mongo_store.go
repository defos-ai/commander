package outbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
	"github.com/defos-ai/commander/providers/mongo/store"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const collection = "outbound_messages"

type OutboundMongoStore struct{ database *store.MongoStore }

var _ outbound.Store = (*OutboundMongoStore)(nil)

// The message stays in the bytes that are forwarded. The other fields are for
// queries.
type messageDocument struct {
	ID        string `bson:"_id"`
	TaskID    string `bson:"task_id"`
	AgentType string `bson:"agent_type"`
	Message   []byte `bson:"message"`
	Forwarded bool   `bson:"forwarded"`
}

func NewOutboundMongoStore(ctx context.Context, database *store.MongoStore) (*OutboundMongoStore, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if database == nil {
		return nil, errors.New("outbound message database is required")
	}
	if err := database.EnsureIndexes(ctx, collection, []mongo.IndexModel{{
		Keys:    bson.D{{Key: "forwarded", Value: 1}, {Key: "agent_type", Value: 1}},
		Options: options.Index().SetName("outbound_messages_to_forward").SetPartialFilterExpression(bson.M{"forwarded": false}),
	}}); err != nil {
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
	encoded, err := message.Encode()
	if err != nil {
		return err
	}
	err = s.database.Insert(ctx, collection, messageDocument{
		ID: message.ID, TaskID: message.TaskID, AgentType: message.AgentType, Message: encoded,
	})
	if !mongo.IsDuplicateKeyError(err) {
		return err
	}
	var stored messageDocument
	if err := s.database.GetByID(ctx, collection, message.ID, &stored); err != nil {
		return err
	}
	if !bytes.Equal(stored.Message, encoded) {
		return outbound.ErrConflict
	}
	return nil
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
	if err := s.database.Find(ctx, collection, filter, &documents, options.Find().SetLimit(int64(limit))); err != nil {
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
	result, err := s.database.Update(ctx, collection, bson.M{"_id": message.ID}, bson.M{"$set": bson.M{"forwarded": true}})
	if err != nil {
		return err
	}
	if result.MatchedCount == 0 {
		return outbound.ErrUnknownMessage
	}
	return nil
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
