package logview

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLnavReadsCombinedTimelineAndSeverity(t *testing.T) {
	program := os.Getenv("LNAV_TEST_BIN")
	if program == "" {
		var err error
		program, err = exec.LookPath("lnav")
		if err != nil {
			t.Skip("install lnav or set LNAV_TEST_BIN to validate the real viewer")
		}
	}
	dir := t.TempDir()
	formats := filepath.Join(dir, "formats", "installed")
	if err := os.MkdirAll(formats, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(formats, "whereiseveryone.json"), lnavFormat, 0600); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // Explicit optional integration-test executable, fixed arguments, no shell.
	cmd := exec.CommandContext(t.Context(), program, "-n", "-I", dir,
		"-c", ";SELECT source, log_level, count(*) AS events FROM whereiseveryone GROUP BY source, log_level",
		"-c", ":write-csv-to -", "testdata/example.jsonl")
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+dir, "TZ=UTC")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("lnav integration failed: %v\n%s", err, output)
	}
	for _, row := range []string{"app,error,1", "app,info,1", "server,error,1"} {
		if !strings.Contains(string(output), row) {
			t.Fatalf("lnav lost records or severity %q: %s", row, output)
		}
	}
}

func TestViewerUsesPrivateFilesAndCleansUp(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "lnav")
	capture := filepath.Join(dir, "snapshot-path")
	script := "#!/bin/sh\n[ -r \"$2/formats/installed/whereiseveryone.json\" ] || exit 3\n" +
		"[ -r \"$3\" ] || exit 4\nprintf '%s' \"$3\" > \"$LOGVIEW_TEST_CAPTURE\"\n"
	if err := os.WriteFile(program, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // The private lnav test stub must be executable.
	if err := os.Chmod(program, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("LOGVIEW_TEST_CAPTURE", capture)
	var output bytes.Buffer
	entry := Entry{Time: time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC), Source: "server", Level: "info", Message: "test"}
	if err := View(t.Context(), []Entry{entry}, strings.NewReader(""), &output, &output); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // Read a capture file created by our private test stub.
	path, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // The path was produced by our fixed stub, not external input.
	if _, statErr := os.Stat(filepath.Dir(string(path))); !os.IsNotExist(statErr) {
		t.Fatalf("viewer left diagnostic files behind: %v", statErr)
	}
}
