package logview

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"whereiseveryone/internal/telemetry"
	"whereiseveryone/pkg/id"
)

// MongoSource reads diagnostics without creating indexes or changing documents.
type MongoSource struct{ collection *mongo.Collection }

// NewMongoSource requires only read access to telemetry_events for snapshots.
// Following additionally needs MongoDB change-stream privileges.
func NewMongoSource(db *mongo.Database) *MongoSource {
	return &MongoSource{collection: db.Collection("telemetry_events")}
}

// List retrieves the newest matching events using the schema-v2 receipt indexes.
func (s *MongoSource) List(ctx context.Context, q Query) ([]Entry, error) {
	filter, err := telemetryFilter(q)
	if err != nil {
		return nil, err
	}
	cursor, err := s.collection.Find(ctx, filter, options.Find().
		SetSort(bson.D{{Key: "received_at", Value: -1}, {Key: "_id", Value: -1}}).SetLimit(int64(q.Limit)))
	if err != nil {
		return nil, fmt.Errorf("query app diagnostics: %w", err)
	}
	var records []diagnostic
	if err := cursor.All(ctx, &records); err != nil {
		return nil, fmt.Errorf("read app diagnostics: %w", err)
	}
	entries := make([]Entry, 0, len(records))
	for _, record := range records {
		entries = append(entries, record.entry())
	}
	return entries, nil
}

// Follow opens a change stream before the snapshot, preventing a snapshot/watch
// gap. Only inserted events are emitted; UUID retries do not create extra rows.
func (s *MongoSource) Follow(ctx context.Context, q Query, emit func(Entry) error) (result error) {
	stream, err := s.collection.Watch(ctx, mongo.Pipeline{
		bson.D{{Key: "$match", Value: bson.M{"operationType": "insert"}}},
	}, options.ChangeStream().SetMaxAwaitTime(time.Second))
	if err != nil {
		return fmt.Errorf("watch app diagnostics (requires replica set and change-stream access): %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if closeErr := stream.Close(closeCtx); closeErr != nil {
			result = errors.Join(result, fmt.Errorf("close app diagnostic stream: %w", closeErr))
		}
	}()
	entries, err := s.List(ctx, q)
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		seen[entry.Key()] = true
		if err := emit(entry); err != nil {
			return err
		}
	}
	for stream.Next(ctx) {
		var change struct {
			Document diagnostic `bson:"fullDocument"` //nolint:tagliatelle // MongoDB change-stream protocol.
		}
		if err := stream.Decode(&change); err != nil {
			return fmt.Errorf("decode app diagnostic change: %w", err)
		}
		entry := change.Document.entry()
		if seen[entry.Key()] {
			delete(seen, entry.Key())
			continue
		}
		if q.Matches(entry) {
			if err := emit(entry); err != nil {
				return err
			}
		}
	}
	if ctx.Err() != nil {
		return fmt.Errorf("follow app diagnostics: %w", ctx.Err())
	}
	if err := stream.Err(); err != nil {
		return fmt.Errorf("follow app diagnostics: %w", err)
	}
	return errors.New("app diagnostic change stream closed")
}

func telemetryFilter(q Query) (bson.M, error) {
	rangeFilter := bson.M{"$gte": q.Since}
	if !q.Until.IsZero() {
		rangeFilter["$lte"] = q.Until
	}
	filter := bson.M{"received_at": rangeFilter}
	if q.UserID != "" {
		userID, err := id.FromString(q.UserID)
		if err != nil {
			return nil, fmt.Errorf("invalid account ID: %w", err)
		}
		filter["user_id"] = userID
	}
	for key, value := range map[string]string{
		"component": q.Component, "app_version": q.AppVersion, "tracking_mode": q.TrackingMode,
		"event_id": q.EventID, "correlation_id": q.RequestID,
	} {
		if value != "" {
			filter[key] = value
		}
	}
	types := make([]string, 0, 4)
	for _, candidate := range []struct{ kind, level string }{
		{"battery", levelInfo}, {"location", levelInfo}, {levelError, levelError}, {levelFatal, levelFatal},
	} {
		entry := Entry{Time: q.Since, Source: "app", Level: candidate.level, Type: candidate.kind,
			Component: q.Component, UserID: q.UserID, AppVersion: q.AppVersion,
			TrackingMode: q.TrackingMode, ID: q.EventID, CorrelationID: q.RequestID}
		metadata := q
		metadata.Contains = ""
		if metadata.Matches(entry) {
			types = append(types, candidate.kind)
		}
	}
	filter["type"] = bson.M{"$in": types}
	if q.Contains != "" {
		pattern := bson.Regex{Pattern: regexp.QuoteMeta(q.Contains), Options: "i"}
		filter["$or"] = bson.A{bson.M{"message": pattern}, bson.M{"error_type": pattern}, bson.M{"stack_trace": pattern}}
	}
	return filter, nil
}

type diagnostic struct {
	telemetry.Event `bson:",inline"`
	UserID          id.ID     `bson:"user_id"`
	ReceivedAt      time.Time `bson:"received_at"`
}

func (d diagnostic) entry() Entry {
	level := levelInfo
	if d.Type == levelError || d.Type == levelFatal {
		level = d.Type
	}
	occurred := time.UnixMilli(d.OccurredAt).UTC()
	message := d.Message
	if message == "" {
		message = d.Type + " event"
	}
	return Entry{Time: d.ReceivedAt.UTC(), OccurredAt: &occurred, Source: "app", Origin: "telemetry_events", Level: level,
		Type: d.Type, ID: d.EventID, UserID: d.UserID.Hex(), AppVersion: d.AppVersion,
		Component: d.Component, TrackingMode: string(d.TrackingMode), Message: message, Details: details(d.Event)}
}
