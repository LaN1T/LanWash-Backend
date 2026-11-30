package domain

import "testing"

func TestScheduleTimeValidation(t *testing.T) {
	current := at(8)
	if err := ValidateScheduleTime(atMinute(13, 15), 60, current); err != nil {
		t.Fatalf("valid quarter-hour appointment rejected: %v", err)
	}
	for _, tc := range []struct {
		name  string
		start int64
	}{
		{"past", at(8)},
		{"not a quarter", atMinute(13, 10)},
		{"before opening", atMinute(7, 45)},
		{"after closing", atMinute(21, 30)},
		{"beyond horizon", StartOfDay(current) + BookingHorizonDays*DayMillis},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateScheduleTime(tc.start, 60, current); err == nil {
				t.Fatal("invalid appointment time accepted")
			}
		})
	}
}

func TestAvailabilityShiftValidation(t *testing.T) {
	minutes := func(value int) *int { return &value }
	if err := ValidateAvailabilityShift(AvailabilityAvailable, minutes(9*60), minutes(18*60)); err != nil {
		t.Fatalf("valid shift rejected: %v", err)
	}
	if err := ValidateAvailabilityShift(AvailabilityAvailable, nil, nil); err != nil {
		t.Fatalf("legacy full-day availability rejected: %v", err)
	}
	if err := ValidateAvailabilityShift(AvailabilityUnavailable, nil, nil); err != nil {
		t.Fatalf("day off rejected: %v", err)
	}
	for _, tc := range []struct {
		name       string
		status     AvailabilityStatus
		start, end *int
	}{
		{"missing end", AvailabilityAvailable, minutes(540), nil},
		{"missing start", AvailabilityAvailable, nil, minutes(1080)},
		{"same time", AvailabilityAvailable, minutes(540), minutes(540)},
		{"reverse time", AvailabilityAvailable, minutes(1080), minutes(540)},
		{"negative start", AvailabilityAvailable, minutes(-1), minutes(540)},
		{"after midnight", AvailabilityAvailable, minutes(540), minutes(1441)},
		{"hours on day off", AvailabilityUnavailable, minutes(540), minutes(1080)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateAvailabilityShift(tc.status, tc.start, tc.end); err == nil {
				t.Fatal("invalid shift accepted")
			}
		})
	}
}

func TestAvailabilityDayAndStatus(t *testing.T) {
	current := at(8)
	got, err := AvailabilityDay("2026-10-05", current)
	if err != nil || got != day+3*DayMillis {
		t.Fatalf("availability day %d, want %d, err %v", got, day+3*DayMillis, err)
	}
	for _, value := range []string{"", "05.10.2026", "2026-02-30", "2026-08-31", "2027-01-10"} {
		if _, err := AvailabilityDay(value, current); err == nil {
			t.Fatalf("invalid availability day accepted: %q", value)
		}
	}
	if !ValidAvailabilityStatus(AvailabilityAvailable) || !ValidAvailabilityStatus(AvailabilityUnavailable) || ValidAvailabilityStatus("WORKING") {
		t.Fatal("availability status validation")
	}
}
