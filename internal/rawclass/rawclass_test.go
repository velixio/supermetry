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
	finder.Forget()
	check(901, db.Ret30, "[30]")
	check(902, db.RetForever, "[0]")
	exec(event + `(901,90,'2026-10-31',1,1,0),(901,0,'2026-10-31',1,1,0)`)
	exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day) values (902,7,1,1,'2026-10-31','2026-10-31','2026-10-31')`)
	check(901, db.Ret30, "[30]") // still remembered
	finder.Forget()
	check(901, db.Ret30, "[30 90 0]") // rows of events alone count
	check(902, db.Ret365, "[7 365]")  // and those of sessions
	check(903, db.Ret30, "[30]")      // a site without data
	Note(903, db.Ret7)
	Note(903, db.Ret7)
	check(903, db.Ret30, "[7 30]")

	// What is known costs no read, also with several classes.
	before := pool.Stat().AcquireCount()
	check(901, db.Ret30, "[30 90 0]")
	check(903, db.Ret30, "[7 30]")
	if reads := pool.Stat().AcquireCount() - before; reads != 0 {
		t.Errorf("%d reads for known classes", reads)
	}

	// Requests at the same time share a lookup.
	finder.Forget()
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
