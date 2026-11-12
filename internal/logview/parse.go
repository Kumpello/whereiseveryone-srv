package logview

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Parse accepts our exports, Logrus JSON/text, Caddy JSON, MongoDB JSON, and
// Docker's timestamp prefix. Untimestamped text explicitly uses the supplied fallback.
func Parse(line, source string, fallback time.Time) Entry {
	text := strings.TrimSpace(line)
	stamp, inferred := fallback.UTC(), true
	if first, rest, ok := strings.Cut(text, " "); ok {
		if parsed, err := time.Parse(time.RFC3339Nano, first); err == nil {
			stamp, inferred, text = parsed.UTC(), false, rest
		}
	}
	var fields map[string]any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&fields); err != nil || fields == nil {
		fields = parseLogfmt(text)
	}
	if parsed, ok := fieldTime(fields); ok {
		stamp, inferred = parsed.UTC(), false
	}
	e := Entry{Time: stamp, Source: source, Level: levelInfo, Type: "log", Message: text,
		InferredTime: inferred, Details: fields}
	if exported, ok := fields["source"].(string); ok && exported != "" {
		// Export files retain their source, even when loaded through --file.
		e.Source = exported
	}
	if value := stringField(fields, "level", "s"); value != "" {
		switch LevelRank(value) {
		case 0:
			e.Level = "trace"
		case 1:
			e.Level = "debug"
		case 3:
			e.Level = "warn"
		case 4:
			e.Level = levelError
		case 5:
			e.Level = levelFatal
		}
	}
	if message := stringField(fields, "message", "msg", "MESSAGE"); message != "" {
		e.Message = message
	}
	e.Component = stringField(fields, "component", "logger", "c")
	e.Origin = stringField(fields, "origin")
	e.ID = stringField(fields, "id", "event_id")
	e.UserID = stringField(fields, "user_id")
	e.AppVersion = stringField(fields, "app_version")
	e.TrackingMode = stringField(fields, "tracking_mode")
	e.CorrelationID = stringField(fields, "correlation_id")
	if kind := stringField(fields, "type"); kind != "" {
		e.Type = kind
	}
	if value, ok := fields["status"]; ok {
		if status, err := strconv.Atoi(fmt.Sprint(value)); err == nil {
			e.Status, e.Type = status, "request"
		}
	}
	if original, ok := fields["details"].(map[string]any); ok {
		e.Details = original
	}
	if original, ok := fields["inferred_time"].(bool); ok {
		e.InferredTime = original
	}
	if occurred, ok := fields["occurred_at"].(string); ok {
		if parsed, err := time.Parse(time.RFC3339Nano, occurred); err == nil {
			e.OccurredAt = &parsed
		}
	}
	if e.ID == "" {
		e.ID = fmt.Sprintf("%x", sha256.Sum256([]byte(source+stamp.Format(time.RFC3339Nano)+line)))
	}
	return e
}

func stringField(fields map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := fields[key].(string); ok {
			return value
		}
	}
	return ""
}

func fieldTime(fields map[string]any) (time.Time, bool) {
	for _, key := range []string{"time", "timestamp", "at"} {
		if value, ok := fields[key].(string); ok {
			if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
				return parsed, true
			}
		}
	}
	if value, ok := fields["ts"].(json.Number); ok {
		if seconds, err := value.Float64(); err == nil {
			return time.Unix(0, int64(seconds*float64(time.Second))), true
		}
	}
	if value, ok := fields["t"].(map[string]any); ok {
		if date, ok := value["$date"].(string); ok {
			parsed, err := time.Parse(time.RFC3339Nano, date)
			return parsed, err == nil
		}
	}
	return time.Time{}, false
}

func parseLogfmt(line string) map[string]any {
	fields := make(map[string]any)
	for line != "" {
		line = strings.TrimSpace(line)
		key, rest, ok := strings.Cut(line, "=")
		if !ok || strings.ContainsAny(key, " \t") || rest == "" {
			break
		}
		end := strings.IndexAny(rest, " \t")
		if rest[0] == '"' {
			end = 1
			for end < len(rest) {
				if rest[end] == '\\' {
					end += 2
					continue
				}
				end++
				if rest[end-1] == '"' {
					break
				}
			}
		}
		if end < 0 || end > len(rest) {
			end = len(rest)
		}
		value := rest[:end]
		if unquoted, err := strconv.Unquote(value); err == nil {
			value = unquoted
		}
		fields[key], line = value, rest[end:]
	}
	return fields
}
