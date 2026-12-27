package replay

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dbretry"
	"supermetry/internal/testpg"
)

func TestIndexWriterCoalesces(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}

	writer := NewIndexWriter(pool, time.Hour, func() { t.Error("unexpected drop") })
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- writer.Run(runCtx) }()
	profileID := int64(88)
	for i := 0; i < 100; i++ {
		writer.Add(IndexUpdate{
			SiteID: 1, SessionID: 7, Day: day, At: day.Add(time.Duration(i) * time.Second),
			Bytes: 10, Page: i%2 == 0, Trigger: "error", ProfileID: &profileID,
		})
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	var startedAt, lastSeenAt time.Time
	var bytes, pages int64
	var trigger, blobKey string
	var gotProfileID int64
	err := pool.QueryRow(ctx, `select started_at, last_seen_at, bytes, pages, trigger, profile_id, blob_key
from replay_sessions where site_id = 1 and session_id = 7`).Scan(
		&startedAt, &lastSeenAt, &bytes, &pages, &trigger, &gotProfileID, &blobKey,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !startedAt.Equal(day) || !lastSeenAt.Equal(day.Add(99*time.Second)) {
		t.Fatalf("time range = %s..%s, want %s..%s", startedAt, lastSeenAt, day, day.Add(99*time.Second))
	}
	if bytes != 1000 || pages != 50 {
		t.Fatalf("totals = %d bytes/%d pages, want 1000/50", bytes, pages)
	}
	if trigger != "error" || gotProfileID != profileID {
		t.Fatalf("metadata = trigger %q/profile %d", trigger, gotProfileID)
	}
	if want := SessionKey(1, day, 7); blobKey != want {
		t.Fatalf("blob_key = %q, want %q", blobKey, want)
	}
}

func TestIndexWriterAddsPagesWithinAndAcrossBatches(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	writer := NewIndexWriter(pool, time.Hour, func() { t.Error("unexpected drop") })
	pending, started := map[indexKey]indexRow{}, map[indexKey]sessionStart{}
	for batch, want := range []int64{6, 12} {
		for i, update := range []IndexUpdate{{Pages: 2}, {Page: true}, {}, {Pages: 3}} {
			update.SiteID, update.SessionID, update.Day = 1, 7, day
			update.At = day.Add(time.Duration(batch*4+i) * time.Second)
			coalesceIndexUpdate(pending, started, update)
		}
		if err := writer.flush(ctx, pending); err != nil {
			t.Fatal(err)
		}
		var rows, pages int64
		if err := pool.QueryRow(ctx, "select count(*), sum(pages) from replay_sessions where site_id=1 and session_id=7").Scan(&rows, &pages); err != nil {
			t.Fatal(err)
		}
		if rows != 1 || pages != want {
			t.Fatalf("after batch %d got %d rows and %d pages, want one row and %d pages", batch+1, rows, pages, want)
		}
	}
}

func TestIndexWriterFlushesOnShutdown(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}

	writer := NewIndexWriter(pool, time.Hour, func() { t.Error("unexpected drop") })
	writer.Add(IndexUpdate{SiteID: 2, SessionID: 9, Day: day, At: day, Bytes: 12, Page: true})
	runCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := writer.Run(runCtx); err != nil {
		t.Fatal(err)
	}
	var bytes int64
	if err := pool.QueryRow(ctx, `select bytes from replay_sessions where site_id = 2 and session_id = 9`).Scan(&bytes); err != nil {
		t.Fatal(err)
	}
	if bytes != 12 {
		t.Fatalf("bytes = %d, want 12", bytes)
	}
}

// brokenPool gives a pool whose connections all fail while down is set, and counts them.
func brokenPool(t *testing.T, pool *pgxpool.Pool) (broken *pgxpool.Pool, down *atomic.Bool, failed *atomic.Int64) {
	t.Helper()
	down, failed = &atomic.Bool{}, &atomic.Int64{}
	config := pool.Config()
	config.MaxConnIdleTime = time.Hour
	config.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) {
		if down.Load() {
			failed.Add(1)
			return true, errors.New("the database is away")
		}
		return true, nil
	}
	broken, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(broken.Close)
	return broken, down, failed
}

func TestIndexWriterKeepsItsRowsWhileTheDatabaseIsAway(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	broken, down, failed := brokenPool(t, pool)
	var dropped atomic.Int64
	down.Store(true)
	writer := NewIndexWriter(broken, 5*time.Millisecond, func() { dropped.Add(1) })
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- writer.Run(runCtx) }()
	add := func(session int64, at time.Time) {
		writer.Add(IndexUpdate{SiteID: 1, SessionID: session, Day: day, At: at, Bytes: 10})
	}
	// More rows than fit in one statement, and one without a partition.
	const visits = indexBatchSize + 10
	for session := range int64(visits) {
		add(session+1, day)
	}
	add(visits+1, day.AddDate(5, 0, 0))
	// The writer takes all that has come before each attempt.
	attempts := func(more int64) {
		t.Helper()
		enough := failed.Load() + more
		for wait := time.Now().Add(20 * time.Second); failed.Load() < enough; time.Sleep(5 * time.Millisecond) {
			select {
			case err := <-done:
				t.Fatalf("the writer ended: %v", err)
			default:
			}
			if time.Now().After(wait) {
				t.Fatal("the writer does not try again")
			}
		}
	}
	attempts(3)
	add(1, day.Add(time.Second))
	attempts(3)
	if writer.waiting.Load() != visits+1 {
		t.Errorf("%d visits wait, want %d", writer.waiting.Load(), visits+1)
	}
	down.Store(false)
	for wait := time.Now().Add(20 * time.Second); writer.waiting.Load() != 1; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(wait) {
			t.Fatalf("%d visits still wait, want only the one without a partition", writer.waiting.Load())
		}
	}
	var rows, bytes int64
	if err := pool.QueryRow(ctx, `select count(*),sum(bytes) from replay_sessions`).Scan(&rows, &bytes); err != nil || rows != visits || bytes != 10*(visits+1) {
		t.Errorf("%d rows with %d bytes, %v; want %d and %d", rows, bytes, err, visits, 10*(visits+1))
	}
	if dropped.Load() != 0 {
		t.Errorf("%d visits are left out, want none before the stop", dropped.Load())
	}
	cancel()
	if err := <-done; err != nil || dropped.Load() != 1 {
		t.Errorf("the stop ends with %v and %d visits left out; want no error and 1", err, dropped.Load())
	}
}

// Many rows of the first project cannot be stored. They hold up neither the others of
// that project nor the ones of the next.
func TestIndexWriterStoresTheRowsBesideRefusedOnes(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	dropped := 0
	writer := NewIndexWriter(pool, time.Hour, func() { dropped++ })
	pending, started := map[indexKey]indexRow{}, map[indexKey]sessionStart{}
	add := func(site int32, session int64, at, day time.Time) {
		coalesceIndexUpdate(pending, started, IndexUpdate{SiteID: site, SessionID: session, Day: day, At: at, Bytes: 1})
	}
	const refused, good, unplaced = 1500, 30, 40
	impossible := time.Date(5_880_000, 1, 1, 0, 0, 0, 0, time.UTC) // PostgreSQL has no such date
	for i := range int64(refused) {
		add(1, i, day, impossible)
	}
	for i := range int64(good) {
		add(1, refused+i*7, day, day)
		add(2, i, day, day)
	}
	for i := range int64(unplaced) {
		add(1, 10_000+i, day.AddDate(-1, 0, 0), day)
	}
	stored := func(site int32) (count int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select count(*) from replay_sessions where site_id=$1`, site).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if err := writer.flush(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if stored(2) != good || dropped == 0 {
		t.Errorf("after one flush %d rows of the second project are stored and %d left out; want %d and some", stored(2), dropped, good)
	}
	for flushes := 1; len(pending) > unplaced; flushes++ {
		if flushes == 100 {
			t.Fatalf("%d rows still wait", len(pending))
		}
		if err := writer.flush(ctx, pending); err != nil {
			t.Fatal(err)
		}
	}
	if stored(1) != good || dropped != refused || writer.unplaced != unplaced {
		t.Errorf("%d rows stored, %d left out and %d without a partition; want %d, %d and %d", stored(1), dropped, writer.unplaced, good, refused, unplaced)
	}

	// They wait for their partition, but not for ever.
	if err := db.EnsurePartitions(ctx, pool, day.AddDate(-1, 0, 0), day.AddDate(-1, 0, 1)); err != nil {
		t.Fatal(err)
	}
	add(1, 20_000, day.AddDate(-2, 0, 0), day)
	if err := writer.flush(ctx, pending); err != nil || stored(1) != good+unplaced || len(pending) != 1 {
		t.Fatalf("%d rows stored and %d wait, %v; want %d and 1", stored(1), len(pending), err, good+unplaced)
	}
	for key, row := range pending {
		row.refused = time.Now().Add(-refusedReplayAge)
		pending[key] = row
	}
	if err := writer.flush(ctx, pending); err != nil || len(pending) != 0 || dropped != refused+1 {
		t.Fatalf("%d rows wait and %d are left out, %v; want none and %d", len(pending), dropped, err, refused+1)
	}
}

func TestIndexWriterLimitsTheRowsWithoutAPartition(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	dropped := 0
	writer := NewIndexWriter(pool, time.Hour, func() { dropped++ })
	pending, started := map[indexKey]indexRow{}, map[indexKey]sessionStart{}
	at := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range int64(maxRefusedReplays + 7) {
		coalesceIndexUpdate(pending, started, IndexUpdate{SiteID: 1, SessionID: i, Day: at, At: at, Bytes: 1})
	}
	if err := writer.flush(ctx, pending); err != nil || len(pending) != maxRefusedReplays || dropped != 7 {
		t.Fatalf("%d rows wait and %d are left out, %v; want %d and 7", len(pending), dropped, err, maxRefusedReplays)
	}
}

// The first project has more refused rows than one flush can find. The good rows of the
// others beside a refused one are stored all the same.
func TestIndexWriterLooksForRefusedRowsInTurn(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	dropped := 0
	writer := NewIndexWriter(pool, time.Hour, func() { dropped++ })
	pending, started := map[indexKey]indexRow{}, map[indexKey]sessionStart{}
	add := func(site int32, session int64, day, at time.Time) {
		coalesceIndexUpdate(pending, started, IndexUpdate{SiteID: site, SessionID: session, Day: day, At: at, Bytes: 1})
	}
	impossible := time.Date(5_880_000, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range int64(150) {
		add(1, i, impossible, day)
	}
	const good = 300
	for _, site := range []int32{2, 3} {
		for i := range int64(good) {
			add(site, i, day, day)
		}
		add(site, good, impossible, day)
	}
	if err := writer.flush(ctx, pending); err != nil {
		t.Fatal(err)
	}
	for _, site := range []int32{2, 3} {
		var stored int
		if err := pool.QueryRow(ctx, `select count(*) from replay_sessions where site_id=$1`, site).Scan(&stored); err != nil || stored != good {
			t.Errorf("%d rows of project %d are stored, %v; want %d", stored, site, err, good)
		}
	}
	if len(pending) == 0 || dropped+len(pending) != 152 || writer.leftOut != dropped {
		t.Errorf("%d rows wait, %d are left out and %d noted for the log; want some, and 152 in all", len(pending), dropped, writer.leftOut)
	}
	for key := range pending {
		if key.siteID != 1 {
			t.Errorf("visit %d of project %d waits", key.sessionID, key.siteID)
		}
	}
	for flushes := 1; len(pending) > 0; flushes++ {
		if flushes == 10 {
			t.Fatalf("%d rows still wait", len(pending))
		}
		if err := writer.flush(ctx, pending); err != nil {
			t.Fatal(err)
		}
	}
	if dropped != 152 {
		t.Errorf("%d rows are left out, want 152", dropped)
	}
}

// More projects have a refused row than one flush can search to the end. Each flush still
// stores or leaves out some rows.
func TestIndexWriterGetsOnWithManyProjects(t *testing.T) {
	const projects = 200
	for name, test := range map[string]struct{ good, refused int64 }{
		"only refused rows":    {0, 4},
		"one beside good rows": {49, 1},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			ctx := context.Background()
			if err := db.Migrate(ctx, pool); err != nil {
				t.Fatal(err)
			}
			day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
			if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 1, 0)); err != nil {
				t.Fatal(err)
			}
			dropped := 0
			writer := NewIndexWriter(pool, time.Hour, func() { dropped++ })
			pending, started := map[indexKey]indexRow{}, map[indexKey]sessionStart{}
			impossible := time.Date(5_880_000, 1, 1, 0, 0, 0, 0, time.UTC)
			for site := range int32(projects) {
				for i := range test.good + test.refused {
					update := IndexUpdate{SiteID: site + 1, SessionID: i, Day: day, At: day, Bytes: 1}
					// The good rows lie on both sides of the refused one.
					if i >= test.good/2 && i < test.good/2+test.refused {
						update.Day = impossible
					}
					coalesceIndexUpdate(pending, started, update)
				}
			}
			for len(pending) > 0 {
				before := len(pending)
				if err := writer.flush(ctx, pending); err != nil {
					t.Fatal(err)
				}
				if len(pending) >= before {
					t.Fatalf("%d rows wait after a flush, %d before", len(pending), before)
				}
			}
			var stored int64
			if err := pool.QueryRow(ctx, `select count(*) from replay_sessions`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != projects*test.good || int64(dropped) != projects*test.refused {
				t.Errorf("%d rows are stored and %d left out; want %d and %d", stored, dropped, projects*test.good, projects*test.refused)
			}
		})
	}
}

// Many projects have a refused row in a month without a partition and one in a month
// that has it. The rows without a partition do not hold up the others.
func TestIndexWriterStoresTheMonthsThatHaveAPartition(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	const projects, good = 50, 3 // good rows of each project in each month
	dropped := 0
	writer := NewIndexWriter(pool, time.Hour, func() { dropped++ })
	pending, started := map[indexKey]indexRow{}, map[indexKey]sessionStart{}
	impossible := time.Date(5_880_000, 1, 1, 0, 0, 0, 0, time.UTC)
	for site := range int32(projects) {
		for month, at := range []time.Time{day, day.AddDate(5, 0, 0)} {
			for i := range int64(good + 1) {
				update := IndexUpdate{SiteID: site + 1, SessionID: int64(month)*100 + i, Day: at, At: at, Bytes: 1}
				if i == good {
					update.Day = impossible
				}
				coalesceIndexUpdate(pending, started, update)
			}
		}
	}
	for flushes := 0; len(pending) > projects*good; flushes++ {
		if flushes == 20 {
			t.Fatalf("%d rows still wait, want %d", len(pending), projects*good)
		}
		if err := writer.flush(ctx, pending); err != nil {
			t.Fatal(err)
		}
	}
	for key := range pending {
		if key.sessionID < 100 {
			t.Errorf("visit %d of project %d waits although its month has a partition", key.sessionID, key.siteID)
		}
	}
	var stored int
	if err := pool.QueryRow(ctx, `select count(*) from replay_sessions`).Scan(&stored); err != nil || stored != projects*good || dropped != 2*projects {
		t.Errorf("%d rows are stored and %d left out, %v; want %d and %d", stored, dropped, err, projects*good, 2*projects)
	}
}

func TestIndexWriterLeavesOutRowsOfTheProjectWithTheMost(t *testing.T) {
	dropped := 0
	writer := NewIndexWriter(nil, time.Hour, func() { dropped++ })
	now := time.Now()
	pending := map[indexKey]indexRow{}
	add := func(site int32, count int, refused time.Time) {
		for i := range int64(count) {
			key := indexKey{site, i}
			pending[key] = indexRow{key: key, refused: refused.Add(time.Duration(i) * time.Millisecond)}
		}
	}
	add(1, maxRefusedReplays, now.Add(-time.Minute))
	add(2, maxRefusedReplays+3, now.Add(-time.Minute))
	add(3, 101, now.Add(-time.Hour)) // the oldest, but few
	for i := range int64(5) {        // not refused
		pending[indexKey{4, i}] = indexRow{key: indexKey{4, i}}
	}
	all := len(pending)
	(&indexFlush{IndexWriter: writer, pending: pending}).giveUp(now)
	left := map[int32]int{}
	for key := range pending {
		left[key.siteID]++
	}
	if left[1] != 4950 || left[2] != 4949 || left[3] != 101 || left[4] != 5 || dropped != all-len(pending) {
		t.Errorf("the projects keep %v rows and %d are left out; want 4950, 4949, 101 and 5", left, dropped)
	}
	if _, ok := pending[indexKey{1, 0}]; ok {
		t.Error("the oldest row of the first project is still there")
	}
	if _, ok := pending[indexKey{1, maxRefusedReplays - 1}]; !ok {
		t.Error("the newest row of the first project is left out")
	}
}

// Partitions begin at midnight in the time zone of the database. A row near the end of
// a month does not wait with those of the next one.
func TestIndexWriterFollowsTheTimeZoneOfTheDatabase(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	config := pool.Config()
	config.ConnConfig.RuntimeParams["timezone"] = "Pacific/Auckland"
	zoned, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer zoned.Close()
	day := time.Date(2001, 10, 31, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, zoned, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	writer := NewIndexWriter(zoned, time.Hour, func() { t.Error("unexpected drop") })
	pending, started := map[indexKey]indexRow{}, map[indexKey]sessionStart{}
	// Midnight in Auckland is at 11:00 UTC.
	for session, hour := range map[int64]int{1: 10, 2: 12} {
		coalesceIndexUpdate(pending, started, IndexUpdate{SiteID: 1, SessionID: session, Day: day, At: day.Add(time.Duration(hour) * time.Hour), Bytes: 1})
	}
	if err := writer.flush(ctx, pending); err != nil {
		t.Fatal(err)
	}
	var stored int64
	if err := pool.QueryRow(ctx, `select coalesce(sum(session_id),0) from replay_sessions`).Scan(&stored); err != nil || stored != 1 || writer.unplaced != 1 {
		t.Errorf("stored %d and %d wait for a partition, %v; want only visit 1, and 1", stored, writer.unplaced, err)
	}
}

func TestIndexWriterStopsWithARefusedRow(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	dropped := 0
	writer := NewIndexWriter(pool, time.Hour, func() { dropped++ })
	writer.Add(IndexUpdate{SiteID: 1, SessionID: 1, Day: time.Date(5_880_000, 1, 1, 0, 0, 0, 0, time.UTC), At: day, Bytes: 1})
	writer.Add(IndexUpdate{SiteID: 1, SessionID: 2, Day: day, At: day, Bytes: 1})
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if err := writer.Run(stopped); err != nil {
		t.Fatal(err)
	}
	var stored int64
	if err := pool.QueryRow(ctx, `select sum(session_id) from replay_sessions`).Scan(&stored); err != nil || stored != 2 || dropped != 1 {
		t.Errorf("stored %d, left out %d, %v; want only visit 2, and 1", stored, dropped, err)
	}
}

func TestIndexWriterReservesOnlyPlacesThatItHas(t *testing.T) {
	writer := NewIndexWriter(nil, time.Hour, func() { t.Error("unexpected drop") })
	places := 0
	for writer.Reserve() {
		if places++; places%2 == 0 {
			writer.Add(IndexUpdate{SessionID: int64(places)})
			writer.Release()
		}
	}
	if places != cap(writer.ch) {
		t.Errorf("%d places, want %d", places, cap(writer.ch))
	}
	writer = NewIndexWriter(nil, time.Hour, nil)
	writer.waiting.Store(maxWaitingReplays)
	if writer.Reserve() {
		t.Error("a place although too many visits wait")
	}
	writer.waiting.Store(maxWaitingReplays - 1)
	if !writer.Reserve() {
		t.Error("no place although fewer visits wait")
	}
}

func TestIndexWriterAddDropsWhenFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var dropped atomic.Int64
		writer := NewIndexWriter(nil, time.Hour, func() { dropped.Add(1) })
		for i := 0; i < cap(writer.ch); i++ {
			writer.Add(IndexUpdate{SessionID: int64(i)})
		}

		done := make(chan struct{})
		go func() {
			writer.Add(IndexUpdate{SessionID: -1})
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("Add blocked on a full buffer")
		}
		if got := dropped.Load(); got != 1 {
			t.Fatalf("onDrop calls = %d, want 1", got)
		}
	})
}

func TestIndexWriterForgetsTheStartsOfOldVisits(t *testing.T) {
	pending, started := map[indexKey]indexRow{}, map[indexKey]sessionStart{}
	at := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	add := func(session int64, at time.Time) indexKey {
		coalesceIndexUpdate(pending, started, IndexUpdate{SiteID: 1, SessionID: session, Day: at, At: at, Bytes: 1})
		return indexKey{siteID: 1, sessionID: session}
	}
	ended, waits, active := add(1, at), add(2, at), add(3, at)
	delete(pending, ended) // stored
	delete(pending, active)
	later := time.Now().Add(startKept)
	start := started[active]
	start.used = later.Add(-startKept + time.Minute)
	started[active] = start

	forgetStarts(pending, started, later)
	if _, ok := started[ended]; ok || len(started) != 2 {
		t.Fatalf("%d starts stay, that of the visit that ended: %v; want 2 without it", len(started), ok)
	}
	for _, key := range []indexKey{waits, active} {
		add(key.sessionID, at.Add(time.Hour))
		if row := pending[key]; !row.startedAt.Equal(at) {
			t.Errorf("visit %d goes on with the start %v, want %v", key.sessionID, row.startedAt, at)
		}
	}
}

func TestIndexWriterWhenAConnectionFallsSilentAtTheCommit(t *testing.T) {
	testpg.SilentCommit(t, func(t *testing.T, direct, linked *pgxpool.Pool) testpg.Counter {
		day := time.Now().UTC().Truncate(24 * time.Hour)
		if err := db.Migrate(t.Context(), direct); err != nil {
			t.Fatal(err)
		}
		if err := db.EnsurePartitions(t.Context(), direct, day, day.AddDate(0, 0, 1)); err != nil {
			t.Fatal(err)
		}
		writer := NewIndexWriter(linked, 10*time.Millisecond, func() { t.Error("a recording is left out") })
		start, stop := testpg.Running(t, writer.Run)
		return testpg.Counter{
			Add:   func() { writer.Add(IndexUpdate{SiteID: 1, SessionID: 1, Day: day, At: day, Bytes: 1}) },
			Start: start,
			Stop:  func() { stop(dbretry.StopBy(time.Now().Add(30 * time.Second))) },
			Count: `select coalesce(sum(bytes),0)::bigint from replay_sessions`}
	})
}
