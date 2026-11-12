package logview

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseLogFormats(t *testing.T) {
	now := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, line, source, level, component, message string
		inferred                                      bool
	}{
		{"server JSON", `{"time":"2026-11-11T10:00:00Z","level":"warning","component":"http","msg":"rejected"}`, "server", "warn", "http", "rejected", false},
		{"legacy Logrus", `time="2026-11-11T10:00:00Z" level=error msg="upload failed" component=http`, "server", "error", "http", "upload failed", false},
		{"Caddy", `{"ts":1794391200,"level":"error","logger":"http.log.error","msg":"upstream unavailable"}`, "proxy", "error", "http.log.error", "upstream unavailable", false},
		{"MongoDB", `{"t":{"$date":"2026-11-11T10:00:00Z"},"s":"W","c":"NETWORK","msg":"connection closed"}`, "database", "warn", "NETWORK", "connection closed", false},
		{"Docker text", `2026-11-11T10:00:00Z startup completed`, "server", "info", "", "startup completed", false},
		{"unstructured", "old unstructured line", "host", "info", "", "old unstructured line", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := Parse(tc.line, tc.source, now)
			if entry.Source != tc.source || entry.Level != tc.level || entry.Component != tc.component ||
				entry.Message != tc.message || entry.InferredTime != tc.inferred || !entry.Time.Equal(now) || entry.ID == "" {
				t.Fatalf("unexpected normalized log: %+v", entry)
			}
		})
	}
}

func TestExportRoundTripAndSafeTable(t *testing.T) {
	now := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	occurred := now.Add(-time.Hour)
	entry := Entry{Time: now, Source: "app", Level: "fatal", Type: "fatal", ID: "event-a",
		Message: "failure\n\x1b[2J", UserID: "account", OccurredAt: &occurred,
		Details: map[string]any{"stack_trace": "one\ntwo", "large_integer": json.Number("9007199254740993"),
			"battery": map[string]any{"charging": false}}}
	var output bytes.Buffer
	if err := WriteEntries(&output, []Entry{entry}, "jsonl"); err != nil {
		t.Fatal(err)
	}
	parsed := Parse(output.String(), "host", now.Add(time.Hour))
	if parsed.ID != entry.ID || parsed.Source != "app" || parsed.UserID != entry.UserID ||
		parsed.OccurredAt == nil || !parsed.OccurredAt.Equal(occurred) || !parsed.Time.Equal(now) ||
		parsed.Details["stack_trace"] != "one\ntwo" || parsed.Details["large_integer"] != json.Number("9007199254740993") {
		t.Fatalf("lossy export: %+v", parsed)
	}
	output.Reset()
	if err := WriteEntries(&output, []Entry{entry}, "table"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "\x1b") || strings.Count(output.String(), "\n") != 2 {
		t.Fatalf("terminal controls or extra rows in table: %q", output.String())
	}
	if !json.Valid(lnavFormat) {
		t.Fatal("invalid embedded lnav configuration")
	}
}

func TestQueryUsesReceiptTimeAndMinimumSeverity(t *testing.T) {
	now := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	occurred := now.Add(-24 * time.Hour)
	entry := Entry{Time: now, OccurredAt: &occurred, Source: "app", Level: "fatal", Type: "fatal",
		Message: "operation failed", Details: map[string]any{"error_type": "java.io.IOException"}}
	query := Query{Since: now.Add(-time.Hour), Until: now, Level: "warn", Contains: "IOEXCEPTION"}
	if !query.Matches(entry) {
		t.Fatal("late upload or higher severity excluded")
	}
	query.Sources = []string{"server"}
	if query.Matches(entry) {
		t.Fatal("source filter ignored")
	}
	query.Sources, query.Contains, query.Level = nil, "", "error"
	entry.Level = "warn"
	if query.Matches(entry) {
		t.Fatal("lower severity included")
	}
}
