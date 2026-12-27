package spans

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dropstats"
	"supermetry/internal/testpg"
)

type countStats struct {
	mu sync.Mutex
	m  map[string]int
}

func (c *countStats) Add(name string, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]int{}
	}
	c.m[name] += n
}

func (c *countStats) get(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[name]
}

var testNow = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

func fixture(t *testing.T, tz string) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(7,1,'appsite00001','App',$1,30,'app')`, tz); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDailyPartitions(ctx, pool, "spans", testNow.AddDate(0, 0, -1), testNow.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	return pool
}

func mkSpan(i int, start time.Time) Span {
	s := Span{SiteID: 7, Start: start, DurationUS: int64(1000 + i), Name: "GET /items", Op: "http.server",
		Description: "GET /items", Status: "ok", Release: "1.0", Environment: "prod", Platform: "go", IsSegment: i%2 == 0}
	s.TraceID[0], s.TraceID[15] = byte(i), byte(i>>8)
	s.SpanID[0], s.SpanID[7] = 1, byte(i)
	s.SegmentID = s.SpanID
	return s
}

func newTestWriter(pool *pgxpool.Pool, cfg WriterConfig, st Stats, late func(int32, []time.Time)) *Writer {
	cfg.Now = func() time.Time { return testNow }
	return NewWriter(pool, cfg, st, late)
}

func count(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from spans`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestWriterCopiesSpans(t *testing.T) {
	pool := fixture(t, "UTC")
	w := newTestWriter(pool, WriterConfig{}, &countStats{}, nil)
	batch := make([]Span, 1000)
	for i := range batch {
		batch[i] = mkSpan(i, testNow.Add(-time.Duration(i)*time.Second))
	}
	parent := [8]byte{9, 9, 9, 9, 9, 9, 9, 9}
	status, ms, sb := int16(200), int32(1200), Bucket(1_200_000)
	batch[0].ParentID, batch[0].HTTPStatus = &parent, &status
	batch[0].AppStartType, batch[0].AppStartMS, batch[0].AppStartBucket = "cold", &ms, &sb
	batch[0].Attrs = map[string]string{"http.method": "GET"}
	if !w.Enqueue(batch) {
		t.Fatal("enqueue refused")
	}
	w.flushAll(context.Background(), newKeeper(nil))
	if n := count(t, pool); n != 1000 {
		t.Fatalf("rows = %d", n)
	}
	var (
		bucket, hs, sbk       int16
		startMS               int32
		parentID              []byte
		startType, attrs, op  string
		isSeg                 bool
		group                 int64
		dur                   int64
		traceLen, segLen, spL int
	)
	err := pool.QueryRow(context.Background(), `select bucket, http_status, app_start_bucket, app_start_ms, parent_span_id,
		app_start_type, attrs->>'http.method', op, is_segment, group_hash, duration_us,
		octet_length(trace_id), octet_length(segment_id), octet_length(span_id)
		from spans where duration_us = 1000`).Scan(&bucket, &hs, &sbk, &startMS, &parentID, &startType, &attrs, &op, &isSeg, &group, &dur, &traceLen, &segLen, &spL)
	if err != nil {
		t.Fatal(err)
	}
	if bucket != Bucket(1000) || hs != 200 || sbk != sb || startMS != 1200 || len(parentID) != 8 || startType != "cold" ||
		attrs != "GET" || op != "http.server" || !isSeg || group != GroupHash("http.server", "GET /items") || traceLen != 16 || segLen != 8 || spL != 8 {
		t.Fatalf("round trip mismatch: %d %d %d %d %v %q %q", bucket, hs, sbk, startMS, parentID, startType, attrs)
	}
	var nulls int
	if err := pool.QueryRow(context.Background(), `select count(*) from spans where duration_us = 1001 and parent_span_id is null and http_status is null and app_start_type is null and attrs is null`).Scan(&nulls); err != nil || nulls != 1 {
		t.Fatalf("null columns: %d %v", nulls, err)
	}
}

func TestWriterQueueFullAllOrNothing(t *testing.T) {
	pool := fixture(t, "UTC")
	st := &countStats{}
	w := newTestWriter(pool, WriterConfig{QueueSpans: 10}, st, nil)
	batch := make([]Span, 11)
	for i := range batch {
		batch[i] = mkSpan(i, testNow)
	}
	if w.Enqueue(batch) {
		t.Fatal("oversized batch accepted")
	}
	if got := st.get("span_queue_full"); got != 11 {
		t.Fatalf("span_queue_full = %d", got)
	}
	w.flushAll(context.Background(), newKeeper(nil))
	if n := count(t, pool); n != 0 {
		t.Fatalf("rows = %d", n)
	}
}

func TestWriterNoPartitionDrops(t *testing.T) {
	pool := fixture(t, "UTC")
	st := &countStats{}
	lost := 0
	w := newTestWriter(pool, WriterConfig{Drop: func(site int32, _ time.Time, reason dropstats.Reason) {
		if site == 7 && reason == dropstats.AppNotStored {
			lost++
		}
	}}, st, nil)
	var before int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_partition_tree('spans') where isleaf`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	old := mkSpan(1, testNow.AddDate(0, 0, -10)) // no partition for this day
	ok := mkSpan(2, testNow)
	w.Enqueue([]Span{old, ok})
	w.flushAll(context.Background(), newKeeper(nil))
	if n := count(t, pool); n != 1 {
		t.Fatalf("rows = %d, want only the span with a partition", n)
	}
	if got := st.get("span_no_partition"); got != 1 || lost != 1 {
		t.Fatalf("span_no_partition = %d, %d counted for the project", got, lost)
	}
	var parts int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_partition_tree('spans') where isleaf`).Scan(&parts); err != nil || parts != before {
		t.Fatalf("writer created a partition: %d %v", parts, err)
	}
}

func TestWriterOnLate(t *testing.T) {
	pool := fixture(t, "Asia/Kolkata")
	kolkata, _ := time.LoadLocation("Asia/Kolkata")
	var got map[int32][]time.Time = map[int32][]time.Time{}
	w := newTestWriter(pool, WriterConfig{Location: func(int32) *time.Location { return kolkata }}, &countStats{},
		func(site int32, hours []time.Time) { got[site] = append(got[site], hours...) })
	late := mkSpan(1, time.Date(2026, 11, 18, 7, 10, 0, 0, time.UTC))    // 12:40 IST, now is 17:30 IST
	recent := mkSpan(2, time.Date(2026, 11, 18, 11, 40, 0, 0, time.UTC)) // 17:10 IST, current hour
	prev := mkSpan(3, time.Date(2026, 11, 18, 10, 40, 0, 0, time.UTC))   // 16:10 IST, previous hour
	w.Enqueue([]Span{late, recent, prev})
	w.flushAll(context.Background(), newKeeper(nil))
	want := time.Date(2026, 11, 18, 12, 0, 0, 0, kolkata)
	if len(got[7]) != 1 || !got[7][0].Equal(want) {
		t.Fatalf("onLate = %v, want [%v]", got[7], want)
	}
}

func TestWriterShutdownDrains(t *testing.T) {
	pool := fixture(t, "UTC")
	w := newTestWriter(pool, WriterConfig{Flush: time.Hour}, &countStats{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	batch := []Span{mkSpan(1, testNow), mkSpan(2, testNow)}
	if !w.Enqueue(batch) {
		t.Fatal("enqueue refused")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool); n != 2 {
		t.Fatalf("rows = %d", n)
	}
	if w.Enqueue([]Span{mkSpan(3, testNow)}) {
		t.Fatal("enqueue after close accepted")
	}
}

func TestWriterDeletedSiteSkipped(t *testing.T) {
	pool := fixture(t, "UTC")
	w := newTestWriter(pool, WriterConfig{}, &countStats{}, nil)
	gone := mkSpan(1, testNow)
	gone.SiteID = 99
	w.Enqueue([]Span{gone, mkSpan(2, testNow)})
	w.flushAll(context.Background(), newKeeper(nil))
	if n := count(t, pool); n != 1 {
		t.Fatalf("rows = %d", n)
	}
}

func TestWriterDropsRepeatedSpansInABatch(t *testing.T) {
	pool := fixture(t, "UTC")
	st := &countStats{}
	w := newTestWriter(pool, WriterConfig{Flush: time.Hour}, st, nil)
	a, b := mkSpan(1, testNow), mkSpan(2, testNow)
	w.Enqueue([]Span{a, b})
	w.Enqueue([]Span{a, b, a})
	w.flushAll(context.Background(), newKeeper(nil))
	if n := count(t, pool); n != 2 {
		t.Fatalf("rows = %d, want 2", n)
	}
	if st.get("span_duplicate") != 3 {
		t.Errorf("span_duplicate = %d, want 3", st.get("span_duplicate"))
	}
}

func TestWriterKeepsOtherSpansWhenOneIsRefused(t *testing.T) {
	pool := fixture(t, "UTC")
	if _, err := pool.Exec(context.Background(), `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(8,1,'appsite00099','Other','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	st := &countStats{}
	w := newTestWriter(pool, WriterConfig{}, st, nil)
	batch := make([]Span, 1000)
	for i := range batch {
		batch[i] = mkSpan(i, testNow)
		batch[i].SiteID = int32(7 + i%2)
	}
	batch[500].Name = "a\x00b"
	if !w.Enqueue(batch) {
		t.Fatal("enqueue refused")
	}
	w.flushAll(context.Background(), newKeeper(nil))
	if n := count(t, pool); n != 999 || st.get("span_write_failed") != 1 {
		t.Fatalf("stored %d, failed %d", n, st.get("span_write_failed"))
	}
}

// Rows that wait during the deletion of their project are not written after it.
func TestSpansOfADeletedProjectAreNotStored(t *testing.T) {
	pool := fixture(t, "UTC")
	if _, err := pool.Exec(t.Context(), `update sites set deleted_at=now()`); err != nil {
		t.Fatal(err)
	}
	w := newTestWriter(pool, WriterConfig{}, &countStats{}, nil)
	w.Enqueue([]Span{mkSpan(1, testNow)})
	w.flushAll(t.Context(), newKeeper(nil))
	if n := count(t, pool); n != 0 {
		t.Errorf("%d stored", n)
	}
}

// The limit of the attempt that stored the spans does not end the write of their groups.
func TestGroupsAreStoredAfterASlowCopy(t *testing.T) {
	pool := fixture(t, "UTC")
	if _, err := pool.Exec(t.Context(), `create function slow() returns trigger language plpgsql as $$ begin perform pg_sleep(0.6); return new; end $$;
create trigger slow before insert on span_groups for each row execute function slow()`); err != nil {
		t.Fatal(err)
	}
	keep := newKeeper(nil)
	keep.First = 400 * time.Millisecond
	w := newTestWriter(pool, WriterConfig{}, &countStats{}, nil)
	w.Enqueue([]Span{mkSpan(1, testNow)}) // not a segment
	w.flushAll(t.Context(), keep)
	var groups int
	if err := pool.QueryRow(t.Context(), `select count(*) from span_groups`).Scan(&groups); err != nil || groups != 1 || count(t, pool) != 1 {
		t.Errorf("%d groups, %d spans, %v", groups, count(t, pool), err)
	}
}

// Retention can drop a day between the look at the partitions and the write.
func TestOnlySpansOfADroppedDayAreLost(t *testing.T) {
	pool := fixture(t, "UTC")
	lost := 0
	w := newTestWriter(pool, WriterConfig{Drop: func(int32, time.Time, dropstats.Reason) { lost++ }}, &countStats{}, nil)
	yesterday := testNow.AddDate(0, 0, -1)
	w.Enqueue([]Span{mkSpan(0, yesterday)}) // now the writer knows the days
	w.flushAll(t.Context(), newKeeper(nil))
	var day string
	if err := pool.QueryRow(t.Context(), `select tableoid::regclass::text from spans`).Scan(&day); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `drop table `+day); err != nil {
		t.Fatal(err)
	}
	var batch []Span
	for i := range 200 {
		start := testNow
		if i%40 == 1 {
			start = yesterday
		}
		batch = append(batch, mkSpan(i, start))
	}
	w.Enqueue(batch)
	w.flushAll(t.Context(), newKeeper(nil))
	if n := count(t, pool); n != 195 || lost != 5 {
		t.Errorf("%d stored, %d lost; want 195 and 5", n, lost)
	}
}

// Two servers that lock the same rows in different orders deadlock.
func TestGroupsAreStoredInOneOrder(t *testing.T) {
	pool := fixture(t, "UTC")
	w := newTestWriter(pool, WriterConfig{}, &countStats{}, nil)
	var batch []Span
	for i := range 30 {
		s := mkSpan(1, testNow)
		s.Description = fmt.Sprint("GET /", i)
		batch = append(batch, s)
	}
	w.upsertGroups(t.Context(), batch)
	var sorted bool
	if err := pool.QueryRow(t.Context(), `select count(*)=30 and array_agg(row(group_hash) order by ctid)=array_agg(row(group_hash) order by group_hash) from span_groups`).Scan(&sorted); err != nil || !sorted {
		t.Errorf("30 rows in one order: %t, %v", sorted, err)
	}
}

func TestCopyRollsBackWhenHourCannotBeMarked(t *testing.T) {
	pool := fixture(t, "UTC")
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `alter table span_hour_state add constraint refuse_dirty check (status <> 'dirty')`); err != nil {
		t.Fatal(err)
	}
	w := newTestWriter(pool, WriterConfig{}, &countStats{}, nil)
	if err := w.copy(ctx, ctx, []Span{mkSpan(1, testNow.Add(-time.Hour))}); err == nil || count(t, pool) != 0 {
		t.Fatalf("copy with rejected hour: %v, stored %d spans", err, count(t, pool))
	}
}
