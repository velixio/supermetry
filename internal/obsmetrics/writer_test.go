package obsmetrics

import (
	"bytes"
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dropstats"
	"supermetry/internal/testpg"
)

func fixture(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(7,1,'appsite00007','App','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDailyPartitions(ctx, pool, "metric_points", testNow.AddDate(0, 0, -2), testNow.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	return pool
}

func newWriter(t *testing.T, pool *pgxpool.Pool, cfg WriterConfig, stats Stats) *Writer {
	t.Helper()
	reg, err := LoadRegistry(context.Background(), pool, cfg.SeriesCap)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Now = func() time.Time { return testNow }
	return NewWriter(pool, reg, cfg, stats)
}

func gaugePoint(name string, i int, v float64) Point {
	k := SeriesKey{Name: name, Kind: "gauge", Attrs: map[string]string{"i": strconv.Itoa(i)}}
	return Point{SiteID: 7, SeriesKey: k, Hash: k.Hash(), TS: testNow.Add(-time.Duration(i) * time.Second), Value: &v}
}

func count(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMetricsWriter(t *testing.T) {
	pool := fixture(t)
	ctx := context.Background()
	w := newWriter(t, pool, WriterConfig{}, nil)
	var batch []Point
	for i := 0; i < 1000; i++ {
		batch = append(batch, gaugePoint("m", i%10, float64(i)))
	}
	if dropped, ok := w.Enqueue(batch); !ok || dropped != 0 {
		t.Fatalf("enqueue: dropped %d ok %v", dropped, ok)
	}
	w.Flush(ctx)
	if n := count(t, pool, `select count(*) from metric_series where site_id=7`); n != 10 {
		t.Fatalf("series = %d, want 10", n)
	}
	if n := count(t, pool, `select count(*) from metric_points where site_id=7`); n != 1000 {
		t.Fatalf("points = %d, want 1000", n)
	}
	var idBefore int64
	_ = pool.QueryRow(ctx, `select id from metric_series where attrs->>'i'='3'`).Scan(&idBefore)

	// A restart loads the registry and reuses the ids.
	w2 := newWriter(t, pool, WriterConfig{}, nil)
	if _, ok := w2.Enqueue([]Point{gaugePoint("m", 3, 1)}); !ok {
		t.Fatal("enqueue after restart")
	}
	w2.Flush(ctx)
	if n := count(t, pool, `select count(*) from metric_series where site_id=7`); n != 10 {
		t.Fatalf("series after restart = %d, want 10", n)
	}
	if n := count(t, pool, `select count(*) from metric_points where series_id=$1`, idBefore); n != 101 {
		t.Fatalf("points of series = %d, want 101", n)
	}
}

func TestWriterCumulativeBaselineThenDelta(t *testing.T) {
	pool := fixture(t)
	w := newWriter(t, pool, WriterConfig{}, nil)
	k := SeriesKey{Name: "requests", Kind: "counter"}
	cum := func(at time.Time, v float64) Point {
		return Point{SiteID: 7, SeriesKey: k, Hash: k.Hash(), TS: at, Cumulative: true, Start: s1, Value: &v}
	}
	// The server just restarted: the writer's delta cache is empty, so the
	// first reading (a huge running total) must not become a spike.
	if _, ok := w.Enqueue([]Point{cum(testNow.Add(-2*time.Minute), 1_000_000), cum(testNow.Add(-time.Minute), 1_000_030)}); !ok {
		t.Fatal("enqueue")
	}
	w.Flush(context.Background())
	var n int
	var v float64
	if err := pool.QueryRow(context.Background(), `select count(*), coalesce(max(value),0) from metric_points where site_id=7`).Scan(&n, &v); err != nil {
		t.Fatal(err)
	}
	if n != 1 || v != 30 {
		t.Fatalf("rows=%d max=%v, want 1 row with delta 30", n, v)
	}
}

func TestWriterHistogramDeltaAndBoundsChange(t *testing.T) {
	pool := fixture(t)
	w := newWriter(t, pool, WriterConfig{}, nil)
	hp := func(at time.Time, bounds []float64, count int64, sumV float64, b ...int64) Point {
		k := SeriesKey{Name: "lat", Kind: "histogram", Bounds: bounds}
		return Point{SiteID: 7, SeriesKey: k, Hash: k.Hash(), TS: at, Cumulative: true, Start: s1, Count: &count, Sum: &sumV, Buckets: b}
	}
	b3 := []float64{10, 50, 100}
	w.Enqueue([]Point{
		hp(testNow.Add(-2*time.Minute), b3, 7, 90, 2, 4, 1, 0),
		hp(testNow.Add(-time.Minute), b3, 25, 600, 5, 14, 5, 1),
		// New bounds: a new series whose first reading is only a baseline.
		hp(testNow.Add(-90*time.Second), []float64{10, 100}, 3, 30, 1, 1, 1),
		hp(testNow.Add(-time.Minute), []float64{10, 100}, 5, 50, 2, 2, 1),
	})
	w.Flush(context.Background())
	if n := count(t, pool, `select count(*) from metric_series where name='lat'`); n != 2 {
		t.Fatalf("series = %d, want 2 (changed bounds are a new series)", n)
	}
	var c int64
	var s float64
	var b []int64
	if err := pool.QueryRow(context.Background(), `select count, sum, bucket_counts from metric_points p join metric_series s on s.id=p.series_id
		where cardinality(s.bounds)=3`).Scan(&c, &s, &b); err != nil {
		t.Fatal(err)
	}
	if c != 18 || s != 510 || len(b) != 4 || b[0] != 3 || b[1] != 10 || b[2] != 4 || b[3] != 1 {
		t.Fatalf("delta = %d %v %v", c, s, b)
	}
}

func TestWriterSeriesCapAndQueueFull(t *testing.T) {
	pool := fixture(t)
	st := &countStats{}
	w := newWriter(t, pool, WriterConfig{SeriesCap: 3, QueuePoints: 6}, st)
	var batch []Point
	for i := 0; i < 4; i++ {
		batch = append(batch, gaugePoint("m", i, 1))
	}
	dropped, ok := w.Enqueue(batch)
	if !ok || dropped != 1 || st.m["metric_series_limit"] != 1 {
		t.Fatalf("dropped %d ok %v stats %v", dropped, ok, st.m)
	}
	if dropped, ok := w.Enqueue([]Point{gaugePoint("m", 0, 2)}); !ok || dropped != 0 {
		t.Fatal("a known series must still be admitted at the cap")
	}
	// 4 queued of 6: five more do not fit, and nothing is queued.
	var more []Point
	for i := 0; i < 5; i++ {
		more = append(more, gaugePoint("m", 0, 3))
	}
	if _, ok := w.Enqueue(more); ok || st.m["metric_queue_full"] != 5 {
		t.Fatalf("queue full: ok=%v stats %v", ok, st.m)
	}
	w.Flush(context.Background())
	if n := count(t, pool, `select count(*) from metric_points`); n != 3+1 {
		t.Fatalf("points = %d, want 4", n)
	}
}

func TestWriterDropsPointsWithoutPartition(t *testing.T) {
	pool := fixture(t)
	st := &countStats{}
	lost := 0
	w := newWriter(t, pool, WriterConfig{Drop: func(site int32, _ time.Time, reason dropstats.Reason) {
		if site == 7 && reason == dropstats.AppNotStored {
			lost++
		}
	}}, st)
	p := gaugePoint("m", 0, 1)
	p.TS = testNow.AddDate(0, 0, -10)
	w.Enqueue([]Point{p, gaugePoint("m", 0, 2)})
	w.Flush(context.Background())
	if st.m["metric_no_partition"] != 1 || lost != 1 || count(t, pool, `select count(*) from metric_points`) != 1 {
		t.Fatalf("stats %v, %d counted for the project", st.m, lost)
	}
}

func TestWriterKeepsOtherPointsWhenOneIsRefused(t *testing.T) {
	pool := fixture(t)
	st := &countStats{}
	w := newWriter(t, pool, WriterConfig{}, st)
	points := []Point{gaugePoint("a", 1, 1), gaugePoint("b\x00", 2, 1), gaugePoint("c", 3, 1)}
	if _, ok := w.Enqueue(points); !ok {
		t.Fatal("enqueue refused")
	}
	w.Flush(context.Background())
	if n := count(t, pool, `select count(*) from metric_points`); n != 2 || st.m["metric_write_failed"] != 1 {
		t.Fatalf("stored %d, failed %d", n, st.m["metric_write_failed"])
	}
}

// Rows that wait during the deletion of their project are not written after it.
func TestPointsOfADeletedProjectAreNotStored(t *testing.T) {
	pool := fixture(t)
	if _, err := pool.Exec(t.Context(), `update sites set deleted_at=now()`); err != nil {
		t.Fatal(err)
	}
	w := newWriter(t, pool, WriterConfig{}, &countStats{})
	w.Enqueue([]Point{gaugePoint("m", 0, 1)})
	w.Flush(t.Context())
	if n := count(t, pool, `select count(*) from metric_points`); n != 0 {
		t.Errorf("%d stored", n)
	}
}

// Two servers that lock the same rows in different orders deadlock.
func TestSeriesAreRegisteredInOneOrder(t *testing.T) {
	pool := fixture(t)
	w := newWriter(t, pool, WriterConfig{}, nil)
	var points []Point
	for i := range 30 {
		points = append(points, gaugePoint("g", i, 1))
	}
	if err := w.resolve(t.Context(), points); err != nil {
		t.Fatal(err)
	}
	for _, p := range points { // each has the ID of its own row
		id, _ := w.reg.ID(7, p.Hash)
		if n := count(t, pool, `select count(*) from metric_series where id=$1 and attrs_hash=$2`, id, p.Hash); n != 1 {
			t.Fatalf("%d series with ID %d and its hash", n, id)
		}
	}
	var sorted bool
	if err := pool.QueryRow(t.Context(), `select count(*)=30 and array_agg(row(attrs_hash) order by ctid)=array_agg(row(attrs_hash) order by attrs_hash) from metric_series`).Scan(&sorted); err != nil || !sorted {
		t.Errorf("30 rows in one order: %t, %v", sorted, err)
	}
}

// The hourly update of known series takes them in the order of their registration, not by ID.
func TestSeriesAreTouchedInOneOrder(t *testing.T) {
	pool := fixture(t)
	points := []Point{gaugePoint("g", 1, 1), gaugePoint("g", 2, 1)}
	slices.SortFunc(points, func(a, b Point) int { return bytes.Compare(b.Hash, a.Hash) })
	for _, p := range points { // so that the higher hash has the lower ID
		if err := newWriter(t, pool, WriterConfig{}, nil).resolve(t.Context(), []Point{p}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(t.Context(), `update metric_series set last_seen=$1`, testNow.Add(-2*touchEvery)); err != nil {
		t.Fatal(err)
	}
	w := newWriter(t, pool, WriterConfig{}, nil)
	last, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = last.Rollback(context.Background()) }()
	if _, err := last.Exec(t.Context(), `select from metric_series where attrs_hash=$1 for update`, points[0].Hash); err != nil {
		t.Fatal(err)
	}
	touched := make(chan error, 1)
	go func() { touched <- w.resolve(t.Context(), points) }()
	for deadline := time.Now().Add(10 * time.Second); count(t, pool, `select count(*) from pg_stat_activity where datname=current_database() and wait_event_type='Lock'`) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the update does not wait for the locked series")
		}
	}
	if n := count(t, pool, `select count(*) from (select from metric_series where attrs_hash=$1 for update skip locked) free`, points[1].Hash); n != 0 {
		t.Error("the update waits for the last series before it has the first one")
	}
	_ = last.Rollback(t.Context())
	if err := <-touched; err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `select count(*) from metric_series where last_seen=$1`, testNow); n != 2 {
		t.Errorf("%d series are updated, want 2", n)
	}
}

func TestWriterDelayedCumulativeSum(t *testing.T) {
	pool := fixture(t)
	w := newWriter(t, pool, WriterConfig{}, nil)
	k := SeriesKey{Name: "requests", Kind: "counter"}
	for _, minute := range []int{0, 2, 1, 3} {
		v := float64(1000 + 10*minute)
		p := Point{SiteID: 7, SeriesKey: k, Hash: k.Hash(), TS: testNow.Add(time.Duration(minute-3) * time.Minute), Cumulative: true, Start: s1, Value: &v}
		if _, ok := w.Enqueue([]Point{p}); !ok {
			t.Fatal("enqueue")
		}
		w.Flush(t.Context())
	}
	var n int
	var sum float64
	if err := pool.QueryRow(t.Context(), "select count(*), sum(value) from metric_points where site_id=7").Scan(&n, &sum); err != nil || n != 2 || sum != 30 {
		t.Fatalf("rows=%d sum=%v, want 2 rows totaling 30, %v", n, sum, err)
	}
}
