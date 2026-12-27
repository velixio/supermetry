package detailremoval

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/datapurge"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/query"
	"supermetry/internal/replay"
	"supermetry/internal/testapi"
)

// stopper ends the server, for a test, right before the statement with the number at.
type stopper struct {
	mu    sync.Mutex
	at, n int
	stop  context.CancelFunc
	last  string
	seen  map[string]int
	quiet bool // in the comparison, which only reads
}

func (s *stopper) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	sql := strings.Join(strings.Fields(data.SQL), " ")
	switch {
	case strings.HasPrefix(sql, "create temporary table"):
		s.quiet = true
	case sql == "commit" || sql == "rollback":
		s.quiet = false
	}
	for _, reads := range []string{"select ", "begin", "set "} {
		if strings.HasPrefix(sql, reads) {
			return ctx // a stop here leaves the same as one right before the next change
		}
	}
	// The same statement a few times is enough: the totals of a day are one transaction.
	if s.seen[sql]++; s.quiet || s.seen[sql] > 2 {
		return ctx
	}
	if s.n++; s.n == s.at {
		s.last = strings.Join(strings.Fields(data.SQL), " ")
		s.stop()
	}
	return ctx
}

func (s *stopper) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *stopper) set(at int, stop context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.at, s.n, s.stop, s.last, s.seen, s.quiet = at, 0, stop, "", map[string]int{}, false
}

// visitTables are the tables with rows of single visits, and the column of the day.
var visitTables = map[string]string{
	"sessions_closed": "day", "custom_closed": "day", "verified_page_sessions": "day", "events": "local_day", "sessions": "local_day", "replay_sessions": "day",
}

// fixture is two projects with twelve closed days. With seven days of raw events, the first
// two of them are old enough: 1 and 2 October.
type fixture struct {
	t        *testing.T
	env      *testapi.Env
	pool     *pgxpool.Pool // with the stopper
	stopper  *stopper
	removing testapi.Site
	other    testapi.Site // keeps its visits
	deps     Deps
	files    map[string]string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	env := testapi.New(t)
	org := env.Org(t)
	f := &fixture{t: t, env: env, stopper: &stopper{seen: map[string]int{}}, removing: env.DemoSite(t, org, 12), other: env.DemoSite(t, env.Org(t), 12)}
	config := env.Pool.Config()
	config.ConnConfig.Tracer = f.stopper
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f.pool = pool
	f.exec(`update sites set retention_class=7`)
	if _, err := closer.NewRollupBackfill(env.Pool, query.CurrentRollupLayout(), nil).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.deps = depsOf(env, pool, f.removing)
	// Verified pages, which the demo has none of.
	f.exec(`update events set path_policy_id='policy', path_sanitizer_version=1 where kind=0 and path_id>0 and local_day<'2026-10-04'`)
	// The first visitor of the second day comes again, which the demo has no example of.
	const again = `select site_id, (array_agg(visitor_id order by ts, session_id))[1] as visitor_id, (array_agg(session_id order by ts desc, session_id))[1] as session_id
		from events where local_day='2026-10-02' and session_id<>0 group by site_id`
	f.exec(`with again as (` + again + `), visits as (
			update sessions s set visitor_id=again.visitor_id from again where s.site_id=again.site_id and s.session_id=again.session_id and s.local_day='2026-10-02')
		update events e set visitor_id=again.visitor_id from again where e.site_id=again.site_id and e.session_id=again.session_id and e.local_day='2026-10-02'`)
	for n := range 3 {
		if _, err := closer.CloseDay(t.Context(), env.Pool, []int32{f.removing.ID, f.other.ID}, day(n+1)); err != nil {
			t.Fatal(err)
		}
	}
	// One recording for each old visit.
	rows, err := env.Pool.Query(t.Context(), `select site_id, day, session_id from sessions_closed where day<'2026-10-04' and not exists (select 1 from replay_sessions r where r.session_id=sessions_closed.session_id)`)
	if err != nil {
		t.Fatal(err)
	}
	type visit struct {
		Site    int32
		Day     time.Time
		Session int64
	}
	visits, err := pgx.CollectRows(rows, pgx.RowToStructByPos[visit])
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range visits {
		f.exec(`insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key) values ($1,$2,$3::date+interval '1 hour',$3::date+interval '1 hour',$3::date,4,1,$4)`,
			v.Site, v.Session, v.Day, replay.SessionKey(v.Site, v.Day, v.Session))
	}
	f.files = map[string]string{}
	rows, err = env.Pool.Query(t.Context(), `select blob_key from replay_sessions`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		f.files[key] = "part"
	}
	f.putFiles()
	// The storage has been the one of this installation for long, and the job ran an hour ago.
	_ = replay.CheckDeletions(t.Context(), env.Pool, f.deps.Blobs, env.Now)
	f.exec(`update instance_settings set settings=jsonb_set(settings,'{replay_storage_owner,since}','"2020-01-01T00:00:00Z"')`)
	f.exec(`update detail_removal_state set last_run_at=clock_timestamp()-interval '1 hour'`)
	return f
}

func depsOf(env *testapi.Env, pool *pgxpool.Pool, removing testapi.Site) Deps {
	return Deps{
		Pool: pool, Blobs: env.Blobs(), Reports: env.NewEngine(pool), Layout: query.CurrentRollupLayout(), Program: "test",
		Projects: func(context.Context) ([]int32, error) { return []int32{removing.ID}, nil },
		Setting: func(_ context.Context, _ pgx.Tx, siteID int32) (Setting, error) {
			return Setting{On: siteID == removing.ID}, nil
		},
		Servers: func(context.Context) (Reason, error) { return "", nil },
		Space:   func(context.Context) (uint64, uint64, bool, error) { return 0, 0, false, nil },
	}
}

func (f *fixture) putFiles() {
	f.t.Helper()
	for key, text := range f.files {
		if _, err := f.deps.Blobs.Delete(f.t.Context(), key); err != nil && !errors.Is(err, fs.ErrNotExist) {
			f.t.Fatal(err)
		}
		if _, err := f.deps.Blobs.Append(f.t.Context(), key, strings.NewReader(text)); err != nil {
			f.t.Fatal(err)
		}
	}
}

func day(n int) time.Time { return time.Date(2026, 10, n, 0, 0, 0, 0, time.UTC) }

func (f *fixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.env.Pool.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *fixture) text(sql string, args ...any) string {
	f.t.Helper()
	var value string
	if err := f.env.Pool.QueryRow(f.t.Context(), `select coalesce((`+sql+`)::text,'')`, args...).Scan(&value); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	return value
}

func (f *fixture) want(what, sql, want string) {
	f.t.Helper()
	if got := f.text(sql); got != want {
		f.t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// job is that of a server that has just started, on 12 October. Its batches are small.
func (f *fixture) job() *Job {
	job := New(f.deps)
	job.batch = 7
	job.now = func() time.Time { return f.env.Now }
	job.dbNow = func(context.Context) (time.Time, error) { return f.env.Now, nil }
	return job
}

// age lets the 7 days after a mark go by.
func (f *fixture) age() {
	f.t.Helper()
	f.exec(`update detail_removal_day set marked_at=marked_at-interval '7 days', due_at=due_at-interval '7 days' where due_at>clock_timestamp()`)
}

// removed marks the two old days and deletes their visits.
func (f *fixture) removed() {
	f.t.Helper()
	f.run(f.job())
	f.age()
	f.run(f.job())
	f.want("finished", finishedDays, f.removing.String()+":1 "+f.removing.String()+":2")
}

func (f *fixture) run(job *Job) {
	f.t.Helper()
	if err := job.Run(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

const markedDays = `select string_agg(site_id || ':' || extract(day from day), ' ' order by site_id, day) from day_close where detail_removed_at is not null`
const finishedDays = `select string_agg(site_id || ':' || extract(day from day), ' ' order by site_id, day) from detail_removal_day where finished_at is not null`
const heldUp = `select site_id || ':' || coalesce(reason,'-') || ':' || days_kept from detail_removal`

// keep notes the rows of the tables that the job changes, and returns a function that brings
// them back. The mark also changes the rollups that have names.
func (f *fixture) keep(tables ...string) func() {
	tables = slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(tables), withNames...))))
	for _, table := range tables {
		f.exec(`create table keep_` + table + ` as table ` + table)
	}
	return func() {
		f.t.Helper()
		for _, table := range tables {
			f.exec(`delete from ` + table)
			f.exec(`insert into ` + table + ` select * from keep_` + table)
		}
		f.putFiles()
	}
}

// everything is all that is stored about the projects, without times and versions.
func (f *fixture) everything(tables ...string) string {
	f.t.Helper()
	var all strings.Builder
	for _, table := range tables {
		all.WriteString(table + "\n" + f.text(`select string_agg(r, chr(10) order by r) from (
			select (to_jsonb(t) - 'version' - 'closed_at' - 'duration_ms' - 'checked_at' - 'last_run_at' - 'worked_at' - 'marked_at' - 'due_at'
				|| case when to_jsonb(t) ? 'detail_removed_at' then jsonb_build_object('detail_removed_at', to_jsonb(t)->>'detail_removed_at' is not null) else '{}' end
				|| case when to_jsonb(t) ? 'began_at' then jsonb_build_object('began_at', to_jsonb(t)->>'began_at' is not null, 'finished_at', to_jsonb(t)->>'finished_at' is not null, 'rows', (to_jsonb(t)->'rows')-'recordings') else '{}' end)::text r from `+table+` t) rows`) + "\n")
	}
	for _, key := range slices.Sorted(maps.Keys(f.files)) {
		file, err := f.deps.Blobs.Open(f.t.Context(), key)
		if err == nil {
			file.Close()
			all.WriteString(key + "\n")
		} else if !errors.Is(err, fs.ErrNotExist) {
			f.t.Fatal(err)
		}
	}
	return all.String()
}

// nothingLeft looks for what may be left of the days that are finished, and that the rest is there.
func (f *fixture) nothingLeft(before map[string]string) {
	f.t.Helper()
	for table, column := range visitTables {
		f.want("rows of finished days in "+table, `select count(*) from `+table+` t join detail_removal_day d on d.site_id=t.site_id and d.day=t.`+column+` where d.finished_at is not null`, "0")
		if got := f.text(`select count(*) from ` + table + ` t left join day_close d on d.site_id=t.site_id and d.day=t.` + column + ` where d.detail_removed_at is null`); got != before[table] {
			f.t.Errorf("%s has %s rows of other days, want %s", table, got, before[table])
		}
	}
	f.want("totals of unmarked days", `select count(*) from detail_totals_day t where not exists (select 1 from day_close d where d.site_id=t.site_id and d.day=t.day and d.detail_removed_at is not null)`, "0")
	for key := range f.files {
		file, err := f.deps.Blobs.Open(f.t.Context(), key)
		if err == nil {
			file.Close()
		}
		if there, entry := err == nil, f.text(`select count(*) from replay_sessions where blob_key=$1`, key) != "0"; there != entry {
			f.t.Errorf("a recording has a file: %v, an entry: %v", there, entry)
		}
	}
}

// otherRows counts the rows of the days that stay.
func (f *fixture) otherRows() map[string]string {
	rows := map[string]string{}
	for table, column := range visitTables {
		rows[table] = f.text(fmt.Sprintf(`select count(*) from %s where site_id<>%d or %s>'2026-10-02'`, table, f.removing.ID, column))
	}
	return rows
}

var withNames = []string{"rollup_day_dim", "cube_day", "rollup_block_dim", "rollup_block_done", "rollup_month_dim", "rollup_month_done"}

var changed = []string{"day_close", "detail_totals_day", "detail_removal", "detail_removal_day", "detail_removal_day_kept", "detail_removal_counted", "detail_removal_state", "events", "sessions", "sessions_closed", "custom_closed", "verified_page_sessions", "replay_sessions"}

// The server stops before every kind of statement that changes something, and another one goes on. In the
// end nothing differs from a run without a stop.
func TestRemovalGoesOnAfterAnyStop(t *testing.T) {
	f := newFixture(t)
	before := f.otherRows()
	for table, column := range visitTables {
		if f.text(`select count(*) from `+table+` where site_id=$1 and `+column+`<'2026-10-03'`, f.removing.ID) == "0" {
			t.Fatalf("%s has no rows to remove", table)
		}
	}
	all := slices.Concat([]string{"rollup_day", "dirty_day", "old_storage_deletions"}, withNames, changed)
	page := f.personsPage()
	restore := f.keep(changed...)
	f.removed()
	want := f.everything(all...)
	f.nothingLeft(before)
	f.want("page of a person", page, "")
	f.deps.Reports = sameReports{f.deps.Reports}

	total := 0
	for _, deleting := range []bool{false, true} {
		stops := 0
		for at := 1; ; at++ {
			restore()
			f.stopper.set(0, nil)
			if deleting {
				f.run(f.job())
				f.age()
			}
			ctx, stop := context.WithCancel(t.Context())
			f.stopper.set(at, stop)
			err := f.job().Run(ctx)
			last := f.stopper.last
			stop()
			f.stopper.set(0, nil)
			if last == "" {
				if err != nil {
					t.Fatal(err)
				}
				break
			}
			stops++
			what := fmt.Sprintf("deleting %t, stop %d at %.90s", deleting, at, last)
			// Visits are missing only on a day whose record says that their deletion has begun.
			f.want(what+": days without a record that have lost visits", `select count(*) from day_close d where site_id=`+f.removing.String()+` and day<'2026-10-03'
				and not exists (select 1 from detail_removal_day b where b.site_id=d.site_id and b.day=d.day and b.began_at is not null and b.due_at<=b.began_at)
				and (select visits from rollup_day r where r.site_id=d.site_id and r.day=d.day)<>(select count(*) from sessions_closed v where v.site_id=d.site_id and v.day=d.day)`, "0")
			f.want(what+": visits of finished days", `select count(*) from sessions_closed v join detail_removal_day d using (site_id,day) where d.finished_at is not null`, "0")
			f.want(what+": marks without a record", `select count(*) from day_close d full join detail_removal_day r using (site_id,day) where (d.detail_removed_at is null)<>(r.day is null)`, "0")
			f.run(f.job())
			f.age()
			f.run(f.job())
			if got := f.everything(all...); got != want {
				t.Errorf("%s: another result", what)
			}
		}
		if stops < 20 {
			t.Errorf("deleting %t: only %d stops", deleting, stops)
		}
		total += stops
	}
	t.Logf("%d stops", total)
}

// sameReports leaves the comparison of the reports out, which only reads.
type sameReports struct{ Reports }

func (sameReports) CompareReports(context.Context, int32, time.Time, ...string) ([]string, int, error) {
	return nil, 1, nil
}

// The lock of the scheduler ends with its connection, so two servers can run the job at once.
func TestTwoServersRemoveTogether(t *testing.T) {
	f := newFixture(t)
	before := f.otherRows()
	restore := f.keep(changed...)
	f.removed()
	want := f.everything(changed...)
	for round := range 4 {
		restore()
		for range 2 {
			var both sync.WaitGroup
			for range 2 {
				both.Go(func() {
					if err := f.job().Run(t.Context()); err != nil {
						t.Errorf("round %d: %v", round, err)
					}
				})
			}
			both.Wait()
			f.run(f.job()) // each can have left something to the other
			f.age()
		}
		if got := f.everything(changed...); got != want {
			t.Errorf("round %d: another result", round)
		}
		f.nothingLeft(before)
	}
}

const visitsLeft = `select count(*) from sessions_closed`

// No visit is deleted in the 7 days after the mark, by the clock of the database.
func TestMarkedDaysWait(t *testing.T) {
	f := newFixture(t)
	before := f.text(visitsLeft)
	f.run(f.job())
	site := f.removing.String()
	f.want("marked", markedDays, site+":1 "+site+":2")
	f.want("records", `select string_agg(marked_by||' '||program||' '||(due_at-marked_at)||' '||(checksum like '1:%'), ',') from detail_removal_day`, "job test 7 days true,job test 7 days true")
	f.exec(`update detail_removal_day set marked_at=marked_at-interval '7 days'+interval '1 minute', due_at=due_at-interval '7 days'+interval '1 minute'`)
	f.run(f.job())
	f.want("visits a minute before", visitsLeft, before)
	f.age()
	f.exec(`update detail_removal_day set marked_at=marked_at-interval '1 minute', due_at=due_at-interval '1 minute'`)
	f.run(f.job())
	f.want("finished", finishedDays, site+":1 "+site+":2")
	f.want("state", heldUp, site+":-:0")
	f.want("what was deleted", `select count(*) from detail_removal_day where (rows->>'sessions_closed')::int=(select visits from rollup_day r where r.site_id=detail_removal_day.site_id and r.day=detail_removal_day.day)
		and (rows->>'recordings')::int>0 and (rows->>'events')::int>0 and (rows->>'sessions')::int>0`, "2")
}

// Each condition for all projects stops marks, deletions that are due and days that have begun.
func TestConditionsStopEverything(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	restore := f.keep(changed...)
	layout := query.CurrentRollupLayout().Version()
	none := func(*Job) {}
	conditions := map[Reason]struct {
		do, undo string
		job      func(*Job)
	}{
		Paused:         {`update detail_removal_state set paused_at=now(),paused_by='x'`, ``, none},
		Restored:       {`update detail_removal_state set identity='another'`, ``, none},
		WaitsAgain:     {`update detail_removal_state set last_run_at=clock_timestamp()-interval '25 hours'`, ``, none},
		UpdateRunning:  {`update rollup_state set layout_version='older'`, `update rollup_state set layout_version='` + layout + `'`, none},
		UpdateRecent:   {``, ``, func(j *Job) { j.Servers = func(context.Context) (Reason, error) { return UpdateRecent, nil } }},
		ServersUnknown: {``, ``, func(j *Job) { j.Servers = nil }},
		ClockDiffers:   {``, ``, func(j *Job) { j.now = func() time.Time { return f.env.Now.AddDate(0, 0, 1) } }},
		SpaceLow: {``, ``, func(j *Job) {
			j.Space = func(context.Context) (uint64, uint64, bool, error) { return 5, 100, true, nil }
		}},
	}
	for reason, c := range conditions {
		for _, begun := range []string{"unmarked", "due", "begun"} {
			restore()
			if begun != "unmarked" {
				f.run(f.job())
				f.age()
			}
			if begun == "begun" {
				f.exec(`update detail_removal_day set began_at=clock_timestamp()`)
			}
			visits, marks := f.text(visitsLeft), f.text(markedDays)
			if c.do != "" {
				f.exec(c.do)
			}
			job := f.job()
			c.job(job)
			f.run(job)
			f.want(string(reason)+", "+begun+": visits", visitsLeft, visits)
			f.want(string(reason)+", "+begun+": marked", markedDays, marks)
			f.want(string(reason)+", "+begun+": reason", `select reason from detail_removal_state`, string(reason))
			if c.undo != "" {
				f.exec(c.undo)
			}
		}
	}
	restore()
	f.removed()
	f.want("state", heldUp, site+":-:0")
}

// A clock of the server that is wrong by a day, in both directions, and one that is nearly right.
func TestWrongClock(t *testing.T) {
	f := newFixture(t)
	for difference, want := range map[time.Duration]Reason{
		-24 * time.Hour: ClockDiffers, 24 * time.Hour: ClockDiffers, -5 * time.Minute: ClockDiffers, 5 * time.Minute: ClockDiffers, 4 * time.Minute: "", -4 * time.Minute: "",
	} {
		job := f.job()
		job.now = func() time.Time { return f.env.Now.Add(difference) }
		if reason, err := job.holdsAll(t.Context()); err != nil || reason != want {
			t.Errorf("%s: %q, %v; want %q", difference, reason, err, want)
		}
	}
}

// A tenth of the disk has to be free, and twice what a run can write. A small database needs
// little; on another machine the space is not known.
func TestFreeSpace(t *testing.T) {
	f := newFixture(t)
	// Otherwise the server can do this by itself between two checks, and the tables grow a little.
	f.exec(`vacuum events, sessions, sessions_closed, custom_closed, verified_page_sessions`)
	size := f.text(`select sum(pg_total_relation_size(relid))::bigint from unnest(array['sessions_closed','custom_closed','verified_page_sessions','events','sessions']) name, pg_partition_tree(name::regclass) where isleaf`)
	var needed uint64
	if _, err := fmt.Sscan(size, &needed); err != nil || needed == 0 {
		t.Fatal(size, err)
	}
	needed *= 2
	for _, c := range []struct {
		free, total uint64
		known       bool
		want        Reason
	}{
		{needed, needed, true, ""}, {needed - 1, needed, true, SpaceLow}, {needed, 10 * needed, true, ""}, {needed, 10*needed + 10, true, SpaceLow}, {0, 0, false, ""},
	} {
		job := f.job()
		job.Space = func(context.Context) (uint64, uint64, bool, error) { return c.free, c.total, c.known, nil }
		if reason, err := job.holdsAll(t.Context()); err != nil || reason != c.want {
			t.Errorf("%+v: %q, %v", c, reason, err)
		}
	}
	job := f.job()
	job.Space = func(context.Context) (uint64, uint64, bool, error) { return 0, 0, false, errors.New("no answer") }
	if reason, err := job.holdsAll(t.Context()); err == nil {
		t.Errorf("%q although the free space could not be read", reason)
	}
}

func TestReplicationSlotThatKeepsTheLogStopsIt(t *testing.T) {
	f := newFixture(t)
	job := f.job()
	f.exec(`select pg_create_physical_replication_slot('supermetry_removal_test_' || (select oid from pg_database where datname=current_database()), true)`)
	t.Cleanup(func() {
		_, _ = f.env.Pool.Exec(context.Background(), `select pg_drop_replication_slot(slot_name) from pg_replication_slots where slot_name='supermetry_removal_test_' || (select oid from pg_database where datname=current_database())`)
	})
	job.runWAL = 1
	f.exec(`create table written as select generate_series(1,1000)`)
	if reason, err := job.holdsAll(t.Context()); err != nil || reason != SpaceLow {
		t.Errorf("%q, %v; want %q", reason, err, SpaceLow)
	}
}

// The last run tells a copy of the disk that was brought back. All marked days wait again.
func TestMarkedDaysWaitAgainAfterALongPause(t *testing.T) {
	f := newFixture(t)
	restore := f.keep(changed...)
	for last, waits := range map[string]bool{
		`clock_timestamp()-interval '23 hours'`: false, `clock_timestamp()-interval '25 hours'`: true, `clock_timestamp()+interval '1 minute'`: true, `null`: true,
	} {
		restore()
		f.run(f.job())
		f.age()
		f.exec(`update detail_removal_day set began_at=clock_timestamp() where day='2026-10-01'`)
		visits := f.text(visitsLeft)
		f.exec(`update detail_removal_state set last_run_at=` + last)
		f.run(f.job())
		if !waits {
			f.want("finished after "+last, `select count(finished_at) from detail_removal_day`, "2")
			continue
		}
		for range 2 {
			f.want("visits after "+last, visitsLeft, visits)
			f.want("waiting after "+last, `select count(*) from detail_removal_day where due_at>clock_timestamp()+interval '6 days 23 hours'`, "2")
			f.run(f.job())
		}
		f.exec(`update detail_removal_state set waits_until=clock_timestamp()`)
		f.run(f.job())
		f.want("visits while the days wait after "+last, visitsLeft, visits)
		f.age()
		f.run(f.job())
		f.want("finished later after "+last, `select count(finished_at) from detail_removal_day`, "2")
	}

	// Stopped right after the wait was stored; and the time of a run is stored while it is paused.
	restore()
	f.run(f.job())
	f.age()
	f.exec(`update detail_removal_state set last_run_at=null, paused_at=now(), paused_by='x'`)
	if reason, err := f.job().startRun(t.Context()); err != nil || reason != Paused {
		t.Fatalf("%q, %v", reason, err)
	}
	f.want("last run", `select last_run_at>clock_timestamp()-interval '1 minute' from detail_removal_state`, "true")
	f.exec(`update detail_removal_state set paused_at=null, paused_by=null`)
	visits := f.text(visitsLeft)
	f.run(f.job())
	f.want("visits after the stop", visitsLeft, visits)
	f.want("reason", `select reason from detail_removal_state`, string(WaitsAgain))
}

// A dump was loaded, or the restore command has run: nothing goes on without a person, and
// then the days wait again.
func TestRestoredDatabaseWaitsForAPerson(t *testing.T) {
	f := newFixture(t)
	restore := f.keep(changed...)
	for name, bringBack := range map[string]func(){
		"a dump": func() { f.exec(`update detail_removal_state set identity='other'`) },
		"the command": func() {
			if err := pgx.BeginFunc(t.Context(), f.env.Pool, func(tx pgx.Tx) error {
				return PauseRestored(t.Context(), tx.Conn(), f.text(`select current_schema()`))
			}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		restore()
		f.run(f.job())
		f.age()
		visits := f.text(visitsLeft)
		bringBack()
		for range 3 {
			f.run(f.job())
			f.want(name+": visits", visitsLeft, visits)
			f.want(name+": reason", `select reason from detail_removal_state`, string(Restored))
		}
		if err := f.job().Continue(t.Context(), 0, "admin"); err != nil {
			t.Fatal(err)
		}
		f.want(name+": reason right after continue", `select reason from detail_removal_state`, string(WaitsAgain))
		if pending, err := f.job().Pending(t.Context(), 0); err != nil || pending.Paused || pending.WaitsUntil == nil || time.Until(*pending.WaitsUntil) < 167*time.Hour || len(pending.Projects) != 0 {
			t.Errorf("%s: waits for %+v, %v", name, pending, err)
		}
		f.run(f.job())
		f.want(name+": visits after it goes on", visitsLeft, visits)
		f.want(name+": reason after it goes on", `select reason from detail_removal_state`, string(WaitsAgain))
		f.exec(`update detail_removal_state set waits_until=clock_timestamp()`)
		f.age()
		f.run(f.job())
		f.want(name+": finished", `select count(finished_at) from detail_removal_day`, "2")
	}
}

const (
	erasureRow  = `insert into profile_erasure_requests(id,site_id,profile_id,external_hash,requested_by,status) overriding system value values (1,%d,1,sha256('x'),'user:1','%s')`
	erasureList = `insert into profile_erasure_sessions(request_id,session_id,local_day,visitor_id,first_ts,last_ts) values (1,1,'2026-09-30',1,now(),now())`
)

func TestErasuresComeFirst(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	erasure := func(status string) { f.exec(fmt.Sprintf(erasureRow, f.removing.ID, status)) }
	forget := func() { f.exec(`delete from profile_erasure_requests`) }

	erasure("running") // before the mark
	f.run(f.job())
	f.want("marked during an erasure", markedDays, "")
	f.want("state", heldUp, site+":erasure_open:2")
	since := f.text(`select since from detail_removal`)
	f.run(f.job())
	f.want("since", `select since from detail_removal`, since)
	forget()

	// One that failed holds back the days of its visits, here the first. Others go on.
	erasure("failed")
	f.exec(erasureList)
	f.run(f.job())
	f.want("marked beside a failed erasure", markedDays, site+":2")
	f.age()
	f.run(f.job())
	f.want("finished beside a failed erasure", finishedDays, site+":2")
	f.want("state", heldUp, site+":erasure_failed:1")
	f.want("kept", `select day||' '||reason from detail_removal_day_kept`, "2026-10-01 erasure_failed")
	forget()
	f.run(f.job())
	f.want("marked", markedDays, site+":1 "+site+":2")
	f.want("kept", `select count(*) from detail_removal_day_kept`, "0")

	// In the 7 days: one that failed holds a due day, but not the mark of another.
	f.age()
	visits := f.text(visitsLeft)
	for _, status := range []string{"pending", "failed"} {
		erasure(status)
		if status == "failed" {
			f.exec(erasureList)
		}
		f.run(f.job())
		f.want("visits, erasure "+status, visitsLeft, visits)
		forget()
	}
	f.run(f.job())
	f.want("finished", finishedDays, site+":1 "+site+":2")
	f.want("state", heldUp, site+":-:0")
}

// A purge begins when the first of two marked days is empty, and the real worker runs it.
func TestPurgeDuringTheRemoval(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	before := f.otherRows()
	f.run(f.job())
	f.age()
	source := f.text(`select d.value from sessions_closed v join dict d on d.id=v.source_id where v.site_id=$1 and v.day='2026-10-02' and d.value<>'' group by 1 order by count(*) desc, 1 limit 1`, f.removing.ID)
	totals := f.text(`select sum(visits) from rollup_day where site_id=$1 and day<'2026-10-03'`, f.removing.ID)
	job := f.job()
	first := true
	job.Blobs = watched{f.deps.Blobs, func() {
		if first && f.text(finishedDays) != "" {
			first = false
			if _, err := datapurge.Create(t.Context(), f.env.Pool, datapurge.Input{SiteID: f.removing.ID, From: day(1), To: day(2), Source: source, RequestedBy: "user:1"}); err != nil {
				t.Error(err)
			}
		}
	}}
	f.run(job)
	if first {
		t.Fatal("no purge began")
	}
	f.want("finished before the purge", finishedDays, site+":1")
	worker := datapurge.NewWorker(f.env.Pool, nil)
	for range 20 {
		if err := worker.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.exec(`update data_purge_requests set settle_after=now()-interval '1 second' where status='settling'`)
	}
	f.want("purge", `select status from data_purge_requests`, "done")
	f.run(f.job())
	f.want("finished", finishedDays, site+":1 "+site+":2")
	f.want("visits in the totals", fmt.Sprintf(`select sum(visits) from rollup_day where site_id=%s and day<'2026-10-03'`, site), totals)
	f.nothingLeft(before)
}

// watched calls a function before each deletion.
type watched struct {
	replay.BlobStore
	before func()
}

func (w watched) Delete(ctx context.Context, key string) (int64, error) {
	w.before()
	return w.BlobStore.Delete(ctx, key)
}

// A purge that fails after the mark has deleted visits, and because a marked day is not closed
// again, the rows that were made from them are left. They go with the day.
func TestRowsThatAFailedPurgeHasLeft(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	before := f.otherRows()
	f.run(f.job())
	f.age()
	f.exec(`insert into data_purge_requests(id,site_id,from_day,to_day,source,country,requested_by,status) overriding system value values (1,$1,'2026-10-02','2026-10-02','x','','user:1','failed')`, f.removing.ID)
	f.exec(`with gone as (delete from sessions_closed where site_id=$1 and day='2026-10-02' returning session_id,visitor_id)
		insert into data_purge_sessions(request_id,session_id,local_day,visitor_id,first_ts,last_ts) select 1,session_id,'2026-10-02',visitor_id,now(),now() from gone`, f.removing.ID)
	const left = `select (select count(*)>0 from custom_closed where site_id=$1 and day='2026-10-02')||' '||(select count(*)>0 from verified_page_sessions where site_id=$1 and day='2026-10-02')`
	if got := f.text(left, f.removing.ID); got != "true true" {
		t.Fatalf("custom events and pages of the purged visits: %s", got)
	}
	f.run(f.job())
	f.want("finished while the purge is failed", finishedDays, "") // a visit can be on the day before
	f.want("state", heldUp, site+":purge_failed:0")
	f.exec(`update data_purge_requests set status='done'`)
	f.run(f.job())
	f.want("finished", finishedDays, site+":1 "+site+":2")
	if got := f.text(left, f.removing.ID); got != "false false" {
		t.Errorf("custom events and pages are left: %s", got)
	}
	// A purge leaves the recordings. Without the visits, only the later look finds them.
	f.exec(`update detail_removal_day set checked_at=checked_at-interval '7 days'`)
	f.run(f.job())
	f.nothingLeft(before)
}

type away struct{ replay.BlobStore }

func (away) Delete(context.Context, string) (int64, error) { return 0, errors.New("away") }

// Without a storage that deletes nothing is marked, and no visit is deleted.
func TestVisitsStayUntilTheirRecordingsAreDeleted(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	before := f.otherRows()
	for name, store := range map[string]replay.BlobStore{"away": away{f.deps.Blobs}, "none": nil} {
		job := f.job()
		job.Blobs = store
		f.run(job)
		f.want("marked while the storage is "+name, markedDays, "")
		f.want("state while the storage is "+name, heldUp, site+":recordings_storage:2")
	}
	f.run(f.job())
	f.age()
	visits := f.text(visitsLeft)
	for name, store := range map[string]replay.BlobStore{"away": away{f.deps.Blobs}, "none": nil} {
		job := f.job()
		job.Blobs = store
		f.run(job)
		f.want("visits while the storage is "+name, visitsLeft, visits)
		f.want("begun while the storage is "+name, `select count(began_at) from detail_removal_day`, "0")
	}
	f.run(f.job())
	f.want("finished", finishedDays, site+":1 "+site+":2")
	f.nothingLeft(before)
}

// Rows that come back to a finished day are deleted and shown a week later.
func TestRowsThatComeBack(t *testing.T) {
	f := newFixture(t)
	before := f.otherRows()
	f.exec(`create table loaded as select * from sessions_closed where site_id=` + f.removing.String() + ` and day='2026-10-01'`)
	count := f.text(`select count(*) from loaded`)
	f.removed()
	f.exec(`insert into sessions_closed select * from loaded`)
	f.exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values ($1,30,null,'2026-10-02 10:00Z',1,1,0)`, f.removing.ID)
	key := replay.SessionKey(f.removing.ID, day(1), 1)
	f.exec(`insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key) values ($1,1,'2026-10-01 01:00Z','2026-10-01 01:00Z','2026-10-01',4,1,$2)`, f.removing.ID, key)
	f.files[key] = "late"
	if _, err := f.deps.Blobs.Append(t.Context(), key, strings.NewReader("late")); err != nil {
		t.Fatal(err)
	}
	f.run(f.job())
	f.want("loaded visits before a week", `select count(*) from sessions_closed where site_id=`+f.removing.String()+` and day='2026-10-01'`, count)
	f.exec(`update detail_removal_day set checked_at=checked_at-interval '7 days'`)
	f.exec(`update detail_removal_state set paused_at=now(), paused_by='x'`)
	f.run(f.job())
	f.want("loaded visits in a pause", `select count(*) from sessions_closed where site_id=`+f.removing.String()+` and day='2026-10-01'`, count)
	f.exec(`update detail_removal_state set paused_at=null, paused_by=null`)
	f.run(f.job())
	f.nothingLeft(before)
	status := f.status()
	if len(status.CameBack) != 2 || fmt.Sprint(status.CameBack[0].Rows["sessions_closed"]) != count || status.CameBack[0].Rows["recordings"] != 1 || status.CameBack[1].Rows["events"] != 1 {
		t.Errorf("%+v", status.CameBack)
	}
}

func (f *fixture) status() ProjectStatus {
	f.t.Helper()
	status, err := f.job().Status(f.t.Context(), f.removing.ID)
	if err != nil || len(status.Projects) != 1 {
		f.t.Fatalf("%+v, %v", status, err)
	}
	return status.Projects[0]
}

// Back to keeping the visits: a day that has begun is finished, the others wait.
func TestSettingIsSwitchedBack(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	setting := Setting{On: true}
	f.deps.Setting = func(context.Context, pgx.Tx, int32) (Setting, error) { return setting, nil }
	f.run(f.job())
	f.age()
	f.exec(`update detail_removal_day set began_at=clock_timestamp() where day='2026-10-02'`)
	setting.On = false
	f.run(f.job())
	f.want("finished", finishedDays, site+":2")
	f.want("state", heldUp, site+":held_by_setting:0")
	// On again: the days wait as long as the switch does.
	setting = Setting{On: true, Since: f.env.Now.Add(-7*24*time.Hour + time.Minute)}
	f.run(f.job())
	f.want("finished while the switch waits", finishedDays, site+":2")
	setting.Since = setting.Since.Add(-time.Minute)
	f.run(f.job())
	f.want("finished", finishedDays, site+":1 "+site+":2")
}

func TestSettingsWithoutMarks(t *testing.T) {
	f := newFixture(t)
	setting := Setting{On: true, Since: f.env.Now.Add(-6 * 24 * time.Hour)}
	f.deps.Setting = func(context.Context, pgx.Tx, int32) (Setting, error) { return setting, nil }
	f.run(f.job())
	f.want("marked while the switch waits", markedDays, "")
	setting.Since = time.Time{}
	f.exec(`update sites set retention_class=0`) // raw events that are kept forever have the same details
	f.run(f.job())
	f.want("marked with raw events for ever", markedDays, "")
}

// Every table of totals and every dimension: one wrong number, one row less, one more. The
// day keeps its visits, its totals stay as they are, and it is not closed again.
func TestTotalsThatDiffer(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	ctx := t.Context()
	// A month and blocks that hold the day.
	f.exec(`insert into rollup_month_done(site_id,month) values ($1,'2026-10-01')`, f.removing.ID)
	for n := range 11 {
		if _, err := closer.CloseDay(ctx, f.env.Pool, []int32{f.removing.ID}, day(n+1)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.deps.Reports.WriteDetailTotals(ctx, f.removing.ID, day(2)); err != nil {
		t.Fatal(err)
	}
	job := f.job()
	differ := func() string {
		t.Helper()
		found, err := job.differingTotals(ctx, f.removing.ID, day(2))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(found.Differ, ",")
	}
	if got := differ(); got != "" {
		t.Fatalf("%s differ without a fault", got)
	}
	type fault struct{ table, where string }
	var faults []fault
	dimensions := strings.Split(f.text(`select string_agg(distinct dim::text,',') from rollup_day_dim where site_id=`+site+` and day='2026-10-02'`), ",")
	if len(dimensions) < 15 {
		t.Fatalf("only the dimensions %v", dimensions)
	}
	for _, dimension := range dimensions {
		faults = append(faults, fault{"rollup_day_dim", "day='2026-10-02' and dim=" + dimension})
	}
	for _, table := range []string{"rollup_day", "cube_day", "visitor_day", "verified_page_day"} {
		faults = append(faults, fault{table, "day='2026-10-02'"})
	}
	for _, kind := range strings.Split(f.text(`select string_agg(distinct kind,',') from detail_totals_day`), ",") {
		faults = append(faults, fault{"detail_totals_day", "day='2026-10-02' and kind='" + kind + "'"})
	}
	faults = append(faults, fault{"rollup_month_dim", "true"})
	for level := range 3 {
		faults = append(faults, fault{"rollup_block_dim", fmt.Sprintf("k=%d and '2026-10-02'::date>=start_day and '2026-10-02'::date<start_day+(1<<%d)", level+1, level+1)})
	}
	for _, fault := range faults {
		where := ` where site_id=` + site + ` and ` + fault.where
		if f.text(`select count(*) from `+fault.table+where) == "0" {
			t.Errorf("no rows to change in %s, %s", fault.table, fault.where)
			continue
		}
		f.exec(`create table saved as select * from ` + fault.table + where)
		one := ` and ctid=(select ctid from ` + fault.table + where + ` limit 1)`
		for name, sql := range map[string]string{
			"another number": `update ` + fault.table + ` set visits=visits+1` + where + one,
			"a row less":     `delete from ` + fault.table + where + one,
			"no rows":        `delete from ` + fault.table + where,
		} {
			f.exec(sql)
			got := strings.Split(differ(), ",")
			// What a sum is made of differs from the sum as well.
			if !slices.Contains(got, fault.table) {
				t.Errorf("%s in %s, %s: %v differ", name, fault.table, fault.where, got)
			}
			f.exec(`delete from ` + fault.table + where)
			f.exec(`insert into ` + fault.table + ` select * from saved`)
		}
		f.exec(`drop table saved`)
	}
	if got := differ(); got != "" {
		t.Fatalf("%s differ after the faults", got)
	}

	// A visit is missing while the rollup is right, and all breakdowns of the other day are gone.
	f.exec(`delete from sessions_closed where site_id=$1 and session_id=(select min(session_id) from sessions_closed where site_id=$1 and day='2026-10-01')`, f.removing.ID)
	f.exec(`delete from rollup_day_dim where site_id=$1 and day='2026-10-02'`, f.removing.ID)
	totals := f.everything("rollup_day", "rollup_day_dim", "cube_day", "visitor_day", "rollup_month_dim", "rollup_block_dim")
	versions := f.text(`select string_agg(version::text,',' order by site_id,day) from day_close`)
	for range 2 {
		f.run(f.job())
		f.want("marked", markedDays, "")
		f.want("state", heldUp, site+":totals_differ:2")
		f.want("versions", `select string_agg(version::text,',' order by site_id,day) from day_close`, versions)
		f.want("stored totals", `select count(*) from detail_totals_day`, "0")
		f.want("days to close again", `select count(*) from dirty_day`, "0")
		if now := f.everything("rollup_day", "rollup_day_dim", "cube_day", "visitor_day", "rollup_month_dim", "rollup_block_dim"); now != totals {
			t.Error("a number has changed")
		}
	}
}

// af3a's example: 10 visits, one purged, closed again (9 and 9), then another row is lost.
func TestAPersonDecidesAboutTotalsThatDiffer(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	ctx := t.Context()
	restore := f.keep(append([]string{"rollup_day", "rollup_day_dim", "cube_day", "visitor_day", "verified_page_day", "rollup_block_dim", "rollup_block_done"}, changed...)...)
	for _, accept := range []bool{false, true} {
		restore()
		f.exec(`delete from data_purge_requests`)
		f.exec(`delete from events where site_id=$1`, f.removing.ID)
		f.exec(`delete from sessions where site_id=$1`, f.removing.ID)
		const lose = `delete from sessions_closed where site_id=$1 and session_id=(select min(session_id) from sessions_closed where site_id=$1 and day='2026-10-01') returning session_id`
		f.exec(`insert into data_purge_requests(id,site_id,from_day,to_day,source,country,requested_by,status) overriding system value values (1,$1,'2026-10-01','2026-10-01','x','','user:1','done')`, f.removing.ID)
		f.exec(`with gone as (`+lose+`) insert into data_purge_sessions(request_id,session_id,local_day,visitor_id,first_ts,last_ts) select 1,session_id,'2026-10-01',1,now(),now() from gone`, f.removing.ID)
		if _, err := closer.CloseDay(ctx, f.env.Pool, []int32{f.removing.ID}, day(1)); err != nil {
			t.Fatal(err)
		}
		f.exec(lose, f.removing.ID)
		left := f.text(`select count(*) from sessions_closed where site_id=` + site + ` and day='2026-10-01'`)
		stored := f.text(`select visits from rollup_day where site_id=` + site + ` and day='2026-10-01'`)
		f.run(f.job())
		f.want("marked", markedDays, site+":2")
		kept := f.status().Kept
		if len(kept) != 1 || kept[0].Reason != TotalsDiffer || kept[0].ProgramFault() || fmt.Sprint(kept[0].Totals) != stored || fmt.Sprint(kept[0].Visits) != left || kept[0].Totals != kept[0].Visits+1 || kept[0].Listed != 1 || kept[0].NotCounted != 0 {
			t.Fatalf("%+v; want %s visits in the totals, %s rows and 1 listed", kept, stored, left)
		}
		if accept {
			if days, err := f.job().AcceptTotals(ctx, f.removing.ID, day(1), day(5), "admin"); err != nil || days != 1 {
				t.Fatal(days, err)
			}
		} else {
			if days, err := f.job().CloseAgain(ctx, f.removing.ID, day(1), day(5), "admin"); err != nil || days != 1 {
				t.Fatal(days, err)
			}
			f.want("day to close", `select day from dirty_day`, "2026-10-01")
			f.run(f.job())
			f.want("marked before it is closed", markedDays, site+":2")
			if _, err := closer.CloseDay(ctx, f.env.Pool, []int32{f.removing.ID}, day(1)); err != nil {
				t.Fatal(err)
			}
			stored = left
		}
		f.run(f.job())
		f.want("marked", markedDays, site+":1 "+site+":2")
		f.want("who", `select marked_by from detail_removal_day where day='2026-10-01'`, map[bool]string{false: "job", true: "admin"}[accept])
		f.want("visits in the totals", `select visits from rollup_day where site_id=`+site+` and day='2026-10-01'`, stored)
	}
	f.want("audit", `select string_agg(action||' '||(metadata->>'by'),',' order by id) from audit_log where action like '%detail_removal%'`, "site.detail_removal_close_again admin,site.detail_removal_totals_accepted admin")
	// Accepted are the totals that somebody has seen, not later ones.
	restore()
	f.exec(`delete from sessions_closed where site_id=$1 and session_id=(select min(session_id) from sessions_closed where site_id=$1 and day='2026-10-01')`, f.removing.ID)
	f.run(f.job())
	if _, err := f.job().AcceptTotals(ctx, f.removing.ID, day(1), day(1), "admin"); err != nil {
		t.Fatal(err)
	}
	f.exec(`update day_close set version=version+1 where day='2026-10-01'`)
	f.run(f.job())
	f.want("marked with other totals than accepted", markedDays, site+":2")
}

// wrongReports has a fault in a report from the totals.
type wrongReports struct{ Reports }

func (wrongReports) CompareReports(context.Context, int32, time.Time, ...string) ([]string, int, error) {
	return []string{"goal"}, 1, nil
}

func TestReportsThatDifferKeepEachDay(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	job := f.job()
	job.Reports = wrongReports{f.deps.Reports}
	f.run(job)
	f.want("marked", markedDays, "")
	f.want("state", heldUp, site+":reports_differ:2")
	if kept := f.status().Kept; len(kept) != 2 || !kept[0].ProgramFault() || kept[0].Found != "goal" {
		t.Errorf("%+v", kept)
	}
	for _, decide := range []func(context.Context, int32, time.Time, time.Time, string) (int, error){job.AcceptTotals, job.CloseAgain} {
		if days, err := decide(t.Context(), f.removing.ID, day(1), day(2), "admin"); err != nil || days != 2 {
			t.Errorf("%d days, %v: a person cannot decide", days, err)
		}
	}
}

// Somebody changes a total between the mark and the deletion, or a mark gets lost.
func TestTotalsThatChangeAfterTheMark(t *testing.T) {
	f := newFixture(t)
	restore := f.keep(append([]string{"rollup_day_dim"}, changed...)...)
	for _, begun := range []bool{false, true} {
		restore()
		f.run(f.job())
		f.age()
		if begun {
			f.exec(`update detail_removal_day set began_at=clock_timestamp()`)
		}
		visits := f.text(visitsLeft)
		f.exec(`update rollup_day_dim set pageviews=pageviews+1 where site_id=$1 and day='2026-10-01' and dim=4`, f.removing.ID)
		f.run(f.job())
		f.want("visits", visitsLeft, visits)
		f.want("state", heldUp, f.removing.String()+":totals_changed:0")
		if status := f.status(); len(status.Changed) != 1 {
			t.Errorf("changed: %v", status.Changed)
		}
	}
	restore()
	f.run(f.job())
	f.age()
	f.exec(`update detail_removal_day set began_at=clock_timestamp()`)
	f.exec(`alter table day_close disable trigger user; update day_close set detail_removed_at=null; alter table day_close enable trigger user`)
	totals, visits := f.text(`select count(*) from detail_totals_day`), f.text(visitsLeft)
	f.run(f.job())
	f.want("totals without a mark", `select count(*) from detail_totals_day`, totals)
	f.want("visits", visitsLeft, visits)
	f.want("state", heldUp, f.removing.String()+":mark_missing:0")
	if status := f.status(); len(status.Lost) != 2 {
		t.Errorf("without a mark: %v", status.Lost)
	}
}

// Totals without a mark go in every state of a project and of the job.
func TestUnmarkedTotalsAreDeletedAlways(t *testing.T) {
	f := newFixture(t)
	f.deps.Projects = func(context.Context) ([]int32, error) { return nil, nil }
	for _, state := range []string{`select 1`, `update detail_removal_state set paused_at=now(), paused_by='x'`} {
		if _, err := f.deps.Reports.WriteDetailTotals(t.Context(), f.other.ID, day(3)); err != nil {
			t.Fatal(err)
		}
		f.exec(state)
		f.run(f.job())
		f.want("totals after "+state, `select count(*) from detail_totals_day`, "0")
	}
}

func TestUnmark(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	ctx := t.Context()
	f.run(f.job())
	f.age()
	f.exec(`update detail_removal_day set began_at=clock_timestamp() where day='2026-10-01'`)
	if _, err := f.env.Pool.Exec(ctx, `update day_close set detail_removed_at=null, version=version+1 where site_id=$1 and day='2026-10-01'`, f.removing.ID); err == nil {
		t.Error("the database lets the mark of a day go whose deletion has begun")
	}
	if _, err := f.env.Pool.Exec(ctx, `update day_close set detail_removed_at=null where site_id=$1 and day='2026-10-02'`, f.removing.ID); err == nil {
		t.Error("the database lets a mark go with the same version")
	}
	// As a purge does. The visit is the first one of a visitor who came again on that day, and
	// who is counted by it: another visit has to take its place.
	visit := f.text(`select session_id from sessions_closed s where day='2026-10-02' and site_id=$1 and flags&1<>0 and exists (
		select 1 from sessions_closed o where o.site_id=s.site_id and o.day=s.day and o.visitor_id=s.visitor_id and o.session_id<>s.session_id)
		order by started_at limit 1`, f.removing.ID)
	if visit == "" {
		t.Fatal("no visitor came twice")
	}
	for _, table := range []string{"events", "sessions", "custom_closed", "verified_page_sessions"} {
		f.exec(`delete from `+table+` where site_id=$1 and session_id=`+visit, f.removing.ID)
	}
	if err := pgx.BeginFunc(ctx, f.env.Pool, func(tx pgx.Tx) error {
		_, _, err := closer.DeleteClosedSessions(ctx, tx, f.removing.ID, `select tableoid,ctid from sessions_closed where site_id=$1 and session_id=`+visit, f.removing.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	shared := `select string_agg(key,',' order by key) from detail_totals_day where site_id=` + site + ` and day='2026-10-02' and kind='shared_names' and grouped`
	dimensions := f.text(shared)
	if dimensions == "" {
		t.Fatal("no names grouped on the second day")
	}
	unmarked, again, err := f.job().Unmark(ctx, f.removing.ID, day(1), day(9), "admin")
	if err != nil || len(unmarked) != 1 || !unmarked[0].Equal(day(2)) || len(again) != 1 {
		t.Fatalf("%v, %v, %v; want the second day, to be closed again", unmarked, again, err)
	}
	f.want("marked", markedDays, site+":1")
	f.want("totals", `select string_agg(distinct day::text,',') from detail_totals_day where kind<>'shared_names'`, "2026-10-01")
	f.want("names still grouped", shared, dimensions)
	f.want("to close again", `select day from dirty_day`, "2026-10-02")
	f.run(f.job())
	f.want("marked in the pause", markedDays, site+":1")
	f.want("state", heldUp, site+":paused:0")
	if _, err := closer.CloseDay(ctx, f.env.Pool, []int32{f.removing.ID}, day(2)); err != nil {
		t.Fatal(err)
	}
	if err := f.job().Continue(ctx, f.removing.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	f.run(f.job())
	f.want("finished", finishedDays, site+":1")
	f.want("marked again", markedDays, site+":1 "+site+":2")
	// Without a purge, the day need not be closed again.
	if unmarked, again, err = f.job().Unmark(ctx, f.removing.ID, day(1), day(9), "admin"); err != nil || len(unmarked) != 1 || len(again) != 0 {
		t.Errorf("%v, %v, %v; want the second day, not to be closed again", unmarked, again, err)
	}
}

// A pause and an unmark while the job deletes: it stops before the next batch.
func TestPauseDuringTheDeletion(t *testing.T) {
	f := newFixture(t)
	f.run(f.job())
	f.age()
	job := f.job()
	deletions := 0
	job.Blobs = watched{f.deps.Blobs, func() {
		if deletions++; deletions == 4 { // after the test of the storage
			if err := f.job().Pause(t.Context(), 0, "admin"); err != nil {
				t.Error(err)
			}
		}
	}}
	visits := f.text(visitsLeft)
	f.run(job)
	f.want("visits", visitsLeft, visits)
	f.want("begun", `select count(began_at) from detail_removal_day`, "1")
	unmarked, _, err := f.job().Unmark(t.Context(), f.removing.ID, day(1), day(9), "admin")
	if err != nil || len(unmarked) != 1 || !unmarked[0].Equal(day(2)) {
		t.Errorf("%v, %v; want only the second day", unmarked, err)
	}
	if err := f.job().Continue(t.Context(), 0, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := f.job().Continue(t.Context(), f.removing.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	f.run(f.job())
	f.want("finished", finishedDays, f.removing.String()+":1")
}

func TestRunStopsWhenItHasWorkedLongEnough(t *testing.T) {
	f := newFixture(t)
	f.run(f.job())
	f.age()
	for begun, limit := range []func(*Job){func(j *Job) { j.runTime = 0 }, func(j *Job) { j.runWAL = 0 }} {
		job := f.job()
		limit(job)
		if err := job.Run(t.Context()); err == nil || err.Error() != "run again" {
			t.Errorf("%v, want another run soon", err)
		}
		f.want("begun and finished", `select count(began_at)||' '||count(finished_at) from detail_removal_day`, fmt.Sprint(begun)+" 0")
	}
}

// Days with only raw rows, with old events that have no local day, and with only custom events.
func TestDaysWithoutClosedVisits(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	f.exec(`insert into day_close(site_id,day,status,version) values ($1,'2026-09-28','done',1),($1,'2026-09-29','done',1),($1,'2026-09-30','done',1)`, f.removing.ID)
	f.exec(`delete from events where site_id=$1 and local_day<'2026-10-01'`, f.removing.ID)
	f.exec(`delete from sessions where site_id=$1 and local_day<'2026-10-01'`, f.removing.ID)
	f.exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,engagement_ms) values ($1,30,null,'2026-09-28 10:00Z',1,1,2,5),($1,30,'2026-09-29','2026-09-29 10:00Z',1,2,2,5)`, f.removing.ID)
	f.exec(`insert into custom_closed(site_id,day,session_id,visitor_id,name_id,path_id) values ($1,'2026-09-30',3,1,1,1)`, f.removing.ID)
	// Raw rows from the time when the project kept them for a year.
	if err := db.EnsurePartitions(t.Context(), f.env.Pool, day(1), day(2)); err != nil {
		t.Fatal(err)
	}
	f.exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,engagement_ms) values ($1,365,'2026-10-02','2026-10-02 10:00Z',1,9,2,5)`, f.removing.ID)
	f.run(f.job())
	f.want("kept", `select string_agg(day||' '||reason||' '||found,';') from detail_removal_day_kept`, "")
	f.want("marked", markedDays, site+":28 "+site+":29 "+site+":30 "+site+":1 "+site+":2")
	f.age()
	f.run(f.job())
	f.want("finished", `select count(finished_at) from detail_removal_day`, "5")
	f.want("events", `select count(*) from events where site_id=`+site+` and ts<'2026-10-03'`, "0")
	f.want("custom events", `select count(*) from custom_closed where site_id=`+site+` and day<'2026-10-01'`, "0")
}

func TestDryRunChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.deps.Projects = func(context.Context) ([]int32, error) { return nil, nil }
	f.nameVisits(2, 1, "few")
	f.exec(`update rollup_day set visits=visits+1 where site_id=$1 and day='2026-10-01'`, f.removing.ID)
	all := append([]string{"rollup_day", "rollup_day_dim", "dirty_day"}, changed...)
	before := f.everything(all...)
	estimate, err := f.job().DryRun(t.Context(), f.removing.ID)
	if err != nil {
		t.Fatal(err)
	}
	if f.everything(all...) != before {
		t.Error("something has changed")
	}
	visits := f.text(`select count(*) from sessions_closed where site_id=$1 and day='2026-10-02'`, f.removing.ID)
	if estimate.Days != 1 || len(estimate.Differ["2026-10-01"]) != 1 || fmt.Sprint(estimate.Rows["sessions_closed"]) != visits || estimate.Recordings == 0 || estimate.Bytes < 100*estimate.Rows["sessions_closed"] || estimate.TotalsRows == 0 {
		t.Errorf("%+v; want one day with %s visits, and one that differs", estimate, visits)
	}
	if _, err := f.deps.Reports.WriteDetailTotals(t.Context(), f.removing.ID, day(2)); err != nil {
		t.Fatal(err)
	}
	var kept, hidden int64
	if err := f.pool.QueryRow(t.Context(), `select count(*) filter (where kind<>$2), count(*) filter (where kind=$2)
		from detail_totals_day where site_id=$1 and day='2026-10-02'`, f.removing.ID, closer.HiddenNames).Scan(&kept, &hidden); err != nil || hidden == 0 || estimate.TotalsRows != kept {
		t.Errorf("estimated %d rows, want %d without %d temporary rows, %v", estimate.TotalsRows, kept, hidden, err)
	}
}

// The calendar of the project decides, not the one of the server.
func TestOldestDayByTheCalendarOfTheProject(t *testing.T) {
	env := testapi.New(t)
	org := env.Org(t)
	for _, test := range []struct{ zone, now, through string }{
		{"UTC", "2026-10-12T00:00:00Z", "2026-10-02"},
		{"UTC", "2026-10-11T23:59:59Z", "2026-10-01"},
		{"Etc/GMT+12", "2026-10-12T11:59:59Z", "2026-10-01"},
		{"Etc/GMT+12", "2026-10-12T12:00:00Z", "2026-10-02"},
		{"Pacific/Kiritimati", "2026-10-11T09:59:59Z", "2026-10-01"},
		{"Pacific/Kiritimati", "2026-10-11T10:00:00Z", "2026-10-02"},
		// The clocks of New York change on 8 March and 1 November 2026.
		{"America/New_York", "2026-03-18T03:59:59Z", "2026-03-07"},
		{"America/New_York", "2026-03-18T04:00:00Z", "2026-03-08"},
		{"America/New_York", "2026-11-11T04:59:59Z", "2026-10-31"},
		{"America/New_York", "2026-11-11T05:00:00Z", "2026-11-01"},
	} {
		site := env.SiteInTimezone(t, org, test.zone)
		if _, err := env.Pool.Exec(t.Context(), `update sites set retention_class=7 where id=$1`, site.ID); err != nil {
			t.Fatal(err)
		}
		now, err := time.Parse(time.RFC3339, test.now)
		if err != nil {
			t.Fatal(err)
		}
		job := New(depsOf(env, env.Pool, site))
		job.dbNow = func(context.Context) (time.Time, error) { return now, nil }
		projects, err := job.load(t.Context())
		if err != nil || len(projects) != 1 {
			t.Fatal(projects, err)
		}
		if got := projects[0].through.Format(time.DateOnly); got != test.through {
			t.Errorf("%s at %s: up to %s, want %s", test.zone, test.now, got, test.through)
		}
	}
}

// Raw visits that no total has keep their day, until a person decides or a purge has them.
func TestRawVisitsThatWereNeverCounted(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	restore := f.keep(changed...)
	const view = `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,name_id) values ($1,30,%s,'2026-10-01 10:00Z',77,777,%d,1,(select id from dict where kind=7 and value='Purchase'))`
	for name, event := range map[string]string{
		"a page view": fmt.Sprintf(view, `'2026-10-01'`, 0), "an event": fmt.Sprintf(view, `'2026-10-01'`, 1), "an old page view": fmt.Sprintf(view, `null`, 0),
	} {
		restore()
		f.exec(event, f.removing.ID)
		f.exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,pageviews) values ($1,30,777,77,'2026-10-01 10:00Z','2026-10-01 10:00Z','2026-10-01',1)`, f.removing.ID)
		f.run(f.job())
		f.want(name+": kept", `select day||' '||reason||' '||found from detail_removal_day_kept`, "2026-10-01 totals_differ events")
		f.age()
		f.run(f.job())
		f.want(name+": finished", finishedDays, site+":2")
		f.want(name+": raw rows", `select (select count(*) from events where session_id=777)||' '||(select count(*) from sessions where session_id=777)`, "1 1")
		estimate, err := f.job().DryRun(t.Context(), f.removing.ID)
		if err != nil || !slices.Equal(estimate.Differ["2026-10-01"], []string{"events"}) {
			t.Errorf("%s: dry run %v, %v", name, estimate.Differ, err)
		}
	}
	// The normal way there: the raw rows of a closed day are gone, and one comes late.
	restore()
	f.exec(`delete from events where site_id=$1 and local_day='2026-10-01'`, f.removing.ID)
	f.exec(`delete from sessions where site_id=$1 and local_day='2026-10-01'`, f.removing.ID)
	f.exec(fmt.Sprintf(view, `'2026-10-01'`, 0), f.removing.ID)
	if _, err := closer.CloseDay(t.Context(), f.env.Pool, []int32{f.removing.ID}, day(1)); err != nil {
		t.Fatal(err)
	}
	f.run(f.job())
	f.want("kept after a late visit", `select day||' '||reason||' '||found from detail_removal_day_kept`, "2026-10-01 totals_differ events")
	if kept := f.status().Kept; len(kept) != 1 || kept[0].NotCounted != 1 || kept[0].Totals != kept[0].Visits {
		t.Errorf("%+v; want 1 visit that was not counted", kept)
	}
	// On the list of a purge, or counted on the day before, it is no reason.
	f.exec(`insert into data_purge_requests(id,site_id,from_day,to_day,source,country,requested_by,status) overriding system value values (1,$1,'2026-10-01','2026-10-01','x','','user:1','done')`, f.removing.ID)
	f.exec(`insert into data_purge_sessions(request_id,session_id,local_day,visitor_id,first_ts,last_ts) values (1,777,'2026-10-01',77,now(),now())`)
	f.anotherDay()
	f.run(f.job())
	f.want("marked beside a purged visit", markedDays, site+":1 "+site+":2")
	restore()
	f.exec(`delete from data_purge_requests`)
	f.exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id) select site_id,30,'2026-10-01','2026-10-01 23:59Z',visitor_id,session_id,0,entry_path from sessions_closed where site_id=$1 and day='2026-10-02' limit 1`, f.removing.ID)
	f.exec(`update sessions set pageviews=pageviews+1 where session_id=(select session_id from events where local_day='2026-10-01' and ts='2026-10-01 23:59Z')`)
	f.closeDay(2) // counts it
	f.run(f.job())
	f.want("marked with an event of a visit of the next day", markedDays, site+":1 "+site+":2")
}

// A longer retention period, for ever, or another calendar, chosen after the mark: a day that has
// not begun keeps its visits as long as it is not old enough, and one that has begun is finished.
func TestRetentionThatChangesAfterTheMark(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	restore := f.keep(changed...)
	for _, change := range []string{`retention_class=30`, `retention_class=365`, `retention_class=0`, `timezone='Etc/GMT+12'`} {
		restore()
		f.exec(`update sites set retention_class=7, timezone='UTC'`)
		f.run(f.job())
		f.age()
		f.exec(`update detail_removal_day set began_at=clock_timestamp() where day='2026-10-01'`)
		f.exec(`update sites set ` + change)
		visits := `select count(*) from sessions_closed where site_id=` + site + ` and day='2026-10-02'`
		before := f.text(visits)
		job := f.job()
		job.dbNow = func(context.Context) (time.Time, error) {
			return f.env.Now.Truncate(24 * time.Hour).Add(time.Hour), nil
		}
		job.now = func() time.Time { return f.env.Now.Truncate(24 * time.Hour).Add(time.Hour) }
		f.run(job)
		f.want(change+": finished", finishedDays, site+":1")
		f.want(change+": visits", visits, before)
		f.want(change+": begun", `select count(began_at) from detail_removal_day`, "1")
		f.want(change+": state", heldUp, site+":held_by_setting:0")
	}
	f.exec(`update sites set retention_class=7, timezone='UTC'`)
	f.run(f.job())
	f.want("finished with the first setting", finishedDays, site+":1 "+site+":2")

	// Chosen in the moment before a day begins, or before the next one is marked.
	restore()
	f.run(f.job())
	f.age()
	visits := f.text(visitsLeft)
	job, once := f.job(), sync.Once{}
	job.Blobs = watched{f.deps.Blobs, func() { once.Do(func() { f.exec(`update sites set retention_class=365`) }) }} // the test of the storage
	f.run(job)
	f.want("visits after the change in the last moment", visitsLeft, visits)
	f.want("begun after the change in the last moment", `select count(began_at) from detail_removal_day`, "0")
	f.want("state after the change in the last moment", heldUp, site+":held_by_setting:0")
	restore()
	f.exec(`update sites set retention_class=7`)
	job, once = f.job(), sync.Once{}
	job.Blobs = watched{f.deps.Blobs, func() { once.Do(func() { f.exec(`update sites set retention_class=365`) }) }}
	f.run(job)
	f.want("marked after the change in the last moment", markedDays, "")
}

// A person accepts what the last look at a day has found, and nothing that came after it.
func TestOnlyTotalsThatSomebodyHasSeenAreAccepted(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	totals := []string{"rollup_day", "rollup_day_dim", "cube_day", "visitor_day"}
	restore := f.keep(append(slices.Clone(totals), changed...)...)
	const fault = `update rollup_day set pageviews=pageviews+1 where site_id=$1 and day='2026-10-01'`
	accept := func() int {
		t.Helper()
		days, err := f.job().AcceptTotals(t.Context(), f.removing.ID, day(1), day(2), "admin")
		if err != nil {
			t.Fatal(err)
		}
		return days
	}
	for name, change := range map[string]string{
		"the breakdowns are gone":               `delete from rollup_day_dim where day='2026-10-01'`,
		"another number differs":                `update rollup_day set pageviews=pageviews+1 where day='2026-10-01'`,
		"a visit is gone":                       `delete from sessions_closed where site_id=` + site + ` and session_id=(select min(session_id) from sessions_closed where site_id=` + site + ` and day='2026-10-01')`,
		"a raw visit came that was not counted": `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) select min(site_id),30,'2026-10-01','2026-10-01 10:00Z',77,777,0 from day_close`,
		"it was closed again":                   `update day_close set version=version+1 where day='2026-10-01'`,
	} {
		for _, late := range []bool{false, true} { // after the person has accepted
			restore()
			f.exec(fault, f.removing.ID)
			f.run(f.job())
			f.want(name+": kept", `select day||' '||reason||' '||found from detail_removal_day_kept`, "2026-10-01 totals_differ rollup_day")
			if late {
				if days := accept(); days != 1 {
					t.Fatalf("%s: %d days accepted, want 1", name, days)
				}
			}
			f.exec(change)
			if !late {
				if days := accept(); days != 0 {
					t.Errorf("%s: %d days accepted that nobody has seen so", name, days)
				}
			}
			f.run(f.job())
			f.want(fmt.Sprintf("%s, accepted before %t: marked", name, late), markedDays, site+":2")
			f.want(fmt.Sprintf("%s, accepted before %t: kept", name, late), `select reason||' '||coalesce(accepted_by,'-') from detail_removal_day_kept`, "totals_differ -")
			// Now it was seen, or will be on the next day.
			f.anotherDay()
			f.run(f.job())
			if days := accept(); days != 1 {
				t.Errorf("%s: %d days accepted after the next look, want 1", name, days)
			}
			f.run(f.job())
			f.want(fmt.Sprintf("%s, accepted before %t: marked after the next look", name, late), markedDays, site+":1 "+site+":2")
		}
	}
	// The reports are compared also when the totals are accepted.
	restore()
	f.exec(fault, f.removing.ID)
	f.run(f.job())
	if days := accept(); days != 1 {
		t.Fatalf("%d days accepted, want 1", days)
	}
	job := f.job()
	job.Reports = wrongReports{f.deps.Reports}
	f.run(job)
	f.want("marked although a report differs", markedDays, site+":2")
	f.want("state", heldUp, site+":reports_differ:1")
	f.want("accepted totals beside a report that differs", `select reason||' '||coalesce(accepted_by,'-') from detail_removal_day_kept`, "reports_differ -")
}

// disturbedReports lets something happen once after the totals are written, or after the
// reports are compared.
type disturbedReports struct {
	Reports
	written, compared func()
}

func (r disturbedReports) WriteDetailTotals(ctx context.Context, siteID int32, day time.Time) (int, error) {
	version, err := r.Reports.WriteDetailTotals(ctx, siteID, day)
	r.written()
	return version, err
}

func (r disturbedReports) CompareReports(ctx context.Context, siteID int32, day time.Time, accepted ...string) ([]string, int, error) {
	differ, asked, err := r.Reports.CompareReports(ctx, siteID, day, accepted...)
	r.compared()
	return differ, asked, err
}

// Another server cleans up, or closes the day again, while a day is compared. That is no fault
// of the day.
func TestSomethingHappensWhileADayIsCompared(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	restore := f.keep(changed...)
	cleanUp := func() {
		if err := closer.DeleteLeftTotals(t.Context(), f.env.Pool); err != nil {
			t.Error(err)
		}
	}
	closeAgain := func() {
		if _, err := closer.CloseDay(t.Context(), f.env.Pool, []int32{f.removing.ID}, day(1)); err != nil {
			t.Error(err)
		}
	}
	nothing := func() {}
	for name, happens := range map[string]func(){"a clean-up": cleanUp, "a closing": closeAgain} {
		for _, when := range []string{"written", "compared"} {
			for _, always := range []bool{false, true} {
				restore()
				var once sync.Once
				do := func() { once.Do(happens) }
				if always {
					do = happens
				}
				job := f.job()
				if when == "written" {
					job.Reports = disturbedReports{f.deps.Reports, do, nothing}
				} else {
					job.Reports = disturbedReports{f.deps.Reports, nothing, do}
				}
				f.run(job)
				what := fmt.Sprintf("%s after the totals are %s, always %t", name, when, always)
				if !always {
					f.want(what+": marked", markedDays, site+":1 "+site+":2")
					continue
				}
				f.want(what+": days with another reason", `select string_agg(reason||' '||found,',') from detail_removal_day_kept where reason<>'day_waits'`, "")
				f.anotherDay()
				f.run(f.job())
				f.want(what+": marked later", markedDays, site+":1 "+site+":2")
			}
		}
	}
}

// nameVisits gives visits of a day a campaign, content and term, and closes the day again.
func (f *fixture) nameVisits(on, visits int, name string) {
	f.t.Helper()
	for kind, column := range map[dict.Kind]string{dict.Campaign: "campaign_id", dict.UTMContent: "utm_content_id", dict.UTMTerm: "utm_term_id"} {
		f.exec(`insert into dict(kind,value) values ($1,$2) on conflict do nothing`, kind, name)
		for _, table := range []string{"events", "sessions"} {
			f.exec(`update `+table+` set `+column+`=(select id from dict where kind=$1 and value=$2) where site_id=$3 and session_id in (
				select min(session_id) from sessions where site_id=$3 and local_day=$4 and (pageviews>0 or events>0) group by visitor_id order by 1 limit $5)`, kind, name, f.removing.ID, day(on), visits)
		}
	}
	if _, err := closer.CloseDay(f.t.Context(), f.env.Pool, []int32{f.removing.ID}, day(on)); err != nil {
		f.t.Fatal(err)
	}
}

// personsPage gives the first page of most visits of 1 October an address of a person, and returns a
// query for the visits that the rollups of the two old days have for it.
func (f *fixture) personsPage() string {
	f.t.Helper()
	f.exec(`update dict set value='/user/jane@example.com' where kind=0 and id=(select value_id from rollup_day_dim where site_id=$1 and day='2026-10-01' and dim=7 order by visits desc limit 1)`, f.removing.ID)
	page := `select string_agg(r.day||' '||r.dim||' '||r.visits,',') from rollup_day_dim r join dict d on d.id=r.value_id and d.kind=0
		where r.site_id=` + f.removing.String() + ` and r.day<'2026-10-03' and r.dim in (1,7,8) and d.value='/user/jane@example.com'`
	if f.text(page) == "" {
		f.t.Fatal("no visit begins with the page of a person")
	}
	return page
}

// From the visits to the finished day: the names of few visitors are gone, the sums are not.
func TestRemovalHidesNames(t *testing.T) {
	f := newFixture(t)
	f.nameVisits(3, 5, "common later")
	f.nameVisits(1, 1, "common later")
	f.nameVisits(2, 4, "few")
	f.nameVisits(9, 9, "few") // after the 7 days that count
	f.exec(`update dict set value='jane%40example.com' where value='common later' and kind=6`)
	visits := `select string_agg(day||' '||visits,',' order by day) from (select day, count(*) as visits from sessions_closed where site_id=` + f.removing.String() + ` and day<'2026-10-03' and utm_content_id<>0 group by day) d`
	stored := `select string_agg(day||' '||visits,',' order by day) from (select day, sum(visits) as visits from detail_totals_day where kind='utm_content' and key<>'' group by day) d`
	before := f.text(visits)
	sums := func(dims string) string {
		return `select string_agg(line,',' order by line) from (select concat_ws(' ',day,dim,sum(visits),sum(pageviews),sum(duration_ms)) as line from rollup_day_dim
			where site_id=` + f.removing.String() + ` and day<'2026-10-03' and dim in (` + dims + `) group by day, dim) l`
	}
	rollups, page := f.text(sums("2,7,8,11,17,18")), f.personsPage()
	f.removed()
	f.want("visits with a content", stored, before)
	f.want("sums of the rollups", sums("2,7,8,11,17,18"), rollups)
	f.want("page of a person", page, "")
	campaigns := `select string_agg(distinct (extract(day from r.day)||' '||d.value) collate "C",',') from rollup_day_dim r join dict d on d.id=r.value_id and d.kind=4
		where r.dim=18 and r.site_id=` + f.removing.String() + ` and r.day<'2026-10-03' and d.value in ('common later','few','Other')`
	f.want("campaigns in the rollups", campaigns, "1 Other,1 common later,2 Other")
	names := `select string_agg(distinct (extract(day from day)||' '||key) collate "C",',') from detail_totals_day where key in ('common later','few','jane%40example.com')`
	f.want("names on 1 and 2 October", names, "1 common later")
	f.want("shared rows", `select count(*) from detail_totals_day where grouped and kind in ('utm_campaign','utm_content','utm_term') and day='2026-10-02'`, "3")
}

// A later day counts for the names of the day that is compared. If it changes meanwhile, the
// day is looked at once more, and that is no fault of its totals.
func TestNamesChangeWhileADayIsCompared(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	f.nameVisits(1, 1, "campaign")
	restore := f.keep(changed...)
	for _, always := range []bool{false, true} {
		restore()
		times := 0
		change := func() { // the name becomes common, then rare again
			if times++; times > 1 && !always {
				return
			}
			f.exec(`update sessions_closed set utm_content_id=case when $1 then (select id from dict where kind=5 and value='campaign') else 0 end where site_id=$2 and day='2026-10-05'`, times%2 == 1, f.removing.ID)
			f.exec(`update day_close set version=version+1 where site_id=$1 and day='2026-10-05'`, f.removing.ID)
		}
		job := f.job()
		job.Reports = disturbedReports{f.deps.Reports, change, func() {}}
		f.run(job)
		f.want("names", `select string_agg(distinct key,',') from detail_totals_day where kind='utm_content' and key='campaign'`, map[bool]string{false: "campaign"}[always])
		if !always {
			f.want("marked", markedDays, site+":1 "+site+":2")
			continue
		}
		f.want("why the first day waits", `select string_agg(extract(day from day)||' '||reason,',') from detail_removal_day_kept`, "1 day_waits")
		f.anotherDay()
		f.run(f.job())
		f.want("marked later", markedDays, site+":1 "+site+":2")
	}
}

// A run ends within a day when it has written enough, and the next ones go on.
func TestRunStopsWithinADay(t *testing.T) {
	f := newFixture(t)
	before := f.otherRows()
	f.run(f.job())
	f.age()
	site := f.removing.String()
	rows := `select (select count(*) from sessions_closed where site_id=` + site + ` and day<'2026-10-03')+(select count(*) from custom_closed where site_id=` + site + ` and day<'2026-10-03')
		+(select count(*) from verified_page_sessions where site_id=` + site + ` and day<'2026-10-03')+(select count(*) from replay_sessions where site_id=` + site + ` and day<'2026-10-03')
		+(select count(*) from events where site_id=` + site + ` and local_day<'2026-10-03')+(select count(*) from sessions where site_id=` + site + ` and local_day<'2026-10-03')`
	runs := 0
	for f.text(rows) != "0" {
		if runs++; runs > 1000 {
			t.Fatal("no end")
		}
		left := f.text(rows) + f.text(finishedDays)
		job := f.job()
		job.runWAL = 1000
		if err := job.Run(t.Context()); (err == nil || err.Error() != "run again") && (err != nil || f.text(rows) != "0") {
			t.Fatalf("run %d: %v, want another run soon", runs, err)
		}
		if f.text(rows)+f.text(finishedDays) == left {
			t.Fatalf("run %d has deleted nothing", runs)
		}
		if runs == 1 {
			f.want("begun after a run", `select count(began_at)||' '||count(finished_at) from detail_removal_day`, "1 0")
			f.want("state after a run", heldUp, site+":-:0")
		}
	}
	if runs < 20 {
		t.Errorf("only %d runs", runs)
	}
	f.run(f.job())
	f.want("finished", finishedDays, site+":1 "+site+":2")
	f.nothingLeft(before)
}

// A pause in the moment before a day begins: its mark can still be taken back.
func TestPauseRightBeforeTheDeletion(t *testing.T) {
	f := newFixture(t)
	restore := f.keep(changed...)
	for name, pause := range map[string]func(){
		"a pause of all": func() {
			if err := f.job().Pause(t.Context(), 0, "admin"); err != nil {
				t.Error(err)
			}
		},
		"a pause of the project": func() {
			if err := f.job().Pause(t.Context(), f.removing.ID, "admin"); err != nil {
				t.Error(err)
			}
		},
		"an erasure": func() {
			if _, err := f.env.Pool.Exec(t.Context(), fmt.Sprintf(erasureRow, f.removing.ID, "pending")); err != nil {
				t.Error(err)
			}
		},
	} {
		restore()
		f.run(f.job())
		f.age()
		visits := f.text(visitsLeft)
		var once sync.Once
		job := f.job()
		job.Blobs = watched{f.deps.Blobs, func() { once.Do(pause) }} // the test of the storage
		f.run(job)
		f.want(name+": visits", visitsLeft, visits)
		f.want(name+": begun", `select count(began_at) from detail_removal_day`, "0")
		if unmarked, _, err := f.job().Unmark(t.Context(), f.removing.ID, day(1), day(9), "admin"); err != nil || len(unmarked) != 2 {
			t.Errorf("%s: unmarked %v, %v; want both days", name, unmarked, err)
		}
		f.exec(`delete from profile_erasure_requests`)
	}
}

// A project that is erased meanwhile gets no row that nobody deletes.
func TestNoReasonIsKeptForAnErasedProject(t *testing.T) {
	f := newFixture(t)
	for _, erase := range []string{`update sites set deleted_at=now() where id=$1`, ``} {
		if erase != "" {
			f.exec(erase, f.removing.ID)
		}
		p := &project{id: f.removing.ID, known: &known{days: []time.Time{day(1)}}}
		if erase == "" {
			p.id = 999_999
		}
		if err := f.job().keep(t.Context(), p, DayWaits, closer.Comparison{}); err != nil {
			t.Fatal(err)
		}
		f.want("days kept", `select count(*) from detail_removal_day_kept`, "0")
	}
}

func TestReturnedVisitsNeedTheirTotals(t *testing.T) {
	f := newFixture(t)
	site := f.removing.String()
	f.exec(`create table loaded as select * from sessions_closed where site_id=` + site + ` and day='2026-10-01'`)
	f.removed()
	f.exec(`delete from detail_totals_day where site_id=$1 and day='2026-10-01'`, f.removing.ID)
	f.exec(`insert into sessions_closed select * from loaded`)
	f.exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values ($1,30,null,'2026-10-02 10:00Z',1,1,0)`, f.removing.ID)
	key := replay.SessionKey(f.removing.ID, day(1), 1)
	f.exec(`insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key) values ($1,1,'2026-10-01 01:00Z','2026-10-01 01:00Z','2026-10-01',4,1,$2)`, f.removing.ID, key)
	f.exec(`update detail_removal_day set checked_at=checked_at-interval '7 days'`)
	f.run(f.job())
	f.want("state", heldUp, site+":totals_changed:0")
	f.want("loaded visits", `select count(*) from sessions_closed where site_id=`+site+` and day='2026-10-01'`, f.text(`select count(*) from loaded`))
	f.want("recording", `select count(*) from replay_sessions where site_id=`+site+` and day='2026-10-01'`, "1")
	f.want("other day", `select count(*) from events where site_id=`+site+` and ts='2026-10-02 10:00Z'`, "0")
}
