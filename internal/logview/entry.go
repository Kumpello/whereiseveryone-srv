// Package logview provides read-only, bounded browsing of operational logs.
package logview

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	levelInfo  = "info"
	levelError = "error"
	levelFatal = "fatal"
)

// Entry is the common export format. Time is the server/receipt timeline;
// OccurredAt preserves a mobile device's potentially delayed or incorrect clock.
type Entry struct {
	Time          time.Time      `json:"time"`
	Source        string         `json:"source"`
	Origin        string         `json:"origin,omitempty"`
	Level         string         `json:"level"`
	Type          string         `json:"type"`
	ID            string         `json:"id"`
	Message       string         `json:"msg"`
	Component     string         `json:"component,omitempty"`
	UserID        string         `json:"user_id,omitempty"`
	AppVersion    string         `json:"app_version,omitempty"`
	TrackingMode  string         `json:"tracking_mode,omitempty"`
	CorrelationID string         `json:"correlation_id,omitempty"`
	Status        int            `json:"status,omitempty"`
	OccurredAt    *time.Time     `json:"occurred_at,omitempty"`
	InferredTime  bool           `json:"inferred_time,omitempty"`
	Details       map[string]any `json:"details,omitempty"`
}

// Query filters all sources consistently. Since/Until apply to Time, not a phone clock.
type Query struct {
	Since, Until                        time.Time
	Limit, ScanLimit                    int
	Level, UserID, Component            string
	AppVersion, TrackingMode, RequestID string
	EventID, Contains                   string
	Types, Sources                      []string
	Status                              int
}

// LevelRank returns a severity rank, or -1 for an unsupported level.
func LevelRank(level string) int {
	switch strings.ToLower(level) {
	case "trace":
		return 0
	case "debug", "d":
		return 1
	case levelInfo, "i":
		return 2
	case "warn", "warning", "w":
		return 3
	case levelError, "e":
		return 4
	case levelFatal, "panic", "f":
		return 5
	default:
		return -1
	}
}

// Matches applies metadata and message/error substring filters.
func (q Query) Matches(e Entry) bool {
	if (len(q.Sources) > 0 && !slices.Contains(q.Sources, "all") && !slices.Contains(q.Sources, e.Source)) ||
		e.Time.Before(q.Since) || (!q.Until.IsZero() && e.Time.After(q.Until)) ||
		(q.Level != "" && LevelRank(e.Level) < LevelRank(q.Level)) ||
		(q.UserID != "" && e.UserID != q.UserID) || (q.Component != "" && e.Component != q.Component) ||
		(q.AppVersion != "" && e.AppVersion != q.AppVersion) ||
		(q.TrackingMode != "" && e.TrackingMode != q.TrackingMode) ||
		(q.RequestID != "" && e.CorrelationID != q.RequestID) || (q.EventID != "" && e.ID != q.EventID) ||
		(q.Status != 0 && e.Status != q.Status) || (len(q.Types) > 0 && !slices.Contains(q.Types, e.Type)) {
		return false
	}
	if q.Contains == "" {
		return true
	}
	text := e.Message
	for _, key := range []string{levelError, "error_type", "stack_trace"} {
		if value, ok := e.Details[key]; ok {
			text += "\n" + fmt.Sprint(value)
		}
	}
	return strings.Contains(strings.ToLower(text), strings.ToLower(q.Contains))
}

// Newest sorts by receipt time with deterministic tie breaking, and bounds results.
func Newest(entries []Entry, limit int) []Entry {
	slices.SortFunc(entries, func(a, b Entry) int {
		if order := b.Time.Compare(a.Time); order != 0 {
			return order
		}
		return cmp.Compare(a.Key(), b.Key())
	})
	if len(entries) > limit {
		return entries[:limit]
	}
	return entries
}

// Key distinguishes equal event IDs belonging to different accounts/sources.
func (e Entry) Key() string { return e.Source + ":" + e.Origin + ":" + e.UserID + ":" + e.ID }

func details(value any) map[string]any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return map[string]any{levelError: "cannot encode log details"}
	}
	var result map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(encoded)))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil {
		return map[string]any{levelError: "cannot decode log details"}
	}
	return result
}
