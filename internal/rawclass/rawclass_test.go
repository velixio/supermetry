package rawclass

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

func TestClasses(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	finder := For(pool)
	if For(pool) != finder {
		t.Fatal("the readers of a pool do not share what is known")
	}
	check := func(siteID int32, current db.RetentionClass, want string) {
		t.Helper()
		got, err := finder.Classes(ctx, siteID, current)
		if err != nil || fmt.Sprint(got) != want {
			t.Errorf("site %d with %d: %v, %v; want %s", siteID, current, got, err, want)
		}
	}
	event := `insert into events(site_id,retention_class,ts,visitor_id,session_id,kind) values `
	check(901, db.Ret30, "[30]") // an empty server
	exec(event + `(901,30,'2026-10-31',1,1,0)`)
	finder.ForgetSite(901)
	check(901, db.Ret30, "[30]")
	check(902, db.RetForever, "[0]")
	exec(event + `(901,90,'2026-10-31',1,1,0),(901,0,'2026-10-31',1,1,0)`)
	exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day) values (902,7,1,1,'2026-10-31','2026-10-31','2026-10-31')`)
	check(901, db.Ret30, "[30]") // still remembered
	finder.ForgetSite(901)
	check(901, db.Ret30, "[30 90 0]") // rows of events alone count
	finder.ForgetSite(902)
	check(902, db.Ret365, "[7 365]") // and those of sessions
	check(903, db.Ret30, "[30]")     // a site without data
	Note(903, db.Ret7)
	Note(903, db.Ret7)
	check(903, db.Ret30, "[7 30]")

	// What is known costs no read, also with several classes.
	before := pool.Stat().AcquireCount()
	check(901, db.Ret30, "[30 90 0]")
	check(903, db.Ret30, "[7 30]")
	finder.ForgetSite(99) // leaves the answers for other sites
	if _, _, ok := finder.peek(siteKey(901)); !ok {
		t.Error("another site was forgotten too")
	}
	check(99, db.Ret30, "[30]")
	before = pool.Stat().AcquireCount()
	check(901, db.Ret30, "[30 90 0]")
	if reads := pool.Stat().AcquireCount() - before; reads != 0 {
		t.Errorf("%d reads for known classes", reads)
	}

	// Requests at the same time share a lookup.
	finder.ForgetSite(901)
	before = pool.Stat().AcquireCount()
	var group sync.WaitGroup
	start := make(chan struct{})
	for range 50 {
		group.Go(func() {
			<-start
			check(901, db.Ret30, "[30 90 0]")
		})
	}
	close(start)
	group.Wait()
	if reads := pool.Stat().AcquireCount() - before; reads > 10 {
		t.Errorf("%d reads for 50 requests at the same time", reads)
	}

	// Without its table a class counts as filled, so that no row is missed.
	exec(`alter table events_rf rename to events_other`)
	stored, err := finder.storedClasses(ctx)
	if err != nil || stored&bit(db.RetForever) == 0 {
		t.Errorf("classes %v, %v; want forever among them", stored.classes(), err)
	}
}

// Site 911 keeps 30 days, site 912 fills the class of 90 days. The table events
// has no index on the site, so to find nothing for 911 means to read it all.
func TestASlowLookupGivesAllClasses(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into events(site_id,retention_class,ts,visitor_id,session_id,kind) select 912,90,'2026-10-31',n,n,0 from generate_series(1,200000) n;
		insert into events(site_id,retention_class,ts,visitor_id,session_id,kind) values (911,30,'2026-10-31',1,1,0);
		insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day) values
			(911,30,1,1,'2026-10-31','2026-10-31','2026-10-31'),(913,90,1,1,'2026-10-31','2026-10-31','2026-10-31')`); err != nil {
		t.Fatal(err)
	}
	fresh := func(look, events time.Duration) *Finder {
		return &Finder{pool: pool, places: make(chan struct{}, 2), lookLimit: look, eventsLimit: events, entries: map[string]entry{}, forgotten: map[string]uint64{}}
	}
	check := func(f *Finder, siteID int32, want string) {
		t.Helper()
		got, err := f.Classes(ctx, siteID, db.Ret30)
		if err != nil || fmt.Sprint(got) != want {
			t.Errorf("site %d: %v, %v; want %s", siteID, got, err, want)
		}
	}
	remembered := func(f *Finder, siteID int32, want string) {
		t.Helper()
		before := pool.Stat().AcquireCount()
		check(f, siteID, want)
		if reads := pool.Stat().AcquireCount() - before; reads != 0 {
			t.Errorf("site %d: %d more reads", siteID, reads)
		}
	}
	check(fresh(time.Minute, time.Minute), 911, "[30]")
	slow := fresh(time.Minute, time.Millisecond)
	check(slow, 911, "[30 90]")
	remembered(slow, 911, "[30 90]")

	lock := func(table string) (release func()) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `lock table `+table); err != nil {
			t.Fatal(err)
		}
		return func() { _ = tx.Rollback(ctx) }
	}
	// A visit answers without events. For many sites at once, few connections wait.
	release := lock(db.RawParentName("events", db.Ret90))
	started := time.Now()
	finder := fresh(300*time.Millisecond, 100*time.Millisecond)
	finder.entries[storedKey] = entry{classes: bit(db.Ret30) | bit(db.Ret90), until: started.Add(time.Hour)}
	check(finder, 913, "[30 90]")
	var group sync.WaitGroup
	for site := range int32(20) {
		group.Go(func() { check(finder, 920+site, "[30 90]") })
	}
	most := int32(0)
	done := make(chan struct{})
	go func() { group.Wait(); close(done) }()
	for waiting := true; waiting; {
		select {
		case <-done:
			waiting = false
		case <-time.After(5 * time.Millisecond):
			most = max(most, pool.Stat().AcquiredConns())
		}
	}
	if most > 1+2 {
		t.Errorf("%d connections in use for the lookups", most-1)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("the lookups took %s", took)
	}
	release()

	// The index is out of reach too, and then the list of the stored classes.
	release = lock(db.RawParentName("sessions", db.Ret90))
	finder = fresh(300*time.Millisecond, 100*time.Millisecond)
	finder.entries[storedKey] = entry{classes: bit(db.Ret30) | bit(db.Ret90), until: time.Now().Add(time.Hour)}
	check(finder, 911, "[30 90]")
	remembered(finder, 911, "[30 90]")
	release()
	release = lock("events_r90_20261031, sessions_r90_20261031")
	finder = fresh(200*time.Millisecond, 100*time.Millisecond)
	check(finder, 911, "[7 30 90 365 0]")
	remembered(finder, 911, "[7 30 90 365 0]")
	release()

	// Only a caller that gives up gets an error, and it leaves nothing behind.
	ended, cancel := context.WithCancel(ctx)
	cancel()
	finder = fresh(time.Minute, time.Minute)
	if _, err := finder.Classes(ended, 911, db.Ret30); err == nil {
		t.Error("no error for a caller that is gone")
	}
	check(finder, 911, "[30]")
}

// The writer and the reports use Note and Classes at the same time.
func TestNoteAtTheSameTime(t *testing.T) {
	var group sync.WaitGroup
	for _, class := range db.RetentionClasses() {
		group.Go(func() { Note(904, class) })
	}
	group.Wait()
	if got := notedOf(904).classes(); len(got) != len(db.RetentionClasses()) {
		t.Errorf("noted %v", got)
	}
}

func BenchmarkNote(b *testing.B) {
	for b.Loop() {
		Note(905, db.Ret30)
	}
}
