package telemetry

import (
	"math"
	"strings"
	"testing"
)

func TestEventValidation(t *testing.T) {
	level, charging, charge := 0, false, int64(0)
	valid := Event{
		EventID: "12345678-1234-1234-1234-123456789abc", OccurredAt: 1,
		Type: "error", AppVersion: "0.9-development", TrackingMode: "background",
		Component: "LocationService", ErrorType: "java.io.IOException",
	}
	for _, tc := range []struct {
		name   string
		change func(*Event)
		valid  bool
	}{
		{"error", func(*Event) {}, true},
		{"fatal", func(e *Event) { e.Type = "fatal" }, true},
		{"battery zero values", func(e *Event) {
			e.Type, e.ErrorType = "battery", ""
			e.Battery = &Battery{DurationMS: 1, StartLevelPercent: &level, EndLevelPercent: &level,
				Charging: &charging, StartChargeUAH: &charge, EndChargeUAH: &charge}
		}, true},
		{"invalid uuid", func(e *Event) { e.EventID = "not-a-uuid" }, false},
		{"missing timestamp", func(e *Event) { e.OccurredAt = 0 }, false},
		{"negative timestamp", func(e *Event) { e.OccurredAt = -1 }, false},
		{"missing version", func(e *Event) { e.AppVersion = "" }, false},
		{"long version", func(e *Event) { e.AppVersion = strings.Repeat("v", 65) }, false},
		{"unknown mode", func(e *Event) { e.TrackingMode = "secret" }, false},
		{"unsafe component", func(e *Event) { e.Component = "location\nbody" }, false},
		{"long message", func(e *Event) { e.Message = strings.Repeat("x", 513) }, false},
		{"long error type", func(e *Event) { e.ErrorType = strings.Repeat("x", 129) }, false},
		{"long stack", func(e *Event) { e.StackTrace = strings.Repeat("x", 2049) }, false},
		{"unknown type", func(e *Event) { e.Type = "debug" }, false},
		{"location stationary", func(e *Event) {
			e.Type, e.TrackingMode, e.ErrorType = "location", ModeBackgroundStationary, ""
			e.Location = newLocationWindow()
		}, true},
		{"location walking", func(e *Event) {
			e.Type, e.TrackingMode, e.ErrorType = "location", ModeBackgroundWalking, ""
			e.Location = newLocationWindow()
		}, true},
		{"missing location", func(e *Event) { e.Type, e.ErrorType = "location", "" }, false},
		{"location with message", func(e *Event) {
			e.Type, e.Location, e.ErrorType, e.Message = "location", newLocationWindow(), "", "unexpected"
		}, false},
		{"location with error", func(e *Event) { e.Type, e.Location = "location", newLocationWindow() }, false},
		{"location with battery", func(e *Event) {
			e.Type, e.Location, e.ErrorType, e.Battery = "location", newLocationWindow(), "", &Battery{}
		}, false},
		{"error with location", func(e *Event) { e.Location = newLocationWindow() }, false},
		{"missing battery", func(e *Event) { e.Type, e.ErrorType = "battery", "" }, false},
		{"error with battery", func(e *Event) { e.Battery = &Battery{} }, false},
		{"battery with error", func(e *Event) { e.Type, e.Battery = "battery", &Battery{} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := valid
			tc.change(&event)
			if err := event.Validate(); (err == nil) != tc.valid {
				t.Fatalf("Validate() = %v, valid = %v", err, tc.valid)
			}
		})
	}
}

func TestBatteryValidation(t *testing.T) {
	level, charging := 50, false
	for _, tc := range []struct {
		name   string
		change func(*Battery)
	}{
		{"missing start level", func(b *Battery) { b.StartLevelPercent = nil }},
		{"missing end level", func(b *Battery) { b.EndLevelPercent = nil }},
		{"missing charging", func(b *Battery) { b.Charging = nil }},
		{"zero duration", func(b *Battery) { b.DurationMS = 0 }},
		{"negative duration", func(b *Battery) { b.DurationMS = -1 }},
		{"negative level", func(b *Battery) { value := -1; b.StartLevelPercent = &value }},
		{"high level", func(b *Battery) { value := 101; b.EndLevelPercent = &value }},
		{"negative start charge", func(b *Battery) { value := int64(-1); b.StartChargeUAH = &value }},
		{"negative end charge", func(b *Battery) { value := int64(-1); b.EndChargeUAH = &value }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			battery := Battery{DurationMS: 1, StartLevelPercent: &level, EndLevelPercent: &level, Charging: &charging}
			tc.change(&battery)
			if err := battery.Validate(); err == nil {
				t.Fatal("invalid battery interval accepted")
			}
		})
	}
}

func TestLocationValidation(t *testing.T) {
	one, two, three := 1, 2, 3
	limitPlusOne := 1_000_001
	averageLatency, p95Latency := 100.0, 150.0
	averageAccuracy, p95Accuracy := 12.25, 21.25
	averageInterval, p95Interval := 90_000.0, 90_000.0
	badNaN, badInfinity, negativeAccuracy := math.NaN(), math.Inf(1), -1.0
	gnss, energy, wakeLock := int64(40_000), int64(0), int64(12_000)
	negativeDuration, excessiveDuration := int64(-1), int64(60_001)

	for _, tc := range []struct {
		name   string
		change func(*Location)
		valid  bool
	}{
		{"zero counts", func(*Location) {}, true},
		{"measurements", func(l *Location) {
			l.Acquisitions, l.UnsuccessfulAcquisitions, l.LatencySampleCount = &three, &one, &two
			l.AverageAcquisitionLatencyMS, l.P95AcquisitionLatencyMS = &averageLatency, &p95Latency
			l.AccuracySampleCount, l.FixesWithin20Meters = &three, &two
			l.AverageAccuracyMeters, l.P95AccuracyMeters = &averageAccuracy, &p95Accuracy
			l.IntervalSampleCount = &one
			l.AverageDeliveryIntervalMS, l.P95DeliveryIntervalMS = &averageInterval, &p95Interval
			l.GNSSActiveMS, l.EnergyConsumedNWH, l.CPUWakeLockMS = &gnss, &energy, &wakeLock
		}, true},
		{"zero duration", func(l *Location) { l.DurationMS = 0 }, false},
		{"missing count", func(l *Location) { l.Acquisitions = nil }, false},
		{"excessive count", func(l *Location) { l.IntervalSampleCount = &limitPlusOne }, false},
		{"unsuccessful exceeds acquisitions", func(l *Location) { l.UnsuccessfulAcquisitions = &one }, false},
		{"latency count does not match successes", func(l *Location) { l.Acquisitions = &one }, false},
		{"near fixes exceed accuracy samples", func(l *Location) { l.FixesWithin20Meters = &one }, false},
		{"summary without samples", func(l *Location) { l.AverageAccuracyMeters = &averageAccuracy }, false},
		{"missing percentile", func(l *Location) {
			l.AccuracySampleCount, l.AverageAccuracyMeters = &one, &averageAccuracy
		}, false},
		{"nonfinite average", func(l *Location) {
			l.AccuracySampleCount, l.AverageAccuracyMeters, l.P95AccuracyMeters = &one, &badNaN, &p95Accuracy
		}, false},
		{"nonfinite percentile", func(l *Location) {
			l.AccuracySampleCount, l.AverageAccuracyMeters, l.P95AccuracyMeters = &one, &averageAccuracy, &badInfinity
		}, false},
		{"negative average", func(l *Location) {
			l.AccuracySampleCount, l.AverageAccuracyMeters, l.P95AccuracyMeters = &one, &negativeAccuracy, &p95Accuracy
		}, false},
		{"negative GNSS duration", func(l *Location) { l.GNSSActiveMS = &negativeDuration }, false},
		{"excessive wake lock duration", func(l *Location) { l.CPUWakeLockMS = &excessiveDuration }, false},
		{"negative energy", func(l *Location) { l.EnergyConsumedNWH = &negativeDuration }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			location := newLocationWindow()
			tc.change(location)
			if err := location.Validate(); (err == nil) != tc.valid {
				t.Fatalf("Validate() = %v, valid = %v", err, tc.valid)
			}
		})
	}
}

func TestNormalizeCanonicalizesUUID(t *testing.T) {
	event := Event{EventID: "12345678-ABCD-1234-1234-123456789ABC"}
	if got := event.Normalize().EventID; got != "12345678-abcd-1234-1234-123456789abc" {
		t.Fatalf("normalized ID = %s", got)
	}
}

func newLocationWindow() *Location {
	zero := 0
	return &Location{
		DurationMS: 60_000, Acquisitions: &zero, UnsuccessfulAcquisitions: &zero,
		LatencySampleCount: &zero, AccuracySampleCount: &zero, FixesWithin20Meters: &zero, IntervalSampleCount: &zero,
	}
}
