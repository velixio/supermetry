package appingest

import (
	"context"
	"errors"
	"fmt"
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

// The search for refused events is limited for each project. Beyond the limit a
// clear data error costs the whole part, an unclear one costs no good event.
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
			if _, err := w.store(ctx, firstAttempt, batch); err != nil && release == "refused-clear" {
				t.Fatal(err)
			}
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
			if release == "refused-clear" {
				if w.waiting.count != 0 {
					t.Errorf("%d wait after a clear error", w.waiting.count)
				}
				return
			}
			in.places.Add(400) // the batch did not come through the queue
			if left := deliverAll(ctx, w, nil); len(left) != 0 || countEvents(t, pool) != 250 || lost() != 200 {
				t.Errorf("%d left, %d stored of 250, %d given up of 200", len(left), countEvents(t, pool), lost())
			}
		})
	}
}
