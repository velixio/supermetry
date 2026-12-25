package appsessions

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dropstats"
	"supermetry/internal/testpg"
)

func TestSessionsSurviveAnOutage(t *testing.T) {
	testpg.Outages(t, `select count(*), count(distinct session_hash) from app_sessions`, fixture,
		func(t *testing.T, pool *pgxpool.Pool, o testpg.OutageOptions) testpg.OutageWriter {
			w := newWriter(pool, WriterConfig{QueueSize: o.Size, FlushEvery: 10 * time.Millisecond, Drop: func(site int32, _ time.Time, reason dropstats.Reason) {
				if site == 7 && reason == dropstats.AppNotStored {
					o.Lost()
				}
			}}, nil)
			w.stopLimit = o.StopLimit
			w.start()
			return testpg.OutageWriter{Add: func(i int, refused bool) bool {
				u := upd("ok", 0)
				u.SessionHash = []byte(fmt.Sprint("session ", i))
				if refused {
					u.Release = "a\x00b"
				}
				return w.Enqueue(u)
			}, Stop: w.Close}
		})
}

// Here the partitions are there already, so the connection that writes the sessions is the
// one that falls silent.
func TestSessionsAfterASilentConnection(t *testing.T) {
	direct := fixture(t)
	pool, link := testpg.Linked(t, direct)
	if err := db.EnsureAppEventPartitions(t.Context(), direct, t0.AddDate(0, 0, -1), t0.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	w := newWriter(pool, WriterConfig{FlushEvery: 10 * time.Millisecond}, nil)
	w.partitions[time.Date(t0.Year(), t0.Month(), 1, 0, 0, 0, 0, time.UTC)] = struct{}{}
	link.SilenceAt(testpg.Commit)
	w.start()
	defer w.Close()
	if !w.Enqueue(upd("ok", 0)) {
		t.Fatal("not accepted")
	}
	for end := time.Now().Add(40 * time.Second); w.places.Load() > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the session still waits")
		}
	}
	if r := rows(t, direct); r.N != 1 {
		t.Errorf("%+v", r)
	}
}
