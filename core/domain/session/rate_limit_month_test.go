package session

import (
	"testing"
	"time"
)

func TestMonthMinutes(t *testing.T) {
	for reset, days := range map[string]int{
		"2026-10-01T00:00:00Z": 30, // September
		"2026-10-22T14:26:29Z": 30,
		"2027-03-01T00:00:00Z": 28,
		"2028-03-01T00:00:00Z": 29,
		"2027-01-31T12:00:00Z": 31,
		// The month before has no such day, so it begins on its last one.
		"2027-03-31T12:00:00Z": 31,
		"2027-03-29T12:00:00Z": 29,
		"2027-05-31T12:00:00Z": 31,
		"2028-03-30T12:00:00Z": 30,
	} {
		at, err := time.Parse(time.RFC3339, reset)
		if err != nil {
			t.Fatal(err)
		}
		if got := MonthMinutes(at); got != days*24*60 {
			t.Errorf("the month that ends at %s has %d minutes, want %d days", reset, got, days)
		}
	}
}
