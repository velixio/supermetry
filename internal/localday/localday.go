// Package localday says when a calendar day begins in a time zone.
//
// It is not always at midnight. In some zones the clock goes from 23:59 to 01:00 on the day
// that it changes: then the day begins at 01:00, while time.Date gives 23:00 of the day before
// in zones west of UTC. In others midnight comes twice, and the day begins at the first one.
// AddDate does not help either: the day after one that began at 01:00 begins at midnight.
package localday

import "time"

// MonthsBack returns the civil date n months before day, clamped to the last
// day of the target month, as a date at midnight UTC.
func MonthsBack(day time.Time, n int) time.Time {
	year, month, date := day.Date()
	month -= time.Month(n)
	last := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC)
	return time.Date(year, month, min(date, last.Day()), 0, 0, 0, 0, time.UTC)
}

// Start returns the first moment of the year, month and day of day in loc. The time and the
// zone of day do not matter. A day that the zone left out begins when the next one does.
func Start(day time.Time, loc *time.Location) time.Time {
	year, month, date := day.Date()
	return start(year, month, date, 0, loc)
}

// Hour returns the first moment at which the clock in loc shows the day and the hour of at. The
// zone of at does not matter. An hour that comes twice begins with the first pass, for which
// time.Date takes the second one in some zones. An hour that the clock skips begins when the
// next one does.
func Hour(at time.Time, loc *time.Location) time.Time {
	year, month, date := at.Date()
	return start(year, month, date, at.Hour(), loc)
}

// Range returns the half-open interval from the start of the first day to the end of the last.
func Range(first, last time.Time, loc *time.Location) (from, to time.Time) {
	year, month, date := last.Date()
	return Start(first, loc), start(year, month, date+1, 0, loc)
}

func start(year int, month time.Month, date, hour int, loc *time.Location) time.Time {
	at := time.Date(year, month, date, hour, 0, 0, 0, loc)
	_, offset := at.Zone()
	shown := at.Unix() + int64(offset) // what the clock shows, as if it were UTC
	began, ends := at.ZoneBounds()
	switch wanted := time.Date(year, month, date, hour, 0, 0, 0, time.UTC).Unix(); {
	case shown < wanted:
		return ends // the clock skips the hour then
	case shown > wanted:
		return began
	case began.IsZero():
		return at
	}
	// The clock shows the hour. If it was set back shortly before, it did so already.
	_, before := began.Add(-time.Second).Zone()
	if back := time.Duration(before-offset) * time.Second; at.Sub(began) < back {
		return at.Add(-back)
	}
	return at
}
