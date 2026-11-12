package logview

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"text/tabwriter"
	"unicode"
)

//go:embed lnav.json
var lnavFormat []byte

// WriteArrival writes one live entry without repeating a table header.
func WriteArrival(out io.Writer, entry Entry, format string) error {
	if format != "table" {
		return WriteEntries(out, []Entry{entry}, format)
	}
	_, err := fmt.Fprintf(out, "%s %-8s %-5s %-7s %-24s %s\n", entry.Time.UTC().Format("2006-01-02 15:04:05.000"),
		cell(entry.Source, 16), cell(entry.Level, 8), cell(entry.Type, 12),
		cell(entry.Component, 24), cell(entry.Message, 120))
	if err != nil {
		return fmt.Errorf("write arriving log: %w", err)
	}
	return nil
}

// WriteEntries prints a table or lossless JSON. JSONL is suitable for scripting and lnav.
func WriteEntries(out io.Writer, entries []Entry, format string) error {
	switch format {
	case "json":
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(entries); err != nil {
			return fmt.Errorf("write log JSON: %w", err)
		}
	case "jsonl":
		encoder := json.NewEncoder(out)
		for _, entry := range entries {
			if err := encoder.Encode(entry); err != nil {
				return fmt.Errorf("write log JSONL: %w", err)
			}
		}
	case "table":
		writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		if _, err := fmt.Fprintln(writer, "TIME (UTC)\tSOURCE\tLEVEL\tTYPE\tCOMPONENT\tMESSAGE"); err != nil {
			return fmt.Errorf("write log header: %w", err)
		}
		for _, entry := range entries {
			stamp := entry.Time.UTC().Format("2006-01-02 15:04:05.000")
			if entry.InferredTime {
				stamp += "~"
			}
			if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\n", stamp,
				cell(entry.Source, 16), cell(entry.Level, 8), cell(entry.Type, 12),
				cell(entry.Component, 24), cell(entry.Message, 120)); err != nil {
				return fmt.Errorf("write log row: %w", err)
			}
		}
		if err := writer.Flush(); err != nil {
			return fmt.Errorf("flush log table: %w", err)
		}
	default:
		return errors.New("format must be table, json, or jsonl")
	}
	return nil
}

// View opens a private snapshot in lnav. Temporary data and configuration are
// removed after exit; no global lnav configuration is installed or modified.
func View(ctx context.Context, entries []Entry, in io.Reader, out, stderr io.Writer) (result error) {
	program, err := exec.LookPath("lnav")
	if err != nil {
		return errors.New("lnav is required for logs view; install lnav on the operator host, or use logs export")
	}
	if len(entries) == 0 {
		if _, noticeErr := fmt.Fprintln(stderr, "No matching logs."); noticeErr != nil {
			return fmt.Errorf("write viewer notice: %w", noticeErr)
		}
		return nil
	}
	dir, err := os.MkdirTemp("", "whereiseveryone-logs-")
	if err != nil {
		return fmt.Errorf("create private viewer directory: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(dir); cleanupErr != nil {
			result = errors.Join(result, fmt.Errorf("remove private viewer files: %w", cleanupErr))
		}
	}()
	formats := filepath.Join(dir, "formats", "installed")
	if mkdirErr := os.MkdirAll(formats, 0700); mkdirErr != nil {
		return fmt.Errorf("create viewer format directory: %w", mkdirErr)
	}
	if formatErr := os.WriteFile(filepath.Join(formats, "whereiseveryone.json"), lnavFormat, 0600); formatErr != nil {
		return fmt.Errorf("write viewer format: %w", formatErr)
	}
	path := filepath.Join(dir, "events.jsonl")
	//nolint:gosec // Exclusive file in our private MkdirTemp directory.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("create viewer snapshot: %w", err)
	}
	// lnav's combined timeline reads oldest to newest.
	ordered := append([]Entry(nil), entries...)
	for left, right := 0, len(ordered)-1; left < right; left, right = left+1, right-1 {
		ordered[left], ordered[right] = ordered[right], ordered[left]
	}
	writeErr := WriteEntries(file, ordered, "jsonl")
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return fmt.Errorf("write viewer snapshot: %w", err)
	}
	//nolint:gosec // Fixed lnav arguments, private paths, no shell.
	cmd := exec.CommandContext(ctx, program, "-I", dir, path)
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+dir, "TZ=UTC")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("run lnav: %w", err)
	}
	return nil
}

func cell(value string, limit int) string {
	clean := make([]rune, 0, limit)
	for _, character := range value {
		if unicode.IsControl(character) {
			character = ' '
		}
		if len(clean) == limit {
			return string(clean) + "…"
		}
		clean = append(clean, character)
	}
	return string(clean)
}
