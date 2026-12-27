package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/detailremoval"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/goals"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/platform/store"
	"supermetry/internal/query"
	"supermetry/internal/replay"
	"supermetry/internal/scheduler"
	"supermetry/internal/testapi"
	"supermetry/internal/testpg"
)

// removalInstallation is a database with two projects that have visits from 1 to 12 October
// 2026, and the servers on it. All closed days are older than the 7 days of raw events.
type removalInstallation struct {
	t                *testing.T
	env              *testapi.Env
	org              testapi.Org
	session          *http.Cookie
	project, other   testapi.Site
	sites            *sitesvc.Sites
	files            []string // of the recordings
	questions        []string
	before           map[string]string // the answers
	untouched        map[string]string // rows of days and projects that keep their details
	server, neighbor *removalServer
}

type removalServer struct {
	signs *detailremoval.Servers
	job   *detailremoval.Job
}

const oldDays = `(site_id=%d and %s between '2026-10-01' and '2026-10-11')`

var detailTables = map[string]string{
	"sessions_closed": "day", "custom_closed": "day", "verified_page_sessions": "day", "events": "local_day", "sessions": "local_day", "replay_sessions": "day",
}

func newRemovalInstallation(t *testing.T) *removalInstallation {
	t.Helper()
	t.Setenv("PGAPPNAME", db.ApplicationName) // the connections of the test are those of a server
	env := testapi.New(t)
	in := &removalInstallation{t: t, env: env, org: env.Org(t)}
	in.session = env.Session(t, in.org.Owner)
	in.project, in.other = env.DemoSite(t, in.org, 12), env.DemoSite(t, env.Org(t), 12)
	in.exec(`update sites set is_demo=false, retention_class=7`)
	env.RefreshSites(t)
	if _, err := closer.NewRollupBackfill(env.Pool, query.CurrentRollupLayout(), nil).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Verified pages, which the demo has none of.
	in.exec(`update events set path_policy_id='policy', path_sanitizer_version=1 where kind=0 and path_id>0 and local_day<'2026-10-04'`)
	// Two sources with enough visitors on each day: the reports of removed days have no rare names,
	// and the answers here have to stay the same. TestMarkHidesNamesInRollups is about rare ones.
	for _, table := range []string{"events", "sessions"} {
		in.exec(`update ` + table + ` set source_id=(select id from dict where kind=2 and value<>'Other' order by id offset visitor_id%2 limit 1) where source_id<>0`)
	}
	for n := range 11 {
		if _, err := closer.CloseDay(t.Context(), env.Pool, []int32{in.project.ID, in.other.ID}, time.Date(2026, 10, n+1, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	data := &store.Store{Pool: env.Pool}
	registry := sitesvc.NewRegistry(data, 0)
	t.Cleanup(registry.Close)
	in.sites = sitesvc.New(data, registry)
	rows, err := env.Pool.Query(t.Context(), `select blob_key from replay_sessions`)
	if err != nil {
		t.Fatal(err)
	}
	if in.files, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(in.files) == 0 {
		t.Fatalf("%d recordings, %v", len(in.files), err)
	}
	// The storage has been the one of this installation for long.
	_ = replay.CheckDeletions(t.Context(), env.Pool, env.Blobs(), time.Now())
	in.exec(`update instance_settings set settings=jsonb_set(settings,'{replay_storage_owner,since}','"2020-01-01T00:00:00Z"')`)
	in.server, in.neighbor = in.newServer("one", "0.3.0"), in.newServer("two", "0.3.0")

	for _, report := range []string{"summary?", "timeseries?interval=day&", "breakdown?dimension=page&", "breakdown?dimension=country&", "breakdown?dimension=source&"} {
		in.questions = append(in.questions, "/api/private/stats/"+report+"period=custom&date_from=2026-10-01&date_to=2026-10-11&site_id="+in.project.String())
	}
	in.before = in.answers()
	in.untouched = in.rowsLeft()
	return in
}

func (in *removalInstallation) newServer(id, version string) *removalServer {
	in.t.Helper()
	signs := &detailremoval.Servers{Pool: in.env.Pool, Version: version, ID: id}
	definitions := goals.New(&store.Store{Pool: in.env.Pool}, 0)
	in.t.Cleanup(definitions.Close)
	job := newDetailRemoval(in.env.Pool, in.env.Blobs(), in.env.NewEngine(in.env.Pool), definitions, signs)
	job.Space = func(context.Context) (uint64, uint64, bool, error) { return 0, 0, false, nil }
	return &removalServer{signs, job}
}

func (in *removalInstallation) exec(sql string, args ...any) {
	in.t.Helper()
	if _, err := in.env.Pool.Exec(in.t.Context(), sql, args...); err != nil {
		in.t.Fatalf("%s: %v", sql, err)
	}
}

func (in *removalInstallation) text(sql string, args ...any) string {
	in.t.Helper()
	var value string
	if err := in.env.Pool.QueryRow(in.t.Context(), `select coalesce((`+sql+`)::text,'')`, args...).Scan(&value); err != nil {
		in.t.Fatalf("%s: %v", sql, err)
	}
	return value
}

func (in *removalInstallation) want(what, sql, want string) {
	in.t.Helper()
	if got := in.text(sql); got != want {
		in.t.Errorf("%s: %q, want %q", what, got, want)
	}
}

func (in *removalInstallation) answers() map[string]string {
	in.t.Helper()
	in.env.ForgetPlans(in.project)
	answers := map[string]string{}
	for _, path := range in.questions {
		answer := in.env.Do(in.t, testapi.Req{Name: in.t.Name(), Method: http.MethodGet, Path: path, Cookie: in.session})
		if answer.Status != http.StatusOK {
			in.t.Fatalf("%s: %d %s", path, answer.Status, answer.Body)
		}
		answers[path] = string(answer.Body)
	}
	return answers
}

func (in *removalInstallation) sameAnswers(when string) {
	in.t.Helper()
	for path, answer := range in.answers() {
		if answer != in.before[path] {
			in.t.Errorf("%s: %s\n%s\nwant\n%s", when, path, answer, in.before[path])
		}
	}
}

// rowsLeft are the rows with details that nothing may touch.
func (in *removalInstallation) rowsLeft() map[string]string {
	in.t.Helper()
	left := map[string]string{}
	for table, day := range detailTables {
		left[table] = in.text(`select count(*)||' '||coalesce(md5(string_agg(r::text,'' order by r::text)),'') from ` + table + ` r where not coalesce(` + fmt.Sprintf(oldDays, in.project.ID, day) + `,false)`)
	}
	return left
}

func (in *removalInstallation) details() string {
	in.t.Helper()
	var counts []string
	for _, table := range slices.Sorted(maps.Keys(detailTables)) {
		counts = append(counts, in.text(`select count(*) from `+table+` where `+fmt.Sprintf(oldDays, in.project.ID, detailTables[table])))
	}
	return strings.Join(counts, " ")
}

// pass lets time go by: every time that the removal has stored becomes older. The servers run
// all the while.
func (in *removalInstallation) pass(duration time.Duration) {
	in.t.Helper()
	const step = 12 * time.Hour
	for ; duration > 0; duration -= step {
		by := min(step, duration)
		for table, columns := range map[string][]string{
			"sites": {"detail_removal_since"}, "detail_removal_state": {"last_run_at", "waits_until", "paused_at"},
			"detail_removal_day": {"marked_at", "due_at", "began_at", "finished_at", "checked_at"},
			"detail_removal":     {"checked_at", "since", "worked_at"}, "detail_removal_day_kept": {"checked_at"},
			"server_state": {"changed_at", "older_at"}, "server_signs": {"started_at", "seen_at"},
		} {
			sets := make([]string, len(columns))
			for index, column := range columns {
				sets[index] = column + "=" + column + "-$1::interval"
			}
			in.exec(`update `+table+` set `+strings.Join(sets, ","), by)
		}
		in.run()
	}
}

// run is one turn of the scheduler on both servers.
func (in *removalInstallation) run() {
	in.t.Helper()
	for _, server := range []*removalServer{in.server, in.neighbor} {
		if err := server.signs.Show(in.t.Context()); err != nil {
			in.t.Fatal(err)
		}
	}
	for _, server := range []*removalServer{in.server, in.neighbor} {
		if err := detailRemovalJob(server.job).Run(in.t.Context()); err != nil && err.Error() != "run again" {
			in.t.Fatal(err)
		}
	}
}

func (in *removalInstallation) choose(patch sitesvc.SitePatch) {
	in.t.Helper()
	patch.RecentSignIn = true
	owner := authz.Principal{UserID: in.org.Owner.ID, OrgID: in.org.ID, Role: authz.RoleOwner}
	if _, err := in.sites.Update(in.t.Context(), owner, in.project.ID, patch); err != nil {
		in.t.Fatal(err)
	}
}

// page is what the settings of the project say about the removal.
func (in *removalInstallation) page() api.DetailRemovalStatus {
	in.t.Helper()
	status, err := detailRemovalState{newDetailRemoval(in.env.Pool, nil, nil, nil, nil)}.DetailRemovalStatus(in.t.Context(), in.project.ID)
	if err != nil {
		in.t.Fatal(err)
	}
	return status
}

func (in *removalInstallation) command(args ...string) string {
	in.t.Helper()
	do, err := parseDetailRemoval(args)
	if err != nil {
		in.t.Fatal(err)
	}
	var out bytes.Buffer
	if err := do.run(in.t.Context(), in.env.Pool, &out); err != nil {
		in.t.Fatalf("%v: %v", args, err)
	}
	return out.String()
}

const (
	markedDays   = `select count(*) from day_close where detail_removed_at is not null`
	finishedDays = `select count(*) from detail_removal_day where finished_at is not null`
	reasonForAll = `select reason from detail_removal_state`
	day          = 24 * time.Hour
)

// A project from the switch to its last finished day, with the job, the setting and the signs
// of the servers as they are in a server.
func TestDetailRemovalFromTheSwitchToTheEnd(t *testing.T) {
	in := newRemovalInstallation(t)
	in.want("Web Vitals outside the visit count", `select exists (
		select 1 from sessions_closed s join custom_closed c using(site_id,day,session_id)
		join dict d on d.kind=7 and d.id=c.name_id
		where s.site_id=`+in.project.String()+` and s.day between '2026-10-01' and '2026-10-11'
		  and s.custom=0 and d.value='Web Vitals' and not -d.id=any(s.seq))`, "true")
	full := in.details()
	if strings.HasPrefix(full, "0 ") || strings.Contains(full, " 0") {
		t.Fatalf("a table has nothing to delete: %s", full)
	}
	totals, keep, week := store.KeepTotals, store.KeepDetails, 7
	nothingGone := func(when, marked string) {
		t.Helper()
		in.want(when+": marked days", markedDays, marked)
		if got := in.details(); got != full {
			t.Errorf("%s: %s rows, want %s", when, got, full)
		}
	}

	// All projects keep their details, however long the servers run.
	in.run()
	in.want("the first run ever", reasonForAll, string(detailremoval.WaitsAgain))
	in.pass(9 * day)
	in.want("later", reasonForAll, "")
	nothingGone("before the switch", "0")

	in.choose(sitesvc.SitePatch{DetailRetention: &totals, Confirmed: sitesvc.Confirmation{Removal: true, SeenDays: &week}})
	in.pass(6*day + 12*time.Hour)
	nothingGone("6.5 days after the switch", "0")

	// An older server is started, and stopped again.
	config := in.env.Pool.Config()
	config.ConnConfig.RuntimeParams["application_name"] = "supermetry"
	older, err := pgxpool.NewWithConfig(t.Context(), config)
	if err == nil {
		err = older.Ping(t.Context())
	}
	if err != nil {
		t.Fatal(err)
	}
	in.pass(3 * day)
	in.want("beside an older server", reasonForAll, string(detailremoval.OlderServer))
	nothingGone("beside an older server", "0")
	if page := in.page(); !slices.Contains(page.Reasons, "older_server") || !slices.Equal(page.Server.OlderConnections, []string{"supermetry"}) || page.Server.OlderSeenAt == nil {
		t.Errorf("page beside an older server: %+v", page)
	}
	older.Close()
	for deadline := time.Now().Add(10 * time.Second); in.text(`select count(*) from pg_stat_activity where datname=current_database() and application_name='supermetry'`) != "0"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the connection of the older server stays")
		}
	}
	in.run()
	in.pass(12 * time.Hour)
	in.want("12 hours after an older server", reasonForAll, string(detailremoval.OlderServer))
	nothingGone("12 hours after an older server", "0")
	in.pass(day)
	nothingGone("marked", "11")
	in.sameAnswers("marked")
	if page := in.page(); len(page.Reasons) != 0 || page.Days.Marked != 11 || page.NextDeletionAt == nil || page.LastRunAt == nil {
		t.Errorf("page with marked days: %+v", page)
	}

	// Back to all details, for longer than the 7 days of a mark.
	in.choose(sitesvc.SitePatch{DetailRetention: &keep})
	in.pass(9 * day)
	nothingGone("switched back", "11")
	in.want("switched back", `select reason from detail_removal where site_id=`+in.project.String(), string(detailremoval.HeldBySetting))
	if got := in.command("status"); !strings.Contains(got, "keeps all details") || !strings.Contains(got, "11 marked and with details") || !strings.Contains(got, "(held_by_setting)") {
		t.Errorf("status:\n%s", got)
	}

	// In the trash the marks still count: an older version could restore the project.
	in.exec(`update sites set deleted_at=now() where id=` + in.project.String())
	for _, got := range []string{in.command("status"), in.command("status", in.project.PublicID)} {
		if !strings.Contains(got, "with the trash: 11 can be unmarked, 0 cannot") || !strings.Contains(got, "in the trash; keeps all details") || !strings.Contains(got, "11 marked and with details") {
			t.Errorf("status with the project in the trash:\n%s", got)
		}
	}
	in.exec(`update sites set deleted_at=null where id=` + in.project.String())

	// And to totals again: 7 more days. In between a server of another version starts.
	in.choose(sitesvc.SitePatch{DetailRetention: &totals, Confirmed: sitesvc.Confirmation{Removal: true, SeenDays: &week}})
	in.pass(6 * day)
	nothingGone("switched on again", "11")
	in.exec(`delete from server_signs where id='two'`)
	in.neighbor = in.newServer("two again", "0.3.1")
	in.pass(day + 12*time.Hour)
	in.want("beside another version", reasonForAll, string(detailremoval.UpdateRecent))
	nothingGone("beside another version", "11")
	in.exec(`delete from server_signs where id='one'`)
	in.server = in.newServer("one again", "0.3.1")
	in.run()
	in.pass(12 * time.Hour)
	nothingGone("12 hours after the update", "11")

	// The day after, the ordinary schedulers of both servers do it.
	in.exec(`update server_state set changed_at=changed_at-interval '12 hours'`)
	in.want("before the end", finishedDays, "0")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 2)
	for _, server := range []*removalServer{in.server, in.neighbor} {
		job := detailRemovalJob(server.job)
		job.Every = 50 * time.Millisecond
		go func() { done <- scheduler.New(in.env.Pool, nil, job).Run(ctx) }()
	}
	for deadline := time.Now().Add(2 * time.Minute); in.text(finishedDays) != "11" && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
	}
	stop()
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	in.want("finished", finishedDays, "11")
	in.wholeDatabase()
	in.sameAnswers("finished")

	// Nothing more happens, also after going back once more.
	in.choose(sitesvc.SitePatch{DetailRetention: &keep})
	in.pass(9 * day)
	in.wholeDatabase()
	in.sameAnswers("in the end")
	in.want("in the end", finishedDays, "11")
	in.want("rows that came back", `select count(*) from detail_removal_day where came_back is not null`, "0")
	if got := in.command("status", in.project.PublicID); !strings.Contains(got, "11 finished; 0 kept") || !strings.Contains(got, "0 can be unmarked, 11 cannot") || strings.Contains(got, "Held up") {
		t.Errorf("status:\n%s", got)
	}
	in.want("audit entries", `select string_agg((metadata->>'from')||'-'||(metadata->>'to'),' ' order by id) from audit_log where action='site.detail_retention_changed'`, "keep-totals totals-keep keep-totals totals-keep")
}

// wholeDatabase looks for what may be left of the finished days, and that all else is there.
func (in *removalInstallation) wholeDatabase() {
	in.t.Helper()
	if got, want := in.details(), strings.TrimSpace(strings.Repeat("0 ", len(detailTables))); got != want {
		in.t.Errorf("details of finished days: %s", got)
	}
	in.want("days with a mark, a record, and an end", `select count(*) from day_close d join detail_removal_day r using (site_id,day)
		where d.detail_removed_at is not null and r.finished_at is not null and r.began_at is not null and d.version=r.version`, "11")
	in.want("marks without a record", `select count(*) from day_close d where detail_removed_at is not null and not exists (select 1 from detail_removal_day r where r.site_id=d.site_id and r.day=d.day)`, "0")
	in.want("totals of unmarked days", `select count(*) from detail_totals_day t where not exists (select 1 from day_close d where d.site_id=t.site_id and d.day=t.day and d.detail_removed_at is not null)`, "0")
	in.want("days without totals", `select count(*) from detail_removal_day r where not exists (select 1 from detail_totals_day t where t.site_id=r.site_id and t.day=r.day)`, "0")
	in.want("other projects", `select count(*) from detail_removal_day where site_id<>`+in.project.String(), "0")
	for table, want := range in.untouched {
		if got := in.rowsLeft()[table]; got != want {
			in.t.Errorf("rows of %s that stay: %s, want %s", table, got, want)
		}
	}
	for _, key := range in.files {
		file, err := in.env.Blobs().Open(in.t.Context(), key)
		if err == nil {
			file.Close()
		}
		if there, entry := err == nil, in.text(`select count(*) from replay_sessions where blob_key=$1`, key) != "0"; there != entry {
			in.t.Errorf("a recording has a file: %v, an entry: %v", there, entry)
		}
	}
	// Any other table that leads from a finished day to a visit.
	rows, err := in.env.Pool.Query(in.t.Context(), `select distinct c.table_name::text, d.column_name::text from information_schema.columns c
		join information_schema.columns d using (table_schema, table_name) join information_schema.tables t using (table_schema, table_name)
		where c.table_schema=current_schema() and c.column_name in ('session_id','visitor_id') and d.column_name in ('day','local_day') and t.table_type='BASE TABLE'
			and c.table_name !~ '_[0-9]{4}' order by 1, 2`)
	if err != nil {
		in.t.Fatal(err)
	}
	type place struct{ Table, Day string }
	places, err := pgx.CollectRows(rows, pgx.RowToStructByPos[place])
	if err != nil || len(places) < len(detailTables)-1 {
		in.t.Fatalf("found %v, %v", places, err)
	}
	for _, p := range places {
		if in.text(`select count(*) from information_schema.columns where table_schema=current_schema() and table_name=$1 and column_name='site_id'`, p.Table) == "0" {
			continue
		}
		in.want("rows of single visits in "+p.Table, `select count(*) from `+p.Table+` where `+fmt.Sprintf(oldDays, in.project.ID, p.Day), "0")
	}
}

func TestDetailRemovalCommands(t *testing.T) {
	in := newRemovalInstallation(t)
	project := in.project.String()
	tables := func() map[string]string {
		t.Helper()
		rows, err := in.env.Pool.Query(t.Context(), `select c.relname::text from pg_class c where c.relkind='r' and c.relnamespace=current_schema()::regnamespace order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		stored := map[string]string{}
		for _, name := range names {
			stored[name] = in.text(`select count(*)||' '||coalesce(sum(hashtextextended(r::text,0)),0) from ` + pgx.Identifier{name}.Sanitize() + ` r`)
		}
		return stored
	}
	before := tables()
	one := in.command("dry-run", project)
	if !strings.Contains(one, "Project "+project+": 11 day(s) would keep only their totals") || !strings.Contains(one, "sessions_closed ") || strings.Contains(one, "recordings: 0") || !strings.Contains(one, "Nothing was changed.") {
		t.Errorf("dry run:\n%s", one)
	}
	if all := in.command("dry-run"); strings.Count(all, "11 day(s)") != 2 {
		t.Errorf("dry run of all:\n%s", all)
	}
	in.command("status")
	in.command("status", in.project.PublicID)
	for name, now := range tables() {
		if now != before[name] {
			t.Errorf("the dry run or the status has changed %s", name)
		}
	}

	in.exec(`update sites set detail_retention='totals' where id=$1`, in.project.ID)
	in.run()
	if got := in.command("status"); !strings.Contains(got, "(waits_again)") || !strings.Contains(got, "Everything waits until") || !strings.Contains(got, "keeps only totals after 7 days") || !strings.Contains(got, "The first day is marked after") {
		t.Errorf("status after the first run:\n%s", got)
	}
	if page := in.page(); !slices.Contains(page.Reasons, "waits_again") || page.WaitsUntil == nil {
		t.Errorf("page after the first run: %+v", page)
	}
	in.command("pause", project)
	in.command("pause")
	if page := in.page(); !slices.Contains(page.Reasons, "paused") || page.PausedFor == nil || *page.PausedFor != api.DetailRemovalPausedForAll || page.Server.PausedBy == nil || !strings.HasPrefix(*page.Server.PausedBy, "command line") {
		t.Errorf("page of a paused server: %+v", page)
	}
	in.pass(9 * day)
	in.want("paused", reasonForAll, string(detailremoval.Paused))
	if got := in.command("continue", project); !strings.Contains(got, "still paused for all projects") || strings.Contains(got, "goes on") {
		t.Errorf("a project goes on in a pause of all:\n%s", got)
	}
	in.command("pause", project)
	if got := in.command("continue"); !strings.Contains(got, "goes on with the next run") || !strings.Contains(got, "Project "+project+" has a pause of its own") {
		t.Errorf("all go on, but not the project:\n%s", got)
	}
	in.want("the reason right after", reasonForAll, "")
	in.pass(12 * time.Hour)
	in.want("the pause of the project stays", markedDays, "0")
	if page := in.page(); page.PausedFor == nil || *page.PausedFor != api.DetailRemovalPausedForProject || !slices.Contains(page.Reasons, "paused") {
		t.Errorf("page of a paused project: %+v", page)
	}
	if got := in.command("status"); !strings.Contains(got, "Paused since") || !strings.Contains(got, "command line") {
		t.Errorf("status of a paused project:\n%s", got)
	}
	if got := in.command("continue", project); !strings.Contains(got, "goes on with the next run") || strings.Contains(got, "stays paused") {
		t.Errorf("the project goes on:\n%s", got)
	}
	in.want("what held the project up", `select reason from detail_removal where site_id=`+project, "")

	// A day whose totals differ waits for a decision.
	in.exec(`update rollup_day set visits=visits+1 where site_id=$1 and day in ('2026-10-04','2026-10-05')`, in.project.ID)
	in.pass(12 * time.Hour)
	in.want("days that agree", markedDays, "9")
	if got := in.command("status", project); !strings.Contains(got, "2026-10-04 keeps its details (totals_differ") || !strings.Contains(got, "accept-totals") {
		t.Errorf("status of days that differ:\n%s", got)
	}
	if page := in.page(); !slices.Contains(page.Reasons, "totals_differ") || page.KeptTotal != 2 || page.Kept[0].Day.String() != "2026-10-04" || page.Kept[0].Reason != "totals_differ" || page.Kept[0].LateEvents {
		t.Errorf("page with days that differ: %+v", page)
	}
	if got := in.command("close-again", project, "2026-10-04"); !strings.HasPrefix(got, "1 day(s)") {
		t.Error(got)
	}
	in.want("to be closed", `select string_agg(day::text,' ') from dirty_day`, "2026-10-04")
	if got := in.command("accept-totals", project, "2026-10-05", "2026-10-06"); !strings.HasPrefix(got, "The totals of 1 day(s)") {
		t.Error(got)
	}
	if got := in.command("unmark", project, "2026-10-01", "2026-10-02"); !strings.HasPrefix(got, "2 day(s) keep their details: 2026-10-01, 2026-10-02\n") || !strings.Contains(got, "continue "+project) {
		t.Error(got)
	}
	in.want("marked after unmark", markedDays, "7")
	in.exec(`update sites set deleted_at=now() where id=` + project) // also in the trash
	if got := in.command("unmark", project); !strings.HasPrefix(got, "7 day(s)") {
		t.Error(got)
	}
	in.exec(`update sites set deleted_at=null where id=` + project)
	in.want("all unmarked", markedDays, "0")
	in.exec(`update rollup_day set visits=visits-1 where site_id=$1 and day in ('2026-10-04','2026-10-05')`, in.project.ID)
	in.want("audit entries", `select string_agg(replace(action,'detail_removal_',''),' ' order by id) from audit_log where action like '%detail_removal%' and metadata->>'by' like 'command line%'`,
		"site.paused instance.paused site.continued site.paused instance.continued site.continued site.close_again site.totals_accepted site.unmarked site.unmarked")
	in.sameAnswers("after all commands")

	// After a restore everything waits again, and the command and the status say so.
	in.exec(`update detail_removal_state set identity='another'`)
	in.run()
	in.want("restored", reasonForAll, string(detailremoval.Restored))
	if got := in.command("continue"); !strings.Contains(got, "Everything waits until") || strings.Contains(got, "goes on") {
		t.Errorf("continue after a restore:\n%s", got)
	}
	if got := in.command("status"); !strings.Contains(got, "(waits_again)") || strings.Contains(got, "(restored)") {
		t.Errorf("status after it:\n%s", got)
	}
	in.exec(`update detail_removal_state set waits_until=null, last_run_at=last_run_at-interval '25 hours'`)
	if got := in.command("continue"); !strings.Contains(got, "with the next run everything waits for 7 days") {
		t.Errorf("continue after a day without a run:\n%s", got)
	}
}

// A server starts although another transaction holds the row that it notes itself in.
func TestTheSignDoesNotHoldUpTheStart(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `select 1 from server_state for update`); err != nil {
		t.Fatal(err)
	}
	servers := &detailremoval.Servers{Pool: pool, Version: "0.3.0", ID: "one"}
	began := time.Now()
	showAtStart(ctx, servers)
	if took := time.Since(began); took < time.Second || took > 10*time.Second {
		t.Errorf("the start waited %s, want about 2 seconds", took)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	showAtStart(ctx, servers)
	var shown int
	if err := pool.QueryRow(ctx, `select count(*) from server_signs`).Scan(&shown); err != nil || shown != 1 {
		t.Errorf("%d signs after the lock, %v", shown, err)
	}
}

func TestDetailRemovalArguments(t *testing.T) {
	for _, args := range [][]string{
		{}, {"delete"}, {"status", "1", "2"}, {"pause", "--all"}, {"unmark"}, {"unmark", ""}, {"unmark", "1", "yesterday"}, {"unmark", "1", "2026-10-02", "2026-10-01"},
		{"close-again", "1"}, {"accept-totals", "1"}, {"accept-totals", "1", "2026-10-01", "2026-10-02", "2026-10-03"},
	} {
		var out bytes.Buffer
		if err := detailRemovalCommand(t.Context(), args, &out, func(string) string { t.Fatalf("%q reads the settings", args); return "" }); err == nil || !strings.Contains(err.Error(), "usage: supermetry detail-removal") {
			t.Errorf("%q: %v", args, err)
		}
	}
	if do, err := parseDetailRemoval([]string{"close-again", "7", "2026-10-02"}); err != nil || do.from != do.to || do.project != "7" {
		t.Errorf("one day: %+v, %v", do, err)
	}
	var out bytes.Buffer
	if err := detailRemovalCommand(t.Context(), []string{"--help"}, &out, os.Getenv); err != nil || !strings.Contains(out.String(), "dry-run") {
		t.Errorf("help: %v %s", err, &out)
	}
	for _, reason := range detailremoval.Reasons() {
		if reasonTexts[reason] == "" {
			t.Errorf("status does not explain %s", reason)
		}
	}
}

// The totals of a day are never counted with goals that could not be read.
func TestTotalsNeedTheGoals(t *testing.T) {
	reports := &countedReports{}
	failing := freshGoals{reports, invalidator(func() error { return errors.New("away") })}
	if _, err := failing.WriteDetailTotals(t.Context(), 1, time.Time{}); err == nil {
		t.Error("totals are written without the goals")
	}
	if err := failing.CountDetailTotals(t.Context(), nil, 1, time.Time{}); err == nil {
		t.Error("totals are counted without the goals")
	}
	if reports.asked != 0 {
		t.Errorf("asked %d times", reports.asked)
	}
	fresh := freshGoals{reports, invalidator(func() error { return nil })}
	if _, err := fresh.WriteDetailTotals(t.Context(), 1, time.Time{}); err != nil || reports.asked != 1 {
		t.Errorf("asked %d times, %v", reports.asked, err)
	}
}

type invalidator func() error

func (f invalidator) Invalidate() error { return f() }

type countedReports struct {
	detailremoval.Reports
	asked int
}

func (r *countedReports) WriteDetailTotals(context.Context, int32, time.Time) (int, error) {
	r.asked++
	return 1, nil
}

func (r *countedReports) CountDetailTotals(context.Context, pgx.Tx, int32, time.Time) error {
	r.asked++
	return nil
}

func TestDatabaseSpace(t *testing.T) {
	pool := testapi.New(t).Pool
	asked := ""
	free, total, known, err := databaseSpace(t.Context(), pool, func(path string) (uint64, uint64, error) {
		asked = path
		return 1, 2, nil
	})
	if err != nil || known != (asked != "") || known && (free != 1 || total != 2) {
		t.Errorf("free %d of %d, known %v, asked %q, %v", free, total, known, asked, err)
	}
	if _, _, known, err := databaseSpace(t.Context(), pool, func(string) (uint64, uint64, error) { return 0, 0, os.ErrNotExist }); known || err != nil {
		t.Errorf("a directory that is not here: known %v, %v", known, err)
	}
	if free, total, err := diskSpace(t.TempDir()); err != nil || free == 0 || total < free {
		t.Errorf("free %d of %d, %v", free, total, err)
	}
}

func TestDetailRemovalDryRunWithWebVitals(t *testing.T) {
	in := newRemovalInstallation(t)
	project := in.project.String()
	// A late event in a visit with Web Vitals and an event without a visit
	// keep their own days. The other visits with Web Vitals are counted.
	in.exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id)
		select site_id,retention_class,local_day,ts,visitor_id,session_id,1,
		       (select min(id) from dict where kind=7 and value<>'Web Vitals')
		from events where site_id=$1 and local_day between '2026-10-01' and '2026-10-10'
		  and kind=1 and session_id<>0 and name_id=(select id from dict where kind=7 and value='Web Vitals')
		order by ts limit 1`, in.project.ID)
	in.exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id)
		select site_id,retention_class,local_day,ts,visitor_id,0,1,
		       (select min(id) from dict where kind=7 and value<>'Web Vitals')
		from events where site_id=$1 and local_day='2026-10-11' limit 1`, in.project.ID)
	got := in.command("dry-run", project)
	if !strings.Contains(got, "Project "+project+": 9 day(s) would keep only their totals") ||
		strings.Count(got, "would keep its details, because its totals differ: events") != 2 {
		t.Errorf("dry run:\n%s", got)
	}
}
