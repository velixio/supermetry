package appingest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appattach"
	"supermetry/internal/lateerase"
)

func execAll(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// lateBody is a body whose event arrived ten minutes ago.
func lateBody(id string, user []byte) Body {
	b := testBody(7, id)
	b.Row.UserHash, b.ReceivedAt = user, time.Now().Add(-10*time.Minute)
	b.Files = []appattach.File{{Name: "log.txt", ContentType: "text/plain", Data: []byte("hi")}}
	return b
}

func userErasure(t *testing.T, pool *pgxpool.Pool, user []byte, status string) {
	t.Helper()
	execAll(t, pool, `insert into app_erasure_requests(site_id,user_hash,status,requested_by,completed_at) values (7,$1,$2,'user:1',now())`, user, status)
}

func bodyIDs(t *testing.T, pool *pgxpool.Pool) (ids string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select coalesce(string_agg(event_id,' ' order by event_id),'')
		from (select event_id from app_event_bodies union select event_id from app_event_attachments) stored`).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

func writeBodies(t *testing.T, pool *pgxpool.Pool, bodies ...Body) error {
	t.Helper()
	w := NewBodyWriter(pool, BodyWriterConfig{})
	var batch []bodyRow
	for _, b := range bodies {
		if !w.Enqueue(b) {
			t.Fatal("enqueue refused")
		}
		batch = append(batch, *<-w.ch)
	}
	return w.copyRows(context.Background(), batch)
}

func TestLateBodiesOfErasedUsersAreLeftOut(t *testing.T) {
	alice, bob := mac(make([]byte, 32), "alice"), mac(make([]byte, 32), "bob")
	for _, status := range []string{"pending", "failed", "done"} {
		t.Run(status, func(t *testing.T) {
			pool, _, _ := writerFixture(t)
			userErasure(t, pool, alice, status)
			fresh := lateBody("fresh", alice)
			fresh.ReceivedAt = time.Now()
			if err := writeBodies(t, pool, lateBody("alice", alice), lateBody("bob", bob), lateBody("nobody", nil), fresh); err != nil {
				t.Fatal(err)
			}
			if got := bodyIDs(t, pool); got != "bob fresh nobody" {
				t.Fatalf("stored: %s", got)
			}
		})
	}
}

func TestLateBodiesOfAnErasedInstallAreLeftOut(t *testing.T) {
	pool, _, _ := writerFixture(t)
	secret := make([]byte, 32)
	execAll(t, pool, `insert into app_hash_secrets(site_id,secret) values (7,$1)`, secret)
	execAll(t, pool, `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at)
		values (7,1,sha256(convert_to('i:'||encode($1::bytea,'hex'),'UTF8')),'done','user:1',now())`, mac(secret, "device"))
	device, other := lateBody("device", nil), lateBody("other", nil)
	device.InstallID, other.InstallID = "device", "other"
	if err := writeBodies(t, pool, device, other); err != nil {
		t.Fatal(err)
	}
	if got := bodyIDs(t, pool); got != "other" {
		t.Fatalf("stored: %s", got)
	}
}

// The erasure can take the user off an event that arrived after the request, too. Then
// nothing would find a body that is stored later.
func TestALateBodyWithoutTheUserOfItsEventIsLeftOut(t *testing.T) {
	pool, _, w := writerFixture(t)
	alice := mac(make([]byte, 32), "alice")
	var events []Queued
	for _, id := range []string{"cleared", "kept"} {
		q := queued(id, "fp", "1.0.0", testNow.Add(-time.Minute), 1)
		q.ReceivedAt, q.Event.UserHash = time.Now(), alice
		events = append(events, q)
	}
	if err := w.flush(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	execAll(t, pool, `update app_events set user_hash=null where event_id='cleared'`)
	if err := writeBodies(t, pool, lateBody("cleared", alice), lateBody("kept", alice)); err != nil {
		t.Fatal(err)
	}
	if got := bodyIDs(t, pool); got != "kept" {
		t.Fatalf("stored: %s", got)
	}
}

func TestBodiesAreNotStoredWithoutTheComparison(t *testing.T) {
	pool, _, _ := writerFixture(t)
	execAll(t, pool, `alter table app_erasure_requests rename to away`)
	if err := writeBodies(t, pool, lateBody("alice", mac(make([]byte, 32), "alice"))); err == nil || bodyIDs(t, pool) != "" {
		t.Fatalf("err = %v, stored: %s", err, bodyIDs(t, pool))
	}
}

// A body can be on its way, compared before the request, when its late event loses its
// user. The event writer waits for it and deletes it.
func TestALateEventWaitsForItsBody(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	alice := mac(make([]byte, 32), "alice")
	q := queued("late", "fp", "1.0.0", testNow, 1)
	q.ReceivedAt, q.Event.UserHash = time.Now().Add(-10*time.Minute), alice
	if err := w.ensurePartitions(ctx, []Queued{q}); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lateerase.Lock(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into app_event_bodies(site_id,ts,event_id,body,size) values (7,$1,'late','{}',2)`, testNow); err != nil {
		t.Fatal(err)
	}
	userErasure(t, pool, alice, "pending")
	done := make(chan error, 1)
	go func() { done <- w.flush(ctx, []Queued{q}) }()
	select {
	case err := <-done:
		t.Fatalf("the event did not wait: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if countEvents(t, pool) != 1 || bodyIDs(t, pool) != "" {
		t.Fatalf("%d events, bodies: %s", countEvents(t, pool), bodyIDs(t, pool))
	}
}

func TestAnEventThatIsGivenUpAfterAWaitTakesItsDetailsWithIt(t *testing.T) {
	pool, in, w := writerFixture(t)
	if err := writeBodies(t, pool, lateBody("gone", nil), lateBody("other", nil)); err != nil {
		t.Fatal(err)
	}
	q := queued("gone", "fp", "1.0.0", testBody(7, "gone").TS, 1)
	q.ReceivedAt = time.Now().Add(-10 * time.Minute)
	in.places.Add(1)
	w.giveUp([]Queued{q}, "test", nil)
	if got := bodyIDs(t, pool); got != "other" {
		t.Fatalf("stored: %s", got)
	}
}
