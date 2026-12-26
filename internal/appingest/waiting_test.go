package appingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// refuseSome makes the database refuse the errors whose release starts with
// "refused": with "refused-unclear" for a reason that could be its own fault, with
// "refused-clear" for their data.
func refuseSome(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `create function refuse() returns trigger language plpgsql as $$ begin
if new.release = 'refused-unclear' then raise exception 'injected'; end if;
if new.release = 'refused-clear' then raise exception 'injected' using errcode='22023'; end if;
return new; end $$;
create trigger refuse before insert on app_events for each row execute function refuse();
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(8,1,'appsite00002','B','UTC',30,'app'),(9,1,'appsite00003','C','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
}

func eventsOf(site int32, name, release string, n int) []Queued {
	var out []Queued
	for i := range n {
		q := queued(fmt.Sprintf("%s-%d", name, i), "fp-"+name, release, testNow.Add(-time.Hour+time.Duration(i)*time.Millisecond), 1)
		q.SiteID = site
		out = append(out, q)
	}
	return out
}

// accept puts events in the queue as if a front door had accepted them.
func accept(t *testing.T, in *Intake, events []Queued) {
	t.Helper()
	for _, q := range events {
		if !in.enqueue(q, nil) {
			t.Fatal("the queue is full")
		}
	}
}

func countOf(t *testing.T, pool *pgxpool.Pool, name string) (n int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select count(*) from app_events where event_id like $1 || '-%'`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// However many events are refused with an unclear error before the database took
// any event: new ones are stored, and then the refused ones are given up.
func TestRefusedEventsNeverStopTheWriter(t *testing.T) {
	const batchSize = 50
	for _, n := range []int{batchSize - 1, batchSize, 2 * batchSize, 5 * batchSize} {
		for name, site := range map[string]int32{"another project": 8, "the same project": 7} {
			t.Run(fmt.Sprintf("%d refused, then %s", n, name), func(t *testing.T) {
				pool, in, _ := writerFixture(t)
				refuseSome(t, pool)
				w := NewWriter(pool, in, WriterConfig{BatchSize: batchSize, FlushEvery: 10 * time.Millisecond})
				lost := lostEvents(t)
				stop := runWriter(t, w)
				accept(t, in, eventsOf(7, "refused", "refused-unclear", n))
				time.Sleep(time.Second)
				if lost() != 0 {
					t.Fatalf("%d given up before the database took any event", lost())
				}
				accept(t, in, eventsOf(site, "good", "1.0.0", 60))
				waitFor(t, func() bool { return countOf(t, pool, "good") == 60 })
				waitFor(t, in.Settled)
				stop()
				if lost() != uint64(n) || in.places.Load() != 0 {
					t.Fatalf("%d given up, want %d; %d places held", lost(), n, in.places.Load())
				}
			})
		}
	}
}

// fillQueue accepts single events of a site until the front door refuses one.
func fillQueue(t *testing.T, in *Intake, site int32, name, release string) (accepted int) {
	t.Helper()
	for _, q := range eventsOf(site, name, release, 2*int(in.size)) {
		if !in.enqueue(q, nil) {
			return accepted
		}
		accepted++
	}
	t.Fatal("the queue never filled")
	return 0
}

// While the database is well, one project cannot take the queue with events that
// wait for the search.
func TestWaitingEventsLeaveRoomInTheQueue(t *testing.T) {
	pool, _, _ := writerFixture(t)
	refuseSome(t, pool)
	in := NewIntake(Config{QueueSize: 200})
	w := NewWriter(pool, in, WriterConfig{BatchSize: 200})
	in.places.Add(200) // the batch does not come through the queue
	logged := captureLog(t)
	lost := lostEvents(t)
	if _, err := w.store(context.Background(), firstAttempt, eventsOf(8, "good", "1.0.0", 1)); err != nil {
		t.Fatal(err)
	}
	_, _ = w.store(context.Background(), firstAttempt, mixedWith("refused-unclear", 99))
	if w.waiting.count != 50 || !strings.Contains(logged.String(), "too many wait") {
		t.Fatalf("%d wait, want 50; log = %s", w.waiting.count, logged)
	}
	if n := countEvents(t, pool); n+int(lost())+w.waiting.count != 199 {
		t.Fatalf("%d stored, %d given up, %d wait: want 199 in all", n, lost(), w.waiting.count)
	}
}

// All errors of one project are refused for an unclear reason, before and after
// one of them was stored. The queue fills and refuses that project, but not the
// others. As soon as the database takes an error of another project, the refused
// ones are given up.
func TestOneProjectsDoubtDoesNotStopTheOthers(t *testing.T) {
	for _, before := range []int{0, 1} {
		t.Run(fmt.Sprint(before, " stored before"), func(t *testing.T) {
			pool, _, _ := writerFixture(t)
			refuseSome(t, pool)
			ctx := context.Background()
			in := NewIntake(Config{QueueSize: 200})
			w := NewWriter(pool, in, WriterConfig{BatchSize: 20, FlushEvery: 10 * time.Millisecond})
			lost := lostEvents(t)
			stop := runWriter(t, w)
			accept(t, in, eventsOf(7, "early", "1.0.0", before))
			waitFor(t, in.Settled)
			// From now on the witness, if there is one, is refused too.
			if _, err := pool.Exec(ctx, `create function refuse7() returns trigger language plpgsql as $$ begin
if new.site_id = 7 then raise exception 'injected'; end if; return new; end $$;
create trigger refuse7 before insert on app_events for each row execute function refuse7()`); err != nil {
				t.Fatal(err)
			}
			n := fillQueue(t, in, 7, "refused", "1.0.0")
			waitFor(t, func() bool { return in.crowd.Load() != nil })
			time.Sleep(500 * time.Millisecond)
			if lost() != 0 || n != 200 || in.enqueue(eventsOf(7, "more", "1.0.0", 1)[0], nil) {
				t.Fatalf("%d given up, %d accepted; want 0, 200 and a full queue", lost(), n)
			}
			accept(t, in, eventsOf(8, "good", "1.0.0", 30))
			waitFor(t, func() bool { return countOf(t, pool, "good") == 30 })
			waitFor(t, in.Settled)
			waitFor(t, func() bool { return in.crowd.Load() == nil })
			stop()
			if lost() != 200 || in.places.Load() != 0 {
				t.Errorf("%d given up, want 200; %d places held", lost(), in.places.Load())
			}
		})
	}
}

// dropTrigger tries again when the writer uses the table and the database ends the
// drop as a deadlock.
func dropTrigger(t *testing.T, pool *pgxpool.Pool, name, table string) {
	t.Helper()
	var err error
	for range 20 {
		_, err = pool.Exec(context.Background(), `drop trigger `+name+` on `+table)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != "40P01" {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}

// refuseAll makes the database refuse every row of a table for an unclear reason,
// until allow is called.
func refuseAll(t *testing.T, pool *pgxpool.Pool, table string) (allow func()) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `create function refuse_all() returns trigger language plpgsql as $$ begin
raise exception 'injected' using errcode='XX002'; end $$;
create trigger refuse_all before insert on `+table+` for each row execute function refuse_all()`); err != nil {
		t.Fatal(err)
	}
	return func() {
		dropTrigger(t, pool, "refuse_all", table)
	}
}

// However many good events wait while the database refuses everything, for an
// unclear reason or at the login, all are stored later.
func TestAFaultOfTheDatabaseCostsNoWaitingEvent(t *testing.T) {
	const n = 3000 // more than the bound for one project, a quarter of the queue
	for _, before := range []int{0, 1} {
		t.Run(fmt.Sprint("every write is refused, ", before, " stored before"), func(t *testing.T) {
			pool, _, _ := writerFixture(t)
			in := NewIntake(Config{})
			w := NewWriter(pool, in, WriterConfig{FlushEvery: 10 * time.Millisecond})
			lost := lostEvents(t)
			stop := runWriter(t, w)
			accept(t, in, eventsOf(7, "early", "1.0.0", before))
			waitFor(t, in.Settled)
			allow := refuseAll(t, pool, "app_events")
			accept(t, in, eventsOf(7, "good", "1.0.0", n))
			waitFor(t, func() bool { return in.crowd.Load() != nil })
			fillQueue(t, in, 7, "more", "1.0.0")
			time.Sleep(2 * time.Second)
			if lost() != 0 {
				t.Fatalf("%d given up during the fault", lost())
			}
			allow()
			waitFor(t, in.Settled)
			stop()
			if got := countOf(t, pool, "good"); got != n || lost() != 0 || in.places.Load() != 0 {
				t.Errorf("stored %d of %d, %d given up, %d places held", got, n, lost(), in.places.Load())
			}
		})
	}
	t.Run("the login is refused", func(t *testing.T) {
		pool, _, _ := writerFixture(t)
		ctx := context.Background()
		role := pool.Config().ConnConfig.Database + "_login" // roles are shared by all databases of the server
		if _, err := pool.Exec(ctx, `drop role if exists `+role+`; create role `+role+` superuser login password 'x'`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `drop role if exists `+role) })
		cfg := pool.Config()
		cfg.ConnConfig.User, cfg.ConnConfig.Password = role, "x"
		own, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(own.Close)
		in := NewIntake(Config{})
		w := NewWriter(own, in, WriterConfig{FlushEvery: 10 * time.Millisecond})
		lost := lostEvents(t)
		stop := runWriter(t, w)
		accept(t, in, eventsOf(7, "early", "1.0.0", 1))
		waitFor(t, in.Settled)
		if _, err := pool.Exec(ctx, `alter role `+role+` nologin; select pg_terminate_backend(pid) from pg_stat_activity where usename = '`+role+`'`); err != nil {
			t.Fatal(err)
		}
		for range 20 { // connections from before fail in another way
			if err = own.Ping(ctx); errors.As(err, new(*pgconn.ConnectError)) {
				break
			}
		}
		if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code[:2] != "28" || blame(err) != faultDatabase {
			t.Fatalf("login error %v, blamed on %v", err, blame(err))
		}
		accept(t, in, eventsOf(7, "good", "1.0.0", n))
		time.Sleep(2 * time.Second)
		if lost() != 0 || in.places.Load() != n {
			t.Fatalf("%d given up during the fault, %d held of %d", lost(), in.places.Load(), n)
		}
		if _, err := pool.Exec(ctx, `alter role `+role+` login`); err != nil {
			t.Fatal(err)
		}
		waitFor(t, in.Settled)
		stop()
		if got := countOf(t, pool, "good"); got != n || lost() != 0 {
			t.Errorf("stored %d of %d, %d given up", got, n, lost())
		}
	})
}

func sessionsOf(site int32, name string, n int) []Queued {
	sessions := eventsOf(site, name, "1.0.0", n)
	for i := range sessions {
		sessions[i].Event.Kind, sessions[i].Event.Fingerprint = "session", ""
	}
	return sessions
}

// Stored sessions do not show whose fault refused errors are: with a damaged
// issue table the errors wait, however long sessions are stored and however many
// errors there are.
func TestErrorsOutlastADamagedIssueTable(t *testing.T) {
	const n = 1500 // more than the bound for one project
	for _, before := range []int{0, 1} {
		t.Run(fmt.Sprint(before, " errors stored before"), func(t *testing.T) {
			pool, _, _ := writerFixture(t)
			in := NewIntake(Config{})
			w := NewWriter(pool, in, WriterConfig{FlushEvery: 10 * time.Millisecond})
			w.waitLimit = 500 * time.Millisecond
			lost := lostEvents(t)
			stop := runWriter(t, w)
			accept(t, in, eventsOf(7, "early", "1.0.0", before))
			waitFor(t, in.Settled)
			allow := refuseAll(t, pool, "app_issues")
			accept(t, in, eventsOf(7, "good", "1.0.0", n))
			sessions := 0
			for start := time.Now(); time.Since(start) < 6*w.waitLimit; time.Sleep(50 * time.Millisecond) {
				accept(t, in, sessionsOf(7, fmt.Sprint("session", sessions), 1))
				sessions++
			}
			waitFor(t, func() bool { return countEvents(t, pool) == before+sessions })
			if lost() != 0 {
				t.Fatalf("%d errors given up while only sessions are stored", lost())
			}
			allow()
			waitFor(t, in.Settled)
			stop()
			if got := countOf(t, pool, "good"); got != n || lost() != 0 {
				t.Errorf("stored %d of %d errors, %d given up", got, n, lost())
			}
		})
	}
}

// A stored session does not show whose fault a refused error is, so it starts no
// clock. A stored error does, and then the refused ones are given up.
func TestEventsDoNotWaitForeverWhileOthersAreStored(t *testing.T) {
	pool, in, _ := writerFixture(t)
	refuseSome(t, pool)
	w := NewWriter(pool, in, WriterConfig{BatchSize: 20, FlushEvery: 10 * time.Millisecond})
	w.waitLimit = 500 * time.Millisecond
	lost := lostEvents(t)
	stop := runWriter(t, w)
	accept(t, in, eventsOf(7, "refused", "refused-unclear", 30))
	for i := range 20 {
		accept(t, in, sessionsOf(8, fmt.Sprint("session", i), 1))
		time.Sleep(100 * time.Millisecond)
	}
	waitFor(t, func() bool { return lost() != 0 || in.places.Load() <= 30 })
	if lost() != 0 || in.places.Load() != 30 {
		t.Fatalf("%d given up, %d wait, while only sessions were stored", lost(), in.places.Load())
	}
	if n := countEvents(t, pool); n != 20 {
		t.Fatalf("%d stored, want 20 sessions", n)
	}
	accept(t, in, eventsOf(8, "good", "1.0.0", 1))
	waitFor(t, in.Settled)
	if lost() != 30 {
		t.Fatalf("%d given up of 30", lost())
	}
	stop()
}

// The search for refused events is limited for each project and pass, and goes on
// in later passes, so that it costs no good event.
func TestTheSearchForRefusedEventsIsLimited(t *testing.T) {
	for _, release := range []string{"refused-clear", "refused-unclear"} {
		t.Run(release, func(t *testing.T) {
			pool, in, w := writerFixture(t)
			refuseSome(t, pool)
			ctx := context.Background()
			lost := lostEvents(t)
			batch := eventsOf(8, "good", "1.0.0", 50)
			for i := range 200 {
				batch = append(batch, eventsOf(7, fmt.Sprint("refused", i), release, 1)...)
				batch = append(batch, eventsOf(7, fmt.Sprint("mixed", i), "1.0.0", 1)...)
			}
			writes, refusals := 0, 0
			w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
				writes++
				err := pgx.BeginFunc(ctx, pool, fn)
				if err != nil && !errors.Is(err, errRehearsed) {
					refusals++
				}
				return err
			}
			_, _ = w.store(ctx, firstAttempt, batch) // the error of the events that wait
			// One for the mixed batch, and the last single event may be tried twice.
			if refusals > maxRefused+2 || writes > 3*maxRefused {
				t.Errorf("%d writes, %d refused, want at most %d refused", writes, refusals, maxRefused+2)
			}
			if n := countOf(t, pool, "good"); n != 50 {
				t.Errorf("stored %d of 50 events of the other project", n)
			}
			stored := countEvents(t, pool) - 50
			if stored+int(lost())+w.waiting.count != 400 {
				t.Errorf("%d stored, %d given up, %d wait: want 400 in all", stored, lost(), w.waiting.count)
			}
			in.places.Add(400) // the batch did not come through the queue
			if left := deliverAll(ctx, w, nil); len(left) != 0 || countEvents(t, pool) != 250 || lost() != 200 {
				t.Errorf("%d left, %d stored of 250, %d given up of 200", len(left), countEvents(t, pool), lost())
			}
		})
	}
}

// mixedWith returns n good events of project 7, each next to a refused one.
func mixedWith(release string, n int) (batch []Queued) {
	bad, good := eventsOf(7, "refused", release, n), eventsOf(7, "mixed", "1.0.0", n)
	for i := range n {
		batch = append(batch, bad[i], good[i])
	}
	return batch
}

// What is not searched yet is searched further at shutdown. What is left at its
// end is counted.
func TestShutdownGoesOnWithTheSearch(t *testing.T) {
	for name, limit := range map[string]time.Duration{"enough time": shutdownTimeout, "too little time": 50 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			pool, in, w := writerFixture(t)
			refuseSome(t, pool)
			w.shutdownLimit = limit
			lost := lostEvents(t)
			accept(t, in, mixedWith("refused-clear", 200))
			stop := runWriter(t, w)
			started := time.Now()
			stop()
			good, all := countOf(t, pool, "mixed"), countEvents(t, pool)
			if took := time.Since(started); took > limit+2*time.Second {
				t.Errorf("the shutdown took %v with a limit of %v", took, limit)
			}
			if good != all || all+int(lost()) != 400 || in.places.Load() != 0 {
				t.Errorf("stored %d, of them %d good, %d lost, %d places held; want 400 in all", all, good, lost(), in.places.Load())
			}
			if limit == shutdownTimeout && good != 200 {
				t.Errorf("stored %d of 200 good events", good)
			}
		})
	}
}

// Many refused events of one project take no place from the waiting events of
// another one, whose turn comes when the database takes them again.
func TestEndlessRefusedEventsKeepTheOthersWaiting(t *testing.T) {
	pool, _, _ := writerFixture(t)
	refuseSome(t, pool)
	in := NewIntake(Config{QueueSize: 200})
	w := NewWriter(pool, in, WriterConfig{BatchSize: 20, FlushEvery: 10 * time.Millisecond})
	lost := lostEvents(t)
	stop := runWriter(t, w)
	accept(t, in, eventsOf(8, "patient", "refused-unclear", 40))
	if n := fillQueue(t, in, 7, "endless", "refused-unclear"); n != 160 {
		t.Errorf("%d accepted of the other project, want 160", n)
	}
	time.Sleep(time.Second)
	if lost() != 0 {
		t.Errorf("%d given up before the database took an error", lost())
	}
	dropTrigger(t, pool, "refuse", "app_events")
	waitFor(t, in.Settled)
	stop()
	if n := countOf(t, pool, "patient"); n != 40 || lost() != 0 {
		t.Errorf("stored %d of the 40 waiting events of the other project, %d given up", n, lost())
	}
}

// Connections that break during the search, before, during and after a commit,
// neither double nor lose a good event.
func TestLostConnectionsDuringTheSearchStoreNothingTwice(t *testing.T) {
	pool, _, w := writerFixture(t)
	refuseSome(t, pool)
	lost := lostEvents(t)
	writes, broken := 0, 0
	w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		if err := fn(tx); err != nil {
			return err
		}
		writes++
		switch writes % 6 {
		case 1: // committed, the answer is lost
			broken++
			return errors.Join(tx.Commit(ctx), io.ErrUnexpectedEOF)
		case 3: // the server ends the connection before the commit
			broken++
			if _, err := pool.Exec(ctx, `select pg_terminate_backend($1)`, int32(tx.Conn().PgConn().PID())); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
		return tx.Commit(ctx)
	}
	if left := deliverAll(context.Background(), w, mixedWith("refused-clear", 200)); len(left) != 0 {
		t.Fatalf("%d left", len(left))
	}
	var stored, distinct, counted int
	if err := pool.QueryRow(context.Background(), `select count(*), count(distinct event_id),
(select sum(event_count) from app_issues) from app_events`).Scan(&stored, &distinct, &counted); err != nil {
		t.Fatal(err)
	}
	if stored != 200 || distinct != 200 || counted != 200 || lost() != 200 || broken < 20 {
		t.Errorf("stored %d, %d different, issue count %d, want 200 each; %d given up of 200; %d connections broken", stored, distinct, counted, lost(), broken)
	}
}
