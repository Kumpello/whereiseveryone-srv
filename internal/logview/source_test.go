package logview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFileTailFilteringAndBounds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.jsonl")
	var input strings.Builder
	for i := range 5 {
		fmt.Fprintf(&input, "{\"time\":\"2026-11-11T10:00:0%dZ\",\"level\":\"error\",\"msg\":\"event %d\"}\n", i, i)
	}
	if err := os.WriteFile(path, []byte(input.String()), 0600); err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	source := TextSource{Name: "server", File: path, Warnings: &warnings}
	q := Query{Limit: 2, ScanLimit: 3, Level: "warn"}
	entries, err := source.List(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Message != "event 4" || entries[1].Message != "event 3" || warnings.Len() == 0 {
		t.Fatalf("wrong tail/limit: %+v; warnings %s", entries, warnings.String())
	}
	q.Contains = "event 0"
	entries, err = source.List(t.Context(), q)
	if err != nil || len(entries) != 0 {
		t.Fatalf("searched beyond the scan window: %+v, %v", entries, err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", maxLineBytes+1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := source.List(t.Context(), q); err == nil {
		t.Fatal("unbounded log line accepted")
	}
}

func TestFileFollowPartialLinesRotationAndCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.log")
	if err := os.WriteFile(path, []byte("2026-11-11T10:00:00Z initial\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entries := make(chan Entry, 8)
	done := make(chan error, 1)
	source := TextSource{Name: "server", File: path}
	go func() {
		done <- source.Follow(ctx, Query{Limit: 10, ScanLimit: 10}, func(e Entry) error {
			entries <- e
			return nil
		})
	}()
	waitEntry := func(want string) {
		t.Helper()
		select {
		case entry := <-entries:
			if entry.Message != want {
				t.Fatalf("message = %q, want %q", entry.Message, want)
			}
		case err := <-done:
			t.Fatalf("follow ended early: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("follow did not deliver entry")
		}
	}
	waitEntry("initial")
	appendText := func(text string) {
		t.Helper()
		//nolint:gosec // Append to a test fixture inside t.TempDir.
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString(text); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	appendText("2026-11-11T10:00:01Z par")
	appendText("tial\n")
	waitEntry("partial")
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("2026-11-11T10:00:02Z rotated\n"), 0600); err != nil {
		t.Fatal(err)
	}
	waitEntry("rotated")
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("follow did not stop")
	}
}

func TestDockerSourceIncludesStderrAndReportsFailures(t *testing.T) {
	dir := t.TempDir()
	program := "#!/bin/sh\nprintf '%s\\n' '2026-11-11T10:00:00Z normal'\nprintf '%s\\n' '2026-11-11T10:00:01Z failure' >&2\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(program), 0600); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // The private Docker test stub must be executable.
	if err := os.Chmod(filepath.Join(dir, "docker"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	source := TextSource{Name: "server", Container: "test-container"}
	entries, err := source.List(t.Context(), Query{Limit: 10, ScanLimit: 10})
	if err != nil || len(entries) != 2 || entries[0].Message != "failure" {
		t.Fatalf("lost Docker stdout/stderr: %+v, %v", entries, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\nexit 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := source.List(t.Context(), Query{Limit: 10, ScanLimit: 10}); err == nil {
		t.Fatal("Docker failure was silently ignored")
	}
}
