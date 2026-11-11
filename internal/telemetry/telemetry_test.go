package telemetry

import (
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

func TestNormalizeCanonicalizesUUID(t *testing.T) {
	event := Event{EventID: "12345678-ABCD-1234-1234-123456789ABC"}
	if got := event.Normalize().EventID; got != "12345678-abcd-1234-1234-123456789abc" {
		t.Fatalf("normalized ID = %s", got)
	}
}
