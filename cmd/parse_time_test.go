package cmd

import (
	"testing"
	"time"
)

func TestParseTime_Formats(t *testing.T) {
	// RFC3339 with Z is parsed in UTC and should round-trip.
	got, err := parseTime("2026-06-16T12:00:00Z")
	if err != nil {
		t.Fatalf("parseTime RFC3339 error: %v", err)
	}
	want := time.Date(2026, 6, 16, 12, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("parseTime RFC3339 = %v, want %v", got, want)
	}

	// Local-format input is parsed in the local zone and converted to UTC.
	got2, err := parseTime("2026-06-16 12:00:00")
	if err != nil {
		t.Fatalf("parseTime local error: %v", err)
	}
	// Verify it lands on the same calendar day after UTC conversion.
	if got2.Year() != 2026 || got2.Month() != time.June || got2.Day() != 16 {
		t.Errorf("parseTime local day mismatch: got %v", got2)
	}
}

func TestParseTime_Invalid(t *testing.T) {
	if _, err := parseTime("not a time"); err == nil {
		t.Errorf("expected error for invalid time")
	}
}
