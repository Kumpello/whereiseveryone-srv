// Package telemetry persists bounded, account-owned mobile diagnostics.
package telemetry

import (
	"context"
	"errors"
	"math"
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
	case ModeCharging, ModeCar, ModeForeground, ModeBackground, ModeBackgroundStationary, ModeBackgroundWalking, ModeInactive, ModeUnknown:
	default:
		return errors.New("invalid telemetry tracking mode")
	}
	switch e.Type {
	case "battery":
		if e.Battery == nil {
			return errors.New("battery event requires battery measurements")
		}
		if e.Location != nil || e.ErrorType != "" || e.StackTrace != "" {
			return errors.New("battery event cannot contain location or error details")
		}
		return e.Battery.Validate()
	case "location":
		if e.Location == nil {
			return errors.New("location event requires location measurements")
		}
		if e.Battery != nil || e.Message != "" || e.ErrorType != "" || e.StackTrace != "" {
			return errors.New("location event cannot contain battery or error details")
		}
		return e.Location.Validate()
	case "error", "fatal":
		if e.Battery != nil || e.Location != nil {
			return errors.New("error event cannot contain battery or location measurements")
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

// Validate checks the explicit counts and optional summaries within one window.
func (l Location) Validate() error {
	if l.DurationMS <= 0 ||
		!validCount(l.Acquisitions) || !validCount(l.UnsuccessfulAcquisitions) ||
		!validCount(l.LatencySampleCount) || !validCount(l.AccuracySampleCount) ||
		!validCount(l.FixesWithin20Meters) || !validCount(l.IntervalSampleCount) {
		return errors.New("invalid location window duration or counts")
	}
	if *l.UnsuccessfulAcquisitions > *l.Acquisitions ||
		*l.LatencySampleCount != *l.Acquisitions-*l.UnsuccessfulAcquisitions ||
		*l.FixesWithin20Meters > *l.AccuracySampleCount {
		return errors.New("inconsistent location counts")
	}
	if !validSummary(*l.LatencySampleCount, l.AverageAcquisitionLatencyMS, l.P95AcquisitionLatencyMS) ||
		!validSummary(*l.AccuracySampleCount, l.AverageAccuracyMeters, l.P95AccuracyMeters) ||
		!validSummary(*l.IntervalSampleCount, l.AverageDeliveryIntervalMS, l.P95DeliveryIntervalMS) {
		return errors.New("invalid location summaries")
	}
	if !validWindowDuration(l.GNSSActiveMS, l.DurationMS) ||
		!validWindowDuration(l.CPUWakeLockMS, l.DurationMS) ||
		(l.EnergyConsumedNWH != nil && *l.EnergyConsumedNWH < 0) {
		return errors.New("invalid location energy measurements")
	}
	return nil
}

func validCount(count *int) bool {
	const maxSampleCount = 1_000_000
	return count != nil && *count >= 0 && *count <= maxSampleCount
}

func validSummary(count int, average, p95 *float64) bool {
	if count == 0 {
		return average == nil && p95 == nil
	}
	return average != nil && p95 != nil &&
		*average >= 0 && *average <= math.MaxFloat64 && *p95 >= 0 && *p95 <= math.MaxFloat64
}

func validWindowDuration(duration *int64, window int64) bool {
	return duration == nil || (*duration >= 0 && *duration <= window)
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
	Type         string       `json:"type" bson:"type" validate:"required" enums:"battery,location,error,fatal"`
	AppVersion   string       `json:"app_version" bson:"app_version" validate:"required" maxLength:"64"`
	TrackingMode TrackingMode `json:"tracking_mode" bson:"tracking_mode" validate:"required"`
	Component    string       `json:"component" bson:"component" validate:"required" maxLength:"64"`
	Message      string       `json:"message,omitempty" bson:"message,omitempty" maxLength:"512"`
	ErrorType    string       `json:"error_type,omitempty" bson:"error_type,omitempty" maxLength:"128"`
	StackTrace   string       `json:"stack_trace,omitempty" bson:"stack_trace,omitempty" maxLength:"2048"`
	// Battery is required only for battery events.
	Battery *Battery `json:"battery,omitempty" bson:"battery,omitempty"`
	// Location is required only for location events.
	Location *Location `json:"location,omitempty" bson:"location,omitempty"`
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

// Location contains aggregated location efficiency measurements for one tracking window.
type Location struct {
	DurationMS                  int64    `json:"duration_ms" bson:"duration_ms" validate:"required" minimum:"1"`
	Acquisitions                *int     `json:"acquisitions" bson:"acquisitions" validate:"required" minimum:"0" maximum:"1000000"`
	UnsuccessfulAcquisitions    *int     `json:"unsuccessful_acquisitions" bson:"unsuccessful_acquisitions" validate:"required" minimum:"0" maximum:"1000000"`
	LatencySampleCount          *int     `json:"latency_sample_count" bson:"latency_sample_count" validate:"required" minimum:"0" maximum:"1000000"`
	AverageAcquisitionLatencyMS *float64 `json:"average_acquisition_latency_ms,omitempty" bson:"average_acquisition_latency_ms,omitempty" minimum:"0"`
	P95AcquisitionLatencyMS     *float64 `json:"p95_acquisition_latency_ms,omitempty" bson:"p95_acquisition_latency_ms,omitempty" minimum:"0"`
	AccuracySampleCount         *int     `json:"accuracy_sample_count" bson:"accuracy_sample_count" validate:"required" minimum:"0" maximum:"1000000"`
	AverageAccuracyMeters       *float64 `json:"average_accuracy_meters,omitempty" bson:"average_accuracy_meters,omitempty" minimum:"0"`
	P95AccuracyMeters           *float64 `json:"p95_accuracy_meters,omitempty" bson:"p95_accuracy_meters,omitempty" minimum:"0"`
	FixesWithin20Meters         *int     `json:"fixes_within_20_meters" bson:"fixes_within_20_meters" validate:"required" minimum:"0" maximum:"1000000"`
	IntervalSampleCount         *int     `json:"interval_sample_count" bson:"interval_sample_count" validate:"required" minimum:"0" maximum:"1000000"`
	AverageDeliveryIntervalMS   *float64 `json:"average_delivery_interval_ms,omitempty" bson:"average_delivery_interval_ms,omitempty" minimum:"0"`
	P95DeliveryIntervalMS       *float64 `json:"p95_delivery_interval_ms,omitempty" bson:"p95_delivery_interval_ms,omitempty" minimum:"0"`
	GNSSActiveMS                *int64   `json:"gnss_active_ms,omitempty" bson:"gnss_active_ms,omitempty" minimum:"0"`
	EnergyConsumedNWH           *int64   `json:"energy_consumed_nwh,omitempty" bson:"energy_consumed_nwh,omitempty" minimum:"0"`
	CPUWakeLockMS               *int64   `json:"cpu_wake_lock_ms,omitempty" bson:"cpu_wake_lock_ms,omitempty" minimum:"0"`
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
	// ModeBackgroundStationary identifies the slower stationary background acquisition.
	ModeBackgroundStationary TrackingMode = "background_stationary"
	// ModeBackgroundWalking identifies the faster on-foot background acquisition.
	ModeBackgroundWalking TrackingMode = "background_walking"
	// ModeInactive identifies disabled location tracking.
	ModeInactive TrackingMode = "inactive"
	// ModeUnknown is used before a tracking mode is available.
	ModeUnknown TrackingMode = "unknown"
)
