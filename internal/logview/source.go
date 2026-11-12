package logview

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	maxLineBytes = 64 * 1024
	maxFileBytes = 32 * 1024 * 1024
)

// Source supplies bounded snapshots and live arrivals from one log source.
type Source interface {
	List(context.Context, Query) ([]Entry, error)
	Follow(context.Context, Query, func(Entry) error) error
}

// TextSource reads a file or a Docker container. Set exactly one of File/Container.
type TextSource struct {
	Name, File, Container string
	Warnings              io.Writer
}

// List reads only a bounded tail, then filters and keeps the newest matches.
func (s *TextSource) List(ctx context.Context, q Query) ([]Entry, error) {
	entries := make([]Entry, 0, q.Limit)
	err := s.read(ctx, q, false, func(entry Entry) error {
		entries = append(entries, entry)
		if len(entries) > q.Limit {
			entries = Newest(entries, q.Limit)
		}
		return nil
	})
	return Newest(entries, q.Limit), err
}

// Follow streams Docker logs or follows a file, including replacement/truncation.
func (s *TextSource) Follow(ctx context.Context, q Query, emit func(Entry) error) error {
	return s.read(ctx, q, true, emit)
}

func (s *TextSource) read(ctx context.Context, q Query, follow bool, emit func(Entry) error) (result error) {
	output := emit
	emit = func(entry Entry) error {
		if entry.Origin == "" {
			entry.Origin = s.Container
			if s.File != "" {
				entry.Origin = s.File
			}
		}
		return output(entry)
	}
	if s.File != "" {
		return s.readFile(ctx, q, follow, emit)
	}
	args := []string{"logs", "--timestamps", "--since", q.Since.Format(time.RFC3339Nano),
		"--tail", fmt.Sprint(q.ScanLimit)}
	if !q.Until.IsZero() {
		args = append(args, "--until", q.Until.Format(time.RFC3339Nano))
	}
	if follow {
		args = append(args, "--follow")
	}
	args = append(args, s.Container)
	//nolint:gosec // Fixed subcommand, validated container, no shell.
	cmd := exec.CommandContext(ctx, "docker", args...)
	// A single pipe preserves Docker's interleaving of container stdout/stderr.
	reader, writer, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("open Docker log pipe: %w", err)
	}
	defer func() {
		if closeErr := reader.Close(); closeErr != nil {
			result = errors.Join(result, fmt.Errorf("close Docker log pipe: %w", closeErr))
		}
	}()
	cmd.Stdout, cmd.Stderr = writer, writer
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start docker logs for %s: %w", s.Container, errors.Join(err, writer.Close()))
	}
	// The child owns its duplicated descriptor; close our copy to permit EOF.
	pipeCloseErr := writer.Close()
	readErr := scanLines(ctx, reader, s.Name, time.Now(), q, emit)
	if readErr != nil {
		if killErr := cmd.Process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			readErr = errors.Join(readErr, killErr)
		}
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return fmt.Errorf("read docker logs: %w", ctx.Err())
	}
	if waitErr != nil && readErr == nil {
		return fmt.Errorf("docker logs for %s failed (check container/access): %w", s.Container, waitErr)
	}
	if follow && readErr == nil {
		return fmt.Errorf("docker log stream for %s ended; reconnect to follow a restarted container", s.Container)
	}
	if err := errors.Join(readErr, pipeCloseErr); err != nil {
		return fmt.Errorf("read Docker output: %w", err)
	}
	return nil
}

func scanLines(ctx context.Context, input io.Reader, source string, fallback time.Time, q Query,
	emit func(Entry) error,
) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), maxLineBytes)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("read %s logs: %w", source, err)
		}
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		entry := Parse(scanner.Text(), source, fallback)
		if q.Matches(entry) {
			if err := emit(entry); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read %s logs (maximum line size 64 KiB): %w", source, err)
	}
	return nil
}

func (s *TextSource) readFile(ctx context.Context, q Query, follow bool, emit func(Entry) error) (result error) {
	file, err := os.Open(s.File)
	if err != nil {
		return fmt.Errorf("open %s log file: %w", s.Name, err)
	}
	defer func() {
		if file != nil {
			if closeErr := file.Close(); closeErr != nil {
				result = errors.Join(result, fmt.Errorf("close log file: %w", closeErr))
			}
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat log file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("log inputs must be regular files")
	}
	reader := bufio.NewReaderSize(file, maxLineBytes)
	partial, err := s.fileSnapshot(ctx, file, reader, info, q, follow, emit)
	if err != nil {
		return err
	}
	if !follow {
		return nil
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("follow log file: %w", ctx.Err())
		case <-ticker.C:
		}
		current, statErr := os.Stat(s.File)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				continue // Rotation can briefly leave the path absent.
			}
			return fmt.Errorf("stat followed log file: %w", statErr)
		}
		if !current.Mode().IsRegular() {
			return errors.New("followed log input must remain a regular file")
		}
		offset, seekErr := file.Seek(0, io.SeekCurrent)
		if seekErr != nil {
			return fmt.Errorf("read log offset: %w", seekErr)
		}
		if !os.SameFile(info, current) || current.Size() < offset {
			if closeErr := file.Close(); closeErr != nil {
				return fmt.Errorf("close rotated log: %w", closeErr)
			}
			file, err = os.Open(s.File)
			if err != nil {
				return fmt.Errorf("reopen rotated log: %w", err)
			}
			reader.Reset(file)
			info, partial = current, ""
		}
		for {
			line, readErr := readLogLine(reader)
			partial += line
			if len(partial) > maxLineBytes {
				return errors.New("followed log line exceeds 64 KiB")
			}
			if strings.HasSuffix(partial, "\n") {
				if err := scanLines(ctx, strings.NewReader(partial), s.Name, current.ModTime(), q, emit); err != nil {
					return err
				}
				partial = ""
			}
			if readErr != nil {
				if !errors.Is(readErr, io.EOF) {
					return fmt.Errorf("follow log file: %w", readErr)
				}
				break
			}
		}
	}
}

func readLogLine(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return "", errors.New("log line exceeds 64 KiB")
	}
	return string(line), err
}

func (s *TextSource) warnf(format string, args ...any) {
	if s.Warnings != nil {
		//nolint:errcheck // Best-effort diagnostic, separate from checked log output.
		_, _ = fmt.Fprintf(s.Warnings, format, args...)
	}
}

func (s *TextSource) fileSnapshot(ctx context.Context, file *os.File, reader *bufio.Reader, info os.FileInfo,
	q Query, follow bool, emit func(Entry) error,
) (string, error) {
	if info.Size() > maxFileBytes {
		if _, err := file.Seek(-maxFileBytes, io.SeekEnd); err != nil {
			return "", fmt.Errorf("seek log tail: %w", err)
		}
		if _, err := readLogLine(reader); err != nil {
			return "", fmt.Errorf("skip partial log line: %w", err)
		}
		s.warnf("%s: reading only the last 32 MiB of %s\n", s.Name, s.File)
	}
	lines := make([]string, q.ScanLimit)
	count := 0
	var partial string
	for {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("read log tail: %w", err)
		}
		line, readErr := readLogLine(reader)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return "", fmt.Errorf("read log tail: %w", readErr)
		}
		if line != "" && (!follow || !errors.Is(readErr, io.EOF)) {
			lines[count%q.ScanLimit], count = line, count+1
		} else {
			partial = line
		}
		if readErr != nil {
			break
		}
	}
	start := 0
	if count > q.ScanLimit {
		start = count - q.ScanLimit
		s.warnf("%s: scan capped at the latest %d lines; increase --scan-limit to search further\n", s.Name, q.ScanLimit)
	}
	for i := start; i < count; i++ {
		if err := scanLines(ctx, strings.NewReader(lines[i%q.ScanLimit]), s.Name, info.ModTime(), q, emit); err != nil {
			return "", err
		}
	}
	return partial, nil
}

// FollowAll streams sources concurrently. The callback is serialized; any source
// failure cancels its peers and is returned instead of silently losing that source.
func FollowAll(ctx context.Context, sources []Source, q Query, emit func(Entry) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var workers sync.WaitGroup
	results := make(chan error, len(sources))
	for _, source := range sources {
		workers.Go(func() {
			defer cancel()
			results <- source.Follow(ctx, q, func(entry Entry) error {
				mu.Lock()
				defer mu.Unlock()
				return emit(entry)
			})
		})
	}
	workers.Wait()
	close(results)
	var result error
	for err := range results {
		if result == nil || (errors.Is(result, context.Canceled) && !errors.Is(err, context.Canceled)) {
			result = err
		}
	}
	return result
}
