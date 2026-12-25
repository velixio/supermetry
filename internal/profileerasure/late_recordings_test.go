package profileerasure

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/deletedvisits"
	"supermetry/internal/replay"
)

// upload stores a part of a recording as a server does: the file, then its entry.
func (f workerFixture) upload(t *testing.T, session int64) (key string) {
	t.Helper()
	return f.uploadAt(t, f.siteID, session, f.now)
}

func (f workerFixture) uploadAt(t *testing.T, site int32, session int64, at time.Time) (key string) {
	t.Helper()
	ctx := context.Background()
	key = replay.SessionKey(site, at, session)
	if _, err := f.blobs.Append(ctx, key, strings.NewReader("late")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
		values ($1,$2,$3::timestamptz,$3::timestamptz,$3::date,4,1,$4)`, site, session, at, key); err != nil {
		t.Fatal(err)
	}
	return key
}

func (f workerFixture) wantRecording(t *testing.T, when, key string, want bool) {
	t.Helper()
	ctx := context.Background()
	reader, err := f.blobs.Open(ctx, key)
	if err == nil {
		_ = reader.Close()
	}
	var listed bool
	if scanErr := f.pool.QueryRow(ctx, `select exists(select 1 from replay_sessions where blob_key=$1)`, key).Scan(&listed); scanErr != nil {
		t.Fatal(scanErr)
	}
	if (err == nil) != want || listed != want {
		t.Errorf("%s: file %v, entry %v; want %v for both", when, err == nil, listed, want)
	}
}

// makeDue has the time of the next deletion of every listed file come.
func (f workerFixture) makeDue(t *testing.T) (files int) {
	t.Helper()
	tag, err := f.pool.Exec(context.Background(), `update profile_erasure_blobs set next_at=now() where deleted_at is null`)
	if err != nil {
		t.Fatal(err)
	}
	return int(tag.RowsAffected())
}

func (f workerFixture) runPass(t *testing.T, worker *Worker, want Status) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set settle_after=now()-interval '1 second' where status='settling'`); err != nil {
		t.Fatal(err)
	}
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if request, err := f.store.Get(ctx, f.request.ID); err != nil || request.Status != want {
		t.Fatalf("status %s, %v; want %s", request.Status, err, want)
	}
}

// The recording goes on after the first pass has deleted its file.
func TestARecordingThatGoesOnBetweenThePasses(t *testing.T) {
	f := newWorkerFixture(t)
	worker := NewWorker(f.pool, f.store, f.blobs, fakeWorkerClock{now: f.now})
	f.runPass(t, worker, StatusSettling)
	f.upload(t, 100)
	f.runPass(t, worker, StatusDone)
	f.wantRecording(t, "after the last pass", f.blobKey, false)
}

func TestRecordingsOfAFinishedRequest(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	storage := &failingBlobStore{BlobStore: f.blobs}
	worker := NewWorker(f.pool, f.store, storage, fakeWorkerClock{now: f.now})
	other := f.upload(t, 200)
	f.runPass(t, worker, StatusSettling)
	f.runPass(t, worker, StatusDone)

	for _, when := range []string{"first upload", "second upload"} {
		f.upload(t, 100)
		if err := worker.deleteLateRecordings(ctx); err != nil {
			t.Fatal(err)
		}
		f.wantRecording(t, when, f.blobKey, false)
	}

	// While the storage refuses, the file stays listed for a later run.
	f.upload(t, 100)
	storage.fail = &url.Error{Op: "Head", URL: "https://s3.example.test/" + f.blobKey, Err: errors.New(f.blobKey)}
	if err := worker.deleteLateRecordings(ctx); err == nil || strings.Contains(err.Error(), f.blobKey) {
		t.Fatalf("error %v, want one without the name of the file", err)
	}
	f.makeDue(t)
	if err := worker.deleteLateRecordings(ctx); err != nil {
		t.Fatal(err)
	}
	f.wantRecording(t, "after the storage is back", f.blobKey, false)
	f.wantRecording(t, "the recording of another visitor", other, true)
}

func TestRecordingsThatAFinishedRequestLeavesAlone(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	worker := NewWorker(f.pool, f.store, f.blobs, fakeWorkerClock{now: f.now})
	f.runPass(t, worker, StatusSettling)
	f.runPass(t, worker, StatusDone)
	var otherSite int32
	if err := f.pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class)
		select org_id,'eraseworker2','Other','UTC',30 from sites where id=$1 returning id`, f.siteID).Scan(&otherSite); err != nil {
		t.Fatal(err)
	}
	sameNumber := f.uploadAt(t, otherSite, 100, f.now)
	otherTime := f.uploadAt(t, f.siteID, 100, f.now.AddDate(0, 0, -3))

	// The visits stay listed for seven days, and so long their recordings are found.
	for _, c := range []struct {
		ended time.Duration
		stays bool
	}{{deletedvisits.Kept - time.Hour, false}, {deletedvisits.Kept + time.Hour, true}} {
		if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set completed_at=now()-$1::bigint*interval '1 second'`, int64(c.ended/time.Second)); err != nil {
			t.Fatal(err)
		}
		f.upload(t, 100)
		if err := worker.deleteLateRecordings(ctx); err != nil {
			t.Fatal(err)
		}
		f.wantRecording(t, c.ended.String()+" after the end", f.blobKey, c.stays)
	}
	f.wantRecording(t, "the same number on another site", sameNumber, true)
	f.wantRecording(t, "the same number at another time", otherTime, true)
}

// Files that can never be deleted must not take the turn of the others.
func TestFilesThatCannotBeDeletedWaitBehindTheOthers(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	storage := lockedBlobStore{BlobStore: f.blobs}
	worker := NewWorker(f.pool, f.store, storage, fakeWorkerClock{now: f.now})
	f.runPass(t, worker, StatusSettling)
	f.runPass(t, worker, StatusDone)
	if _, err := f.pool.Exec(ctx, `insert into profile_erasure_blobs(request_id,blob_key,next_at)
		select $1::bigint,'locked/'||n,now()-interval '1 hour' from generate_series(1,$2::int) n`, f.request.ID, recordingFailures); err != nil {
		t.Fatal(err)
	}
	f.upload(t, 100)
	if err := worker.deleteLateRecordings(ctx); err == nil {
		t.Fatal("no error for the locked files")
	}
	if err := worker.deleteLateRecordings(ctx); err != nil {
		t.Fatal(err)
	}
	f.wantRecording(t, "in the second run", f.blobKey, false)
	if left := f.makeDue(t); left != recordingFailures+1 {
		t.Errorf("%d files are listed, want the locked ones and the one that is looked for again", left)
	}
}

type lockedBlobStore struct{ replay.BlobStore }

func (s lockedBlobStore) Delete(ctx context.Context, key string) (int64, error) {
	if strings.HasPrefix(key, "locked/") {
		return 0, errors.New("the file is locked")
	}
	return s.BlobStore.Delete(ctx, key)
}

// Another server still has a part on its own disk and uploads it later, without a new
// entry in the index.
func TestAFileThatAnotherServerUploadsLater(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	var mu sync.Mutex
	objects := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch key := strings.TrimPrefix(r.URL.Path, "/replays/"); {
		case r.Method == http.MethodPut:
			objects[key] = true
			w.Header().Set("ETag", `"tag"`)
		case r.Method == http.MethodDelete:
			delete(objects, key)
			w.WriteHeader(http.StatusNoContent)
		case !objects[key]:
			w.WriteHeader(http.StatusNotFound)
		default:
			w.Header().Set("ETag", `"tag"`)
			w.Header().Set("Content-Length", "4")
			w.Header().Set("Last-Modified", "Thu, 08 Oct 2026 00:00:00 GMT")
		}
	}))
	defer server.Close()
	open := func() *replay.S3Store {
		t.Helper()
		store, err := replay.NewS3Store(replay.S3Settings{Endpoint: server.URL, Bucket: "replays", Region: "us-east-1", AccessKey: "a", SecretKey: "b"}, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	first, second := open(), open()
	stored := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return objects[f.blobKey]
	}
	uploadSecond := func() {
		t.Helper()
		if _, err := second.Append(ctx, f.blobKey, strings.NewReader("part")); err != nil {
			t.Fatal(err)
		}
		if err := second.CloseIdleSessions(ctx, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if !stored() {
			t.Fatal("the second server uploaded nothing")
		}
	}

	worker := NewWorker(f.pool, f.store, first, fakeWorkerClock{now: f.now})
	f.runPass(t, worker, StatusSettling)
	f.runPass(t, worker, StatusDone)
	// The last look is not before the visits stop being listed: a server can be off for
	// days, and has its part of the recording then.
	var last time.Duration
	for _, pause := range blobPauses {
		last += pause
	}
	if last < deletedvisits.Kept {
		t.Errorf("the last look is after %s, want at least %s", last, deletedvisits.Kept)
	}
	for i := range blobPauses {
		uploadSecond()
		if err := worker.deleteLateRecordings(ctx); err != nil {
			t.Fatal(err)
		}
		if !stored() {
			t.Fatalf("look %d came before its time", i+1)
		}
		if due := f.makeDue(t); due != 1 {
			t.Fatalf("look %d: %d files are listed, want 1", i+1, due)
		}
		if err := worker.deleteLateRecordings(ctx); err != nil {
			t.Fatal(err)
		}
		if stored() {
			t.Errorf("look %d left the file", i+1)
		}
	}
	if left := f.makeDue(t); left != 0 {
		t.Errorf("%d files are listed after the last look, want none", left)
	}
}
