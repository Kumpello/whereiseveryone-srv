// Package telemetry persists bounded, account-owned mobile diagnostics.
package telemetry

import (
	"context"
	"errors"
	"strings"
	"time"

	"whereiseveryone/pkg/id"
)

const (
	// MaxBatchSize bounds database work for each upload.
	MaxBatchSize = 10
	// Retention bounds server-side diagnostic history from first receipt.
	Retention = 30 * 24 * time.Hour
)

// Validate rejects malformed diagnostics before any event is persisted.
func (e Event) Validate() error {
	if !validUUID(e.EventID) || e.OccurredAt <= 0 ||
		len(e.AppVersion) == 0 || len(e.AppVersion) > 64 ||
		!validComponent(e.Component) || len(e.Message) > 512 ||
		len(e.ErrorType) > 128 || len(e.StackTrace) > 2048 {
		return errors.New("invalid telemetry event metadata")
	}
	switch e.TrackingMode {
	case ModeCharging, ModeCar, ModeForeground, ModeBackground, ModeInactive, ModeUnknown:
	default:
		return errors.New("invalid telemetry tracking mode")
	}
	switch e.Type {
	case "battery":
		if e.Battery == nil {
			return errors.New("battery event requires battery measurements")
		}
		if e.ErrorType != "" || e.StackTrace != "" {
			return errors.New("battery event cannot contain error details")
		}
		return e.Battery.Validate()
	case "error", "fatal":
		if e.Battery != nil {
			return errors.New("error event cannot contain battery measurements")
		}
	default:
		return errors.New("invalid telemetry event type")
	}
	return nil
}

// Normalize makes differently cased UUID retries address the same event.
func (e Event) Normalize() Event {
	e.EventID = strings.ToLower(e.EventID)
	return e
}

// Validate checks interval measurements, including explicitly supplied zero levels.
func (b Battery) Validate() error {
	if b.DurationMS <= 0 || b.StartLevelPercent == nil || b.EndLevelPercent == nil || b.Charging == nil ||
		*b.StartLevelPercent < 0 || *b.StartLevelPercent > 100 ||
		*b.EndLevelPercent < 0 || *b.EndLevelPercent > 100 ||
		(b.StartChargeUAH != nil && *b.StartChargeUAH < 0) ||
		(b.EndChargeUAH != nil && *b.EndChargeUAH < 0) {
		return errors.New("invalid battery interval measurements")
	}
	return nil
}

func validUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for index := range len(value) {
		switch {
		case index == 8 || index == 13 || index == 18 || index == 23:
			if value[index] != '-' {
				return false
			}
		case value[index] >= '0' && value[index] <= '9':
		case value[index] >= 'a' && value[index] <= 'f':
		case value[index] >= 'A' && value[index] <= 'F':
		default:
			return false
		}
	}
	return true
}

func validComponent(value string) bool {
	if len(value) == 0 || len(value) > 64 {
		return false
	}
	for _, character := range value {
		switch {
		case character >= 'a' && character <= 'z':
		case character >= 'A' && character <= 'Z':
		case character >= '0' && character <= '9':
		case character == '_', character == '.', character == '-':
		default:
			return false
		}
	}
	return true
}

// Store acknowledges a batch only after its events are durably saved.
type Store interface {
	Save(context.Context, id.ID, []Event, time.Time) error
}

// Event contains diagnostics only; account ownership and expiry are assigned by the server.
type Event struct {
	EventID      string       `json:"event_id" bson:"event_id" validate:"required" format:"uuid"`
	OccurredAt   int64        `json:"occurred_at" bson:"occurred_at" validate:"required" minimum:"1"`
	Type         string       `json:"type" bson:"type" validate:"required" enums:"battery,error,fatal"`
	AppVersion   string       `json:"app_version" bson:"app_version" validate:"required" maxLength:"64"`
	TrackingMode TrackingMode `json:"tracking_mode" bson:"tracking_mode" validate:"required"`
	Component    string       `json:"component" bson:"component" validate:"required" maxLength:"64"`
	Message      string       `json:"message,omitempty" bson:"message,omitempty" maxLength:"512"`
	ErrorType    string       `json:"error_type,omitempty" bson:"error_type,omitempty" maxLength:"128"`
	StackTrace   string       `json:"stack_trace,omitempty" bson:"stack_trace,omitempty" maxLength:"2048"`
	// Battery is required only for battery events; error/fatal events must omit it.
	Battery *Battery `json:"battery,omitempty" bson:"battery,omitempty"`
}

// Battery measures whole-device discharge over an interval in one tracking mode.
type Battery struct {
	DurationMS        int64  `json:"duration_ms" bson:"duration_ms" validate:"required" minimum:"1"`
	StartLevelPercent *int   `json:"start_level_percent" bson:"start_level_percent" validate:"required,min=0,max=100"`
	EndLevelPercent   *int   `json:"end_level_percent" bson:"end_level_percent" validate:"required,min=0,max=100"`
	Charging          *bool  `json:"charging" bson:"charging" validate:"required"`
	StartChargeUAH    *int64 `json:"start_charge_uah,omitempty" bson:"start_charge_uah,omitempty" minimum:"0"`
	EndChargeUAH      *int64 `json:"end_charge_uah,omitempty" bson:"end_charge_uah,omitempty" minimum:"0"`
}

// TrackingMode identifies the mode active for a diagnostic event or battery interval.
type TrackingMode string

const (
	// ModeCharging identifies a device connected to power.
	ModeCharging TrackingMode = "charging"
	// ModeCar identifies active car tracking.
	ModeCar TrackingMode = "car"
	// ModeForeground identifies ordinary foreground tracking.
	ModeForeground TrackingMode = "foreground"
	// ModeBackground identifies ordinary background tracking.
	ModeBackground TrackingMode = "background"
	// ModeInactive identifies disabled location tracking.
	ModeInactive TrackingMode = "inactive"
	// ModeUnknown is used before a tracking mode is available.
	ModeUnknown TrackingMode = "unknown"
)
