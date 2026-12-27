package cronexpr

import (
	"strings"
	"testing"
	"time"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestNext(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	cases := []struct {
		name, expr, after, want string
		loc                     *time.Location
	}{
		{"every 15", "*/15 * * * *", "2026-11-20T10:07:00Z", "2026-11-20T10:15:00Z", nil},
		{"strictly after", "*/15 * * * *", "2026-11-20T10:15:00Z", "2026-11-20T10:30:00Z", nil},
		{"weekday 9 in Berlin", "0 9 * * 1-5", "2026-11-20T08:00:00Z", "2026-11-23T08:00:00Z", berlin},
		{"31st skips short months", "0 0 31 * *", "2026-11-01T00:00:00Z", "2026-12-31T00:00:00Z", nil},
		{"hourly macro", "@hourly", "2026-11-20T10:00:00Z", "2026-11-20T11:00:00Z", nil},
		{"names", "30 6 * jan mon", "2026-12-31T00:00:00Z", "2027-01-04T06:30:00Z", nil},
		{"dom and dow are OR", "0 0 1 * mon", "2026-11-02T00:00:00Z", "2026-11-09T00:00:00Z", nil},
		{"stepped month day", "0 9 */2 * *", "2027-01-01T09:00:00Z", "2027-01-03T09:00:00Z", nil},
		{"stepped weekday", "0 9 * * */2", "2027-01-03T09:00:00Z", "2027-01-05T09:00:00Z", nil},
		{"stepped month day on Mondays", "0 9 */2 * mon", "2027-01-01T09:00:00Z", "2027-01-11T09:00:00Z", nil},
		{"sunday as 7", "0 0 * * 7", "2026-11-20T00:00:00Z", "2026-11-22T00:00:00Z", nil},
		{"step from value", "5/20 * * * *", "2026-11-20T10:30:00Z", "2026-11-20T10:45:00Z", nil},
		{"clocks go back, before the change", "30 2 * * *", "2026-10-24T00:30:00Z", "2026-10-25T00:30:00Z", berlin},
		{"clocks go back, once a day", "30 2 * * *", "2026-10-25T00:30:00Z", "2026-10-26T01:30:00Z", berlin},
		{"leap day", "0 0 29 2 *", "2026-11-20T00:00:00Z", "2028-02-29T00:00:00Z", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := Parse(c.expr)
			if err != nil {
				t.Fatal(err)
			}
			got := s.Next(mustTime(t, c.after), c.loc)
			if want := mustTime(t, c.want); !got.Equal(want) {
				t.Fatalf("Next = %s, want %s", got.Format(time.RFC3339), want.Format(time.RFC3339))
			}
		})
	}
}

// Next agrees with a walk over every minute around the clock changes of zones
// with unusual offsets or changes at midnight.
func TestNextInTimeZones(t *testing.T) {
	exprs := []string{"0 0 * * *", "30 0 * * *", "0 9 * * *", "30 2 * * *", "50 3 * * *", "15 1-3 * * *", "45 23 * * 1-5", "0 0 1 * *", "*/20 * * * *", "0 12 * 3,9 0"}
	for _, zone := range []string{
		"Europe/Berlin", "Asia/Kolkata", "Asia/Kathmandu", "Australia/Adelaide", "Australia/Lord_Howe", "America/St_Johns", "Pacific/Chatham",
		"America/Santiago", "America/Havana", "America/Asuncion", "Atlantic/Azores", "Africa/Cairo", "Asia/Beirut",
	} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Skip("tzdata unavailable")
		}
		// Three days around every clock change of 2023, or in January without one.
		var windows []time.Time
		for at := time.Date(2023, 1, 1, 0, 0, 0, 0, loc); at.Year() == 2023; {
			_, end := at.ZoneBounds()
			if end.IsZero() || end.Year() != 2023 {
				break
			}
			windows = append(windows, end.Add(-36*time.Hour))
			at = end
		}
		windows = append(windows, time.Date(2023, 1, 30, 7, 13, 0, 0, time.UTC))
		for _, expr := range exprs {
			s, err := Parse(expr)
			if err != nil {
				t.Fatal(err)
			}
			for _, start := range windows {
				seen := map[string]bool{}
				var want []time.Time
				for at := start.Truncate(time.Minute).Add(-3 * time.Hour); at.Before(start.Add(72 * time.Hour)); at = at.Add(time.Minute) {
					local := at.In(loc)
					wall := local.Format("2006-01-02 15:04")
					first := !seen[wall]
					seen[wall] = true
					if at.After(start) && has(s.minute, local.Minute()) && has(s.hour, local.Hour()) && has(s.month, int(local.Month())) && s.dayMatches(local) &&
						(first || strings.Fields(expr)[1] == "*") {
						want = append(want, at)
					}
				}
				at := start
				for _, w := range want {
					if at = s.Next(at, loc); !at.Equal(w) {
						t.Fatalf("%s %q: %s, want %s", zone, expr, at.In(loc), w.In(loc))
					}
				}
				if at = s.Next(at, loc); at.Before(start.Add(72 * time.Hour)) {
					t.Fatalf("%s %q: unexpected %s", zone, expr, at.In(loc))
				}
			}
		}
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct{ expr, want string }{
		{"61 * * * *", "field 1"},
		{"* 24 * * *", "field 2"},
		{"* * 0 * *", "field 3"},
		{"* * * 13 *", "field 4"},
		{"* * * * 8", "field 5"},
		{"* * * *", "5 fields"},
		{"*/0 * * * *", "step"},
		{"5-1 * * * *", "backwards"},
		{"a * * * *", "invalid value"},
	}
	for _, c := range cases {
		if _, err := Parse(c.expr); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Parse(%q) error = %v, want containing %q", c.expr, err, c.want)
		}
	}
}

func TestNextInterval(t *testing.T) {
	ok := mustTime(t, "2026-11-20T10:00:00Z")
	if got := NextInterval(ok, 2, "hour"); !got.Equal(mustTime(t, "2026-11-20T12:00:00Z")) {
		t.Fatalf("2 hours after 10:00Z = %s", got)
	}
	if got := NextInterval(ok, 1, "week"); !got.Equal(mustTime(t, "2026-11-27T10:00:00Z")) {
		t.Fatalf("1 week = %s", got)
	}
	if !NextInterval(ok, 0, "hour").IsZero() || !NextInterval(ok, 1, "fortnight").IsZero() {
		t.Fatal("invalid interval should give the zero time")
	}
}

func FuzzParse(f *testing.F) {
	for _, seed := range []string{"* * * * *", "*/15 0-5 1,15 jan-mar mon", "@daily", "61 * * * *", "0 0 31 2 *", "5/7 * * * 7"} {
		f.Add(seed)
	}
	base := time.Date(2026, 11, 20, 10, 7, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, expr string) {
		s, err := Parse(expr)
		if err != nil {
			return
		}
		next := s.Next(base, time.UTC)
		if !next.IsZero() && !next.After(base) {
			t.Fatalf("Next(%q) = %s does not advance", expr, next)
		}
	})
}
