package spanrollup

import "time"

// Wall returns t's wall-clock hour as a UTC time (minutes and below dropped):
// the representation of a site-local hour in the timestamp columns.
func Wall(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, time.UTC)
}

// LocalHourBounds returns the UTC intervals whose wall-clock hour in loc equals
// hour's wall clock. Intersect the candidate hour for each UTC offset with
// the time that offset actually applies. A transition can split an hour.
func LocalHourBounds(hour time.Time, loc *time.Location) [][2]time.Time {
	if loc == nil {
		loc = time.UTC
	}
	wall := Wall(hour)
	var out [][2]time.Time
	limit := wall.Add(25 * time.Hour)
	for start := wall.Add(-24 * time.Hour); start.Before(limit); {
		local := start.In(loc)
		_, offset := local.Zone()
		_, end := local.ZoneBounds()
		if end.IsZero() || end.After(limit) {
			end = limit
		} else if !end.After(start) {
			// ZoneBounds can end at the start of the last day of a leap year.
			end = start.Add(24 * time.Hour)
		}
		lo := wall.Add(-time.Duration(offset) * time.Second)
		hi := lo.Add(time.Hour)
		if lo.Before(start) {
			lo = start
		}
		if hi.After(end) {
			hi = end.UTC()
		}
		if lo.Before(hi) {
			out = append(out, [2]time.Time{lo.UTC(), hi})
		}
		start = end.UTC()
	}
	return out
}

// hourEnd returns the instant the local hour is over (the latest interval
// end), and false for a skipped hour.
func hourEnd(hour time.Time, loc *time.Location) (time.Time, bool) {
	b := LocalHourBounds(hour, loc)
	if len(b) == 0 {
		return time.Time{}, false
	}
	return b[len(b)-1][1], true
}
