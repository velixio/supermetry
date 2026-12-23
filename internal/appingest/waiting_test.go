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

// One project cannot take the queue with events that wait.
func TestWaitingEventsLeaveRoomInTheQueue(t *testing.T) {
	pool, _, _ := writerFixture(t)
	refuseSome(t, pool)
	in := NewIntake(Config{QueueSize: 200})
	w := NewWriter(pool, in, WriterConfig{BatchSize: 20, FlushEvery: 10 * time.Millisecond})
	logged := captureLog(t)
	lost := lostEvents(t)
	stop := runWriter(t, w)
	accept(t, in, eventsOf(7, "a", "refused-unclear", 180))
	waitFor(t, func() bool { return in.places.Load() == 50 })
	if lost() != 130 || !strings.Contains(logged.String(), "too many wait") {
		t.Fatalf("%d given up, want 130; log = %s", lost(), logged)
	}
	accept(t, in, eventsOf(8, "b", "refused-unclear", 60))
	accept(t, in, eventsOf(9, "c", "refused-unclear", 60))
	waitFor(t, func() bool { return in.places.Load() == 100 })
	accept(t, in, eventsOf(8, "good", "1.0.0", 100))
	waitFor(t, func() bool { return countOf(t, pool, "good") == 100 })
	waitFor(t, in.Settled)
	stop()
}

// A stored session does not show whose fault a refused error is. The error still
// does not wait forever.
func TestEventsDoNotWaitForeverWhileOthersAreStored(t *testing.T) {
	pool, in, _ := writerFixture(t)
	refuseSome(t, pool)
	w := NewWriter(pool, in, WriterConfig{BatchSize: 20, FlushEvery: 10 * time.Millisecond})
	w.waitLimit = 1500 * time.Millisecond
	lost := lostEvents(t)
	stop := runWriter(t, w)
	accept(t, in, eventsOf(7, "refused", "refused-unclear", 30))
	time.Sleep(2 * time.Second)
	if lost() != 0 {
		t.Fatalf("%d given up while nothing was stored", lost())
	}
	started := time.Now()
	for i := 0; !in.Settled() || i == 0; i++ {
		session := eventsOf(8, fmt.Sprint("session", i), "1.0.0", 1)
		session[0].Event.Kind, session[0].Event.Fingerprint = "session", ""
		accept(t, in, session)
		time.Sleep(100 * time.Millisecond)
		if time.Since(started) > 20*time.Second {
			t.Fatalf("%d still wait", in.places.Load())
		}
	}
	if took := time.Since(started); lost() != 30 || took < w.waitLimit {
		t.Fatalf("%d given up after %v", lost(), took)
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

// One project with refused events without end takes no place from the waiting
// events of another one.
func TestEndlessRefusedEventsKeepTheOthersWaiting(t *testing.T) {
	pool, _, _ := writerFixture(t)
	refuseSome(t, pool)
	in := NewIntake(Config{QueueSize: 200})
	w := NewWriter(pool, in, WriterConfig{BatchSize: 20, FlushEvery: 10 * time.Millisecond})
	lost := lostEvents(t)
	stop := runWriter(t, w)
	accept(t, in, eventsOf(8, "patient", "refused-unclear", 40))
	for i := range 20 {
		accept(t, in, eventsOf(7, fmt.Sprint("endless", i), "refused-unclear", 30))
		waitFor(t, func() bool { return in.places.Load() <= 90 }) // 40 and a quarter of the queue
	}
	if got := lost(); got != 20*30-50 {
		t.Errorf("%d given up, want %d", got, 20*30-50)
	}
	if _, err := pool.Exec(context.Background(), `drop trigger refuse on app_events`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, in.Settled)
	stop()
	if n := countOf(t, pool, "patient"); n != 40 {
		t.Errorf("stored %d of the 40 waiting events of the other project", n)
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
