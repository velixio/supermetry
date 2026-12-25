package closer

import (
	"testing"
	"time"

	"supermetry/internal/sites"
)

type oneSite struct {
	sites.Registry
	site sites.Site
}

func (r oneSite) All() []sites.Site { return []sites.Site{r.site} }

func TestDueAfterADayWithoutMidnight(t *testing.T) {
	for zone, day := range map[string]string{"America/Santiago": "2026-09-06", "America/Havana": "2026-03-08", "Atlantic/Azores": "2026-03-29", "Africa/Cairo": "2026-04-24", "Asia/Beirut": "2026-03-29"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		noon, _ := time.ParseInLocation("2006-01-02 15:04", day+" 12:00", loc)
		for due := range Due(noon, oneSite{site: sites.Site{ID: 1, TZ: loc}}, nil) {
			if want := noon.AddDate(0, 0, -1).Format(time.DateOnly); due.Format(time.DateOnly) != want {
				t.Errorf("%s at noon on %s: due is %s, want %s", zone, day, due.Format(time.DateOnly), want)
			}
		}
	}
}
