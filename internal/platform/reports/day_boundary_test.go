package reports

import (
	"testing"
	"time"
)

// In the Azores the last day of March 2030 has no midnight.
func TestMonthThatEndsWithADayWithoutAMidnight(t *testing.T) {
	location, err := time.LoadLocation("Atlantic/Azores")
	if err != nil {
		t.Fatal(err)
	}
	current, previous := reportRanges(deliveryBoundary(time.Date(2030, 4, 2, 12, 0, 0, 0, time.UTC), location, Monthly), Monthly, location)
	got := current.from.Format(time.DateOnly) + " " + current.to.Format(time.DateOnly) + ", " + previous.from.Format(time.DateOnly) + " " + previous.to.Format(time.DateOnly)
	if got != "2030-03-01 2030-03-31, 2030-02-01 2030-02-28" {
		t.Error(got)
	}
}
