package appingest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appproduct"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/dropstats"
	"supermetry/internal/platform/appkeys"
	"supermetry/internal/privacy"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
	"supermetry/internal/writer"
)

// productEnv is a handler wired to the real product adapter, web writer and
// app writer over a test database.
type productEnv struct {
	*handlerEnv
	pool *pgxpool.Pool
	web  *writer.Writer
	stop func()
}

type productClock struct{ now time.Time }

func (c productClock) Now() time.Time { return c.now }

func newProductEnv(t *testing.T) *productEnv {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, testNow.AddDate(0, 0, -10), testNow.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(7,1,'appsite00001','App','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	env := newHandlerEnv(t, Config{}, func(s *sites.Site) {
		s.App.HashSecret = []byte("0123456789abcdef0123456789abcdef")
		s.ProfilesEnabled = true
	})
	clock := productClock{now: testNow}
	sess := session.NewMemory(1, clock)
	w := writer.New(pool, sess, 100, time.Hour, time.Hour)
	w.SetClock(clock)
	w.SetTrackingPolicy(privacy.Identified, fakeRegistry{byPublic: map[string]sites.Site{env.site.PublicID: env.site}})
	adapter := appproduct.New(w, sess, dict.New(pool), nil, func() time.Time { return testNow })
	env.h.WithProduct(adapter)
	appWriter := NewWriter(pool, env.in, WriterConfig{FlushEvery: 10 * time.Millisecond})

	runCtx, cancel := context.WithCancel(ctx)
	var done []chan error
	for _, run := range []func(context.Context) error{w.Run, appWriter.Run} {
		ch := make(chan error, 1)
		done = append(done, ch)
		go func() { ch <- run(runCtx) }()
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			for _, ch := range done {
				if err := <-ch; err != nil {
					t.Errorf("writer: %v", err)
				}
			}
		})
	}
	t.Cleanup(stop)
	return &productEnv{handlerEnv: env, pool: pool, web: w, stop: stop}
}

// fillQueue takes every place in the web writer's queue, until the end of the test:
// the writer does not stop while a place is held.
func (e *productEnv) fillQueue(t *testing.T) []*writer.EventReservation {
	var held []*writer.EventReservation
	t.Cleanup(func() {
		for _, place := range held {
			place.Cancel()
		}
	})
	for {
		place, ok := e.web.ReserveEvent()
		if !ok {
			return held
		}
		held = append(held, place)
	}
}

func (e *productEnv) budgetLeft() float64 { return e.in.budgets.left(e.budgetKey(), testNow) }

func (e *productEnv) budgetKey() string {
	hash := appkeys.Hash(e.key)
	return string(hash[:])
}

// screens is a request with one screen for each id; the screens are named after it.
func (e *productEnv) screens(name string, ids ...string) string {
	events := make([]string, len(ids))
	for i, id := range ids {
		events[i] = productJSON(id, "screen", fmt.Sprintf(`,"screen":"%s %d"`, name, i))
	}
	return batch(e.site.PublicID, events...)
}

func manyIDs(prefix string) []string {
	ids := make([]string, MaxEventsPerRequest)
	for i := range ids {
		ids[i] = fmt.Sprintf("%s%d", prefix, i)
	}
	return ids
}

func productJSON(id, kind, extra string) string {
	return fmt.Sprintf(`{"id":%q,"kind":%q,"ts":%d,"install_id":"install-raw-123","platform":"ios","release":"1.0.0"%s}`, id, kind, testNow.UnixMilli(), extra)
}

func scalar(t *testing.T, pool *pgxpool.Pool, query string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func decodeEvent(t *testing.T, raw string) map[string]any {
	t.Helper()
	obj, err := decodeObject([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func TestHandlerProductKindsRouteToAdapter(t *testing.T) {
	env := newProductEnv(t)
	rr := env.post(batch(env.site.PublicID,
		productJSON("e1", "error", `,"error_type":"Boom","frames":"a.go:1 f"`),
		productJSON("s1", "screen", `,"screen":"home"`),
		productJSON("p1", "event", `,"name":"purchase","props":{"plan":"pro"}`),
	), env.key, "203.0.113.1")
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	var got reply
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || got.Accepted != 3 || len(got.Dropped) != 0 {
		t.Fatalf("reply %+v err=%v", got, err)
	}
	env.stop()
	if n := scalar(t, env.pool, `select count(*) from app_events`); n != 1 {
		t.Fatalf("app_events rows=%d, want 1 (the error only)", n)
	}
	if n := scalar(t, env.pool, `select count(*) from events where site_id=7`); n != 2 {
		t.Fatalf("events rows=%d, want 2 (screen and event)", n)
	}
	if n := scalar(t, env.pool, `select count(*) from events where site_id=7 and kind=0 and props->>'$release'='1.0.0'`); n != 1 {
		t.Fatalf("screen row missing: %d", n)
	}
	if n := scalar(t, env.pool, `select count(*) from events where site_id=7 and kind=1 and props->>'plan'='pro'`); n != 1 {
		t.Fatalf("event row missing: %d", n)
	}
}

func TestHandlerProductDuplicateAndNoSink(t *testing.T) {
	env := newProductEnv(t)
	body := batch(env.site.PublicID, productJSON("dup", "screen", `,"screen":"home"`), productJSON("dup", "screen", `,"screen":"home"`))
	var got reply
	if err := json.Unmarshal(env.post(body, env.key, "203.0.113.1").Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Accepted != 1 || len(got.Dropped) != 1 || got.Dropped[0].Reason != ReasonDuplicate {
		t.Fatalf("reply %+v", got)
	}
	bare := newHandlerEnv(t, Config{}, nil)
	got = reply{}
	if err := json.Unmarshal(bare.post(batch(bare.site.PublicID, productJSON("x", "screen", `,"screen":"home"`)), bare.key, "203.0.113.2").Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Accepted != 0 || len(got.Dropped) != 1 || got.Dropped[0].Reason != ReasonInvalid {
		t.Fatalf("no sink: %+v", got)
	}
}

func TestHandlerProductKindValidation(t *testing.T) {
	env := newHandlerEnv(t, Config{}, nil)
	for name, event := range map[string]string{
		"bad name":        productJSON("a", "event", `,"name":"bad/name"`),
		"dollar name":     productJSON("b", "event", `,"name":"$internal"`),
		"missing name":    productJSON("c", "event", ``),
		"missing screen":  productJSON("d", "screen", ``),
		"long screen":     productJSON("e", "screen", `,"screen":"`+strings.Repeat("s", 201)+`"`),
		"dollar prop key": productJSON("f", "event", `,"name":"ok","props":{"$release":"x"}`),
		"non-string prop": productJSON("g", "event", `,"name":"ok","props":{"n":1}`),
		"no install":      fmt.Sprintf(`{"id":"h","kind":"screen","screen":"home","ts":%d}`, testNow.UnixMilli()),
	} {
		if _, err := ParseEvent(decodeEvent(t, event)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ok := `{"id":"ok","kind":"event","name":"Level 2: done-1.x","install_id":"i","props":{"k":"v"}}`
	if e, err := ParseEvent(decodeEvent(t, ok)); err != nil || !e.IsProduct() || e.Name != "Level 2: done-1.x" || e.Props["k"] != "v" {
		t.Fatalf("valid event: %+v err=%v", e, err)
	}
	rr := env.post(batch(env.site.PublicID, productJSON("z", "event", `,"name":"bad/name"`)), env.key, "203.0.113.3")
	var got reply
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || len(got.Dropped) != 1 || got.Dropped[0].Reason != ReasonInvalid {
		t.Fatalf("reply %+v err=%v", got, err)
	}
}

func TestHandlerProductNoRawInstall(t *testing.T) {
	env := newProductEnv(t)
	rr := env.post(batch(env.site.PublicID,
		productJSON("e1", "error", `,"session_id":"session-raw-456","error_type":"Boom","frames":"a.go:1 f"`),
		productJSON("s1", "screen", `,"screen":"home","session_id":"session-raw-456"`),
		productJSON("p1", "event", `,"name":"purchase"`),
	), env.key, "203.0.113.1")
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	env.stop()
	rows, err := env.pool.Query(context.Background(), `select table_name from information_schema.tables
		where table_schema = current_schema() and table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		query := fmt.Sprintf(`select count(*) from %s t where t::text like '%%install-raw-123%%' or t::text like '%%session-raw-456%%'`, pgx.Identifier{table}.Sanitize())
		if leaked := scalar(t, env.pool, query); leaked != 0 {
			t.Errorf("raw id leaked into %s (%d rows)", table, leaked)
		}
	}
	if scalar(t, env.pool, `select count(*) from events where site_id=7`) != 2 {
		t.Fatal("product events were not stored")
	}
}

// Our clients send a request again after a 5xx, with the same event ids. So a request
// without room for its screens and custom events must leave nothing behind.
func TestHandlerRefusesAProductRequestWithoutRoom(t *testing.T) {
	env := newProductEnv(t)
	drops := dropstats.New(env.pool, dropstats.Options{})
	env.in.dropStats = drops
	body := batch(env.site.PublicID,
		productJSON("e1", "error", `,"error_type":"Boom","frames":"a.go:1 f"`),
		fmt.Sprintf(`{"id":"old","kind":"screen","ts":%d,"install_id":"i","screen":"home"}`, testNow.AddDate(0, 0, -30).UnixMilli()),
		productJSON("s1", "screen", `,"screen":"home"`),
		productJSON("p1", "event", `,"name":"purchase"`),
	)
	held := env.fillQueue(t)
	refused := func(why string) {
		t.Helper()
		rr := env.post(body, env.key, "203.0.113.1")
		if rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Retry-After") != "5" {
			t.Fatalf("%s: status %d %v: %s", why, rr.Code, rr.Header(), rr.Body)
		}
	}
	refused("full queue")
	held[0].Cancel()
	refused("room for one of two")
	for _, place := range held[1:] {
		place.Cancel()
	}
	if _, err := env.pool.Exec(context.Background(), `alter table dict rename to dict_away`); err != nil {
		t.Fatal(err)
	}
	refused("names cannot be stored")
	if _, err := env.pool.Exec(context.Background(), `alter table dict_away rename to dict`); err != nil {
		t.Fatal(err)
	}
	if r := decodeReply(t, env.post(body, env.key, "203.0.113.1")); r.Accepted != 3 || len(r.Dropped) != 1 || r.Dropped[0].Reason != ReasonTooOld {
		t.Fatalf("again = %+v", r)
	}
	if r := decodeReply(t, env.post(body, env.key, "203.0.113.1")); r.Accepted != 0 {
		t.Fatalf("a third time = %+v", r)
	}
	env.stop()
	if n := scalar(t, env.pool, `select count(*) from events where site_id=7`); n != 2 {
		t.Errorf("events = %d, want 2", n)
	}
	if n := scalar(t, env.pool, `select count(*) from app_events`); n != 1 {
		t.Errorf("app_events = %d, want 1", n)
	}
	if err := drops.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, err := drops.Read(context.Background(), []dropstats.SiteDay{{SiteID: 7, Today: testNow}})
	if err != nil {
		t.Fatal(err)
	}
	if got := rows[0].Today; got[dropstats.AppRequestBusy] != 3 || got[dropstats.AppRateLimited] != 0 {
		t.Errorf("busy %d, rate limited %d; want 3 and 0", got[dropstats.AppRequestBusy], got[dropstats.AppRateLimited])
	}
}

const countNames = `select count(*) from dict where value like '%name %'`

func TestProductNamesAreOnlyStoredForNewEventsWithinTheBudget(t *testing.T) {
	env := newProductEnv(t)
	ids := manyIDs("s")
	if r := decodeReply(t, env.post(env.screens("first name", ids...), env.key, "203.0.113.1")); r.Accepted != len(ids) {
		t.Fatalf("first request = %+v", r)
	}
	before := scalar(t, env.pool, countNames)
	if before != len(ids) {
		t.Fatalf("names = %d, want %d", before, len(ids))
	}
	left := env.budgetLeft()
	if r := decodeReply(t, env.post(env.screens("second name", ids...), env.key, "203.0.113.1")); r.Accepted != 0 || len(r.Dropped) != len(ids) || r.Dropped[0].Reason != ReasonDuplicate {
		t.Fatalf("repeat = %+v", r)
	}
	if n := scalar(t, env.pool, countNames); n != before || env.budgetLeft() != left {
		t.Errorf("a repeat left %d names and a budget of %v, want %d and %v", n, env.budgetLeft(), before, left)
	}

	for env.budgetLeft() >= 2 {
		env.in.budgets.take(env.budgetKey(), testNow)
	}
	r := decodeReply(t, env.post(env.screens("third name", manyIDs("t")...), env.key, "203.0.113.1"))
	if r.Accepted != 1 || len(r.Dropped) != MaxEventsPerRequest-1 || r.Dropped[0].Index != 1 || r.Dropped[0].Reason != ReasonRateLimited {
		t.Fatalf("budget of one = %+v", r)
	}
	if n := scalar(t, env.pool, countNames); n != before+1 {
		t.Errorf("a budget of one stored %d names", n-before)
	}
}

func TestErrorsBeforeAScreenKeepTheirBudget(t *testing.T) {
	env := newProductEnv(t)
	for env.budgetLeft() >= 2 {
		env.in.budgets.take(env.budgetKey(), testNow)
	}
	r := decodeReply(t, env.post(batch(env.site.PublicID,
		productJSON("e1", "error", `,"error_type":"Boom","frames":"a.go:1 f"`), productJSON("s1", "screen", `,"screen":"home"`),
	), env.key, "203.0.113.1"))
	if r.Accepted != 1 || len(r.Dropped) != 1 || r.Dropped[0].Index != 1 || r.Dropped[0].Reason != ReasonRateLimited {
		t.Fatalf("reply = %+v, want the error and no screen", r)
	}
}

func TestAStoredProductRequestIsADuplicateWhileTheQueueIsFull(t *testing.T) {
	env := newProductEnv(t)
	body := batch(env.site.PublicID, productJSON("e1", "error", `,"error_type":"Boom","frames":"a.go:1 f"`), productJSON("s1", "screen", `,"screen":"home"`))
	if r := decodeReply(t, env.post(body, env.key, "203.0.113.1")); r.Accepted != 2 {
		t.Fatalf("first = %+v", r)
	}
	env.fillQueue(t)
	rr := env.post(body, env.key, "203.0.113.1")
	if rr.Code != http.StatusAccepted {
		t.Fatalf("repeat: status %d: %s", rr.Code, rr.Body)
	}
	if r := decodeReply(t, rr); r.Accepted != 0 || len(r.Dropped) != 2 || r.Dropped[0].Reason != ReasonDuplicate || r.Dropped[1].Reason != ReasonDuplicate {
		t.Fatalf("repeat = %+v", r)
	}
}

func TestARefusedProductRequestGivesEverythingBack(t *testing.T) {
	env := newProductEnv(t)
	ids := manyIDs("s")
	body := env.screens("some name", ids...)
	left := env.budgetLeft()
	free := func(want int) {
		t.Helper()
		held := env.fillQueue(t)
		for _, place := range held {
			place.Cancel()
		}
		if len(held) != want || env.budgetLeft() != left || len(env.in.dedup.claims) != 0 {
			t.Fatalf("free places %d, budget %v, held ids %d; want %d, %v, 0", len(held), env.budgetLeft(), len(env.in.dedup.claims), want, left)
		}
	}
	held := env.fillQueue(t)
	all := len(held)
	for _, place := range held[:len(ids)-1] {
		place.Cancel()
	}
	if rr := env.post(body, env.key, "203.0.113.1"); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	free(len(ids) - 1)
	if n := scalar(t, env.pool, countNames); n != 0 {
		t.Errorf("a request without room stored %d names", n)
	}
	for _, place := range held[len(ids)-1:] {
		place.Cancel()
	}

	env.h.product = panicSink{env.h.product, new(int)}
	func() {
		defer func() { _ = recover() }()
		env.post(body, env.key, "203.0.113.1")
		t.Error("no panic")
	}()
	free(all)
	env.h.product = env.h.product.(panicSink).ProductSink
	if r := decodeReply(t, env.post(body, env.key, "203.0.113.1")); r.Accepted != len(ids) {
		t.Fatalf("again = %+v", r)
	}
}

// panicSink panics for the second event.
type panicSink struct {
	ProductSink
	calls *int
}

func (s panicSink) Prepare(site sites.Site, hit appproduct.Hit) *appproduct.Prepared {
	if *s.calls++; *s.calls == 2 {
		panic("test")
	}
	return s.ProductSink.Prepare(site, hit)
}

// blockingSink holds a request between taking its ids and its places.
type blockingSink struct {
	ProductSink
	reached, goOn chan struct{}
}

func (s blockingSink) Prepare(site sites.Site, hit appproduct.Hit) *appproduct.Prepared {
	s.reached <- struct{}{}
	<-s.goOn
	return s.ProductSink.Prepare(site, hit)
}

// While a request can still be refused, its repeat must not hear "duplicate": the
// sender would drop events that are then not stored.
func TestAParallelRepeatWaitsForTheFirstRequest(t *testing.T) {
	for _, full := range []bool{true, false} {
		env := newProductEnv(t)
		body := env.screens("home", "s1")
		var held []*writer.EventReservation
		if full {
			held = env.fillQueue(t)
		}
		sink := env.h.product
		block := blockingSink{sink, make(chan struct{}), make(chan struct{})}
		env.h.product = block
		first := make(chan int)
		go func() { first <- env.post(body, env.key, "203.0.113.1").Code }()
		<-block.reached
		if rr := env.post(body, env.key, "203.0.113.2"); rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("repeat during the first: status %d: %s", rr.Code, rr.Body)
		}
		close(block.goOn)
		wantFirst, wantAfter := http.StatusAccepted, 0
		if full {
			wantFirst, wantAfter = http.StatusServiceUnavailable, 1
		}
		if code := <-first; code != wantFirst {
			t.Fatalf("first: status %d, want %d", code, wantFirst)
		}
		for _, place := range held {
			place.Cancel()
		}
		env.h.product = sink
		if r := decodeReply(t, env.post(body, env.key, "203.0.113.2")); r.Accepted != wantAfter {
			t.Fatalf("after the first (%d) = %+v, want %d accepted", wantFirst, r, wantAfter)
		}
		env.stop()
		if n := scalar(t, env.pool, `select count(*) from events where site_id=7`); n != 1 {
			t.Errorf("events = %d, want 1", n)
		}
	}
}

func TestParallelRepeatsAreStoredOnce(t *testing.T) {
	env := newProductEnv(t)
	body := env.screens("some name", manyIDs("s")...)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for try := range 200 {
				if env.post(body, env.key, fmt.Sprintf("10.0.%d.%d", i, try)).Code == http.StatusAccepted {
					return
				}
				time.Sleep(time.Millisecond)
			}
			t.Error("never accepted")
		}()
	}
	wg.Wait()
	env.stop()
	if n := scalar(t, env.pool, `select count(*) from events where site_id=7`); n != MaxEventsPerRequest {
		t.Errorf("events = %d, want %d", n, MaxEventsPerRequest)
	}
}

func TestAProductRequestThatItsSenderGaveUpUsesItsBudget(t *testing.T) {
	env := newProductEnv(t)
	body := env.screens("some name", "s1", "s2")
	left := env.budgetLeft()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/public/v1/app-events", strings.NewReader(body))
	req.Header.Set("X-Supermetry-Key", env.key)
	rr := httptest.NewRecorder()
	env.h.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable || env.budgetLeft() != left-2 {
		t.Fatalf("status %d, budget %v, want 503 and %v", rr.Code, env.budgetLeft(), left-2)
	}
	if r := decodeReply(t, env.post(body, env.key, "203.0.113.1")); r.Accepted != 2 {
		t.Fatalf("again = %+v", r)
	}
}
