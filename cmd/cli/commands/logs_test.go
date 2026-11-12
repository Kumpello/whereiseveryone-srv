package commands

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"whereiseveryone/internal/logview"
)

type logTestClock struct{ now time.Time }

func (c logTestClock) Now() time.Time { return c.now }

func TestLogCommandsWorkOfflineAndPreserveDetails(t *testing.T) {
	now := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "combined logs.jsonl")
	input := `{"time":"2026-11-11T09:58:00Z","source":"server","level":"error","id":"server-a","msg":"server failed","status":500}` + "\n" +
		`{"time":"2026-11-11T09:59:00Z","source":"app","level":"fatal","type":"fatal","id":"app-a","user_id":"0123456789abcdef01234567","message":"app failed","occurred_at":"2026-11-10T09:59:00Z","details":{"stack_trace":"one\ntwo"}}` + "\n"
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		t.Helper()
		log := logrus.New()
		log.SetOutput(io.Discard)
		command := NewCommandApp(log, logTestClock{now})
		var output bytes.Buffer
		command.SetOut(&output)
		command.SetErr(io.Discard)
		command.SetArgs(args)
		err := command.ExecuteContext(t.Context())
		return output.String(), err
	}
	output, err := run("logs", "export", "--offline", "--file", "host="+path, "--since", "2h", "--limit", "1")
	if err != nil {
		t.Fatal(err)
	}
	var entry logview.Entry
	if decodeErr := json.Unmarshal([]byte(output), &entry); decodeErr != nil || entry.ID != "app-a" {
		t.Fatalf("wrong bounded export: %s; %v", output, decodeErr)
	}
	output, err = run("logs", "list", "--offline", "--file", "host="+path, "--source", "server", "--since", "2h", "--format", "jsonl")
	if err != nil || !strings.Contains(output, "server-a") || strings.Contains(output, "app-a") {
		t.Fatalf("mixed-export source filtering failed: %s; %v", output, err)
	}
	output, err = run("logs", "show", "app-a", "--offline", "--file", "host="+path, "--source", "app", "--since", "2h")
	if err != nil || !strings.Contains(output, `"stack_trace": "one\ntwo"`) || !strings.Contains(output, "2026-11-10T09:59:00Z") {
		t.Fatalf("show lost details: %s; %v", output, err)
	}
}

func TestLogCommandRejectsInvalidOptionsBeforeConnecting(t *testing.T) {
	for _, args := range [][]string{
		{"--limit", "0"}, {"--scan-limit", "0"}, {"--since", "-1h"}, {"--since", "yesterday"},
		{"--level", "secret"}, {"--source", "unknown"}, {"--user-id", "invalid"},
		{"--format", "csv"}, {"--status", "999"}, {"--offline"}, {"--container", "server=--help"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			command := NewCommandApp(logrus.New(), logTestClock{time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)})
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs(append([]string{"logs", "list", "--config", "/missing-config"}, args...))
			err := command.ExecuteContext(t.Context())
			if err == nil || strings.Contains(err.Error(), "config") {
				t.Fatalf("invalid flags reached config/database initialization: %v", err)
			}
		})
	}
}
