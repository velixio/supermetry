package profileerasure

import (
	"context"
	"errors"
	"testing"
	"time"

	"supermetry/internal/appproduct"
	"supermetry/internal/db"
	"supermetry/internal/deletedvisits"
)

// The erasure of an install can be asked for again while it is under way. When
// it is done, nothing is left of what was stored before the last request.
func TestInstallErasureAskedForAgain(t *testing.T) {
	const install, second = "install-1", "install-2"
	visitor, bob := appproduct.VisitorID(appTestSecret, install), appproduct.VisitorID(appTestSecret, "bob")
	secondVisitor := appproduct.VisitorID(appTestSecret, second)
	external := []string{appproduct.ProfileExternalID(appTestSecret, install), appproduct.ProfileExternalID(appTestSecret, second)}

	type run struct {
		appFixture
		worker *Worker
		// screen stores a screen without a profile, ask names an install again,
		// pass runs the worker on whatever is waiting for its next pass.
		screen func(visitor int64)
		ask    func(install string)
		pass   func()
	}
	// during runs do while the worker waits for a lock on table.
	during := func(t *testing.T, r run, table string, do func()) {
		t.Helper()
		ctx := context.Background()
		lock, err := r.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lock.Rollback(ctx) }()
		if _, err := lock.Exec(ctx, `lock table `+table+` in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		finished := make(chan struct{})
		go func() { defer close(finished); r.pass() }()
		for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
			var waiting bool
			if err := r.pool.QueryRow(ctx, `select exists(select 1 from pg_locks where relation=$1::regclass and not granted)`, table).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			if time.Since(start) > 10*time.Second {
				t.Fatalf("the worker does not wait for %s", table)
			}
		}
		do()
		if err := lock.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		<-finished
	}

	// A pass that lists a visit for the first time is not the last one: the visit can
	// still be active. So one more follows when the last pass of a scenario found one.
	const foundByAnEarlierPass = "after a failure in the second pass"
	for name, scenario := range map[string]func(t *testing.T, r run){
		"between the passes": func(t *testing.T, r run) {
			r.pass()
			r.screen(visitor)
			r.ask(install)
			r.pass()
		},
		foundByAnEarlierPass: func(t *testing.T, r run) {
			r.pass()
			r.fail(t)
			r.screen(visitor)
			r.ask(install)
			r.pass()
			r.pass()
		},
		"in the second pass, after its profile was deleted": func(t *testing.T, r run) {
			r.pass()
			during(t, r, "day_close", func() {
				r.screen(visitor)
				r.ask(install)
			})
			r.pass()
		},
		"in the second pass, before its profile is deleted": func(t *testing.T, r run) {
			r.pass()
			r.ask(install)
			during(t, r, "profile_erasure_blobs", func() {
				r.screen(visitor)
				r.ask(install)
			})
			r.pass()
		},
		// The worker claims both at once. One of them is asked for again during its
		// own pass, the other while it waits for its turn.
		"with another in the same run": func(t *testing.T, r run) {
			r.screen(secondVisitor)
			r.ask(second)
			r.pass()
			during(t, r, "day_close", func() {
				for id, visitor := range map[string]int64{install: visitor, second: secondVisitor} {
					r.screen(visitor)
					r.ask(id)
				}
			})
			r.pass()
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAppFixture(t)
			ctx := context.Background()
			now := time.Now().UTC()
			if err := db.EnsurePartitions(ctx, f.pool, now.AddDate(0, 0, -1), now.AddDate(0, 0, 1)); err != nil {
				t.Fatal(err)
			}
			session := 0
			r := run{appFixture: f, worker: NewWorker(f.pool, New(f.pool), nil, nil)}
			r.screen = func(visitor int64) {
				session++
				if _, err := f.pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id)
					values (7,30,$1::timestamptz::date,$1,$2,$3,0,1)`, now, visitor, session); err != nil {
					t.Error(err)
				}
			}
			r.ask = func(install string) { f.eraseInstall(t, 7, install) }
			r.pass = func() {
				if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set settle_after=now()-interval '1 second' where settle_after is not null`); err != nil {
					t.Error(err)
				}
				if err := r.worker.RunOnce(ctx); err != nil {
					t.Error(err)
				}
			}
			r.screen(bob)
			r.ask(install)
			scenario(t, r)
			var open, waiting int
			if err := f.pool.QueryRow(ctx, `select count(*) filter (where status<>'done'),count(*) filter (where status='settling' and settle_after>now() and last_error is null)
				from profile_erasure_requests`).Scan(&open, &waiting); err != nil {
				t.Fatal(err)
			}
			if open != waiting || (open == 0) != (name == foundByAnEarlierPass) {
				t.Errorf("after the scenario %d erasures are not done, %d of them wait for one more pass", open, waiting)
			}
			r.pass()

			var requests, installs, done, profiles, screens, others int
			if err := f.pool.QueryRow(ctx, `select count(*),count(distinct external_hash),count(*) filter (where status='done'),
					(select count(*) from profiles where site_id=7 and external_id=any($1)),
					(select count(*) from events where visitor_id=any($2)),(select count(*) from events where visitor_id=$3)
				from profile_erasure_requests`, external, []int64{visitor, secondVisitor}, bob).Scan(&requests, &installs, &done, &profiles, &screens, &others); err != nil {
				t.Fatal(err)
			}
			if requests != installs || done != installs || profiles != 0 || screens != 0 || others != 1 {
				t.Errorf("%d erasures of %d installs, %d done, %d profiles, %d screens left, %d of another; want one done for each install, then 0, 0, 1", requests, installs, done, profiles, screens, others)
			}
		})
	}
}

// An install that shows a new visit before every pass does not keep its erasure open:
// the passes for visits that may still be active are limited.
func TestInstallErasureEndsWhileVisitsGoOn(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := db.EnsurePartitions(ctx, f.pool, now.AddDate(0, 0, -1), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	visitor, worker := appproduct.VisitorID(appTestSecret, "install-1"), NewWorker(f.pool, New(f.pool), nil, nil)
	f.eraseInstall(t, 7, "install-1")
	passes := 0
	for status := ""; status != string(StatusDone); {
		if passes++; passes > 10 {
			t.Fatal("the erasure does not end")
		}
		if _, err := f.pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id)
			values (7,30,$1::timestamptz::date,$1,$2,$3,0,1)`, now, visitor, passes); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set settle_after=now()-interval '1 second' where settle_after is not null`); err != nil {
			t.Fatal(err)
		}
		if err := worker.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		var screens int
		if err := f.pool.QueryRow(ctx, `select status,(select count(*) from events where visitor_id=$1) from profile_erasure_requests`, visitor).Scan(&status, &screens); err != nil {
			t.Fatal(err)
		}
		if screens != 0 {
			t.Errorf("%d screens left after pass %d", screens, passes)
		}
	}
	if want := 2 + deletedvisits.MaxExtraPasses; passes != want {
		t.Errorf("%d passes, want %d", passes, want)
	}
}

// fail makes the last attempt of the only profile erasure fail.
func (f appFixture) fail(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	var id int64
	if err := f.pool.QueryRow(ctx, `update profile_erasure_requests set attempts=$1 returning id`, maxAttempts-1).Scan(&id); err != nil {
		t.Fatal(err)
	}
	store := New(f.pool)
	if err := store.MarkFailure(ctx, id, errors.New("test")); err != nil {
		t.Fatal(err)
	}
	if request, err := store.Get(ctx, id); err != nil || request.Status != StatusFailed {
		t.Fatalf("request = %+v %v, want failed", request, err)
	}
}
