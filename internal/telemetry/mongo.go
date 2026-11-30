package telemetry

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
	"whereiseveryone/pkg/id"
)

const userIDField = "user_id"

// NewMongoStore keeps diagnostics separate from user and location records.
func NewMongoStore(db *mongo.Database) *MongoStore {
	// Clients discard queued events after success, so connection defaults such
	// as w=0 must not weaken telemetry's durability requirement.
	return &MongoStore{
		events: db.Collection("telemetry_events", options.Collection().SetWriteConcern(writeconcern.Majority())),
	}
}

// EnsureIndexes applies additive migrations 1 (storage) and 2 (log browsing).
// Existing events and user documents are untouched.
func (m *MongoStore) EnsureIndexes(ctx context.Context) error {
	_, err := m.events.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: userIDField, Value: 1}, {Key: "event_id", Value: 1}},
			Options: options.Index().SetName("telemetry_user_event_v1").SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "expires_at", Value: 1}},
			Options: options.Index().SetName("telemetry_expiry_v1").SetExpireAfterSeconds(0),
		},
		{
			Keys:    bson.D{{Key: "received_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("telemetry_received_v2"),
		},
		{
			Keys:    bson.D{{Key: userIDField, Value: 1}, {Key: "received_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("telemetry_user_received_v2"),
		},
	})
	if err != nil {
		return fmt.Errorf("ensure telemetry index migrations 1 and 2: %w", err)
	}
	return nil
}

// Save preserves the original receipt/expiry when an acknowledged event is retried.
func (m *MongoStore) Save(ctx context.Context, userID id.ID, events []Event, receivedAt time.Time) error {
	if len(events) == 0 {
		return nil
	}
	receivedAt = receivedAt.UTC()
	models := make([]mongo.WriteModel, 0, len(events))
	for _, event := range events {
		event = event.Normalize()
		schemaVersion := 1
		if event.Location != nil || event.TrackingMode == ModeBackgroundStationary || event.TrackingMode == ModeBackgroundWalking {
			schemaVersion = 2
		}
		models = append(models, mongo.NewUpdateOneModel().
			SetFilter(bson.M{userIDField: userID, "event_id": event.EventID}).
			SetUpdate(bson.M{"$setOnInsert": record{
				Event: event, UserID: userID, ReceivedAt: receivedAt,
				ExpiresAt: receivedAt.Add(Retention), SchemaVersion: schemaVersion,
			}}).SetUpsert(true))
	}
	result, err := m.events.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	if err != nil && !duplicateRetries(err) {
		return fmt.Errorf("save telemetry events: %w", err)
	}
	if result == nil || !result.Acknowledged {
		return errors.New("save telemetry events: write was not acknowledged")
	}
	return nil
}

func duplicateRetries(err error) bool {
	var writeErr mongo.BulkWriteException
	if !errors.As(err, &writeErr) || writeErr.WriteConcernError != nil || len(writeErr.WriteErrors) == 0 {
		return false
	}
	for _, item := range writeErr.WriteErrors {
		if item.Code != 11000 {
			return false
		}
	}
	return true
}

// MongoStore persists diagnostics across server restarts and client retries.
type MongoStore struct {
	events *mongo.Collection
}

type record struct {
	Event         `bson:",inline"`
	UserID        id.ID     `bson:"user_id"`
	ReceivedAt    time.Time `bson:"received_at"`
	ExpiresAt     time.Time `bson:"expires_at"`
	SchemaVersion int       `bson:"schema_version"`
}
