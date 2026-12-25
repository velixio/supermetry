package profileerasure

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/appproduct"
	"supermetry/internal/replay"
)

// While the storage is away, everything else goes, and the files are still found
// afterwards: by another worker, without the profile, and with those that came meanwhile.
func TestOnlyTheFilesWaitForTheStorage(t *testing.T) {
	f := newLinkedFixture(t)
	ctx := context.Background()
	f.send(t, f.now, report(t, "a", "customer-1"), report(t, "b", "customer-2"))
	f.workerFixture.request = f.request(t, f.siteID, f.profileID, "customer-1")
	away := func() *Worker {
		return NewWorker(f.pool, f.store, &brokenBlobStore{BlobStore: f.blobs, broken: true}, fakeWorkerClock{now: f.now})
	}
	check := func(when string) {
		t.Helper()
		assertErasedCounts(t, f.pool, f.siteID, f.profileID, 0, 0, 0, 0, 0, 0)
		if left := f.named(t, "customer-1") + f.named(t, "customer-2"); left != "b" {
			t.Errorf("%s: reports with a hash = %q, want only that of the other person", when, left)
		}
	}
	f.pass(t, away(), StatusPending)
	check("after the first attempt")
	f.want(t, f.blobKey, true, true, false)

	// A server uploads another recording of the visit, and a report of the person arrives.
	yesterday := f.now.AddDate(0, 0, -1)
	late := replay.SessionKey(f.siteID, yesterday, 100)
	f.write(t, late)
	if _, err := f.pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
		values ($1,100,$2::timestamptz,$2::timestamptz,$2::date,4,1,$3)`, f.siteID, yesterday, late); err != nil {
		t.Fatal(err)
	}
	f.send(t, f.now, report(t, "c", "customer-1"))
	f.pass(t, away(), StatusPending)
	check("after the second attempt")
	f.want(t, late, true, true, false)

	f.pass(t, f.worker(), StatusSettling)
	f.want(t, f.blobKey, false, false, false)
	f.want(t, late, false, false, false)

	// The last look at the files needs the storage, too.
	f.write(t, f.blobKey)
	f.pass(t, away(), StatusPending)
	f.want(t, f.blobKey, true, false, false)
	f.pass(t, f.worker(), StatusSettling)
	f.pass(t, f.worker(), StatusDone)
	f.want(t, f.blobKey, false, false, false)
	check("at the end")
}

// The reports of an install are found through its profile row, so they go before it.
func TestTheReportsOfAnInstallDoNotWaitForTheStorage(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	f.nativeRow(t, 7, "mine", "install-1")
	f.nativeRow(t, 7, "other", "install-2")
	f.withContent(t)
	var request Request
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		var err error
		request, _, err = EraseAppInstall(ctx, tx, New(f.pool), 7, "install-1", appTestSecret, RequestedByUser(5))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into profile_erasure_blobs(request_id,blob_key) values ($1,'replay/7/2026-11-17/1.gz')`, request.ID); err != nil {
		t.Fatal(err)
	}
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := NewWorker(f.pool, nil, &brokenBlobStore{BlobStore: blobs, broken: true}, nil).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := New(f.pool).Get(ctx, request.ID)
	if err != nil || got.Status != StatusPending || got.LastError == nil {
		t.Fatalf("request = %+v %v, want one that waits", got, err)
	}
	if mine, other, content := f.carrying(t, 7, "install-1"), f.carrying(t, 7, "install-2"), f.contentOf(t, 7); mine != "" || other != "native-other:install" || content != "native-other" {
		t.Errorf("rows of the install %q, of the other %q, content of %q", mine, other, content)
	}
	var profiles int
	if err := f.pool.QueryRow(ctx, `select count(*) from profiles where site_id=7 and external_id=$1`, appproduct.ProfileExternalID(appTestSecret, "install-1")).Scan(&profiles); err != nil || profiles != 0 {
		t.Errorf("%d profiles, %v; want none", profiles, err)
	}
}

// refusingBlobStore cannot delete some files.
type refusingBlobStore struct {
	replay.BlobStore
	refused func(key string) bool
	err     error
}

func (s refusingBlobStore) Delete(ctx context.Context, key string) (int64, error) {
	if s.refused(key) {
		return 0, s.err
	}
	return s.BlobStore.Delete(ctx, key)
}

// Files that cannot be deleted do not keep the others, even if there are more of them than
// one attempt tries. The request waits for them.
func TestAFileThatCannotBeDeletedLetsTheOthersGo(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	const refused = recordingFailures + 1
	var keys []string
	for session := range int64(refused + 2) {
		keys = append(keys, replay.SessionKey(f.siteID, f.now, 200+session))
		f.write(t, keys[session])
	}
	if _, err := f.pool.Exec(ctx, `insert into profile_erasure_blobs(request_id,blob_key) select $1,unnest($2::text[])`, f.request.ID, keys); err != nil {
		t.Fatal(err)
	}
	store := refusingBlobStore{BlobStore: f.blobs, err: errors.New("denied"), refused: func(key string) bool {
		for _, one := range keys[:refused] {
			if key == one {
				return true
			}
		}
		return false
	}}
	worker := NewWorker(f.pool, f.store, store, fakeWorkerClock{now: f.now})
	f.pass(t, worker, StatusPending)
	f.pass(t, worker, StatusPending)
	for _, key := range append([]string{f.blobKey}, keys[refused:]...) {
		f.want(t, key, false, false, false)
	}
	for range 2 {
		f.pass(t, worker, StatusPending)
	}
	for _, key := range keys[:refused] {
		f.want(t, key, true, true, false)
	}
	f.pass(t, f.worker(), StatusSettling)

	// In the last look, too, the others go.
	store.refused = func(key string) bool { return key == keys[0] }
	worker = NewWorker(f.pool, f.store, store, fakeWorkerClock{now: f.now})
	f.write(t, keys[0])
	f.write(t, keys[refused])
	f.pass(t, worker, StatusPending)
	f.want(t, keys[0], true, false, false)
	f.want(t, keys[refused], false, false, false)
	f.pass(t, f.worker(), StatusSettling)
	f.pass(t, f.worker(), StatusDone)
	f.want(t, keys[0], false, false, false)
}

// refuseAppEvents has the database refuse every change of an error event.
func (f workerFixture) refuseAppEvents(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
		create function refuse_app_events() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
		create trigger refuse_app_events before update on app_events for each row execute function refuse_app_events()`); err != nil {
		t.Fatal(err)
	}
}

// A step of the linked app that keeps failing ends the request, but not before the visits,
// the profile and the recordings are gone.
func TestTheFilesDoNotWaitForTheLinkedApp(t *testing.T) {
	f := newLinkedFixture(t)
	f.send(t, f.now, report(t, "a", "customer-1"))
	f.workerFixture.request = f.request(t, f.siteID, f.profileID, "customer-1")
	f.refuseAppEvents(t)
	var got Request
	for attempt := 1; attempt < maxAttempts; attempt++ {
		if got = f.pass(t, f.worker(), StatusPending); got.Attempts != attempt {
			t.Fatalf("%d attempts counted, want %d", got.Attempts, attempt)
		}
		assertErasedCounts(t, f.pool, f.siteID, f.profileID, 0, 0, 0, 0, 0, 0)
		f.want(t, f.blobKey, false, false, false)
	}
	f.pass(t, f.worker(), StatusFailed)
}

// The rows of the visits are found through the profile, so it stays as long as they do. The
// files that are already listed go nevertheless.
func TestTheProfileStaysWhileItsRowsDo(t *testing.T) {
	f := newWorkerFixture(t)
	if _, err := f.pool.Exec(context.Background(), `
		create function refuse_events() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
		create trigger refuse_events before delete on events for each row execute function refuse_events()`); err != nil {
		t.Fatal(err)
	}
	f.pass(t, f.worker(), StatusPending)
	var profiles int
	if err := f.pool.QueryRow(context.Background(), `select count(*) from profiles where id=$1`, f.profileID).Scan(&profiles); err != nil || profiles != 1 {
		t.Errorf("%d profiles, %v; want the one", profiles, err)
	}
	f.want(t, f.blobKey, false, false, false)
}

// With an error of the database in the same attempt, the request does not wait, but fails
// in the end. The way out for the old storage is in its text all the same.
func TestTwoErrorsInOneAttemptAreAFailure(t *testing.T) {
	f := newLinkedFixture(t)
	ctx := context.Background()
	f.send(t, f.now, report(t, "a", "customer-1"))
	f.workerFixture.request = f.request(t, f.siteID, f.profileID, "customer-1")
	f.refuseAppEvents(t)
	if _, err := f.pool.Exec(ctx, `update instance_settings set settings=jsonb_set(settings, '{replay_migration}', '{"id":"marker","started":true}')`); err != nil {
		t.Fatal(err)
	}
	gone, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(f.pool, f.store, replay.NewMovingStore(f.pool, &replay.MoveRequest{}, f.blobs, func() (replay.BlobStore, error) { return gone, nil }), fakeWorkerClock{now: f.now})
	var got Request
	for range maxAttempts - 1 {
		got = f.pass(t, worker, StatusPending)
	}
	if got = f.pass(t, worker, StatusFailed); got.Attempts != maxAttempts || !strings.Contains(errorText(got.LastError), replay.OldStorageFailure) {
		t.Errorf("request = %+v (%s), want the text of the old storage", got, errorText(got.LastError))
	}
	if _, err := f.blobs.Open(ctx, f.blobKey); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the recording in the new storage: %v", err)
	}
}

// Only errors in a row end a request: an attempt that gets as far as the storage takes the
// errors before it back.
func TestSingleErrorsBetweenWaitsDoNotAddUp(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	mark := func(waits bool, want Status) {
		t.Helper()
		var err error
		if waits {
			err = f.store.MarkWaiting(ctx, f.request.ID, "away")
		} else {
			err = f.store.MarkFailure(ctx, f.request.ID, errors.New("another error"))
		}
		if err != nil {
			t.Fatal(err)
		}
		if got, err := f.store.Get(ctx, f.request.ID); err != nil || got.Status != want {
			t.Fatalf("request = %+v %v, want %s", got, err, want)
		}
	}
	for range waitingAttempts {
		mark(true, StatusPending)
	}
	for range 2 * maxAttempts {
		mark(false, StatusPending)
		mark(true, StatusPending)
	}
	for range maxAttempts - waitingAttempts - 1 {
		mark(false, StatusPending)
	}
	mark(false, StatusFailed)
}

func TestARequestThatIsAskedForAgainDoesNotWait(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	for range waitingAttempts {
		if err := f.store.MarkWaiting(ctx, f.request.ID, "away"); err != nil {
			t.Fatal(err)
		}
	}
	if waiting, err := f.store.Get(ctx, f.request.ID); err != nil || waiting.SettleAfter == nil || time.Until(*waiting.SettleAfter) < 30*time.Minute {
		t.Fatalf("request = %+v %v, want one that waits", waiting, err)
	}
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		again, err := f.store.CreateOrGetTx(ctx, tx, f.siteID, f.profileID, "customer-1", f.request.RequestedBy)
		if err == nil && (again.ID != f.request.ID || again.Status != StatusPending || again.SettleAfter != nil) {
			t.Errorf("request = %+v, want the same one without a wait", again)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
