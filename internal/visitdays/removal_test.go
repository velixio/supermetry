package visitdays_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/detailremoval"
	"supermetry/internal/query"
	"supermetry/internal/replay"
	"supermetry/internal/testapi"
)

// stopAt ends the server, for this test, right before a statement.
type stopAt struct {
	sql  *regexp.Regexp
	stop context.CancelFunc
	hit  bool
}

func (s *stopAt) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if s.sql != nil && s.sql.MatchString(data.SQL) {
		s.hit = true
		s.stop()
	}
	return ctx
}

func (s *stopAt) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The job that removes the visits stops after each of its steps. From the mark of a day
// on a report answers from the totals or refuses, however many rows are left.
func TestReportsWhileVisitsAreRemoved(t *testing.T) {
	s := newSweep(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.env.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := closer.NewRollupBackfill(s.env.Pool, query.CurrentRollupLayout(), nil).Run(ctx); err != nil {
		t.Fatal(err)
	}
	questions := slices.DeleteFunc(s.questions(t), func(q question) bool {
		return !slices.Contains(strings.Split(strings.TrimSpace(readers), "\n"), shortName(q.route))
	})
	before := map[string]testapi.Resp{}
	for _, q := range questions {
		before[q.route.Pattern+q.name()] = s.ask(t, q.route, q.ask)
	}

	// The storage has been the one of this installation for long, and the job ran an hour ago.
	_ = replay.CheckDeletions(ctx, s.env.Pool, s.env.Blobs(), s.env.Now)
	exec(`update instance_settings set settings=jsonb_set(settings,'{replay_storage_owner,since}','"2020-01-01T00:00:00Z"')`)
	exec(`update detail_removal_state set last_run_at=clock_timestamp()-interval '1 hour'`)

	s.expectGrouping(t, 7)
	tracer := &stopAt{}
	config := s.env.Pool.Config()
	config.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var retention int
	if err := pool.QueryRow(ctx, `select max(retention_class) from sites`).Scan(&retention); err != nil {
		t.Fatal(err)
	}
	run := func(sql string) {
		t.Helper()
		stopped, stop := context.WithCancel(ctx)
		defer stop()
		tracer.sql, tracer.stop, tracer.hit = nil, stop, false
		if sql != "" {
			tracer.sql = regexp.MustCompile(sql)
		}
		// With 7 days, the first two of the twelve are old enough. The raw events were stored for longer.
		exec(`update sites set retention_class=7 where set_config('supermetry.detail_removal_confirmed','yes',true)='yes'`)
		// The shorter period is noted as a choice of now, which the project shows.
		defer exec(`update sites set retention_class=$1, detail_removal_since=null`, retention)
		err := detailremoval.New(detailremoval.Deps{
			Pool: pool, Blobs: s.env.Blobs(), Reports: s.env.NewEngine(pool), Layout: query.CurrentRollupLayout(), Now: func() time.Time { return s.env.Now },
			Projects: func(context.Context) ([]int32, error) { return []int32{s.web.ID, s.app.ID}, nil },
			Setting: func(context.Context, pgx.Tx, int32) (detailremoval.Setting, error) {
				return detailremoval.Setting{On: true}, nil
			},
			Servers: func(context.Context) (detailremoval.Reason, error) { return "", nil },
			Space:   func(context.Context) (uint64, uint64, bool, error) { return 0, 0, false, nil },
		}).Run(stopped)
		if err != nil && sql == "" && errors.Unwrap(err) != nil || tracer.hit != (sql != "") {
			t.Fatalf("stop at %q: %v, reached %v", sql, err, tracer.hit)
		}
		s.env.ForgetPlans(s.web)
		s.env.ForgetPlans(s.app)
	}

	same := func(when string) {
		t.Helper()
		for _, q := range questions {
			if changing[shortName(q.route)] != "" {
				continue
			}
			was, now := before[q.route.Pattern+q.name()], s.ask(t, q.route, q.ask)
			if was.Status != now.Status || body(t, was) != body(t, now) {
				t.Errorf("%s: another answer %s\n was %d %s\n now %d %s", q.name(), when, was.Status, body(t, was), now.Status, body(t, now))
			}
		}
	}
	run(`update day_close set detail_removed_at`)
	same("before a day is marked")
	run("")
	person := detailremoval.New(detailremoval.Deps{Pool: s.env.Pool, Reports: s.env.NewEngine(s.env.Pool)})
	for _, site := range []testapi.Site{s.web, s.app} {
		unmarked, again, err := person.Unmark(ctx, site.ID, time.Time{}, s.env.Now, "admin")
		if err != nil || len(unmarked) != 2 || len(again) != 0 {
			t.Fatalf("unmarked %v, to be closed again %v, %v; want two days and none", unmarked, again, err)
		}
		s.env.ForgetPlans(site)
	}
	same("after the marks were taken back")
	for _, site := range []testapi.Site{s.web, s.app} {
		if err := person.Continue(ctx, site.ID, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	run("")
	var marked, rows int
	if err := pool.QueryRow(ctx, `select (select count(*) from day_close where detail_removed_at is not null), (select count(*) from sessions_closed where day<'2026-10-03')`).Scan(&marked, &rows); err != nil || marked != 4 || rows == 0 {
		t.Fatalf("%d days marked with %d visits, %v; want 4 with all of them", marked, rows, err)
	}
	s.compare(t, questions, before, true)
	exec(`update detail_removal_day set marked_at=marked_at-interval '7 days', due_at=due_at-interval '7 days'`)
	for _, sql := range []string{
		`delete from replay_sessions`, `delete from "verified_page_sessions"`, `delete from "events_`, `delete from "sessions_r`,
		`delete from "sessions_closed"`, `update detail_removal_day set finished_at`,
	} {
		run(sql)
		s.compare(t, questions, before, true)
	}
	run("")
	s.compare(t, questions, before, false)
	for table, day := range map[string]string{"sessions_closed": "day", "custom_closed": "day", "verified_page_sessions": "day", "events": "local_day", "sessions": "local_day", "replay_sessions": "day"} {
		if err := pool.QueryRow(ctx, `select count(*) from `+table+` where `+day+`<'2026-10-03'`).Scan(&rows); err != nil || rows != 0 {
			t.Errorf("%d rows of the removed days left in %s, %v", rows, table, err)
		}
	}
	if err := pool.QueryRow(ctx, `select count(*) from detail_removal_day where finished_at is not null`).Scan(&marked); err != nil || marked != 4 {
		t.Errorf("%d days finished, %v; want 4", marked, err)
	}
}
