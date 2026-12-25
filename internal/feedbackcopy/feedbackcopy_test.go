package feedbackcopy

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// newDatabase has feedback without hashes and the copy at its start.
func newDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, 0, -60), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	exec(t, pool, `insert into orgs(id,name,slug) overriding system value values (1,'Feedback','feedback')`)
	exec(t, pool, `insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value
		values (7,1,'feedback0007','Seven','UTC',30),(8,1,'feedback0008','Eight','UTC',30)`)
	exec(t, pool, `insert into app_events(site_id,ts,received_at,event_id,kind,user_hash) values
		(7,now()-interval '1 day',now(),'own','error','\xaa'),(7,now()-interval '1 day',now(),'nobody','error',null),
		(7,now()-interval '55 days',now(),'old','error','\xcc'),(7,now()-interval '1 day',now(),'without body','error','\xdd'),
		(7,now()-interval '1 day',now(),'both','error','\xaa'),(8,now()-interval '1 day',now(),'both','error','\xbb'),
		(8,now()-interval '1 day',now(),'foreign','error','\xbb')`)
	exec(t, pool, `insert into app_event_bodies(site_id,ts,event_id,body) select site_id,ts,event_id,'{}' from app_events where event_id<>'without body'`)
	exec(t, pool, `insert into app_feedback(site_id,event_id,at,message,user_hash) values
		(7,'own',now(),'own',null),(7,'own',now(),'own again',null),(7,'nobody',now(),'nobody',null),(7,'old',now()-interval '55 days','old',null),
		(7,'without body',now(),'without body',null),(7,'foreign',now(),'foreign',null),(7,'gone',now(),'gone',null),(7,null,now(),'no event',null),
		(7,'both',now(),'seven',null),(8,'both',now(),'eight',null),(7,'own',now(),'by another','\xee')`)
	exec(t, pool, `update instance_settings set settings='{"other": 1, "app_feedback_user_copy": {"after": 0}}'`)
	return pool
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

func text(t *testing.T, pool *pgxpool.Pool, sql string) (s string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), sql).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

const (
	hashes   = `select string_agg(message||'='||coalesce(encode(user_hash,'hex'),'none'),', ' order by message collate "C") from app_feedback`
	position = `select (settings #- '{app_feedback_user_copy,started}')::text from instance_settings`
	copied   = "by another=ee, eight=bb, foreign=none, gone=none, no event=none, nobody=none, old=cc, own=aa, own again=aa, seven=aa, without body=none"
)

func TestTheCopyGoesOnWhereItStopped(t *testing.T) {
	pool := newDatabase(t)
	ctx := context.Background()
	if more, err := Batch(ctx, pool, 3); err != nil || !more {
		t.Fatalf("first batch: more %v, %v", more, err)
	}
	if got := text(t, pool, position); got != `{"other": 1, "app_feedback_user_copy": {"after": 3}}` {
		t.Fatalf("position = %s", got)
	}
	// What is before the position is not read again.
	exec(t, pool, `update app_feedback set user_hash=null where message='own'`)
	if err := run(ctx, pool, 3, 0); err != nil {
		t.Fatal(err)
	}
	if got := text(t, pool, `select count(*)::text from app_feedback where message='own' and user_hash is null`); got != "1" {
		t.Fatal("the copy read a row before its position again")
	}
	exec(t, pool, `update app_feedback set user_hash='\xaa' where message='own'`)
	if got := text(t, pool, hashes); got != copied {
		t.Fatalf("hashes = %s\nwant     %s", got, copied)
	}
	if got := text(t, pool, position); got != `{"other": 1}` {
		t.Fatalf("settings at the end = %s", got)
	}
	if open, _, err := Open(ctx, pool, time.Now()); err != nil || open {
		t.Fatalf("open = %v, %v", open, err)
	}
	// Later runs do nothing.
	exec(t, pool, `update app_feedback set user_hash=null`)
	if err := Job(pool).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := text(t, pool, `select count(user_hash)::text from app_feedback`); got != "0" {
		t.Fatalf("%s rows changed after the end", got)
	}
}

func TestTheFirstStartOfTheCopyStays(t *testing.T) {
	pool := newDatabase(t)
	ctx := context.Background()
	first := time.Date(2026, 10, 1, 3, 0, 0, 0, time.UTC)
	for _, now := range []time.Time{first, first.AddDate(0, 0, 3)} {
		if open, started, err := Open(ctx, pool, now); err != nil || !open || !started.Equal(first) {
			t.Fatalf("at %s: open %v, started %s, %v", now, open, started, err)
		}
		if more, err := Batch(ctx, pool, 1); err != nil || !more {
			t.Fatalf("batch: more %v, %v", more, err)
		}
	}
	if got := text(t, pool, position); got != `{"other": 1, "app_feedback_user_copy": {"after": 2}}` {
		t.Fatalf("position = %s", got)
	}
}

func TestAStartThatCannotBeRightIsReplaced(t *testing.T) {
	pool := newDatabase(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 1, 3, 0, 0, 0, time.UTC)
	for value, want := range map[string]string{
		`{"after": 2}`:                                    `{"after": 2}`,
		`{"after": 2, "started": null}`:                   `{"after": 2}`,
		`{"after": 2, "started": "soon"}`:                 `{"after": 2}`,
		`{"after": 2, "started": 5}`:                      `{"after": 2}`,
		`{"after": 2, "started": {}}`:                     `{"after": 2}`,
		`{"after": 2, "started": "infinity"}`:             `{"after": 2}`,
		`{"after": 2, "started": "2099-01-01T00:00:00Z"}`: `{"after": 2}`,
		`2`:       `{"after": 0}`,
		`null`:    `{"after": 0}`,
		`"text"`:  `{"after": 0}`,
		`["a",1]`: `{"after": 0}`,
	} {
		if _, err := pool.Exec(ctx, `update instance_settings set settings=jsonb_build_object('app_feedback_user_copy', $1::jsonb)`, value); err != nil {
			t.Fatal(err)
		}
		// The second look finds the time of the first one.
		for _, at := range []time.Time{now, now.Add(time.Hour)} {
			if open, started, err := Open(ctx, pool, at); err != nil || !open || !started.Equal(now) {
				t.Errorf("%s at %s: open %v, started %s, %v", value, at, open, started, err)
			}
		}
		if got := text(t, pool, position); got != `{"app_feedback_user_copy": `+want+`}` {
			t.Errorf("%s: position = %s", value, got)
		}
	}
}

func TestAStoppedServerLeavesThePosition(t *testing.T) {
	pool := newDatabase(t)
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- run(ctx, pool, 2, time.Hour) }()
	for deadline := time.Now().Add(20 * time.Second); text(t, pool, position) != `{"other": 1, "app_feedback_user_copy": {"after": 2}}`; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no batch was stored")
		}
	}
	stop()
	if err := <-stopped; err == nil {
		t.Fatal("a copy that was stopped says it is done")
	}
	if err := Job(pool).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := text(t, pool, hashes); got != copied {
		t.Fatalf("hashes = %s\nwant     %s", got, copied)
	}
}

// The last step of an erasure deletes the feedback and clears the hash of the event. The
// copy has read the hash and then waits for the row, first for a moment, then too long.
func TestTheCopyWaitsForAnErasureAndGivesNothingBack(t *testing.T) {
	const left = "eight=bb, foreign=none, gone=none, no event=none, nobody=none, old=cc, seven=aa, without body=none"
	for name, long := range map[string]bool{"short": false, "long": true} {
		t.Run(name, func(t *testing.T) {
			pool := newDatabase(t)
			ctx := context.Background()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `with feedback as (delete from app_feedback where site_id=7 and event_id='own')
				update app_events set user_hash=null where site_id=7 and event_id='own'`); err != nil {
				t.Fatal(err)
			}
			if long {
				if err := Job(pool).Run(ctx); err == nil {
					t.Fatal("the job did not ask for another run")
				}
				if open, _, err := Open(ctx, pool, time.Now()); err != nil || !open {
					t.Fatalf("open = %v, %v", open, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := Job(pool).Run(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				done := make(chan error, 1)
				go func() { // again, as the scheduler does, if this test is slow
					err := run(ctx, pool, 100, 0)
					for locked(err) {
						err = run(ctx, pool, 100, 0)
					}
					done <- err
				}()
				for deadline := time.Now().Add(20 * time.Second); text(t, pool, `select count(*)::text from pg_stat_activity where datname=current_database() and wait_event_type='Lock'`) == "0"; time.Sleep(time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal("the copy does not wait for the row")
					}
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			if got := text(t, pool, hashes); got != left {
				t.Fatalf("hashes = %s\nwant     %s", got, left)
			}
		})
	}
}
