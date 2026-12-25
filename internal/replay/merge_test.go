package replay

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// addEntry adds an entry that begins and ends at these hours of day.
func addEntry(t *testing.T, pool *pgxpool.Pool, siteID int32, session int64, day time.Time, from, to float64, trigger string, profileID *int64) {
	t.Helper()
	hours := func(n float64) time.Time { return day.Add(time.Duration(n * float64(time.Hour))) }
	if _, err := pool.Exec(context.Background(), `
insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,trigger,profile_id,blob_key)
values ($1,$2,$3,$4,$5,10,2,nullif($6,''),$7,$8)`,
		siteID, session, hours(from), hours(to), day, trigger, profileID, SessionKey(siteID, day, session)); err != nil {
		t.Fatal(err)
	}
}

// entries lists the entries of a project as "session from-to bytes/pages trigger".
func entries(t *testing.T, pool *pgxpool.Pool, siteID int32) string {
	t.Helper()
	var got string
	if err := pool.QueryRow(context.Background(), `
select coalesce(string_agg(concat(session_id,' ',extract(hour from started_at at time zone 'UTC'),'-',extract(hour from last_seen_at at time zone 'UTC'),' ',bytes,'/',pages,' ',trigger),', '
  order by session_id,started_at),'') from replay_sessions where site_id=$1`, siteID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func saveReplay(t *testing.T, pool *pgxpool.Pool, siteID int32, session int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into users(email,name,password_hash)
select 'saved@example.test','One','hash' where not exists (select from users)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `insert into replay_saved(site_id,user_id,session_id) select $1,id,$2 from users`, siteID, session); err != nil {
		t.Fatal(err)
	}
}

func savedReplays(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var got string
	if err := pool.QueryRow(context.Background(), `select coalesce(string_agg(session_id::text,' ' order by session_id),'') from replay_saved`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRetentionMergesTheEntriesOfARecording(t *testing.T) {
	pool, store, siteID, now := newRetentionFixture(t, 30, 1<<20)
	ctx := context.Background()
	today := now.Truncate(24 * time.Hour)
	day := today.AddDate(0, 0, -1)
	one, two := int64(1), int64(2)
	addEntry(t, pool, siteID, 1, day, 1, 2, "", nil)
	addEntry(t, pool, siteID, 1, day, 3, 6, "error", &one)
	addEntry(t, pool, siteID, 1, day, 4, 5, "", nil)
	addEntry(t, pool, siteID, 2, day, 1, 2, "url", nil) // has one
	addEntry(t, pool, siteID, 3, day, 1, 2, "", nil)    // has two files
	addEntry(t, pool, siteID, 3, today, 3, 4, "", nil)
	addEntry(t, pool, siteID, 4, day, 1, 2, "", &one) // names two people
	addEntry(t, pool, siteID, 4, day, 3, 4, "", &two)
	addEntry(t, pool, siteID, 5, today, 10, 11, "", nil) // goes on
	addEntry(t, pool, siteID, 5, today, 11, 11.75, "", nil)
	for _, session := range []int64{1, 3} {
		saveReplay(t, pool, siteID, session)
	}
	rows, err := loadRetainedReplays(ctx, pool, siteID)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := newMerger(pool, store, now).merge(ctx, siteID, rows)
	if err != nil {
		t.Fatal(err)
	}
	want := "1 1-6 30/6 error, 2 1-2 10/2 url, 3 1-2 10/2 , 3 3-4 10/2 , 4 1-2 10/2 , 4 3-4 10/2 , 5 10-11 10/2 , 5 11-11 10/2 "
	if got := entries(t, pool, siteID); got != want {
		t.Fatalf("entries: %s\nwant:    %s", got, want)
	}
	if got := savedReplays(t, pool); got != "1 3" {
		t.Fatalf("saved: %s, want 1 3", got)
	}
	stored, err := loadRetainedReplays(ctx, pool, siteID)
	if err != nil {
		t.Fatal(err)
	}
	if len(merged) != len(stored) || replayBytes(merged) != replayBytes(stored) {
		t.Fatalf("the run goes on with %d entries and %d bytes, stored are %d and %d", len(merged), replayBytes(merged), len(stored), replayBytes(stored))
	}
	for i := range merged {
		if !merged[i].startedAt.Equal(stored[i].startedAt) || !merged[i].lastSeen.Equal(stored[i].lastSeen) || merged[i].blobKey != stored[i].blobKey {
			t.Fatalf("entry %d is %+v, stored %+v", i, merged[i], stored[i])
		}
	}
}

func TestMergingIsLimitedAndWaitsForAMove(t *testing.T) {
	pool, store, siteID, now := newRetentionFixture(t, 30, 1<<20)
	ctx := context.Background()
	day := now.Truncate(24*time.Hour).AddDate(0, 0, -1)
	limit := mergesPerRun
	mergesPerRun = 2
	t.Cleanup(func() { mergesPerRun = limit })
	for session := range int64(3) {
		addEntry(t, pool, siteID, session+1, day, 1, 2, "", nil)
		addEntry(t, pool, siteID, session+1, day, 3, 4, "", nil)
	}
	count := func() int {
		if err := RunRetention(ctx, pool, store, now); err != nil {
			t.Fatal(err)
		}
		return strings.Count(entries(t, pool, siteID), ",") + 1
	}
	moving := NewMovingStore(pool, &MoveRequest{}, store, nil)
	disk := store
	store = moving
	if got := newMerger(pool, store, now).left; got != 0 {
		t.Fatalf("merges %d recordings during a move", got)
	}
	moving.over.Store(true)
	if got := newMerger(pool, store, now).left; got != 2 {
		t.Fatalf("merges %d recordings after a move, want 2", got)
	}
	store = disk
	if first, second := count(), count(); first != 4 || second != 3 {
		t.Fatalf("%d and %d entries after the runs, want 4 and 3", first, second)
	}
}

// A deletion at the same time wins: merging makes no entry, and no mark stays.
func TestMergingDuringADeletion(t *testing.T) {
	for _, first := range []string{"deletion", "merge"} {
		t.Run(first+" first", func(t *testing.T) {
			pool, store, siteID, now := newRetentionFixture(t, 30, 1<<20)
			ctx := context.Background()
			day := now.Truncate(24*time.Hour).AddDate(0, 0, -1)
			addEntry(t, pool, siteID, 1, day, 1, 2, "", nil)
			addEntry(t, pool, siteID, 1, day, 3, 4, "", nil)
			saveReplay(t, pool, siteID, 1)
			rows, err := loadRetainedReplays(ctx, pool, siteID)
			if err != nil {
				t.Fatal(err)
			}
			merge := func() error {
				_, err := newMerger(pool, store, now).merge(ctx, siteID, rows)
				return err
			}
			erase := func() error { return EraseSessions(ctx, pool, store, siteID, []int64{1}) }
			if first == "merge" {
				if err := merge(); err != nil {
					t.Fatal(err)
				}
				if got := savedReplays(t, pool); got != "1" {
					t.Fatalf("saved after the merge: %q", got)
				}
				if err := erase(); err != nil {
					t.Fatal(err)
				}
			} else {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if err := EraseSessionsTx(ctx, tx, store, siteID, []int64{1}); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- merge() }()
				select {
				case err := <-done:
					t.Fatalf("the merge did not wait: %v", err)
				case <-time.After(300 * time.Millisecond):
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			if got, saved := entries(t, pool, siteID), savedReplays(t, pool); got != "" || saved != "" {
				t.Fatalf("left: entries %q, saved %q", got, saved)
			}
		})
	}
}

// The marks go with the last entry, however the entries are deleted.
func TestSavedMarksGoWithTheLastEntry(t *testing.T) {
	pool, _, siteID, now := newRetentionFixture(t, 30, 1<<20)
	ctx := context.Background()
	day := now.Truncate(24*time.Hour).AddDate(0, 0, -1)
	setup := func() {
		for _, from := range []float64{1, 3, 5} {
			addEntry(t, pool, siteID, 1, day, from, from+1, "", nil)
		}
		saveReplay(t, pool, siteID, 1)
	}
	remove := func(where string) string {
		t.Helper()
		if _, err := pool.Exec(ctx, `delete from replay_sessions where `+where); err != nil {
			t.Fatal(err)
		}
		return savedReplays(t, pool)
	}
	setup()
	if got := remove(`session_id=1`); got != "" {
		t.Fatalf("saved after one deletion of all entries: %q", got)
	}
	setup()
	if got := remove(`started_at<(select max(started_at) from replay_sessions)`); got != "1" {
		t.Fatalf("saved while an entry is left: %q", got)
	}
	if got := remove(`session_id=1`); got != "" {
		t.Fatalf("saved after the last entry: %q", got)
	}

	// Two transactions delete one entry each, and neither sees the other's.
	setup()
	remove(`started_at=(select max(started_at) from replay_sessions)`)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `delete from replay_sessions where started_at=(select min(started_at) from replay_sessions)`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := pool.Exec(ctx, `delete from replay_sessions where started_at=(select max(started_at) from replay_sessions)`)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the second deletion did not wait: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := savedReplays(t, pool); got != "" {
		t.Fatalf("saved after two deletions at once: %q", got)
	}
}

// Recordings that stay as they are take no place of those that can be merged.
func TestOnlyRecordingsThatCanBeMergedCount(t *testing.T) {
	pool, _, siteID, now := newRetentionFixture(t, 30, 1<<20)
	day := now.Truncate(24*time.Hour).AddDate(0, 0, -1)
	rows := func(session int64, last time.Time, people ...int64) []retainedReplay {
		var list []retainedReplay
		for i, from := range []float64{1, 3, 5} {
			row := retainedReplay{sessionID: session, startedAt: day.Add(time.Duration(from) * time.Hour), lastSeen: last, day: day, bytes: 10, blobKey: SessionKey(siteID, day, session)}
			var person *int64
			if i > 0 && len(people) >= i { // the first entry names nobody
				person = &people[i-1]
			}
			row.profileID = person
			addEntry(t, pool, siteID, session, day, from, from+1, "", person)
			list = append(list, row)
		}
		return list
	}
	idle := day.Add(6 * time.Hour)
	all := append(rows(1, idle, 7, 8), rows(2, now)...)
	all = append(all, rows(3, idle, 7, 7)...)
	m := &merger{pool: pool, idleBefore: now.Add(-replayRetentionIdleTimeout), left: 1}
	left, err := m.merge(context.Background(), siteID, all)
	if err != nil || m.left != 0 || len(left) != 7 {
		t.Fatalf("%d entries left, %d more could be merged, %v; want 7 and 0", len(left), m.left, err)
	}
	if got := strings.Count(entries(t, pool, siteID), ",") + 1; got != 7 {
		t.Fatalf("%d entries are stored, want 7", got)
	}
}

// Two entries of one recording are deleted at the same moment, with and without a mark.
func TestTwoDeletionsAtTheSameMoment(t *testing.T) {
	pool, _, siteID, now := newRetentionFixture(t, 30, 1<<20)
	day := now.Truncate(24*time.Hour).AddDate(0, 0, -1)
	for round := range 20 {
		addEntry(t, pool, siteID, 1, day, 1, 2, "", nil)
		addEntry(t, pool, siteID, 1, day, 3, 4, "", nil)
		if round%2 == 0 {
			saveReplay(t, pool, siteID, 1)
		}
		// Both have their entry before either of them looks for the other one.
		first, second := deleteLater(t, pool, day.Add(time.Hour)), deleteLater(t, pool, day.Add(3*time.Hour))
		done := make(chan error, 2)
		go func() { done <- first() }()
		go func() { done <- second() }()
		for range 2 {
			if err := <-done; err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if got, saved := entries(t, pool, siteID), savedReplays(t, pool); got != "" || saved != "" {
			t.Fatalf("round %d: entries %q, saved %q", round, got, saved)
		}
	}
}

// deleteLater locks the entry that begins at start. What it returns deletes it.
func deleteLater(t *testing.T, pool *pgxpool.Pool, start time.Time) func() error {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	if _, err := tx.Exec(ctx, `select from replay_sessions where started_at=$1 for update`, start); err != nil {
		t.Fatal(err)
	}
	return func() error {
		if _, err := tx.Exec(ctx, `delete from replay_sessions where started_at=$1`, start); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
}

// The deletion of recordings that nobody saved does not look at the other entries.
func TestDeletingRecordingsWithoutMarksLooksForNoEntries(t *testing.T) {
	pool, _, siteID, now := newRetentionFixture(t, 30, 1<<20)
	ctx := context.Background()
	day := now.Truncate(24 * time.Hour)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const recordings = 2000
	if _, err := tx.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
select $1,n,$2::timestamptz+n*interval '1 s',$2::timestamptz+interval '1 hour',$2::date,1,1,n::text from generate_series(1,$3::int) n`, siteID, day, recordings); err != nil {
		t.Fatal(err)
	}
	scans := func() (n int64) {
		t.Helper()
		// the numbers of this transaction, for the table with its indexes and partitions
		if err := tx.QueryRow(ctx, `select coalesce(sum(pg_stat_get_xact_numscans(c)),0) from (
  select relid as c from pg_partition_tree('replay_sessions')
  union all select indexrelid from pg_index where indrelid in (select relid from pg_partition_tree('replay_sessions'))) x`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := scans()
	if _, err := tx.Exec(ctx, `delete from replay_sessions where site_id=$1 and day=$2`, siteID, day); err != nil {
		t.Fatal(err)
	}
	if got := scans() - before; got > 50 {
		t.Fatalf("%d scans of the entries for %d deleted recordings", got, recordings)
	}
}
