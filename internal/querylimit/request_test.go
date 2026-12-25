package querylimit

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// inRequest calls fn with the context of a request to a server with this write timeout.
func inRequest(writeTimeout time.Duration, fn func(context.Context)) {
	PerRequest(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { fn(r.Context()) }), writeTimeout).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}

func pgSleep(ctx context.Context, l *Limiter, pool *pgxpool.Pool, seconds string) error {
	return l.Run(ctx, pool, time.Minute, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "select pg_sleep("+seconds+")")
		return err
	})
}

func TestRequestKeepsItsRoute(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /a/{id}", func(http.ResponseWriter, *http.Request) {})
	r := httptest.NewRequest(http.MethodGet, "/a/1", nil)
	PerRequest(mux, time.Minute).ServeHTTP(httptest.NewRecorder(), r)
	if r.Pattern != "GET /a/{id}" {
		t.Errorf("pattern = %q", r.Pattern)
	}
}

func TestReadsOfOneRequestShareTheWait(t *testing.T) {
	pool := smallPool(t, 2) // 1 place
	places := NewPlaces(2)
	web, apps := places.Website(0), places.App(time.Minute)
	web.wait, apps.wait = 600*time.Millisecond, 600*time.Millisecond
	inRequest(0, func(ctx context.Context) {
		_, done := begin(t, apps, pool, "other")
		time.AfterFunc(400*time.Millisecond, done)
		if err := pgSleep(ctx, web, pool, "0"); err != nil {
			t.Fatal(err)
		}
		_, done = begin(t, apps, pool, "other")
		defer done()
		start := time.Now()
		if err := pgSleep(ctx, web, pool, "0"); !IsBusy(err) || time.Since(start) > 400*time.Millisecond {
			t.Errorf("second read: %v after %v, want busy after about 200ms", err, time.Since(start))
		}
		if _, _, err := apps.Begin(ctx, pool); !IsBusy(err) {
			t.Errorf("App read of the same request: %v, want busy", err)
		}
	})
}

func TestReadsEndInTimeForTheAnswer(t *testing.T) {
	pool := smallPool(t, 2)
	places := NewPlaces(2)
	web := places.Website(0)
	const writeTimeout = time.Second // the answer must be ready after half of it
	reads := map[string]func(context.Context) error{
		"website": func(ctx context.Context) error { return pgSleep(ctx, web, pool, "5") },
		"without a limit": func(ctx context.Context) error {
			return web.Run(ctx, pool, 0, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "select pg_sleep(5)")
				return err
			})
		},
		"later statement": func(ctx context.Context) error {
			return web.Run(ctx, pool, 400*time.Millisecond, func(tx pgx.Tx) error {
				for range 20 {
					if _, err := tx.Exec(ctx, "select pg_sleep(0.1)"); err != nil {
						return err
					}
				}
				return nil
			})
		},
		"app": func(ctx context.Context) error {
			db, done, err := places.App(time.Minute).Begin(ctx, pool)
			if err != nil {
				return err
			}
			defer done()
			return sleep(ctx, db, 5)
		},
		"shared": func(ctx context.Context) error {
			var flights Flights
			_, err := flights.Do(ctx, web, "a", time.Minute, func(ctx context.Context) (any, error) { return nil, pgSleep(ctx, web, pool, "5") })
			return err
		},
	}
	for name, read := range reads {
		inRequest(writeTimeout, func(ctx context.Context) {
			start := time.Now()
			if err := read(ctx); !IsTimeout(err) || time.Since(start) > 900*time.Millisecond {
				t.Errorf("%s: %v after %v, want a timeout after half a second", name, err, time.Since(start))
			}
		})
	}
	eventually(t, "the shared read has stopped", func() bool { free, _ := places.state(); return free == 1 })
	_, done := begin(t, places.App(time.Minute), pool, "other")
	defer done()
	for name, read := range reads {
		inRequest(writeTimeout, func(ctx context.Context) {
			if err := read(ctx); !IsBusy(err) {
				t.Errorf("%s without a place: %v, want busy", name, err)
			}
		})
	}
	// The server's own work waits longer, but also not longer than the request.
	inRequest(writeTimeout, func(ctx context.Context) {
		if err := pgSleep(Background(ctx), web, pool, "0"); !IsBusy(err) {
			t.Errorf("background: %v, want busy", err)
		}
	})
	inRequest(writeTimeout, func(ctx context.Context) {
		time.AfterFunc(writeTimeout, done)
		if err := pgSleep(Patient(ctx), web, pool, "0"); err != nil {
			t.Errorf("export: %v", err)
		}
	})
}

// A later statement gets only what is left of the request.
func TestLaterStatementEndsWithTheRequest(t *testing.T) {
	pool := smallPool(t, 2)
	web := NewPlaces(2).Website(0)
	inRequest(4*time.Second, func(ctx context.Context) { // the answer must be ready after 2 seconds
		start := time.Now()
		err := web.Run(ctx, pool, 1900*time.Millisecond, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "select pg_sleep(1.5)"); err != nil {
				t.Errorf("first statement: %v", err)
			}
			_, err := tx.Exec(ctx, "select pg_sleep(30)")
			return err
		})
		if !IsTimeout(err) || time.Since(start) > 2900*time.Millisecond {
			t.Errorf("%v after %v, want a timeout after 2 seconds", err, time.Since(start))
		}
	})
}

type result struct {
	value any
	err   error
}

func ask(ctx context.Context, f *Flights, l *Limiter, fn func(context.Context) (any, error)) <-chan result {
	got := make(chan result, 1)
	go func() {
		value, err := f.Do(ctx, l, "report", time.Minute, fn)
		got <- result{value, err}
	}()
	return got
}

func (g *Flights) clients() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, f := range g.running {
		n += len(f.clients)
	}
	return n
}

func TestSharedWorkEndsWithItsLastClient(t *testing.T) {
	pool := smallPool(t, 2)
	places := NewPlaces(2)
	web := places.Website(0)
	var flights Flights
	var started atomic.Int64 // the first run may still be ending when the second starts
	fn := func(ctx context.Context) (any, error) {
		run := started.Add(1)
		return run, pgSleep(ctx, web, pool, "0")
	}
	_, done := begin(t, places.App(time.Minute), pool, "other")
	first, leaveFirst := context.WithCancel(context.Background())
	second, leaveSecond := context.WithCancel(context.Background())
	a, b := ask(first, &flights, web, fn), ask(second, &flights, web, fn)
	eventually(t, "both wait", func() bool { _, n := places.state(); return n == 1 && flights.clients() == 2 })
	leaveFirst()
	if got := <-a; !errors.Is(got.err, context.Canceled) {
		t.Fatalf("first: %v", got.err)
	}
	if _, n := places.state(); n != 1 {
		t.Fatal("the work ended while a client still waits")
	}
	leaveSecond()
	<-b
	eventually(t, "the queue is empty", func() bool { _, n := places.state(); return n == 0 })
	late := ask(context.Background(), &flights, web, fn)
	eventually(t, "the late client waits", func() bool { _, n := places.state(); return n == 1 })
	done()
	if got := <-late; got.err != nil || got.value != int64(2) {
		t.Fatalf("late client: %v, %v; want the result of a second run", got.value, got.err)
	}
	if n := flights.clients(); n != 0 {
		t.Fatalf("%d clients left", n)
	}
}

// Whoever comes while the last client leaves gets an answer.
func TestJoinWhileTheLastClientLeaves(t *testing.T) {
	var flights Flights
	for range 2000 {
		gone, leave := context.WithCancel(context.Background())
		fn := func(ctx context.Context) (any, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(50 * time.Microsecond):
				return "answer", nil
			}
		}
		a := ask(gone, &flights, nil, fn)
		go leave()
		b := ask(context.Background(), &flights, nil, fn)
		<-a
		if got := <-b; got.err != nil || got.value != "answer" {
			t.Fatalf("got %v, %v", got.value, got.err)
		}
	}
}

func TestClientsOfSharedWorkKeepTheirOwnWait(t *testing.T) {
	pool := smallPool(t, 2)
	places := NewPlaces(2)
	web := places.Website(0)
	web.wait = 200 * time.Millisecond
	var flights Flights
	fn := func(ctx context.Context) (any, error) { return "answer", pgSleep(ctx, web, pool, "0") }
	_, done := begin(t, places.App(time.Minute), pool, "other")
	person := ask(context.Background(), &flights, web, fn)
	eventually(t, "the person waits", func() bool { return flights.clients() == 1 })
	export := ask(Patient(context.Background()), &flights, web, fn)
	later := ask(context.Background(), &flights, web, fn) // joins while the work waits already
	alert := ask(Background(context.Background()), &flights, web, fn)
	eventually(t, "the alert has its own place in the queue", func() bool { _, n := places.state(); return n == 2 })
	if got := <-person; !IsBusy(got.err) {
		t.Fatalf("person: %v, want busy", got.err)
	}
	select {
	case got := <-later:
		if !IsBusy(got.err) {
			t.Fatalf("second person: %v, want busy", got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second person waits without a limit")
	}
	time.Sleep(200 * time.Millisecond)
	done()
	for name, answer := range map[string]<-chan result{"export": export, "alert": alert} {
		if got := <-answer; got.err != nil || got.value != "answer" {
			t.Errorf("%s: %v, %v", name, got.value, got.err)
		}
	}
}

func TestReportTimeDoesNotCountTheWait(t *testing.T) {
	pool := smallPool(t, 2)
	places := NewPlaces(2)
	web := places.Website(0)
	var flights Flights
	_, done := begin(t, places.App(time.Minute), pool, "other")
	time.AfterFunc(time.Second, done)
	_, err := flights.Do(context.Background(), web, "outer", 600*time.Millisecond, func(ctx context.Context) (any, error) {
		if err := pgSleep(ctx, web, pool, "0.1"); err != nil {
			t.Errorf("a read that waited longer than the report may run: %v", err)
		}
		// A report within it waits on the same clock.
		_, done := begin(t, places.App(time.Minute), pool, "other")
		time.AfterFunc(time.Second, done)
		_, err := flights.Do(ctx, web, "inner", time.Minute, func(ctx context.Context) (any, error) { return nil, pgSleep(ctx, web, pool, "0.1") })
		if err != nil {
			t.Errorf("inner report: %v", err)
		}
		start := time.Now()
		if err := pgSleep(ctx, web, pool, "30"); !IsTimeout(err) || time.Since(start) > 5*time.Second {
			t.Errorf("err = %v after %v, want a timeout when the time of the report is used up", err, time.Since(start))
		}
		return nil, pgSleep(ctx, web, pool, "0")
	})
	if !IsTimeout(err) {
		t.Errorf("next read of the report: %v, want a timeout", err)
	}
}

// A report that is ready but for an optional read is answered without it, before
// its first client is refused.
func TestOptionalReadStopsWaitingInTimeForTheReport(t *testing.T) {
	pool := smallPool(t, 2) // 1 place
	places := NewPlaces(2)
	web := places.Website(0)
	web.wait = 2 * time.Second
	read := func(ctx context.Context) (any, error) {
		if err := pgSleep(Optional(ctx), web, pool, "0"); IsBusy(err) {
			return "without", nil
		} else if err != nil {
			return nil, err
		}
		return "with", nil
	}
	var flights, inner Flights
	within := func(ctx context.Context) (any, error) { // as the report to compare with
		return inner.Do(ctx, web, "inner", time.Minute, read)
	}
	_, done := begin(t, places.App(time.Minute), pool, "other")
	for name, fn := range map[string]func(context.Context) (any, error){"direct": read, "within another": within} {
		person := ask(context.Background(), &flights, web, fn)
		eventually(t, name+": the read waits", func() bool { _, n := places.state(); return n == 1 })
		export := ask(Patient(context.Background()), &flights, web, fn) // shares the run
		for client, answer := range map[string]<-chan result{"person": person, "export": export} {
			if got := <-answer; got.err != nil || got.value != "without" {
				t.Errorf("%s, %s: %v, %v; want the report without the read", name, client, got.value, got.err)
			}
		}
	}
	// Who may wait without a limit gets the read as well.
	export := ask(Patient(context.Background()), &flights, web, within)
	select {
	case got := <-export:
		t.Fatalf("export alone: %v, %v; want it to wait", got.value, got.err)
	case <-time.After(web.wait + 200*time.Millisecond):
	}
	done()
	if got := <-export; got.err != nil || got.value != "with" {
		t.Errorf("export alone: %v, %v; want the report with the read", got.value, got.err)
	}
}

func TestOptionalEnd(t *testing.T) {
	now := time.Now()
	for left, want := range map[time.Duration]time.Duration{
		30 * time.Second:       29 * time.Second,
		time.Second:            250 * time.Millisecond,
		100 * time.Millisecond: 50 * time.Millisecond,
		-time.Second:           -500 * time.Millisecond,
	} {
		if got := optionalEnd(now, now.Add(left)).Sub(now); got != want {
			t.Errorf("%v left: gives up after %v, want %v", left, got, want)
		}
	}
}

// waited is a context of a request whose reads have waited so long already.
func waited(d time.Duration) context.Context {
	r := &request{}
	r.waited = d
	return context.WithValue(context.Background(), scopeKey{}, scope(r))
}

// The bubble has a clock of its own, which stands still while the database works,
// so the short waits are exact also on a slow machine.
func TestOptionalReadTakesAFreePlace(t *testing.T) {
	pool := smallPool(t, 2)                                               // 1 place
	if err := pgSleep(context.Background(), nil, pool, "0"); err != nil { // opens a connection
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		limiter func(*Places) *Limiter
		waited  time.Duration
	}{
		"shortest wait":     {func(p *Places) *Limiter { return p.Website(10 * time.Second).Within(time.Second) }, 0},
		"after a long wait": {func(p *Places) *Limiter { return p.Website(0) }, maxWait - 800*time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				places := NewPlaces(2)
				limiter := tc.limiter(places)
				if tc.waited == 0 && limiter.wait != time.Second {
					t.Fatalf("shortest wait = %v", limiter.wait)
				}
				if err := pgSleep(Optional(waited(tc.waited)), limiter, pool, "0"); err != nil {
					t.Errorf("free place: %v", err)
				}
				begin(t, places.App(time.Minute), pool, "other")
				var flights Flights
				start := time.Now()
				got := <-ask(waited(tc.waited), &flights, limiter, func(ctx context.Context) (any, error) {
					if err := pgSleep(Optional(ctx), limiter, pool, "0"); !IsBusy(err) {
						t.Errorf("no place: %v, want busy", err)
					}
					return "answer", nil
				})
				if got.err != nil || got.value != "answer" {
					t.Errorf("no place: report = %v, %v; want it without the read", got.value, got.err)
				}
				if took := time.Since(start); took != optionalLeast {
					t.Errorf("no place: gave up after %v, want %v", took, optionalLeast)
				}
			})
		})
	}
}

// Somebody with less time left who joins before the optional read starts sets
// how long it waits.
func TestOptionalReadHeedsWhoJoinedLater(t *testing.T) {
	pool := smallPool(t, 2)
	places := NewPlaces(2)
	web := places.Website(0)
	_, done := begin(t, places.App(time.Minute), pool, "other")
	defer done()
	var flights Flights
	joined := make(chan struct{})
	fn := func(ctx context.Context) (any, error) {
		<-joined
		if err := pgSleep(Optional(ctx), web, pool, "0"); !IsBusy(err) {
			return nil, err
		}
		return "without", nil
	}
	start := time.Now()
	first := ask(context.Background(), &flights, web, fn)
	eventually(t, "the first client asks", func() bool { return flights.clients() == 1 })
	second := ask(waited(maxWait-2*time.Second), &flights, web, fn)
	eventually(t, "the second client joins", func() bool { return flights.clients() == 2 })
	close(joined)
	for name, answer := range map[string]<-chan result{"first": first, "second": second} {
		if got := <-answer; got.err != nil || got.value != "without" {
			t.Errorf("%s: %v, %v; want the report without the read", name, got.value, got.err)
		}
	}
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("answered after %v, want the shorter wait of the second client", took)
	}
}

func TestOptionalReadEndsWithItsRequest(t *testing.T) {
	pool := smallPool(t, 2)
	places := NewPlaces(2)
	web := places.Website(0)
	_, done := begin(t, places.App(time.Minute), pool, "other")
	ctx, leave := context.WithCancel(context.Background())
	var flights Flights
	ended := make(chan error, 1)
	answer := ask(ctx, &flights, web, func(ctx context.Context) (any, error) {
		err := pgSleep(Optional(ctx), web, pool, "0")
		ended <- err
		return "without", err
	})
	eventually(t, "the read waits", func() bool { _, n := places.state(); return n == 1 })
	leave()
	if got := <-answer; !errors.Is(got.err, context.Canceled) {
		t.Errorf("request: %v, %v; want cancelled", got.value, got.err)
	}
	if err := <-ended; !errors.Is(err, context.Canceled) || IsBusy(err) {
		t.Errorf("read: %v, want cancelled and not busy", err)
	}
	if _, n := places.state(); n != 0 {
		t.Errorf("%d reads still wait", n)
	}
	done()
	if free, _ := places.state(); free != 1 {
		t.Errorf("%d places free, want 1", free)
	}
}
