package detailremoval

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/query"
)

var totalTables = []string{"rollup_day", "rollup_day_dim", "cube_day", "visitor_day", "verified_page_day", "rollup_block_dim", "rollup_block_done", "rollup_month_dim", "rollup_month_done"}

const keptDays = `select string_agg(extract(day from day)||' '||reason||' '||found, ';' order by day) from detail_removal_day_kept`

func (f *fixture) closeDay(n int) {
	f.t.Helper()
	if _, err := closer.CloseDay(f.t.Context(), f.env.Pool, []int32{f.removing.ID}, day(n)); err != nil {
		f.t.Fatal(err)
	}
}

// anotherDay lets a day go by since the last look at the days that keep their visits.
func (f *fixture) anotherDay() {
	f.t.Helper()
	f.exec(`update detail_removal_day_kept set checked_at=checked_at-interval '1 day'`)
}

// longerClass makes room for raw rows from when the project kept them for a year.
func (f *fixture) longerClass() {
	f.t.Helper()
	if err := db.EnsurePartitions(f.t.Context(), f.env.Pool, day(1), day(3)); err != nil {
		f.t.Fatal(err)
	}
}

// aVisit is a counted visit of 1 October that began with a page view.
const aVisit = `(select * from sessions_closed where site_id=$1 and day='2026-10-01' and seq[1]>0 order by session_id limit 1)`

// lateRows inserts raw rows of it, seconds after its first one.
const lateRows = `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,name_id)
	select v.site_id,365,v.day,v.started_at+make_interval(secs=>n+0.123),v.visitor_id,v.session_id,%d,v.seq[1]>>2,7 from ` + aVisit + ` v, generate_series(1,3) n`

const lateEngagement = `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,engagement_ms)
	select v.site_id,365,v.day,v.started_at+interval '4.5 seconds',v.visitor_id,v.session_id,2,%d from ` + aVisit + ` v`

// Whatever is raw and not proven to be in the totals keeps its day, also when its visit was
// counted.
func TestLateRowsOfCountedVisits(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	f.longerClass()
	restore := f.keep(append(slices.Clone(totalTables), changed...)...)
	expire := func() {
		f.exec(`delete from events where site_id=$1 and local_day='2026-10-01'`, f.removing.ID)
		f.exec(`delete from sessions where site_id=$1 and local_day='2026-10-01'`, f.removing.ID)
	}
	views, events := fmt.Sprintf(lateRows, 0), fmt.Sprintf(lateRows, 1)
	const erased = `insert into profile_erasure_requests(id,site_id,profile_id,external_hash,requested_by,status,completed_at) overriding system value values (1,$1,1,sha256('x'),'user:1','done',now())`
	const listed = `insert into profile_erasure_sessions(request_id,session_id,local_day,visitor_id,first_ts,last_ts)
		select r.id,v.session_id,v.day,v.visitor_id,now(),now() from profile_erasure_requests r, ` + aVisit + ` v`
	rawRows := fmt.Sprintf(`select (select count(*) from events where site_id=%[1]s and local_day='2026-10-01')||' '||(select count(*) from sessions where site_id=%[1]s and local_day='2026-10-01')`, site)
	for name, late := range map[string]func(){
		"page views after the raw rows expired": func() { expire(); f.exec(views, f.removing.ID); f.closeDay(1) },
		"events after the raw rows expired":     func() { expire(); f.exec(events, f.removing.ID); f.closeDay(1) },
		"page views beside all raw rows":        func() { f.exec(views, f.removing.ID) },
		"a page view on a marked day": func() {
			f.run(f.job())
			f.exec(views, f.removing.ID)
			if days, _, err := f.job().Unmark(f.t.Context(), f.removing.ID, day(1), day(1), "admin"); err != nil || len(days) != 1 {
				f.t.Fatal(days, err)
			}
			if err := f.job().Continue(f.t.Context(), f.removing.ID, "admin"); err != nil {
				f.t.Fatal(err)
			}
		},
		// As many of the same pages as have expired.
		"page views in the place of others": func() {
			f.exec(`update events set ts=ts+interval '1 millisecond' where site_id=$1 and session_id=(select session_id from `+aVisit+` v)`, f.removing.ID)
		},
		"a page view twice": func() {
			f.exec(`insert into events select * from events where site_id=$1 and local_day='2026-10-01' and kind=0 limit 1`, f.removing.ID)
		},
		"a visit without events": func() {
			f.exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,pageviews) values ($1,365,777,77,'2026-10-01 10:00Z','2026-10-01 10:00Z','2026-10-01',1)`, f.removing.ID)
		},
		"a visit that went on after its day was closed": func() {
			f.exec(`update sessions set pageviews=pageviews+1 where site_id=$1 and session_id=(select session_id from `+aVisit+` v)`, f.removing.ID)
		},
		"engagement after the day was closed": func() {
			f.exec(`update sessions set engagement_ms=engagement_ms+1 where site_id=$1 and session_id=(select session_id from `+aVisit+` v)`, f.removing.ID)
		},
		"engagement after the raw rows expired": func() {
			expire()
			f.exec(fmt.Sprintf(lateEngagement, 600000), f.removing.ID)
			f.closeDay(1)
		},
		"less engagement than was counted": func() {
			f.exec(`update sessions_closed set engagement_ms=600000 where session_id=(select session_id from `+aVisit+` v)`, f.removing.ID)
			expire()
			f.exec(fmt.Sprintf(lateEngagement, 1000), f.removing.ID)
			f.closeDay(1)
		},
		"engagement beside all raw rows": func() { f.exec(fmt.Sprintf(lateEngagement, 1), f.removing.ID) },
		// An update rebuilds the steps of a visit from rows that came late, but not its numbers.
		"steps without numbers": func() {
			f.exec(`update sessions_closed set pageviews=0 where site_id=$1 and session_id=(select session_id from `+aVisit+` v)`, f.removing.ID)
			f.exec(`delete from sessions where site_id=$1 and local_day='2026-10-01'`, f.removing.ID)
			f.closeDay(1)
		},
		"a page view of another person in a visit that an erasure lists": func() {
			f.exec(erased, f.removing.ID)
			f.exec(listed, f.removing.ID)
			f.exec(views, f.removing.ID)
			f.exec(`update events set profile_id=(select max(id) from profiles where id not in (select profile_id from profile_erasure_requests)) where retention_class=365 and site_id=$1`, f.removing.ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f.t = t
			restore()
			f.exec(`delete from profile_erasure_requests`)
			late()
			raw := f.text(rawRows)
			f.run(f.job())
			f.want("kept", keptDays, "1 totals_differ events")
			if kept := f.status().Kept; len(kept) != 1 || kept[0].NotCounted == 0 {
				t.Errorf("status %+v, want visits that are not counted", kept)
			}
			f.age()
			f.run(f.job())
			f.want("finished", finishedDays, site+":2")
			f.want("raw rows", rawRows, raw)
		})
	}
	f.t = t
	// What an erasure lists, and belongs to that person or to nobody, is no reason.
	restore()
	f.exec(`delete from profile_erasure_requests`)
	f.exec(erased, f.removing.ID)
	f.exec(listed, f.removing.ID)
	f.exec(views, f.removing.ID)
	f.run(f.job())
	f.want("marked beside late rows of an erased person", markedDays, site+":1 "+site+":2")
}

// Days that nothing is wrong with become final, whichever version has closed them.
func TestOrdinaryDaysBecomeFinal(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	restore := f.keep(append(slices.Clone(totalTables), append([]string{"rollup_state"}, changed...)...)...)
	for _, kind := range []string{"0", "1", "2 and engagement_ms>0"} {
		if f.text(`select count(*) from events where site_id=$1 and kind=`+kind+` and local_day<'2026-10-03'`, f.removing.ID) == "0" {
			t.Fatalf("no events of kind %s", kind)
		}
	}
	old := func() {
		f.exec(`update sessions_closed set seq_at=null`)
		f.exec(`update custom_closed set session_id=null`)
	}
	expire := func(what string) {
		f.exec(`delete from events where ` + what)
		f.exec(`delete from sessions where ` + what)
	}
	for name, do := range map[string]func(){
		"with all raw rows":                   func() {},
		"with a part of the raw rows":         func() { expire(`local_day<'2026-10-03' and session_id%2=0`) },
		"without raw rows":                    func() { expire(`true`) },
		"of an old version, without raw rows": func() { old(); expire(`true`) },
		"of an old version, after an update":  func() { old(); f.update() },
	} {
		t.Run(name, func(t *testing.T) {
			f.t = t
			restore()
			do()
			f.run(f.job())
			f.want("kept", keptDays, "")
			f.want("marked", markedDays, site+":1 "+site+":2")
			f.age()
			f.run(f.job())
			f.want("finished", finishedDays, site+":1 "+site+":2")
		})
	}
	f.t = t
	// Raw rows that nothing proves to be counted.
	restore()
	old()
	f.run(f.job())
	f.want("kept without the times of an old version", keptDays, "1 totals_differ events;2 totals_differ events")
}

// update rebuilds the closed days as the first start of a newer version does.
func (f *fixture) update() {
	f.t.Helper()
	f.exec(`update rollup_state set layout_version='older', dimension_set='{}', counter_set='{}'`)
	if _, err := closer.NewRollupBackfill(f.env.Pool, query.CurrentRollupLayout(), nil).Run(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

// A visit over midnight is counted on the day it began. When that day is finished, its raw rows
// of the other day are still known to be counted, and a late one is still known not to be.
func TestVisitsOverMidnight(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	f.longerClass()
	const aPath = `(select min(entry_path) as path from sessions_closed where site_id=$1 and entry_path>0) p`
	const visit = `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events) select $1,365,%d,%[1]d,'%s','%s','%s',path,path,2,1 from ` + aPath
	const step = `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,name_id) select $1,365,'%s','%s',%d,%[3]d,%d,path,%d from ` + aPath
	const engagement = `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,engagement_ms) values ($1,365,'%s','%s',%d,%[3]d,2,%d)`
	const engaged = `update sessions set engagement_ms=%[2]d where site_id=$1 and session_id=%[1]d`
	for _, sql := range []string{
		// One goes on after midnight.
		fmt.Sprintf(visit, 777, "2026-10-01 23:50Z", "2026-10-02 00:10Z", "2026-10-01"),
		fmt.Sprintf(step, "2026-10-01", "2026-10-01 23:50Z", 777, 0, 0),
		fmt.Sprintf(step, "2026-10-02", "2026-10-02 00:05Z", 777, 0, 0),
		fmt.Sprintf(step, "2026-10-02", "2026-10-02 00:10Z", 777, 1, 7),
		// The other began after it, and a page view from before arrived later.
		fmt.Sprintf(visit, 778, "2026-10-02 00:01Z", "2026-10-02 00:03Z", "2026-10-02"),
		fmt.Sprintf(step, "2026-10-01", "2026-10-01 23:59Z", 778, 0, 0),
		fmt.Sprintf(step, "2026-10-02", "2026-10-02 00:01Z", 778, 0, 0),
		fmt.Sprintf(step, "2026-10-02", "2026-10-02 00:03Z", 778, 1, 7),
		fmt.Sprintf(engaged, 777, 30), fmt.Sprintf(engagement, "2026-10-01", "2026-10-01 23:51Z", 777, 10), fmt.Sprintf(engagement, "2026-10-02", "2026-10-02 00:06Z", 777, 20),
		fmt.Sprintf(engaged, 778, 30), fmt.Sprintf(engagement, "2026-10-01", "2026-10-01 23:59:30Z", 778, 10), fmt.Sprintf(engagement, "2026-10-02", "2026-10-02 00:02Z", 778, 20),
		// The third has no page view or event, so no total has it, and the fourth ended before midnight.
		fmt.Sprintf(visit, 779, "2026-10-01 23:55Z", "2026-10-02 00:05Z", "2026-10-01"), `update sessions set pageviews=0, events=0 where site_id=$1 and session_id=779`,
		fmt.Sprintf(engaged, 779, 5), fmt.Sprintf(engagement, "2026-10-02", "2026-10-02 00:05Z", 779, 5),
		fmt.Sprintf(visit, 780, "2026-10-01 23:55Z", "2026-10-01 23:56Z", "2026-10-01"), `update sessions set pageviews=1, events=0 where site_id=$1 and session_id=780`,
		fmt.Sprintf(step, "2026-10-01", "2026-10-01 23:55Z", 780, 0, 0),
	} {
		f.exec(sql, f.removing.ID)
	}
	f.closeDay(1)
	f.closeDay(2)
	restore := f.keep(append(slices.Clone(totalTables), changed...)...)
	for first, second := range map[int]int{1: 2, 2: 1} {
		lates := map[string]string{
			"nothing":     "",
			"a page view": fmt.Sprintf(`insert into events select (jsonb_populate_record(e, jsonb_build_object('ts',ts+interval '1 second'))).* from events e where site_id=$1 and session_id=%d and kind=0 and local_day='2026-10-0%d' limit 1`, 776+first, second),
			"engagement":  fmt.Sprintf(engagement, fmt.Sprintf("2026-10-0%d", second), fmt.Sprintf("2026-10-0%d 12:00Z", second), 776+first, 1),
		}
		if first == 1 {
			lates["engagement of a visit that had nothing there"] = fmt.Sprintf(engagement, "2026-10-02", "2026-10-02 00:10Z", 780, 1)
		}
		for name, late := range lates {
			t.Run(fmt.Sprintf("%d October first, late: %s", first, name), func(t *testing.T) {
				f.t = t
				restore()
				fault := func(by string) {
					f.exec(fmt.Sprintf(`update rollup_day set pageviews=pageviews%s where site_id=%s and day='2026-10-0%d'`, by, site, second))
				}
				fault("+1") // holds the other day
				f.run(f.job())
				f.age()
				f.run(f.job())
				f.want("finished", finishedDays, fmt.Sprintf("%s:%d", site, first))
				fault("-1")
				if late != "" {
					f.exec(late, f.removing.ID)
				}
				f.anotherDay()
				f.run(f.job())
				if late != "" {
					f.want("kept", keptDays, fmt.Sprintf("%d totals_differ events", second))
					if kept := f.status().Kept; len(kept) != 1 || kept[0].NotCounted != 1 {
						t.Errorf("status %+v, want 1 visit", kept)
					}
					return
				}
				f.want("kept", keptDays, "")
				f.age()
				f.run(f.job())
				f.want("finished", finishedDays, site+":1 "+site+":2")
				f.want("proofs", `select count(*) from detail_removal_counted`, "0")
				f.want("raw rows", `select count(*) from events where session_id between 777 and 780`, "0")
			})
		}
	}
}

// The raw rows that a finished day had of a visit of the next day are gone. As many late ones in
// their place must not make the next day look complete when it is closed again.
func TestDayNextToAFinishedOneIsClosedAgain(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	f.longerClass()
	const visit = `(select * from sessions_closed where site_id=$1 and day='2026-10-02' and seq[1]>0 order by session_id limit 1) v`
	const step = `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id) select site_id,365,'%s','%s',visitor_id,session_id,0,entry_path from ` + visit
	f.exec(`update sessions set pageviews=pageviews+1 where session_id=(select session_id from `+visit+`)`, f.removing.ID)
	f.exec(fmt.Sprintf(step, "2026-10-01", "2026-10-01 23:59Z"), f.removing.ID)
	f.closeDay(2)
	const before = `select count(*) from sessions_closed where day='2026-10-02' and '2026-10-01 23:59Z'=any(seq_at)`
	f.want("counted", before, "1")
	fault := `update rollup_day set pageviews=pageviews%s where day='2026-10-02' and site_id=` + site
	f.exec(fmt.Sprintf(fault, "+1")) // holds the second day
	f.run(f.job())
	f.age()
	f.run(f.job())
	f.want("finished", finishedDays, site+":1")
	f.exec(fmt.Sprintf(fault, "-1"))
	f.exec(fmt.Sprintf(step, "2026-10-02", "2026-10-02 23:00Z"), f.removing.ID)
	totals := `select string_agg(r::text,',' order by r::text) from rollup_day_dim r where day='2026-10-02' and site_id=` + site
	want := f.text(totals)
	f.closeDay(2)
	f.want("counted after the day was closed again", before, "1")
	f.want("totals after the day was closed again", totals, want)
	f.anotherDay()
	f.run(f.job())
	f.want("kept", keptDays, "2 totals_differ events")
	// An update reads the raw rows, too.
	f.update()
	f.want("counted after an update", before, "1")
	f.want("totals after an update", totals, want)
}

// storedSetting keeps the setting in the row of the project, as the contract of Deps.Setting
// has it.
func (f *fixture) storedSetting() {
	f.deps.Setting = func(ctx context.Context, tx pgx.Tx, siteID int32) (setting Setting, err error) {
		err = tx.QueryRow(ctx, `select coalesce((settings->>'only_totals')::boolean,false) from sites where id=$1`, siteID).Scan(&setting.On)
		return setting, err
	}
}

const ownerRemoves = `update sites set retention_class=7, settings=settings||'{"only_totals":true}'`

var ownerKeeps = map[string]string{
	"the switch goes off":       `update sites set settings=settings-'only_totals'`,
	"a longer retention period": `update sites set retention_class=365`,
}

// The owner chooses to keep the visits while a server is on its way to delete them.
func TestSettingsRightBeforeTheDeletion(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	f.storedSetting()
	restore := f.keep(changed...)
	marked := func() {
		f.exec(ownerRemoves)
		restore()
		f.run(f.job())
		f.age()
	}
	for name, change := range ownerKeeps {
		// In the test of the storage.
		marked()
		visits := f.text(visitsLeft)
		job, once := f.job(), sync.Once{}
		job.Blobs = watched{f.deps.Blobs, func() { once.Do(func() { f.exec(change) }) }}
		f.run(job)
		f.want(name+": visits", visitsLeft, visits)
		f.want(name+": begun", `select count(began_at) from detail_removal_day`, "0")
		f.want(name+": state", heldUp, site+":held_by_setting:0")

		// While a day begins, the change waits until that is stored.
		marked()
		blocker, err := f.env.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := blocker.Exec(t.Context(), `lock table visitor_day in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- f.job().Run(context.WithoutCancel(t.Context())) }()
		f.waitFor(`select exists (select 1 from pg_locks where relation='visitor_day'::regclass and not granted)`)
		err = pgx.BeginFunc(t.Context(), f.env.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local lock_timeout='300ms'`); err != nil {
				t.Fatal(err)
			}
			_, err := tx.Exec(t.Context(), change)
			return err
		})
		if err == nil {
			t.Errorf("%s: it was stored while a day began by the earlier settings", name)
		}
		if err := blocker.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fixture) waitFor(sql string) {
	f.t.Helper()
	for deadline := time.Now().Add(time.Minute); f.text(sql) != "true"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.t.Fatalf("still not: %s", sql)
		}
	}
}

// The same right before a mark: it waits for a lock, and meanwhile the owner chooses.
func TestSettingsRightBeforeTheMark(t *testing.T) {
	f := newFixture(t)
	f.storedSetting()
	background := context.WithoutCancel(t.Context())
	for name, change := range ownerKeeps {
		f.exec(ownerRemoves)
		job, once, changed := f.job(), sync.Once{}, make(chan error, 1)
		job.Reports = disturbedReports{f.deps.Reports, func() {}, func() {
			once.Do(func() {
				blocker, err := f.env.Pool.Begin(background)
				if err == nil {
					err = closer.LockRollupRefresh(background, blocker)
				}
				if err != nil {
					changed <- err
					return
				}
				go func() {
					defer func() { _ = blocker.Rollback(background) }()
					for waits, deadline := false, time.Now().Add(time.Minute); !waits; time.Sleep(5 * time.Millisecond) {
						if err := f.env.Pool.QueryRow(background, `select exists (select 1 from pg_locks where locktype='advisory' and not granted and database=(select oid from pg_database where datname=current_database()))`).Scan(&waits); err != nil {
							changed <- err
							return
						}
						if time.Now().After(deadline) {
							changed <- fmt.Errorf("no mark waits for the lock")
							return
						}
					}
					_, err := f.env.Pool.Exec(background, change)
					changed <- err
				}()
			})
		}}
		f.run(job)
		if err := <-changed; err != nil {
			t.Fatal(err)
		}
		f.want(name+": marked", markedDays, "")
		f.want(name+": totals", `select count(*) from detail_totals_day`, "0")
	}
}

// Of a month or a block that holds the day, a person has seen the numbers, too.
func TestAcceptedMonthsAndBlocks(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	f.exec(`insert into rollup_month_done(site_id,month) values ($1,'2026-10-01')`, f.removing.ID)
	for n := range 14 { // 28 September to 1 October are a block of four days
		f.closeDay(n - 2)
	}
	restore := f.keep(append(slices.Clone(totalTables), changed...)...)
	const first = `select count(*) from detail_removal_day where day='2026-10-01'`
	for table, where := range map[string]string{
		"rollup_month_dim": ` where site_id=` + site,
		"rollup_block_dim": ` where site_id=` + site + ` and k=2 and '2026-10-01'::date between start_day and start_day+3`,
	} {
		if f.text(`select count(*) from `+table+where) == "0" {
			t.Fatalf("no rows in %s", table)
		}
		accept := func() int {
			t.Helper()
			days, err := f.job().AcceptTotals(t.Context(), f.removing.ID, day(1), day(1), "admin")
			if err != nil {
				t.Fatal(err)
			}
			return days
		}
		for _, late := range []bool{false, true} { // after the person has accepted
			restore()
			f.exec(`update ` + table + ` set visits=visits+1` + where + ` and ctid=(select min(ctid) from ` + table + where + `)`)
			f.run(f.job())
			if kept := f.text(keptDays); !strings.HasPrefix(kept, "1 totals_differ "+table) {
				t.Fatalf("%s: kept %q", table, kept)
			}
			if late {
				if days := accept(); days != 1 {
					t.Fatalf("%s: %d days accepted, want 1", table, days)
				}
			}
			f.exec(`delete from ` + table + where)
			if !late {
				if days := accept(); days != 0 {
					t.Errorf("%s: %d days accepted that nobody has seen so", table, days)
				}
			}
			f.run(f.job())
			f.want(fmt.Sprintf("%s, accepted before %t: marked", table, late), first, "0")
			// As it is now, it can be accepted.
			f.anotherDay()
			f.run(f.job())
			if days := accept(); days != 1 {
				t.Errorf("%s: %d days accepted after the next look, want 1", table, days)
			}
			f.run(f.job())
			f.want(table+": marked after the next look", first, "1")
		}
	}
}

// countedReports counts the comparisons of each project.
type countedReports struct {
	Reports
	written map[int32]int
}

func (r countedReports) WriteDetailTotals(ctx context.Context, siteID int32, day time.Time) (int, error) {
	r.written[siteID]++
	return r.Reports.WriteDetailTotals(ctx, siteID, day)
}

// A project whose days keep their visits does not hold up another one, however little a run does.
func TestNoProjectHoldsUpAnother(t *testing.T) {
	f := newFixture(t)
	site, other := f.removing, f.other
	if site.ID > other.ID {
		site, other = other, site
	}
	f.deps.Projects = func(context.Context) ([]int32, error) { return []int32{site.ID, other.ID}, nil }
	f.deps.Setting = func(context.Context, pgx.Tx, int32) (Setting, error) { return Setting{On: true}, nil }
	f.exec(`update rollup_day set visits=visits+1 where site_id=$1 and day<'2026-10-03'`, site.ID)
	reports := countedReports{f.deps.Reports, map[int32]int{}}
	f.deps.Reports = reports
	runs := func(n int) {
		t.Helper()
		for range n {
			job := f.job()
			job.runWAL = 1
			if err := job.Run(t.Context()); err != nil && err.Error() != "run again" {
				t.Fatal(err)
			}
		}
	}
	runs(6)
	f.want("marked", markedDays, fmt.Sprintf("%d:1 %[1]d:2", other.ID))
	if reports.written[site.ID] != 2 {
		t.Errorf("the 2 days that keep their visits were compared %d times in a day", reports.written[site.ID])
	}
	f.want("state", fmt.Sprintf(`select reason||' '||days_kept from detail_removal where site_id=%d`, site.ID), "totals_differ 2")
	// What is due goes before any comparison.
	f.age()
	f.anotherDay()
	runs(1)
	f.want("begun", `select count(began_at) from detail_removal_day`, "1")
	if reports.written[site.ID] != 2 {
		t.Error("a day was compared before a due one was deleted")
	}
	// A day that was closed again does not have to wait.
	f.exec(`update detail_removal_day_kept set checked_at=clock_timestamp()`)
	f.exec(`update day_close set version=version+1 where site_id=$1 and day='2026-10-02'`, site.ID)
	f.run(f.job())
	if reports.written[site.ID] != 3 {
		t.Errorf("%d comparisons, want one more for the day that was closed again", reports.written[site.ID])
	}
}

// A day whose only rows are raw ones of engagement keeps imported numbers away until they are gone.
func TestImportedNumbersAfterEngagementIsGone(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	engine := f.deps.Reports.(*query.Engine)
	for _, sql := range []string{
		`insert into day_close(site_id,day,status,version) values ($1,'2026-09-28','done',1),($1,'2026-09-29','done',1)`,
		`delete from events where site_id=$1 and local_day<'2026-10-01'`,
		`delete from sessions where site_id=$1 and local_day<'2026-10-01'`,
		`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,engagement_ms) values ($1,30,'2026-09-28','2026-09-28 10:00Z',1,2,2,5)`,
		`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,engagement_ms) values ($1,30,2,1,'2026-09-28 10:00Z','2026-09-28 10:00Z','2026-09-28',5)`,
		`insert into custom_closed(site_id,day,session_id,visitor_id,name_id,path_id) values ($1,'2026-09-29',3,1,1,1)`,
		`with i as (insert into imports(site_id,source,status,file_name) values ($1,'plausible','completed','a.zip') returning id)
			insert into imported_day(site_id,import_id,day,visitors,visits,pageviews,bounces,visit_duration_s) select $1,id,day,500,500,500,0,0 from i, unnest(array['2026-09-28','2026-09-29']::date[]) day`,
	} {
		f.exec(sql, f.removing.ID)
	}
	check := func(when, engagement string) {
		t.Helper()
		var got []string
		for _, date := range []string{"2026-09-28", "2026-09-29"} {
			at, _ := time.Parse(time.DateOnly, date)
			response, err := engine.Query(t.Context(), api.QueryRequest{SiteId: f.removing.ID, Metrics: []api.Metric{api.Visits}, DateRange: &api.DateRange{From: openapi_types.Date{Time: at}, To: openapi_types.Date{Time: at}}})
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprint(response.Totals["visits"]))
		}
		if want := []string{engagement, "0"}; !slices.Equal(got, want) {
			t.Errorf("%s: %v visits, want %v", when, got, want)
		}
	}
	check("before the mark", "0")
	f.run(f.job())
	f.want("marked", markedDays, site+":28 "+site+":29 "+site+":1 "+site+":2")
	check("after the mark", "0")
	versions := f.text(`select sum(version) from day_close where site_id=` + site)
	f.age()
	f.run(f.job())
	f.want("finished", `select count(finished_at) from detail_removal_day`, "4")
	check("after the deletion", "500")
	if f.text(`select sum(version) from day_close where site_id=`+site) == versions {
		t.Error("another server would go on with cached answers")
	}
}

// An administrator has a day closed again while the job is about to delete the visits of the next
// one: raw rows of a visit over midnight must not go while they are counted.
func TestNoDayBeginsWhileOneBesideItIsClosed(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	f.longerClass()
	const path = `(select min(entry_path) from sessions_closed where site_id=$1 and entry_path>0)`
	f.exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events) values ($1,365,777,777,'2026-10-01 23:50Z','2026-10-02 00:10Z','2026-10-01',`+path+`,`+path+`,2,1)`, f.removing.ID)
	f.exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,name_id,revenue_micros,revenue_currency) values
		($1,365,'2026-10-01','2026-10-01 23:50Z',777,777,0,`+path+`,0,0,null), ($1,365,'2026-10-02','2026-10-02 00:05Z',777,777,0,`+path+`,0,0,null),
		($1,365,'2026-10-02','2026-10-02 00:10Z',777,777,1,`+path+`,(select id from dict where kind=7 and value='Purchase'),5000000,'EUR')`, f.removing.ID)
	f.closeDay(1)
	f.closeDay(2)
	const counted = `select (select cardinality(seq) from sessions_closed where session_id=777)||' '||(select coalesce(sum(revenue_micros),0) from custom_closed where session_id=777)`
	f.want("before", counted, "3 5000000")
	views := `select sum(pageviews) from rollup_day_dim where dim=1 and day='2026-10-01' and site_id=` + site
	before := f.text(views)
	f.exec(`update rollup_day set pageviews=pageviews+1 where site_id=$1 and day='2026-10-01'`, f.removing.ID) // holds the first day
	f.run(f.job())
	f.want("marked", markedDays, site+":2")
	f.age()

	background := context.WithoutCancel(t.Context())
	blocker, err := f.env.Pool.Begin(background)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := blocker.Exec(background, `select 1 from rollup_day where site_id=$1 and day='2026-10-01' for update`, f.removing.ID); err != nil {
		t.Fatal(err)
	}
	closed, ran := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := closer.CloseDay(background, f.env.Pool, []int32{f.removing.ID}, day(1))
		closed <- err
	}()
	f.waitFor(`select exists (select 1 from pg_locks where not granted and locktype='transactionid')`)
	go func() { ran <- f.job().Run(background) }()
	const waits = `select exists (select 1 from pg_locks where locktype='advisory' and not granted and database=(select oid from pg_database where datname=current_database()))`
	for deadline := time.Now().Add(time.Minute); f.text(waits) != "true" && len(ran) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the job neither waits nor ends")
		}
	}
	if err := errors.Join(blocker.Rollback(background), <-closed, <-ran); err != nil {
		t.Fatal(err)
	}
	f.want("after", counted, "3 5000000")
	f.want("page views", views, before)
	f.want("finished", finishedDays, site+":2")
}

// Late rows that somebody has asked to be counted are counted before the visits of a day beside
// them go: afterwards they could not be.
func TestDaysToCloseAgainComeFirst(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	f.longerClass()
	f.exec(fmt.Sprintf(lateRows, 0), f.removing.ID)
	f.exec(`update sessions set pageviews=pageviews+3 where site_id=$1 and session_id=(select session_id from `+aVisit+` v)`, f.removing.ID)
	f.run(f.job())
	f.want("kept", keptDays, "1 totals_differ events")
	f.age()
	if days, err := f.job().CloseAgain(t.Context(), f.removing.ID, day(1), day(1), "admin"); err != nil || days != 1 {
		t.Fatal(days, err)
	}
	const begun = `select count(began_at) from detail_removal_day`
	views := `select sum(pageviews) from rollup_day where day='2026-10-01' and site_id=` + site
	before := f.text(views)
	f.run(f.job())
	f.want("begun before the day beside it is closed again", begun, "0")
	if days := f.status().ToClose; len(days) != 1 || !days[0].Equal(day(1)) {
		t.Errorf("status shows %v to close, want 1 October", days)
	}
	f.closeDay(1)
	f.want("the late page views", `select (`+views+`)-`+before, "3")
	f.run(f.job())
	f.want("marked", markedDays, site+":1 "+site+":2")
	f.want("finished", finishedDays, site+":2")

	// One that is never closed: it can be seen in every run what the due day waits for.
	f.age()
	f.exec(`insert into dirty_day(site_id,day,reason) values ($1,'2026-10-03','test')`, f.removing.ID)
	for range 3 {
		f.run(f.job())
		f.want("begun", begun, "1")
		f.want("state", heldUp, site+":day_waits:0")
		if days := f.status().ToClose; len(days) != 1 || !days[0].Equal(day(3)) {
			t.Errorf("status shows %v to close, want 3 October", days)
		}
	}
	f.exec(`delete from dirty_day`)
	f.run(f.job())
	f.want("finished", finishedDays, site+":1 "+site+":2")
	if days := f.status().ToClose; len(days) != 0 {
		t.Errorf("status shows %v to close", days)
	}
}

// A setting that cannot be read holds only its own project.
func TestSettingThatCannotBeRead(t *testing.T) {
	for _, first := range []bool{false, true} {
		f := newFixture(t)
		good, bad := f.removing.ID, f.other.ID
		if first {
			good, bad = bad, good
		}
		f.deps.Projects = func(context.Context) ([]int32, error) { return []int32{good, bad}, nil }
		f.deps.Setting = func(ctx context.Context, tx pgx.Tx, siteID int32) (Setting, error) {
			if siteID == bad {
				_, err := tx.Exec(ctx, `select 'no'::boolean, 'nonsense'::boolean`)
				return Setting{}, err
			}
			return Setting{On: true}, nil
		}
		if err := f.job().Run(t.Context()); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("project %d: ", bad)) {
			t.Errorf("%v; want an error that names project %d", err, bad)
		}
		f.want("marked", markedDays, fmt.Sprintf("%d:1 %[1]d:2", good))
		f.want("state", fmt.Sprintf(`select reason from detail_removal where site_id=%d`, bad), "failed")
	}
}

// A page view that came late, in the place of a raw one that is gone, is not counted for it.
func TestClosingAgainKeepsCountedSteps(t *testing.T) {
	f := newFixture(t)
	const visit = `(select session_id from sessions_closed where site_id=$1 and day='2026-10-01' and pageviews>1 order by session_id limit 1)`
	f.exec(`update events set ts=ts+interval '1 second', path_id=(select max(entry_path) from sessions_closed where entry_path<>path_id)
		where kind=0 and session_id=`+visit+` and ts=(select min(ts) from events where kind=0 and session_id=`+visit+`)`, f.removing.ID)
	// A project without verified pages, which have a check of their own.
	f.exec(`update events set path_policy_id='', path_sanitizer_version=0`)
	f.exec(`delete from verified_page_sessions`)
	f.exec(`delete from verified_page_day`)
	totals := `select string_agg(r::text,',' order by r::text) from rollup_day_dim r where day='2026-10-01' and site_id=` + f.removing.String()
	want := f.text(totals)
	f.closeDay(1)
	f.want("totals after the day was closed again", totals, want)
	f.update()
	f.want("totals after an update", totals, want)
	f.run(f.job())
	f.want("kept", keptDays, "1 totals_differ events")
}

// Proofs go with the raw rows that they are for, whatever holds the days.
func TestProofsWithoutRawRows(t *testing.T) {
	f := newFixture(t)
	f.longerClass()
	f.exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id) select site_id,365,'2026-10-02','2026-10-02 00:01Z',visitor_id,session_id,0,entry_path from `+aVisit+` v`, f.removing.ID)
	f.exec(`update sessions set pageviews=pageviews+1 where session_id=(select session_id from `+aVisit+` v)`, f.removing.ID)
	f.closeDay(1)
	if err := closer.KeepProofs(t.Context(), f.env.Pool, f.removing.ID, day(1)); err != nil {
		t.Fatal(err)
	}
	f.deps.Projects = func(context.Context) ([]int32, error) { return nil, nil }
	f.deps.Setting = nil
	const proofs = `select count(*) from detail_removal_counted`
	f.run(f.job())
	f.want("proofs beside raw rows", proofs, "2")
	f.exec(`delete from events where local_day='2026-10-02'`)
	f.run(f.job())
	f.want("proofs without raw rows", proofs, "0")
}

// wrongOn has a fault in a report of the days it names.
type wrongOn struct {
	Reports
	days []string
}

func (r wrongOn) CompareReports(ctx context.Context, siteID int32, day time.Time, accepted ...string) ([]string, int, error) {
	if slices.Contains(r.days, day.Format(time.DateOnly)) {
		return []string{"goal", "summary"}, 1, nil
	}
	return r.Reports.CompareReports(ctx, siteID, day, accepted...)
}

// A day whose reports differ holds only itself, and a person can decide about it. Three in a row
// hold the project.
func TestReportsThatDifferHoldTheirDay(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	right := f.deps.Reports
	f.exec(`insert into day_close(site_id,day,status,version) values ($1,'2026-09-29','done',1),($1,'2026-09-30','done',1)`, f.removing.ID)
	f.exec(`insert into custom_closed(site_id,day,session_id,visitor_id,name_id,path_id) values ($1,'2026-09-29',3,1,1,1),($1,'2026-09-30',4,1,1,1)`, f.removing.ID)
	restore := f.keep(append(slices.Clone(totalTables), changed...)...)
	accept := func(want int) {
		t.Helper()
		if days, err := f.job().AcceptTotals(t.Context(), f.removing.ID, day(1), day(1), "admin"); err != nil || days != want {
			t.Fatalf("%d days accepted, %v; want %d", days, err, want)
		}
	}

	f.deps.Reports = wrongOn{right, []string{"2026-09-29", "2026-09-30", "2026-10-01"}}
	f.run(f.job())
	f.want("marked after three in a row", markedDays, "")
	f.want("state after three in a row", heldUp, site+":reports_differ:4")

	restore()
	f.deps.Reports = wrongOn{right, []string{"2026-10-01"}}
	f.run(f.job())
	f.want("marked", markedDays, site+":29 "+site+":30 "+site+":2")
	f.want("kept", keptDays, "1 reports_differ goal, summary")
	accept(1)
	f.exec(`update rollup_day set visits=visits+1 where site_id=$1 and day='2026-10-01'`, f.removing.ID)
	f.run(f.job())
	f.want("kept after a change", `select reason||' '||found||' '||coalesce(accepted_by,'-') from detail_removal_day_kept`, "totals_differ rollup_day -")
	// Both at once: first the totals, then all of it.
	accept(1)
	f.run(f.job())
	f.want("kept for both", `select reason||' '||found||' '||coalesce(accepted_by,'-') from detail_removal_day_kept`, "reports_differ rollup_day, goal, summary -")
	accept(1)
	f.run(f.job())
	f.want("who", `select marked_by from detail_removal_day where day='2026-10-01'`, "admin")

	// Accepted were two reports, and now it is one more, or one less.
	for _, now := range [][]string{{"goal"}, {"goal", "summary", "time"}} {
		restore()
		f.run(f.job())
		accept(1)
		job := f.job()
		job.Reports = named{right, now}
		f.run(job)
		f.want("marked with others than accepted", `select count(*) from detail_removal_day where day='2026-10-01'`, "0")
	}

	// A visit that an early version has stored twice, whose raw rows are gone.
	restore()
	f.deps.Reports = right
	f.exec(`update sessions_closed set seq=seq||seq, seq_at=seq_at||seq_at, seq_engage=seq_engage||seq_engage, seq_scroll=seq_scroll||seq_scroll where site_id=$1 and day='2026-10-01'`, f.removing.ID)
	f.exec(`insert into sessions_closed select * from sessions_closed where site_id=$1 and day='2026-10-01'`, f.removing.ID)
	f.exec(`delete from events where local_day='2026-10-01'`)
	f.exec(`delete from sessions where local_day='2026-10-01'`)
	f.closeDay(1)
	f.run(f.job())
	f.want("kept, stored twice", `select extract(day from day)||' '||reason from detail_removal_day_kept`, "1 reports_differ")
	f.want("marked beside it", markedDays, site+":29 "+site+":30 "+site+":2")
	accept(1)
	f.run(f.job())
	f.want("marked", markedDays, site+":29 "+site+":30 "+site+":1 "+site+":2")
	f.age()
	f.run(f.job())
	f.want("finished", finishedDays, site+":29 "+site+":30 "+site+":1 "+site+":2")
}

// named has the same fault every day.
type named struct {
	Reports
	reports []string
}

func (r named) CompareReports(context.Context, int32, time.Time, ...string) ([]string, int, error) {
	return r.reports, 1, nil
}

// A person has accepted that the reports differ. The stored totals still have to be there when the
// day is marked: a second server can clean up between the comparison and the mark.
func TestAcceptedReportsNeedTheirTotals(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	// Each visit is stored twice, as an early version could.
	f.exec(`insert into sessions_closed select * from sessions_closed where site_id=$1 and day='2026-10-01'`, f.removing.ID)
	f.exec(`delete from events where local_day='2026-10-01'`)
	f.exec(`delete from sessions where local_day='2026-10-01'`)
	f.closeDay(1)
	f.run(f.job())
	f.want("kept", `select extract(day from day)||' '||reason from detail_removal_day_kept`, "1 reports_differ")
	if days, err := f.job().AcceptTotals(t.Context(), f.removing.ID, day(1), day(1), "admin"); err != nil || days != 1 {
		t.Fatal(days, err)
	}
	restore := f.keep(changed...)
	const totals = `select count(*) from detail_totals_day where day='2026-10-01'`
	f.run(f.job())
	written := f.text(totals)
	if written == "0" {
		t.Fatal("the undisturbed day has no totals")
	}
	cleanUp := func() {
		if err := closer.DeleteLeftTotals(t.Context(), f.env.Pool); err != nil {
			t.Error(err)
		}
	}
	for _, always := range []bool{false, true} {
		restore()
		do, once := cleanUp, sync.Once{}
		if !always {
			do = func() { once.Do(cleanUp) }
		}
		job := f.job()
		job.Reports = disturbedReports{f.deps.Reports, func() {}, do}
		f.run(job)
		if always {
			f.want("marked without totals", markedDays, site+":2")
		} else { // the second try has written them again
			f.want("marked", markedDays, site+":1 "+site+":2")
			f.want("totals", totals, written)
		}
		f.age()
		f.run(f.job())
		f.want("finished days without totals", `select count(*) from detail_removal_day r where finished_at is not null and not exists (select 1 from detail_totals_day t where t.site_id=r.site_id and t.day=r.day and t.kind='total')`, "0")
		f.want("lost events", `select count(*) from detail_removal_day r where day='2026-10-01' and finished_at is not null and (select count(*) from detail_totals_day t where t.site_id=r.site_id and t.day=r.day)<>`+written, "0")
	}
}

func TestRemovalWithWebVitals(t *testing.T) {
	f := newFixture(t)
	f.longerClass()
	site := f.removing.String()
	f.exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events)
		select $1,365,777,777,v.started_at,v.started_at,v.day,v.entry_path,v.entry_path,1,0 from `+aVisit+` v`, f.removing.ID)
	f.exec(`insert into events(site_id,retention_class,session_id,visitor_id,local_day,ts,kind,path_id,name_id)
		select site_id,365,777,777,local_day,start,k,entry_path,case when k=0 then 0 else (select id from dict where kind=7 and value='Web Vitals') end
		from sessions, generate_series(0,1) k where site_id=$1 and session_id=777`, f.removing.ID)
	// A listed step without a raw row makes engagement doubtful. Web Vitals must not.
	f.exec(`update sessions set engagement_ms=5000 where site_id=$1 and session_id=777`, f.removing.ID)
	f.exec(`insert into events(site_id,retention_class,session_id,visitor_id,local_day,ts,kind,path_id,engagement_ms)
		select site_id,365,777,777,local_day,start,2,entry_path,5000 from sessions where site_id=$1 and session_id=777`, f.removing.ID)
	restore := f.keep(append(slices.Clone(totalTables), append([]string{"rollup_state"}, changed...)...)...)
	for _, tc := range []struct {
		name      string
		old, late bool
	}{
		{"new", false, false}, {"old", true, false},
		{"new with late event", false, true}, {"old with late event", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.t = t
			restore()
			if tc.old {
				f.exec(`update sessions set events=1 where site_id=$1 and session_id=777`, f.removing.ID)
			}
			f.closeDay(1)
			if tc.old {
				f.listVitals()
			}
			if tc.late {
				f.exec(`insert into events(site_id,retention_class,session_id,visitor_id,local_day,ts,kind,path_id,name_id)
					select site_id,365,777,777,local_day,start,1,entry_path,(select min(id) from dict where kind=7 and value<>'Web Vitals')
					from sessions where site_id=$1 and session_id=777`, f.removing.ID)
				f.update()
			}
			want := site + ":1 " + site + ":2"
			if tc.late {
				want = site + ":2"
			}
			f.run(f.job())
			f.want("marked", markedDays, want)
			f.age()
			f.run(f.job())
			f.want("finished", finishedDays, want)
			if tc.late {
				f.want("kept", keptDays, "1 totals_differ events")
				f.want("raw details", `select count(*) from events where site_id=`+site+` and session_id=777`, "4")
			} else {
				f.want("raw details", `select count(*) from events where site_id=`+site+` and session_id=777`, "0")
			}
		})
	}
}

// listVitals puts the Web Vitals of visits into their steps, as versions up to 0.2.4 did.
func (f *fixture) listVitals() {
	f.t.Helper()
	f.exec(`update sessions_closed c set seq=seq||array[-e.name_id], seq_at=seq_at||e.ts, seq_engage=seq_engage||array[0], seq_scroll=seq_scroll||array[0::smallint]
		from events e where c.site_id=$1 and c.day='2026-10-01' and e.site_id=c.site_id and e.session_id=c.session_id
		and e.name_id=(select id from dict where kind=7 and value='Web Vitals')`, f.removing.ID)
}

// mixedVisits closes visits as 0.2.4 did, counting the purchase alone in custom.
func (f *fixture) mixedVisits(n int) {
	f.t.Helper()
	f.longerClass()
	f.exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events)
		select $1,365,i,i,v.started_at,v.started_at,v.day,v.entry_path,v.entry_path,1,1
		from `+aVisit+` v, generate_series(777,776+$2::int) i`, f.removing.ID, n)
	f.exec(`insert into events(site_id,retention_class,session_id,visitor_id,local_day,ts,kind,path_id,name_id,revenue_micros,revenue_currency)
		select site_id,365,session_id,visitor_id,local_day,start,k,entry_path,
			case when k=0 then 0 else (select id from dict where kind=7 and value=name) end,
			case when name='Purchase' then 19000000 else 0 end, case when name='Purchase' then 'USD' end
		from sessions cross join (values (0,''),(1,'Web Vitals'),(1,'Purchase')) names(k,name)
		where site_id=$1 and session_id between 777 and 776+$2::int`, f.removing.ID, n)
	f.closeDay(1)
	f.listVitals()
}

func TestRemovalOfMixedVisitsFrom024(t *testing.T) {
	f := newFixture(t)
	f.mixedVisits(1)
	site := f.removing.String()
	revenue := f.text(`select sum(revenue_micros) from events where site_id=$1 and session_id in
		(select session_id from sessions_closed where site_id=$1 and day='2026-10-01') and revenue_currency='USD'`, f.removing.ID)
	purchases := f.text(`select count(*) from custom_closed where site_id=$1 and day='2026-10-01'
		and name_id=(select id from dict where kind=7 and value='Purchase')`, f.removing.ID)
	f.removed()
	f.want("purchases", `select events from detail_totals_day where site_id=`+site+` and day='2026-10-01' and kind='event' and key='Purchase'`, purchases)
	f.want("marked automatically", `select marked_by from detail_removal_day where site_id=`+site+` and day='2026-10-01'`, "job")
	f.want("raw details", `select count(*) from events where site_id=`+site+` and session_id=777`, "0")
	f.want("closed details", `select count(*) from custom_closed where site_id=`+site+` and session_id=777`, "0")
	f.want("revenue", `select revenue_micros from detail_totals_day where site_id=`+site+` and day='2026-10-01' and kind='revenue' and currency='USD'`, revenue)
}

func TestLargeMixedDayWithLatePurchase(t *testing.T) {
	f := newFixture(t)
	f.mixedVisits(10000)
	if got, err := closer.NotCountedVisits(t.Context(), f.pool, f.removing.ID, day(1)); err != nil || got != 0 {
		t.Fatalf("before the late purchase: %d unproven visits, error %v", got, err)
	}
	site := f.removing.String()
	f.exec(`insert into events select * from events where site_id=$1 and session_id=777 and revenue_micros>0`, f.removing.ID)
	f.run(f.job())
	f.want("kept", keptDays, "1 totals_differ events")
	f.want("marked", markedDays, site+":2")
	checked := f.text(`select checked_at from detail_removal_day_kept`)
	f.stopper.set(0, nil)
	f.age()
	f.run(f.job())
	f.want("unchanged refusal", `select checked_at from detail_removal_day_kept`, checked)
	f.want("raw details", `select count(*) from events where site_id=`+site+` and session_id=777`, "4")
	f.stopper.mu.Lock()
	defer f.stopper.mu.Unlock()
	for sql := range f.stopper.seen {
		if strings.HasPrefix(sql, "create temporary table rollup_day ") {
			t.Fatal("compared the refused day again")
		}
	}
}

// An older rebuild left the original count (one Web Vitals) and added
// a purchase to the steps. Comparing two totals from custom_closed alone
// cannot see that the purchase is missing.
func TestRebuiltMixedVisitWithoutPurchaseTotal(t *testing.T) {
	f := newFixture(t)
	f.mixedVisits(1)
	site := f.removing.String()
	f.exec(`delete from custom_closed where site_id=$1 and session_id=777 and revenue_micros>0`, f.removing.ID)
	f.run(f.job())
	f.want("kept", keptDays, "1 totals_differ events")
	f.age()
	f.run(f.job())
	f.want("finished", finishedDays, site+":2")
	f.want("purchase", `select sum(revenue_micros) from events where site_id=`+site+` and session_id=777`, "19000000")
}
