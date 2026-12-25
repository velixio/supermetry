package replay

import (
	"context"
	"testing"
	"time"
)

// The day that began at 01:00 is the last one that the setting keeps, or today.
func TestRetentionAroundADayWithoutMidnight(t *testing.T) {
	for _, today := range []string{"2026-04-24", "2026-05-24"} {
		for zone := range map[string]bool{"Africa/Cairo": true, "UTC": true} {
			t.Run(zone+" "+today, func(t *testing.T) {
				pool, store, siteID, _ := newRetentionFixture(t, 30, 1<<20)
				if _, err := pool.Exec(t.Context(), `update sites set timezone=$1`, zone); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(t.Context(), `create table replay_sessions_old partition of replay_sessions for values from ('2026-01-01') to ('2026-09-01')`); err != nil {
					t.Fatal(err)
				}
				loc, _ := time.LoadLocation(zone)
				now, _ := time.ParseInLocation("2006-01-02 15:04", today+" 12:00", loc)
				addReplaySession(t, pool, store, siteID, 1, now.AddDate(0, 0, -31), 10, nil)
				addReplaySession(t, pool, store, siteID, 2, now.AddDate(0, 0, -30), 10, nil)
				if err := RunRetention(context.Background(), pool, store, now); err != nil {
					t.Fatal(err)
				}
				assertReplaySessions(t, pool, siteID, []int64{2})
			})
		}
	}
}
