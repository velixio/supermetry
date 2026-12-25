package obslogs

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dropstats"
	"supermetry/internal/testpg"
)

func outageFixture(now time.Time) func(t *testing.T) *pgxpool.Pool {
	return func(t *testing.T) *pgxpool.Pool {
		t.Helper()
		pool, _ := testpg.New(t)
		if err := db.Migrate(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'applogs00001','App','UTC',30,'app')`); err != nil {
			t.Fatal(err)
		}
		if err := db.EnsureDailyPartitions(t.Context(), pool, "logs", now.AddDate(0, 0, -1), now.AddDate(0, 0, 1)); err != nil {
			t.Fatal(err)
		}
		return pool
	}
}

func TestRecordsSurviveAnOutage(t *testing.T) {
	now := time.Now()
	testpg.Outages(t, `select count(*), count(distinct body) from logs`, outageFixture(now),
		func(t *testing.T, pool *pgxpool.Pool, o testpg.OutageOptions) testpg.OutageWriter {
			w := NewWriter(pool, WriterConfig{MaxRecords: o.Size, Flush: 10 * time.Millisecond, Drop: func(site int32, _ time.Time, reason dropstats.Reason) {
				if site == 1 && reason == dropstats.AppNotStored {
					o.Lost()
				}
			}}, nil)
			w.stopLimit = o.StopLimit
			return testpg.OutageWriter{Add: func(i int, refused bool) bool {
				r := Record{SiteID: 1, TS: now, Observed: now, Severity: 9, Body: fmt.Sprint("line ", i), Source: SourceOTLP}
				if refused {
					r.Severity = 99
				}
				return w.Enqueue([]Record{r}) == 1
			}, Stop: w.Close}
		})
}

// The answer to the commit is lost, and the rows of one project are erased before the writer
// can ask what became of it. The batch is not stored again for that.
func TestErasedRowsDoNotRepeatTheBatch(t *testing.T) {
	now := time.Now()
	direct := outageFixture(now)(t)
	if _, err := direct.Exec(t.Context(), `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(2,1,'applogs00002','Other','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	pool, link := testpg.Linked(t, direct)
	w := NewWriter(pool, WriterConfig{Flush: 100 * time.Millisecond}, nil)
	defer w.Close()
	link.CutOff(testpg.Commit)
	var batch []Record
	for i := range 6 {
		batch = append(batch, Record{SiteID: int32(1 + i/3), TS: now, Observed: now, Severity: 9, Body: fmt.Sprint("line ", i), Source: SourceOTLP})
	}
	if w.Enqueue(batch) != 6 {
		t.Fatal("not accepted")
	}
	rows := func(site int) (n int) {
		t.Helper()
		if err := direct.QueryRow(t.Context(), `select count(*) from logs where site_id=$1`, site).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	await := func(what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	await("not committed", func() bool { return link.Cuts() == 1 && rows(1) == 3 })
	if _, err := direct.Exec(t.Context(), `delete from logs where site_id=1`); err != nil {
		t.Fatal(err)
	}
	link.Set(false)
	await("the batch is not finished", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.held == 0 && len(w.queue) == 0 })
	if a, b := rows(1), rows(2); a != 0 || b != 3 {
		t.Errorf("%d rows of the erased project, %d of the other one, want 0 and 3", a, b)
	}
}
