package logger

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestLoggerWritesOneUTCJSONRecord(t *testing.T) {
	var output bytes.Buffer
	log := NewLogger()
	log.SetOutput(&output)
	local := time.Date(2026, 11, 11, 11, 0, 0, 123456789, time.FixedZone("test", 3600))
	log.WithTime(local).WithField("component", "test").Error("first\nsecond")
	var record map[string]any
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record["time"] != "2026-11-11T10:00:00.123456789Z" || record["msg"] != "first\nsecond" ||
		record["level"] != "error" || strings.Count(output.String(), "\n") != 1 {
		t.Fatalf("unexpected JSON log: %s", output.String())
	}
}
