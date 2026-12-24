package writer

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/privacy"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

func deletionFixture(t *testing.T) (*pgxpool.Pool, *Writer, time.Time) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := utcDay(time.Now()).AddDate(0, 0, -1)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`insert into orgs(id,name,slug) overriding system value values (1,'Org','org')`,
		`insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values (1,1,'late00000001','Site','UTC',30)`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	w := New(pool, nil, 10, time.Second, time.Second)
	w.SetTrackingPolicy(privacy.Identified, reliabilityRegistry{site: sites.Site{ID: 1, PublicID: "late00000001", TZ: time.UTC, ProfilesEnabled: true}})
	return pool, w, day
}

// The event of a late visit is stored first, and the day is closed again before
// the visit follows.
func TestALateVisitReachesItsClosedDay(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := context.Background()
	at := day.Add(9 * time.Hour)
	closeDay := func(wantDirty, wantClosed int) {
		t.Helper()
		var dirty, closed int
		if err := pool.QueryRow(ctx, `select count(*) from dirty_day where site_id=1 and day=$1`, day).Scan(&dirty); err != nil {
			t.Fatal(err)
		}
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `select count(*) from sessions_closed where site_id=1 and day=$1`, day).Scan(&closed); err != nil {
			t.Fatal(err)
		}
		if dirty != wantDirty || closed != wantClosed {
			t.Errorf("%d dirty days, %d closed visits; want %d, %d", dirty, closed, wantDirty, wantClosed)
		}
	}
	event := func(id int64) Event {
		return Event{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: id}, SessionID: id}
	}
	visit := func(id int64, day time.Time) session.Snapshot {
		return session.Snapshot{SiteID: 1, SessionID: id, VisitorID: id, Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Pageviews: 1}
	}
	if err := w.copyEvents(ctx, []Event{event(1)}); err != nil {
		t.Fatal(err)
	}
	if err := w.upsertSessions(ctx, []session.Snapshot{visit(1, day)}); err != nil {
		t.Fatal(err)
	}
	closeDay(0, 1)
	if err := w.copyEvents(ctx, []Event{event(2)}); err != nil {
		t.Fatal(err)
	}
	closeDay(1, 1)
	if err := w.upsertSessions(ctx, []session.Snapshot{visit(2, day)}); err != nil {
		t.Fatal(err)
	}
	closeDay(1, 2)
	closeDay(0, 2)

	// Visits of today do not wait for a day that is being closed.
	closing, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer closing.Rollback(ctx)
	if _, err := closing.Exec(ctx, `select pg_advisory_xact_lock($1)`, dayCloseLockID); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := w.upsertSessions(short, []session.Snapshot{visit(3, utcDay(time.Now()))}); err != nil {
		t.Errorf("a visit of today: %v", err)
	}
}

func TestRowsThatWaitFollowDeletions(t *testing.T) {
	const spam, news = 101, 102
	hash := sha256.Sum256([]byte("customer-1"))
	now := time.Now()
	early, afterwards := now.Add(-time.Hour), now.Add(-2*time.Minute) // the deletions end between them

	for name, c := range map[string]struct {
		deletion         string
		events, sessions string // the visits that are left
	}{
		"purge by source":            {`insert into data_purge_requests(site_id,from_day,to_day,source,status,requested_by,completed_at) values (1,$1,$1,'SPAM.test','done','user:1',$2)`, "3 4 5 6", "3 4 5 6"},
		"purge by country, not over": {`insert into data_purge_requests(site_id,from_day,to_day,country,status,requested_by,settle_after) values (1,$1,$1,'BR','settling','user:1',$2)`, "1 2 4 5 6", "1 2 4 5 6"},
		"purge of another day":       {`insert into data_purge_requests(site_id,from_day,to_day,source,status,requested_by,completed_at) values (1,$1::date-3,$1::date-3,'spam.test','done','user:1',$2)`, "1 2 3 4 5 6", "1 2 3 4 5 6"},
		"purge that failed":          {`insert into data_purge_requests(site_id,from_day,to_day,source,status,requested_by,completed_at) values (1,$1,$1,'spam.test','failed','user:1',$2)`, "1 2 3 4 5 6", "1 2 3 4 5 6"},
		"erasure of a profile":       {`with t as (insert into profile_tombstones(site_id,external_hash,erased_at) select 1,$3,$2 where $1::date is not null) insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at) values (1,7,$3,'done','user:1',$2)`, "1 2 3 5 6", "1 2 3 5 6"},
		"erasure of the whole site":  {`update sites set deleted_at=$2,erasure_started_at=$2 where id=1 and $1::date is not null`, "6", "6"},
		"no deletion":                {``, "1 2 3 4 5 6", "1 2 3 4 5 6"},
	} {
		t.Run(name, func(t *testing.T) {
			pool, w, day := deletionFixture(t)
			ctx := context.Background()
			at := day.Add(9 * time.Hour)
			if _, err := pool.Exec(ctx, `insert into dict(id,kind,value) overriding system value values ($1,$3,'spam.test'),($2,$3,'news.test')`, spam, news, int16(dict.Source)); err != nil {
				t.Fatal(err)
			}
			event := func(id int64, received time.Time) Event {
				return Event{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: id}, SessionID: id, received: received}
			}
			visit := func(id int64, source int32, country string, received time.Time) session.Snapshot {
				return session.Snapshot{SiteID: 1, SessionID: id, VisitorID: id, Retention: db.Ret30, Start: at, Last: at.Add(time.Minute), LocalDay: day,
					Source: source, Country: country, Received: received}
			}
			// Visits 1 and 2 came from the unwanted source, 3 from the country, and 4 is
			// of the profile. 5 came after the deletion, and 6 did not have to wait.
			customer := event(4, early)
			customer.ProfileExternalID = "customer-1"
			// Stored in time: an event of visit 1, and visit 4.
			if err := w.copyEvents(ctx, []Event{event(1, time.Time{})}); err != nil {
				t.Fatal(err)
			}
			if err := w.upsertSessions(ctx, []session.Snapshot{visit(4, news, "DE", time.Time{})}); err != nil {
				t.Fatal(err)
			}
			if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
				t.Fatal(err)
			}
			if c.deletion != "" {
				args := []any{day, now.Add(-10 * time.Minute)}
				if name == "erasure of a profile" {
					args = append(args, hash[:])
				}
				if _, err := pool.Exec(ctx, c.deletion, args...); err != nil {
					t.Fatal(err)
				}
			}
			visits := []session.Snapshot{visit(1, spam, "DE", early), visit(2, spam, "DE", early), visit(3, news, "BR", early),
				visit(4, news, "DE", early), visit(5, spam, "DE", afterwards), visit(6, spam, "DE", now)}
			events := []Event{event(1, early), event(2, early), event(3, early), customer, event(5, afterwards), event(6, now)}
			// Events and visits can come in both orders.
			if err := w.upsertSessions(ctx, visits[:1]); err != nil {
				t.Fatal(err)
			}
			if err := w.copyEvents(ctx, events); err != nil {
				t.Fatal(err)
			}
			if err := w.upsertSessions(ctx, visits[1:]); err != nil {
				t.Fatal(err)
			}
			if name == "erasure of the whole site" {
				if err := w.upsertHeatmaps(ctx, map[heatmapCell]int32{{siteID: 1, day: day}: 1}); err != nil {
					t.Fatal(err)
				}
				// What was stored in time is left to the erasure.
				if _, err := pool.Exec(ctx, `with e as (delete from events where session_id=1) delete from sessions where session_id=4`); err != nil {
					t.Fatal(err)
				}
			}
			for sql, want := range map[string]string{
				`select coalesce(string_agg(distinct session_id::text,' '),'') from events`:   c.events,
				`select coalesce(string_agg(distinct session_id::text,' '),'') from sessions`: c.sessions,
				`select coalesce(sum(clicks),0)::text from heatmap_cells`:                     "0",
				`select count(*)::text from profiles`:                                         map[bool]string{true: "0", false: "1"}[name == "erasure of a profile" || name == "erasure of the whole site"],
			} {
				var got string
				if err := pool.QueryRow(ctx, sql).Scan(&got); err != nil || got != want {
					t.Errorf("%s = %q, %v; want %q", sql, got, err, want)
				}
			}
			if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
				t.Fatal(err)
			}
			var closed string
			if err := pool.QueryRow(ctx, `select coalesce(string_agg(session_id::text,' ' order by session_id),'') from sessions_closed`).Scan(&closed); err != nil || closed != c.sessions {
				t.Errorf("closed visits = %q, %v; want %q", closed, err, c.sessions)
			}
		})
	}
}
