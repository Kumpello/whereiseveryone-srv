package telemetry

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
	"whereiseveryone/pkg/id"
)

func TestMongoTelemetryOverridesUnacknowledgedDatabase(t *testing.T) {
	store := mongoTestStore(t)
	db := store.events.Database()
	// Simulate a connection configured with w=0. Telemetry must still wait for
	// MongoDB to report failures before acknowledging an upload.
	unacknowledgedDB := db.Client().Database(db.Name(), options.Database().SetWriteConcern(writeconcern.Unacknowledged()))
	store = NewMongoStore(unacknowledgedDB)
	if err := db.RunCommand(t.Context(), bson.D{
		{Key: "collMod", Value: store.events.Name()},
		{Key: "validator", Value: bson.M{"component": bson.M{"$ne": "rejected"}}},
	}).Err(); err != nil {
		t.Fatal(err)
	}
	userID := id.NewID()
	// Keep expiry ahead of MongoDB's real TTL clock throughout this test.
	now := time.Now().UTC().Truncate(time.Millisecond)
	event := Event{EventID: "12345678-abcd-1234-1234-123456789abc", OccurredAt: now.UnixMilli(),
		Type: "error", AppVersion: "0.9", TrackingMode: ModeBackground, Component: "rejected"}
	err := store.Save(t.Context(), userID, []Event{event}, now)
	var serverErr mongo.ServerError
	if !errors.As(err, &serverErr) || !serverErr.HasErrorCode(121) {
		t.Fatalf("Save() = %v, want MongoDB document validation failure", err)
	}
	count, err := db.Collection(store.events.Name()).CountDocuments(t.Context(), bson.M{})
	if err != nil || count != 0 {
		t.Fatalf("rejected event count = %d, error = %v", count, err)
	}
	event.Component = "accepted"
	if err := store.Save(t.Context(), userID, []Event{event}, now); err != nil {
		t.Fatal(err)
	}
	var saved record
	if err := db.Collection(store.events.Name()).FindOne(t.Context(), bson.M{"user_id": userID}).Decode(&saved); err != nil {
		t.Fatal(err)
	}
	if saved.EventID != event.EventID || saved.Component != event.Component {
		t.Fatalf("acknowledged event was not saved: %+v", saved)
	}
}

func TestMongoTelemetryRejectsUnacknowledgedResult(t *testing.T) {
	store := mongoTestStore(t)
	// Bypass constructor enforcement to exercise the defensive result check.
	store.events = store.events.Clone(options.Collection().SetWriteConcern(writeconcern.Unacknowledged()))
	now := time.Now().UTC().Truncate(time.Millisecond)
	event := Event{EventID: "12345678-abcd-1234-1234-123456789abc", OccurredAt: now.UnixMilli(),
		Type: "error", AppVersion: "0.9", TrackingMode: ModeBackground, Component: "test"}
	if err := store.Save(t.Context(), id.NewID(), []Event{event}, now); err == nil {
		t.Fatal("Save acknowledged an unacknowledged write")
	}
}

func TestMongoTelemetryRetriesPreserveOwnershipAndRetention(t *testing.T) {
	store := mongoTestStore(t)
	// The schema-v1 migration must be safe to rerun on startup.
	if err := store.EnsureIndexes(t.Context()); err != nil {
		t.Fatal(err)
	}
	userID, otherUserID := id.NewID(), id.NewID()
	now := time.Now().UTC().Truncate(time.Millisecond)
	event := Event{EventID: "12345678-ABCD-1234-1234-123456789ABC", OccurredAt: now.UnixMilli(),
		Type: "error", AppVersion: "0.9", TrackingMode: "background", Component: "LocationService"}
	if err := store.Save(t.Context(), userID, []Event{event, event}, now); err != nil {
		t.Fatal(err)
	}
	retried := event.Normalize()
	retried.Message = "must not replace an acknowledged event"
	if err := NewMongoStore(store.events.Database()).Save(t.Context(), userID, []Event{retried}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(t.Context(), otherUserID, []Event{event}, now); err != nil {
		t.Fatal(err)
	}
	count, err := store.events.CountDocuments(t.Context(), bson.M{})
	if err != nil || count != 2 {
		t.Fatalf("event count = %d, error = %v; want one event per account", count, err)
	}
	var saved record
	if decodeErr := store.events.FindOne(t.Context(), bson.M{"user_id": userID}).Decode(&saved); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if saved.EventID != retried.EventID || saved.Message != "" || saved.UserID != userID ||
		!saved.ReceivedAt.Equal(now) || !saved.ExpiresAt.Equal(now.Add(Retention)) || saved.SchemaVersion != 1 {
		t.Fatalf("retry changed account, original event, or retention: %+v", saved)
	}
	cursor, err := store.events.Indexes().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var indexes []bson.M
	if decodeErr := cursor.All(t.Context(), &indexes); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	foundUnique, foundTTL := false, false
	for _, index := range indexes {
		if index["name"] == "telemetry_user_event_v1" {
			foundUnique = index["unique"] == true
		}
		if index["name"] == "telemetry_expiry_v1" {
			foundTTL = index["expireAfterSeconds"] == int32(0) || index["expireAfterSeconds"] == int64(0)
		}
	}
	if !foundUnique || !foundTTL {
		t.Fatalf("schema-v1 indexes missing: %+v", indexes)
	}
}

func TestMongoTelemetryLocationRecordsPreserveLegacyEvents(t *testing.T) {
	store := mongoTestStore(t)
	account := id.NewID()
	now := time.Now().UTC().Truncate(time.Millisecond)
	legacy := Event{EventID: "12345678-abcd-1234-1234-123456789abc", OccurredAt: now.UnixMilli(),
		Type: "error", AppVersion: "0.9", TrackingMode: ModeBackground, Component: "LocationService"}
	if err := store.Save(t.Context(), account, []Event{legacy}, now); err != nil {
		t.Fatal(err)
	}

	location := Event{EventID: "12345678-abcd-1234-1234-123456789def", OccurredAt: now.UnixMilli(),
		Type: "location", AppVersion: "1.0", TrackingMode: ModeBackgroundStationary, Component: "LocationService",
		Location: newLocationWindow()}
	retry := legacy
	retry.Message = "must not replace the original"
	if err := store.Save(t.Context(), account, []Event{retry, location}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	var oldRecord, newRecord record
	if err := store.events.FindOne(t.Context(), bson.M{"event_id": legacy.EventID}).Decode(&oldRecord); err != nil {
		t.Fatal(err)
	}
	if oldRecord.SchemaVersion != 1 || oldRecord.Message != "" || oldRecord.Location != nil || !oldRecord.ReceivedAt.Equal(now) {
		t.Fatalf("legacy event changed: %+v", oldRecord)
	}
	if err := store.events.FindOne(t.Context(), bson.M{"event_id": location.EventID}).Decode(&newRecord); err != nil {
		t.Fatal(err)
	}
	if newRecord.SchemaVersion != 2 || newRecord.Type != "location" || newRecord.TrackingMode != ModeBackgroundStationary ||
		newRecord.Location == nil || newRecord.Location.DurationMS != location.Location.DurationMS ||
		newRecord.Location.Acquisitions == nil || *newRecord.Location.Acquisitions != 0 {
		t.Fatalf("location event lost its version or payload: %+v", newRecord)
	}
}

func TestMongoTelemetryConcurrentRetries(t *testing.T) {
	store := mongoTestStore(t)
	userID := id.NewID()
	event := Event{EventID: "12345678-abcd-1234-1234-123456789abc", OccurredAt: 1,
		Type: "error", AppVersion: "0.9", TrackingMode: "unknown", Component: "test"}
	results := make(chan error, 4)
	var workers sync.WaitGroup
	for range 4 {
		workers.Go(func() {
			results <- store.Save(t.Context(), userID, []Event{event}, time.Now())
		})
	}
	workers.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	count, err := store.events.CountDocuments(t.Context(), bson.M{"user_id": userID})
	if err != nil || count != 1 {
		t.Fatalf("concurrent retries created %d records: %v", count, err)
	}
}

func mongoTestStore(t *testing.T) *MongoStore {
	t.Helper()
	uri := os.Getenv("MONGO_TEST_URI")
	if uri == "" {
		t.Skip("set MONGO_TEST_URI to run telemetry persistence regression tests")
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("telemetry_regression_" + id.NewID().Hex())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := db.Drop(ctx); err != nil {
			t.Error(err)
		}
		if err := client.Disconnect(ctx); err != nil {
			t.Error(err)
		}
	})
	store := NewMongoStore(db)
	if err := store.EnsureIndexes(t.Context()); err != nil {
		t.Fatal(err)
	}
	return store
}
