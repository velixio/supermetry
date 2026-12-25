package profileerasure

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"testing"

	"supermetry/internal/replay"
)

func (f workerFixture) write(t *testing.T, key string) {
	t.Helper()
	if _, err := f.blobs.Append(context.Background(), key, strings.NewReader("late")); err != nil {
		t.Fatal(err)
	}
}

func (f workerFixture) index(t *testing.T, session int64, profileID any) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,profile_id,blob_key)
		values ($1,$2,$3::timestamptz,$3::timestamptz,$3::date,4,1,$4,$5)`, f.siteID, session, f.now, profileID, replay.SessionKey(f.siteID, f.now, session)); err != nil {
		t.Fatal(err)
	}
}

// want checks whether the file is there, listed and never deleted since, and whether the
// index row is there.
func (f workerFixture) want(t *testing.T, key string, file, listed, indexed bool) {
	t.Helper()
	ctx := context.Background()
	reader, err := f.blobs.Open(ctx, key)
	if err == nil {
		_ = reader.Close()
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var isListed, isIndexed bool
	if queryErr := f.pool.QueryRow(ctx, `select exists(select 1 from profile_erasure_blobs where blob_key=$1 and deletions=0 and deleted_at is null),exists(select 1 from replay_sessions where blob_key=$1)`, key).Scan(&isListed, &isIndexed); queryErr != nil {
		t.Fatal(queryErr)
	}
	if (err == nil) != file || isListed != listed || isIndexed != indexed {
		t.Fatalf("%s: file %t, listed %t, indexed %t; want %t, %t, %t", key, err == nil, isListed, isIndexed, file, listed, indexed)
	}
}

// pass runs the worker once when the request is due.
func (f workerFixture) pass(t *testing.T, w *Worker, want Status) Request {
	t.Helper()
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set settle_after=case when status='settling' then now() end where status<>'done'`); err != nil {
		t.Fatal(err)
	}
	if err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := f.store.Get(ctx, f.request.ID)
	if err != nil || got.Status != want {
		t.Fatalf("request = %+v (%s) %v, want %s", got, errorText(got.LastError), err, want)
	}
	return got
}

func (f workerFixture) worker() *Worker {
	return NewWorker(f.pool, f.store, f.blobs, fakeWorkerClock{now: f.now})
}

// leaveFinished makes the request look finished by an older server that left
// these recordings listed as deleted.
func (f workerFixture) leaveFinished(t *testing.T, keys ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `delete from replay_sessions`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set status='done',completed_at=now()`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into profile_erasure_blobs(request_id,blob_key,deleted_at) select $1,key,now() from unnest($2::text[]) key`, f.request.ID, keys); err != nil {
		t.Fatal(err)
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	log, previous := &bytes.Buffer{}, slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return log
}

func wantOneError(t *testing.T, log *bytes.Buffer, cause string) {
	t.Helper()
	if strings.Count(log.String(), "level=ERROR") != 1 || !strings.Contains(log.String(), cause) {
		t.Errorf("log = %q, want one error with %q", log, cause)
	}
}

// clear runs the jobs for finished requests after the time of every listed file has come.
func (f workerFixture) clear(t *testing.T, w *Worker) error {
	t.Helper()
	ctx := context.Background()
	if err := w.HashJob().Run(ctx); err != nil {
		t.Fatal(err)
	}
	f.makeDue(t)
	return w.LateRecordingsJob().Run(ctx)
}

// uploadingBlobStore stores the recording again after a deletion, as an upload
// that is still under way does: the file, then the index row.
type uploadingBlobStore struct {
	replay.BlobStore
	times  int
	upload func()
}

func (s *uploadingBlobStore) Delete(ctx context.Context, key string) (int64, error) {
	freed, err := s.BlobStore.Delete(ctx, key)
	if s.times > 0 {
		s.times--
		s.upload()
	}
	return freed, err
}

func TestRecordingStoredDuringItsDeletion(t *testing.T) {
	for _, tt := range []struct {
		name    string
		times   int
		foreign bool
		left    bool
	}{
		{"once", 1, false, false},
		{"again and again", 100, false, true},
		{"for someone else", 1, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newWorkerFixture(t)
			f.leaveFinished(t, f.blobKey)
			f.index(t, 100, f.profileID)
			owner := f.profileID
			if tt.foreign {
				owner = 4711
			}
			w := f.worker()
			w.blobs = &uploadingBlobStore{BlobStore: f.blobs, times: tt.times, upload: func() {
				f.write(t, f.blobKey)
				f.index(t, 100, owner)
			}}
			if err := f.clear(t, w); (err != nil) != (tt.left && !tt.foreign) {
				t.Fatal(err)
			}
			f.want(t, f.blobKey, tt.left, tt.left, tt.left)
		})
	}
}

// An older server can have finished a request whose recording was written again
// after its deletion. The entry is then the only trace of the file.
func TestRecordingsThatAnOlderServerLeftOnFinishedRequests(t *testing.T) {
	ctx := context.Background()
	t.Run("file still there", func(t *testing.T) {
		f := newWorkerFixture(t)
		f.leaveFinished(t, f.blobKey, replay.SessionKey(f.siteID, f.now, 101))
		if err := f.clear(t, f.worker()); err != nil {
			t.Fatal(err)
		}
		f.want(t, f.blobKey, false, false, false)
		f.want(t, replay.SessionKey(f.siteID, f.now, 101), false, false, false)
	})
	t.Run("never deleted", func(t *testing.T) {
		f := newWorkerFixture(t)
		f.leaveFinished(t, f.blobKey)
		if _, err := f.pool.Exec(ctx, `update profile_erasure_blobs set deleted_at=null`); err != nil {
			t.Fatal(err)
		}
		if err := f.clear(t, f.worker()); err != nil {
			t.Fatal(err)
		}
		f.want(t, f.blobKey, false, false, false)
	})
	t.Run("no storage", func(t *testing.T) {
		f := newWorkerFixture(t)
		f.leaveFinished(t, f.blobKey)
		if err := f.clear(t, NewWorker(f.pool, f.store, nil, nil)); !errors.Is(err, errNoBlobStore) {
			t.Fatal(err)
		}
		f.want(t, f.blobKey, true, true, false)
	})
	t.Run("storage fails for one file", func(t *testing.T) {
		f := newWorkerFixture(t)
		other := replay.SessionKey(f.siteID, f.now, 101)
		f.write(t, other)
		f.leaveFinished(t, f.blobKey, other)
		w := f.worker()
		w.blobs = &failingBlobStore{BlobStore: f.blobs, fail: fmt.Errorf("cannot remove %s", f.blobKey), only: f.blobKey}
		if err := f.clear(t, w); err == nil || strings.Contains(err.Error(), f.blobKey) {
			t.Fatalf("error %v, want one without the name of the recording", err)
		}
		f.want(t, f.blobKey, true, true, false)
		f.want(t, other, false, false, false)
		if err := f.clear(t, w); err != nil {
			t.Fatal(err)
		}
		f.want(t, f.blobKey, false, false, false)
	})
	t.Run("in use by someone else", func(t *testing.T) {
		for name, profile := range map[string]any{"another profile": int64(4711), "no profile": nil} {
			f := newWorkerFixture(t)
			f.leaveFinished(t, f.blobKey)
			f.index(t, 100, profile)
			w := f.worker()
			if err := f.clear(t, w); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			f.want(t, f.blobKey, true, true, true)
			// Its retention ends later.
			if _, err := f.pool.Exec(ctx, `delete from replay_sessions`); err != nil {
				t.Fatal(err)
			}
			if err := f.clear(t, w); err != nil {
				t.Fatal(err)
			}
			f.want(t, f.blobKey, false, false, false)
		}
	})
	t.Run("indexed for the erased profile", func(t *testing.T) {
		f := newWorkerFixture(t)
		f.leaveFinished(t, f.blobKey)
		f.index(t, 100, f.profileID)
		if err := f.clear(t, f.worker()); err != nil {
			t.Fatal(err)
		}
		f.want(t, f.blobKey, false, false, false)
	})
}

// brokenBlobStore counts the calls and refuses them all while broken.
type brokenBlobStore struct {
	replay.BlobStore
	broken bool
	calls  int
}

func (s *brokenBlobStore) Delete(ctx context.Context, key string) (int64, error) {
	s.calls++
	if s.broken {
		return 0, errors.New("storage is away")
	}
	return s.BlobStore.Delete(ctx, key)
}

// With the storage away, a run stops early, and the next goes on with the other files.
func TestFinishedRequestsAreClearedInSteps(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	var keys []string
	for session := range int64(205) {
		keys = append(keys, replay.SessionKey(f.siteID, f.now, 1000+session))
	}
	f.leaveFinished(t, keys...)
	left := func() (n int) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `select count(*) from profile_erasure_blobs where deletions=0`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	w := f.worker()
	blobs := &brokenBlobStore{BlobStore: f.blobs, broken: true}
	w.blobs = blobs
	if err := f.clear(t, w); err == nil || blobs.calls != recordingFailures || left() != len(keys) {
		t.Fatalf("storage away: %v after %d calls, %d files left", err, blobs.calls, left())
	}
	blobs.broken = false
	if err := w.LateRecordingsJob().Run(ctx); err != nil || left() != recordingFailures {
		t.Fatalf("storage back: %v, %d files left, want only those tried before", err, left())
	}
	if err := f.clear(t, w); err != nil || left() != 0 {
		t.Fatalf("last run: %v, %d files left", err, left())
	}
}

// The upload writes the file first and its index row later, and can stop in between.
func TestWorkerDeletesARecordingWrittenAgainWithoutAnIndexRow(t *testing.T) {
	f := newWorkerFixture(t)
	fault := &failingBlobStore{BlobStore: f.blobs}
	w := f.worker()
	w.blobs = fault
	f.pass(t, w, StatusSettling)
	f.write(t, f.blobKey)
	fault.fail = errors.New("storage is away")
	f.pass(t, w, StatusPending)
	f.want(t, f.blobKey, true, false, false)
	f.pass(t, w, StatusSettling)
	f.pass(t, w, StatusDone)
	f.want(t, f.blobKey, false, false, false)
}

// A file that the index names for someone else by now is theirs.
func TestWorkerLeavesARecordingOfSomeoneElse(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	f.pass(t, f.worker(), StatusSettling)
	f.write(t, f.blobKey)
	f.index(t, 100, 4711)
	// The person's sessions do not name this one.
	if _, err := f.pool.Exec(ctx, `delete from profile_erasure_sessions`); err != nil {
		t.Fatal(err)
	}
	f.pass(t, f.worker(), StatusDone)
	f.want(t, f.blobKey, true, false, true)
}

// Two people used the browser in the visit. A later part of the recording names the other
// one. It stays, and a part without a name goes.
func TestLateRecordingsOfAVisitOfTwoPeople(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	f.pass(t, f.worker(), StatusSettling)
	f.pass(t, f.worker(), StatusDone)
	var visits int
	if err := f.pool.QueryRow(ctx, `select count(*) from profile_erasure_sessions where session_id=100`).Scan(&visits); err != nil || visits == 0 {
		t.Fatalf("the deletion knows the visit %d times, %v", visits, err)
	}
	f.write(t, f.blobKey)
	f.index(t, 100, 4711)
	for range 2 {
		if err := f.clear(t, f.worker()); err != nil {
			t.Fatal(err)
		}
		f.want(t, f.blobKey, true, false, true)
	}
	if _, err := f.pool.Exec(ctx, `update replay_sessions set profile_id=null`); err != nil {
		t.Fatal(err)
	}
	if err := f.clear(t, f.worker()); err != nil {
		t.Fatal(err)
	}
	f.want(t, f.blobKey, false, false, false)
}

func TestFinishWaitsForPendingRecordings(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	f.pass(t, f.worker(), StatusSettling)
	f.write(t, f.blobKey)
	if _, err := f.pool.Exec(ctx, `update profile_erasure_blobs set deletions=0,next_at=now()`); err != nil {
		t.Fatal(err)
	}
	asked, err := lastAsked(ctx, f.pool, f.request)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.worker().finish(ctx, f.request, asked); err != nil {
		t.Fatal(err)
	}
	got, err := f.store.Get(ctx, f.request.ID)
	if err != nil || got.Status != StatusSettling || got.SettleAfter == nil {
		t.Fatalf("request = %+v %v, want another pass", got, err)
	}
	f.want(t, f.blobKey, true, true, false)
	f.pass(t, f.worker(), StatusDone)
	f.want(t, f.blobKey, false, false, false)
}

// Deleting a missing file again is no progress: a request that cannot be
// finished still fails for good.
func TestRepeatedDeletesDoNotResetTheAttempts(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `create function refuse() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
		create trigger refuse before update on profile_erasure_requests for each row when (new.status='done') execute function refuse()`); err != nil {
		t.Fatal(err)
	}
	w := f.worker()
	blobs := &brokenBlobStore{BlobStore: f.blobs}
	w.blobs = blobs
	f.pass(t, w, StatusSettling)
	for attempt := 1; attempt < maxAttempts; attempt++ {
		if got := f.pass(t, w, StatusPending); got.Attempts != attempt {
			t.Fatalf("attempts = %d, want %d", got.Attempts, attempt)
		}
		if got := f.pass(t, w, StatusSettling); got.Attempts != attempt {
			t.Fatalf("attempts = %d after the first pass, want %d", got.Attempts, attempt)
		}
	}
	f.pass(t, w, StatusFailed)
	// One in the first pass, and one at the end of each attempt.
	if blobs.calls != maxAttempts+1 {
		t.Errorf("%d calls to the storage, want %d", blobs.calls, maxAttempts+1)
	}
}

// The marks of the people who saved a recording go with it, also when it has several
// entries. The marks of other recordings stay.
func TestTheMarksOfASavedRecordingGoWithIt(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,profile_id,blob_key)
		select $1,100,$2::timestamptz+n*interval '1 minute',$2::timestamptz+n*interval '1 minute',$2::date,4,1,case when n<3 then $3::bigint end,$4 from generate_series(1,3) n`, f.siteID, f.now, f.profileID, f.blobKey); err != nil {
		t.Fatal(err)
	}
	f.index(t, 200, nil)
	if _, err := f.pool.Exec(ctx, `insert into replay_saved(site_id,user_id,session_id) select $1,id,session from users, unnest(array[100,200]) session`, f.siteID); err != nil {
		t.Fatal(err)
	}
	if err := f.worker().RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var entries, saved string
	if err := f.pool.QueryRow(ctx, `select (select string_agg(session_id::text,' ') from replay_sessions), (select string_agg(distinct session_id::text,' ') from replay_saved)`).Scan(&entries, &saved); err != nil {
		t.Fatal(err)
	}
	if entries != "200" || saved != "200" {
		t.Fatalf("entries of %q, saved %q; want only recording 200", entries, saved)
	}
}
