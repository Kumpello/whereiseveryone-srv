package logview

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"whereiseveryone/internal/telemetry"
	"whereiseveryone/pkg/id"
)

func TestMongoBrowsingUpgradesV1WithoutChangingEvents(t *testing.T) {
	db := logTestDatabase(t)
	coll := db.Collection("telemetry_events")
	// Reproduce the previously deployed schema, including both v1 indexes.
	if _, err := coll.Indexes().CreateMany(t.Context(), []mongo.IndexModel{
		{Keys: bson.D{{Key: "user_id", Value: 1}, {Key: "event_id", Value: 1}}, Options: options.Index().SetName("telemetry_user_event_v1").SetUnique(true)},
		{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetName("telemetry_expiry_v1").SetExpireAfterSeconds(0)},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	account, other := id.NewID(), id.NewID()
	for i, tc := range []struct {
		owner id.ID
		kind  string
		at    time.Time
	}{
		{account, "error", now}, {account, "battery", now.Add(-time.Second)},
		{other, "fatal", now.Add(-2 * time.Second)}, {account, "error", now.Add(-2 * time.Hour)},
	} {
		record := bson.M{"event_id": fmt.Sprintf("00000000-0000-4000-8000-%012d", i),
			"user_id": tc.owner, "type": tc.kind, "app_version": "0.9", "component": "LocationService",
			"tracking_mode": "background", "message": "operation failed [retry]", "error_type": "java.io.IOException",
			"occurred_at": int64(1), "received_at": tc.at, "expires_at": now.Add(telemetry.Retention),
			"schema_version": 1, "legacy_extra": "must survive"}
		if tc.kind == "battery" {
			delete(record, "error_type")
			record["battery"] = bson.M{"duration_ms": 60000, "start_level_percent": 50,
				"end_level_percent": 49, "charging": false}
		}
		if _, err := coll.InsertOne(t.Context(), record); err != nil {
			t.Fatal(err)
		}
	}
	readAll := func() []bson.M {
		t.Helper()
		cursor, err := coll.Find(t.Context(), bson.M{}, options.Find().SetSort(bson.D{{Key: "event_id", Value: 1}}))
		if err != nil {
			t.Fatal(err)
		}
		var records []bson.M
		if err := cursor.All(t.Context(), &records); err != nil {
			t.Fatal(err)
		}
		return records
	}
	before := readAll()
	store := telemetry.NewMongoStore(db)
	for range 2 {
		if err := store.EnsureIndexes(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if after := readAll(); !reflect.DeepEqual(before, after) {
		t.Fatal("additive migration changed existing records")
	}
	indexes, err := coll.Indexes().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var definitions []bson.M
	if decodeErr := indexes.All(t.Context(), &definitions); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if len(definitions) != 5 {
		t.Fatalf("v1/v2 indexes missing: %+v", definitions)
	}
	for _, name := range []string{"telemetry_received_v2", "telemetry_user_received_v2"} {
		found := false
		for _, definition := range definitions {
			found = found || definition["name"] == name
		}
		if !found {
			t.Fatalf("missing query index %s", name)
		}
	}
	source := NewMongoSource(db)
	q := Query{Since: now.Add(-time.Hour), Until: now, Limit: 2, Level: "warn"}
	entries, err := source.List(t.Context(), q)
	if err != nil || len(entries) != 2 || entries[0].Type != "error" || entries[1].Type != "fatal" {
		t.Fatalf("ordering/severity/limit failed: %+v; %v", entries, err)
	}
	q.UserID, q.Contains = account.Hex(), "[retry]"
	entries, err = source.List(t.Context(), q)
	if err != nil || len(entries) != 1 || entries[0].UserID != account.Hex() ||
		!entries[0].Time.Equal(now) || entries[0].OccurredAt == nil || entries[0].OccurredAt.UnixMilli() != 1 {
		t.Fatalf("ownership, literal search, or late upload excluded: %+v; %v", entries, err)
	}
}

func TestMongoFollowIncludesLateArrivalsAndDeduplicatesRetries(t *testing.T) {
	db := logTestDatabase(t)
	store := telemetry.NewMongoStore(db)
	if err := store.EnsureIndexes(t.Context()); err != nil {
		t.Fatal(err)
	}
	account, now := id.NewID(), time.Now().UTC().Truncate(time.Millisecond)
	event := telemetry.Event{EventID: "00000000-0000-4000-8000-000000000001", OccurredAt: 1,
		Type: "error", AppVersion: "0.9", TrackingMode: telemetry.ModeBackground, Component: "test"}
	if err := store.Save(t.Context(), account, []telemetry.Event{event}, now); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entries := make(chan Entry, 8)
	done := make(chan error, 1)
	go func() {
		done <- NewMongoSource(db).Follow(ctx, Query{Since: now.Add(-time.Hour), Limit: 10}, func(e Entry) error {
			entries <- e
			return nil
		})
	}()
	waitID := func(want string) {
		t.Helper()
		select {
		case entry := <-entries:
			if entry.ID != want {
				t.Fatalf("event = %s, want %s", entry.ID, want)
			}
		case err := <-done:
			t.Fatalf("follow ended: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("missing followed event")
		}
	}
	waitID(event.EventID) // Receiving the snapshot proves the watch is already open.
	event.EventID = "00000000-0000-4000-8000-000000000002"
	for range 2 {
		if err := store.Save(t.Context(), account, []telemetry.Event{event}, now.Add(-2*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	waitID(event.EventID)
	event.EventID = "00000000-0000-4000-8000-000000000003"
	if err := store.Save(t.Context(), account, []telemetry.Event{event}, now); err != nil {
		t.Fatal(err)
	}
	waitID(event.EventID) // A retry must not appear before this fresh event.
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Mongo follow did not cancel")
	}
}

func logTestDatabase(t *testing.T) *mongo.Database {
	t.Helper()
	uri := os.Getenv("MONGO_TEST_URI")
	if uri == "" {
		t.Skip("set MONGO_TEST_URI for log browsing/migration regression tests")
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("logview_regression_" + id.NewID().Hex())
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
	return db
}
