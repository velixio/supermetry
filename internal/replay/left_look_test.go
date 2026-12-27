package replay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/config"
)

// recordings are noted as the server does it.
func recordingNotes(f *leftFixture) NotedDeletions {
	return NotedDeletions{
		Unneeded: func(ctx context.Context, names []string) ([]string, error) { return UnneededFiles(ctx, f.pool, names) },
		InUse:    func(context.Context, string) error { return nil },
	}
}

// What the retention deletes goes in the storages of the list too, also in one that is away then.
func TestTheRetentionReachesTheStoragesThatAreLeft(t *testing.T) {
	ctx := context.Background()
	pool, blobs, siteID, now := newRetentionFixture(t, 30, 25)
	f := leftFixtureOf(t, pool, blobs.(*DiskStore))
	expired := addReplaySession(t, pool, blobs, siteID, 1, now.AddDate(0, 0, -31), 10, nil)
	overQuota := addReplaySession(t, pool, blobs, siteID, 2, now.AddDate(0, 0, -3), 10, nil)
	kept := []string{
		addReplaySession(t, pool, blobs, siteID, 3, now.AddDate(0, 0, -2), 10, nil),
		addReplaySession(t, pool, blobs, siteID, 4, now.AddDate(0, 0, -1), 10, nil),
	}
	nobody := int64(77)
	ofErased := addReplaySession(t, pool, blobs, siteID, 5, now.Add(-time.Hour), 1, &nobody)
	files := append([]string{expired, overQuota, ofErased}, kept...)
	good, away := f.addDisk(t, "good", files...), f.addDisk(t, "gone", files...)
	if err := os.Rename(away.dir, away.dir+"-away"); err != nil {
		t.Fatal(err)
	}
	if err := RunRetention(ctx, pool, blobs, now); err != nil {
		t.Fatal(err)
	}
	assertReplaySessions(t, pool, siteID, []int64{3, 4})
	store := Erasing(blobs, f.left)
	if err := DeleteRecorded(ctx, pool, store, recordingNotes(f)); !OnlyOld(err) {
		t.Fatalf("error = %v, want one of the storage that is away", err)
	}
	if err := os.Rename(away.dir+"-away", away.dir); err != nil {
		t.Fatal(err)
	}
	f.left.storeOf(f.list[1]).pause(nil, 0)
	if err := DeleteRecorded(ctx, pool, store, recordingNotes(f)); err != nil {
		t.Fatal(err)
	}
	for _, disk := range []*DiskStore{good, away} {
		for _, key := range files[:3] {
			assertBlobMissing(t, ctx, disk, key)
		}
		for _, key := range kept {
			assertBlob(t, ctx, disk, key, "text")
		}
	}
	if got := notes(t, pool); got != "" {
		t.Errorf("notes %q", got)
	}
}

// The quota can end recordings of today. Those that begin later on the same day must not hide
// them, and must stay.
func TestANoteAboutTodayIsAboutItsRecordings(t *testing.T) {
	ctx := context.Background()
	pool, blobs, siteID, _ := newRetentionFixture(t, 30, 15)
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, from := range []time.Time{month.AddDate(0, -1, 0), month} {
		if name := from.Format("200601"); name != "202609" && name != "202610" {
			mustExec(t, pool, fmt.Sprintf(`create table replay_sessions_%s partition of replay_sessions for values from ('%s') to ('%s')`,
				name, from.Format(time.DateOnly), from.AddDate(0, 1, 0).Format(time.DateOnly)))
		}
	}
	f := leftFixtureOf(t, pool, blobs.(*DiskStore))
	day := now.Add(-36 * time.Hour)
	gone := addReplaySession(t, pool, blobs, siteID, 1, day, 10, nil)
	addReplaySession(t, pool, blobs, siteID, 2, now.Add(-time.Hour), 10, nil)
	left := f.addDisk(t, "left", gone)
	if err := RunRetention(ctx, pool, blobs, now); err != nil {
		t.Fatal(err)
	}
	assertReplaySessions(t, pool, siteID, []int64{2})
	later := addReplaySession(t, pool, blobs, siteID, 3, day, 10, nil)
	putBlobs(t, left, "text", later)
	if err := DeleteRecorded(ctx, pool, Erasing(blobs, f.left), recordingNotes(f)); err != nil {
		t.Fatal(err)
	}
	assertBlobMissing(t, ctx, left, gone)
	assertBlob(t, ctx, left, later, "text")
}

func TestTheFilesOfAStorageThatIsLeftAreCounted(t *testing.T) {
	ctx := context.Background()
	pool, blobs, siteID, now := newRetentionFixture(t, 30, 1<<20)
	f := leftFixtureOf(t, pool, blobs.(*DiskStore))
	store := Erasing(blobs, f.left)
	known := addReplaySession(t, pool, blobs, siteID, 1, now.AddDate(0, 0, -1), 10, nil)
	left := f.addDisk(t, "left", known)
	const others = 99
	unknown := []string{
		addOrphan(t, left, siteID, 2, now.AddDate(0, 0, -50), now.AddDate(0, 0, -50)),
		"bundles/1/gone/file", "chunks/gone", CSSKey(others, cssHash([]byte("c"))),
	}
	putBlobs(t, left, "text", unknown[1:]...)
	old, young := []byte("a"), []byte("b")
	putCSSBlob(t, left, siteID, old, now.AddDate(0, 0, -31))
	putCSSBlob(t, left, siteID, young, now.AddDate(0, 0, -3))
	for _, key := range append(unknown[1:], known) {
		setFileTime(t, left, key, now.AddDate(0, 0, -31))
	}
	addOrphan(t, left, siteID, 3, now, now) // its entry can still come
	look := func(files, unknown int64, wantEmpty bool) {
		t.Helper()
		aDayLater(t, pool)
		empty, err := LookAtLeft(ctx, store, config.ReplayEnv{}, now)
		if err != nil || len(empty) != 0 != wantEmpty {
			t.Fatalf("empty %v, %v", empty, err)
		}
		status, err := f.left.Status(ctx)
		if err != nil || *status[0].Files != files || *status[0].UnknownFiles != unknown || status[0].CountedAt == nil {
			t.Fatalf("%+v, %v; want %d files, %d unknown", status, err, files, unknown)
		}
	}
	look(8, 4, false)
	assertBlob(t, ctx, left, unknown[1], "text")
	assertBlobPresent(t, left, CSSKey(siteID, cssHash(old))) // recordings are there
	// Without a recording the old style sheet goes.
	if _, err := left.DeletePrefix(ctx, fmt.Sprintf("replay/%d/2", siteID)); err != nil {
		t.Fatal(err)
	}
	for _, info := range must(left.List(ctx, "replay/")) {
		if recording, ok := recordingFileOf(info); ok {
			f.delete(t, recording.Key)
		}
	}
	look(4, 3, false)
	assertRetainedBlobMissing(t, left, CSSKey(siteID, cssHash(old)))
	assertBlobPresent(t, left, CSSKey(siteID, cssHash(young)))
	assertBlobPresent(t, left, unknown[3])

	f.delete(t, "replay/", "bundles/", "chunks/")
	look(0, 0, false)
	// Not twice on one day.
	counted := func() (at time.Time) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select counted_at from old_storage_looks`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	before := counted()
	if empty, err := LookAtLeft(ctx, store, config.ReplayEnv{}, now); err != nil || len(empty) != 0 {
		t.Fatalf("empty %v, %v on the same day", empty, err)
	}
	if !counted().Equal(before) {
		t.Error("counted twice on the same day")
	}
	look(0, 0, true)
	// One that is away, or not confirmed, is not empty.
	aDayLater(t, pool)
	if err := os.Rename(left.dir, left.dir+"-away"); err != nil {
		t.Fatal(err)
	}
	if empty, err := LookAtLeft(ctx, store, config.ReplayEnv{}, now); err != nil || len(empty) != 0 {
		t.Fatalf("empty %v, %v while it is away", empty, err)
	}
}

// aDayLater moves the times of the looks back.
func aDayLater(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	mustExec(t, pool, `update old_storage_looks set tried_at=tried_at-interval '1 day', counted_at=counted_at-interval '1 day', empty_at=empty_at-interval '1 day'`)
}

// delete deletes as the server does it.
func (f *leftFixture) delete(t *testing.T, names ...string) {
	t.Helper()
	storages, err := LeftOnly(t.Context(), Erasing(f.now, f.left))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		remove := storages.Delete
		if strings.HasSuffix(name, "/") {
			remove = storages.DeletePrefix
		}
		if _, err := remove(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

// countedTwice tells whether two counts with a day in between take the storage for empty.
// between is what happens to it before the second one.
func (f *leftFixture) countedTwice(t *testing.T, between func()) bool {
	t.Helper()
	look := func() int {
		empty, _ := LookAtLeft(context.Background(), Erasing(f.now, f.left), config.ReplayEnv{}, time.Now())
		aDayLater(t, f.pool)
		f.left.storeOf(f.list[0]).pause(nil, 0)
		return len(empty)
	}
	lines := logLines(t)
	defer func() {
		if got := lines("unknown error"); len(got) != 0 {
			t.Errorf("the log does not say what is wrong: %q", got)
		}
	}()
	if look() != 0 {
		t.Error("empty after one count")
	}
	if between != nil {
		between()
	}
	return look() == 1
}

func TestAFolderIsEmptyOnlyWithOurMarks(t *testing.T) {
	remove := func(key string) func(*testing.T, *DiskStore) {
		return func(t *testing.T, disk *DiskStore) {
			if err := os.Remove(filepath.Join(disk.dir, key)); err != nil {
				t.Fatal(err)
			}
		}
	}
	add := func(key string) func(*testing.T, *DiskStore) {
		return func(t *testing.T, disk *DiskStore) { putBlobs(t, disk, "text", key) }
	}
	for name, test := range map[string]struct {
		change func(*testing.T, *DiskStore)
		empty  bool
	}{
		"only the marks": {func(*testing.T, *DiskStore) {}, true},
		"empty folders": {func(t *testing.T, disk *DiskStore) {
			if err := os.MkdirAll(filepath.Join(disk.dir, "replay", "1"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, true},
		"the marker of an ended move": {add(markerKey("older")), true},
		"a disk that is not mounted": {func(t *testing.T, disk *DiskStore) {
			if err := os.Rename(disk.dir, disk.dir+"-away"); err != nil {
				t.Fatal(err)
			}
		}, false},
		"an empty folder at the mount point": {func(t *testing.T, disk *DiskStore) {
			if err := os.Rename(disk.dir, disk.dir+"-away"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(disk.dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}, false},
		"without the marker": {remove(markerKey("left")), false},
		"without the ID":     {remove(installationKey), false},
		"the ID of another installation": {func(t *testing.T, disk *DiskStore) {
			remove(installationKey)(t, disk)
			putBlobs(t, disk, "id-of-another\n", installationKey)
		}, false},
		"a recording":               {add(leftFile), false},
		"a file that nobody knows":  {add("other/file"), false},
		"a file beside the folders": {add("file"), false},
		"a link": {func(t *testing.T, disk *DiskStore) {
			if err := os.Symlink(t.TempDir(), filepath.Join(disk.dir, "replay")); err != nil {
				t.Fatal(err)
			}
		}, false},
		"a folder of others that cannot be read": {func(t *testing.T, disk *DiskStore) {
			putBlobs(t, disk, "text", "other/file")
			folder := filepath.Join(disk.dir, "other")
			if err := os.Chmod(folder, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
		}, false},
		"a folder that cannot be read": {func(t *testing.T, disk *DiskStore) {
			putBlobs(t, disk, "text", leftFile) // root can read it, and then finds this
			folder := filepath.Join(disk.dir, "replay")
			if err := os.Chmod(folder, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
		}, false},
	} {
		// All the time, or only at one of the counts.
		for _, when := range []string{"both", "second"} {
			t.Run(name+", "+when, func(t *testing.T) {
				f := newLeftFixture(t)
				disk := f.addDisk(t, "left")
				between := func() { test.change(t, disk) }
				if when == "both" {
					between()
					between = nil
				}
				if got := f.countedTwice(t, between); got != test.empty {
					t.Errorf("empty: %v, want %v", got, test.empty)
				}
			})
		}
	}
}

// A storage that was away between two counts that found it empty can have got files.
func TestTheProofThatAStorageIsEmptyStartsAnew(t *testing.T) {
	f := newLeftFixture(t)
	disk := f.addDisk(t, "left")
	if f.countedTwice(t, func() {
		if err := os.Rename(disk.dir, disk.dir+"-away"); err != nil {
			t.Fatal(err)
		}
	}) {
		t.Fatal("empty while it is away")
	}
	if err := os.Rename(disk.dir+"-away", disk.dir); err != nil {
		t.Fatal(err)
	}
	if !f.countedTwice(t, nil) { // which wants none after its first count
		t.Error("not empty after two more counts")
	}
}

func TestABucketIsEmptyOnlyAfterACompleteListing(t *testing.T) {
	const top = `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult>`
	list := func(status int, body string) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("list-type") != "2" {
				return false
			}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
			return true
		}
	}
	object := func(key string) string {
		return "<Contents><Key>" + key + "</Key><Size>1</Size><LastModified>2026-10-08T00:00:00Z</LastModified></Contents>"
	}
	const both = "installation/"
	marker, id := object(both+markerKey("left")), object(both+installationKey)
	for name, test := range map[string]struct {
		answer func(http.ResponseWriter, *http.Request) bool // to a listing
		file   string                                        // an object that is there
		page   int
		empty  bool
	}{
		"only the marks":                    {empty: true},
		"only the marks, on two pages":      {page: 1, empty: true},
		"a file on a later page":            {page: 1, file: both + "zzz"},
		"a recording":                       {file: both + leftFile},
		"a file that nobody knows":          {file: both + "other"},
		"a file beside the prefix":          {file: "installation-2/file", empty: true},
		"refused":                           {answer: list(403, `<Error><Code>AccessDenied</Code></Error>`)},
		"no bucket":                         {answer: list(404, `<Error><Code>NoSuchBucket</Code></Error>`)},
		"another 404":                       {answer: list(404, `<Error><Code>NoSuchKey</Code></Error>`)},
		"cut off in the text":               {answer: list(200, top+marker+id+"<Contents><Key>")},
		"cut off without a next page":       {answer: list(200, top+"<IsTruncated>true</IsTruncated>"+marker+id+"</ListBucketResult>")},
		"nothing, although files are there": {answer: list(200, top+"</ListBucketResult>")},
		"of another prefix":                 {answer: list(200, top+object("other/"+markerKey("left"))+object("other/"+installationKey)+"</ListBucketResult>")},
		"without the ID":                    {answer: list(200, top+marker+"</ListBucketResult>")},
		"without the marker":                {answer: list(200, top+id+"</ListBucketResult>")},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLeftFixture(t)
			fake := newFakeS3(t)
			storage := StoredStorage{Backend: "s3", S3: S3Settings{Endpoint: fake.URL(), Bucket: "replays", Region: "r", AccessKey: "a", SecretKey: "s", Prefix: "installation"}}
			f.add(t, "left", storage)
			fake.mu.Lock()
			fake.objects[both+markerKey("left")], fake.objects[both+installationKey] = []byte("text"), []byte("own-id\n")
			if test.file != "" {
				fake.objects[test.file] = []byte("text")
			}
			fake.mu.Unlock()
			fake.setPageSize(test.page)
			fake.intercept(test.answer)
			if got := f.countedTwice(t, nil); got != test.empty {
				t.Errorf("empty: %v, want %v", got, test.empty)
			}
		})
	}
}

// The two counts have to follow each other: after a file, or a listing that failed, one more is not
// enough.
func TestTwoCountsInARowProveThatABucketIsEmpty(t *testing.T) {
	for _, between := range []string{"a file", "a refused listing"} {
		t.Run(between, func(t *testing.T) {
			f := newLeftFixture(t)
			fake := newFakeS3(t)
			f.add(t, "left", StoredStorage{Backend: "s3", S3: S3Settings{Endpoint: fake.URL(), Bucket: "replays", Region: "r", AccessKey: "a", SecretKey: "s"}})
			set := func(key, text string) {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				if fake.objects[key] = []byte(text); text == "" {
					delete(fake.objects, key)
				}
			}
			set(markerKey("left"), "text")
			set(installationKey, "own-id\n")
			if f.countedTwice(t, func() {
				if between == "a file" {
					set(leftFile, "text")
					return
				}
				fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
					refused := r.URL.Query().Get("list-type") == "2"
					if refused {
						w.WriteHeader(http.StatusForbidden)
					}
					return refused
				})
			}) {
				t.Fatal("empty at the second count")
			}
			fake.intercept(nil)
			f.delete(t, leftFile)
			if !f.countedTwice(t, nil) { // which wants none after its first count
				t.Error("not empty after two more counts")
			}
		})
	}
}

// The listing shows the marks first and fails later.
func TestTheMarksAloneProveNothing(t *testing.T) {
	fake := newFakeS3(t)
	store, err := NewS3Store(S3Settings{Endpoint: fake.URL(), Bucket: "replays", Region: "r", AccessKey: "a", SecretKey: "s"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	putBlobs(t, store, "own-id\n", installationKey, markerKey("left"), "zzz")
	fake.setPageSize(2)
	fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		refused := r.URL.Query().Get("continuation-token") != ""
		if refused {
			w.WriteHeader(http.StatusForbidden)
		}
		return refused
	})
	if empty, err := onlyMarks(t.Context(), store, "left", "own-id"); err == nil || empty {
		t.Errorf("empty %v, %v after a listing that failed", empty, err)
	}
	fake.intercept(nil)
	if _, err := store.Delete(t.Context(), "zzz"); err != nil {
		t.Fatal(err)
	}
	if empty, err := onlyMarks(t.Context(), store, "left", "own-id"); err != nil || !empty {
		t.Errorf("empty %v, %v", empty, err)
	}
	for name, marks := range map[string][2]string{"marker": {"other", "own-id"}, "ID": {"left", "id-of-another"}} {
		if empty, err := onlyMarks(t.Context(), store, marks[0], marks[1]); err == nil || empty {
			t.Errorf("empty %v, %v with another %s", empty, err, name)
		}
	}
	if _, err := store.Delete(t.Context(), installationKey); err != nil {
		t.Fatal(err)
	}
	if empty, err := onlyMarks(t.Context(), store, "left", "own-id"); !errors.Is(err, errLeftMarker) || empty {
		t.Errorf("empty %v, %v without the ID", empty, err)
	}
}

// look is what the dashboard shows of the only storage after a count, and whether it is empty.
func (f *leftFixture) look(t *testing.T) (LeftStatus, bool) {
	t.Helper()
	empty, err := LookAtLeft(t.Context(), Erasing(f.now, f.left), config.ReplayEnv{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, err := f.left.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return status[0], len(empty) > 0
}

func wantKept(t *testing.T, status LeftStatus, files int64, reason string) {
	t.Helper()
	got := ""
	if status.KeptReason != nil {
		got = *status.KeptReason
	}
	counted := int64(-1)
	if status.Files != nil && status.CountedAt != nil {
		counted = *status.Files
	}
	state := LeftOK
	if reason == "files_vanished" {
		state = LeftAway
	}
	if got != reason || counted != files || status.CountTriedAt == nil || status.State != state {
		t.Errorf("reason %q, %d files, tried %v, %s; want %q, %d files", got, counted, status.CountTriedAt, status.State, reason, files)
	}
	if files >= 0 && !status.CountedAt.Equal(*status.CountTriedAt) {
		t.Errorf("counted at %v, tried at %v", status.CountedAt, status.CountTriedAt)
	}
}

// A later count that fails keeps the numbers of the last one, and its time.
func TestAFailedCountIsLaterThanTheLastOne(t *testing.T) {
	f := newLeftFixture(t)
	disk := f.addDisk(t, "left", leftFile)
	first, _ := f.look(t)
	wantKept(t, first, 1, "")
	aDayLater(t, f.pool)
	folder := filepath.Join(disk.dir, "replay")
	if err := os.Chmod(folder, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	if _, err := os.ReadDir(folder); err == nil {
		t.Skip("this user can read every folder")
	}
	second, _ := f.look(t)
	if second.KeptReason == nil || *second.KeptReason != "not_readable" || *second.Files != 1 || !second.CountTriedAt.After(*second.CountedAt) {
		t.Errorf("%+v", second)
	}
}

// logLines is what is logged during the test.
func logLines(t *testing.T) func(with string) []string {
	var logged bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return func(with string) (lines []string) {
		for line := range strings.Lines(logged.String()) {
			if strings.Contains(line, with) {
				lines = append(lines, line)
			}
		}
		return lines
	}
}

const uncountedLine = "could not all be counted"

// One that cannot be proven to be empty says why, and is not asked again on the same day.
func TestWhyAnEmptyStorageStays(t *testing.T) {
	noFolder := func(folder string) func(*testing.T, *DiskStore) {
		return func(t *testing.T, disk *DiskStore) {
			path := filepath.Join(disk.dir, folder)
			if err := os.Mkdir(path, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
			if _, err := os.ReadDir(path); err == nil {
				t.Skip("this user can read every folder")
			}
		}
	}
	for name, test := range map[string]struct {
		change func(*testing.T, *DiskStore)
		files  int64
		reason string
	}{
		"lost+found":        {noFolder("lost+found"), 0, "not_readable"},
		"the recordings":    {noFolder("replay"), -1, "not_readable"},
		"a file of others":  {func(t *testing.T, disk *DiskStore) { putBlobs(t, disk, "text", "other/file") }, 0, "other_files"},
		"a file of ours":    {func(t *testing.T, disk *DiskStore) { putBlobs(t, disk, "text", leftFile) }, 1, ""},
		"nothing but marks": {func(*testing.T, *DiskStore) {}, 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLeftFixture(t)
			disk := f.addDisk(t, "left")
			test.change(t, disk)
			lines := logLines(t)
			first, _ := f.look(t)
			wantKept(t, first, test.files, test.reason)
			if got := lines(uncountedLine); test.reason != "not_readable" && len(got) != 0 ||
				test.reason == "not_readable" && (len(got) != 1 || !strings.Contains(got[0], disk.dir) || !strings.Contains(got[0], `error="permission denied"`)) {
				t.Errorf("logged %q", got)
			}
			if again, _ := f.look(t); !again.CountTriedAt.Equal(*first.CountTriedAt) {
				t.Error("asked again on the same day")
			}
			aDayLater(t, f.pool)
			second, empty := f.look(t)
			wantKept(t, second, test.files, test.reason)
			if want := name == "nothing but marks"; empty != want {
				t.Errorf("empty %v, want %v", empty, want)
			}
		})
	}
}

// Keys can be limited to folders, and a listing can take longer than the server waits.
func TestWhyAnEmptyBucketStays(t *testing.T) {
	everything := func(r *http.Request) bool {
		return r.URL.Query().Get("list-type") == "2" && r.URL.Query().Get("prefix") == ""
	}
	hang := make(chan struct{})
	refuse := func(status int) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
	}
	wait := func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-hang:
		}
	}
	for name, test := range map[string]struct {
		which  func(*http.Request) bool
		answer func(http.ResponseWriter, *http.Request)
		files  int64
		reason string
		logged string
	}{
		"keys for some folders": {everything, refuse(http.StatusForbidden), 0, "not_readable", "status 403"},
		"a slow proof":          {everything, wait, 0, "count_unfinished", "did not answer in time"},
		"a slow count":          {func(r *http.Request) bool { return r.URL.Query().Get("prefix") == "replay/" }, wait, -1, "count_unfinished", "did not answer in time"},
		"no bucket":             {everything, refuse(http.StatusNotFound), 0, "count_failed", "no such bucket"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLeftFixture(t)
			f.left.countWait, f.left.probeWait = 500*time.Millisecond, 500*time.Millisecond
			fake := newFakeS3(t)
			f.add(t, "left", StoredStorage{Backend: "s3", S3: S3Settings{Endpoint: fake.URL(), Bucket: "replays", Region: "r", AccessKey: "the-access-key", SecretKey: "the-secret-key"}})
			fake.mu.Lock()
			fake.objects[markerKey("left")], fake.objects[installationKey] = []byte("text"), []byte("own-id\n")
			fake.mu.Unlock()
			var asked atomic.Int32
			fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
				if !test.which(r) {
					return false
				}
				asked.Add(1)
				test.answer(w, r)
				return true
			})
			lines := logLines(t)
			status, _ := f.look(t)
			wantKept(t, status, test.files, test.reason)
			if got := lines(uncountedLine); len(got) != 1 || !strings.Contains(got[0], test.logged) || !strings.Contains(got[0], "replays") || !strings.Contains(got[0], "kept_reason="+test.reason) {
				t.Errorf("logged %q", got)
			}
			if got := append(lines("the-access-key"), lines("the-secret-key")...); len(got) != 0 {
				t.Errorf("keys in the log: %q", got)
			}
			before := asked.Load()
			if before == 0 {
				t.Error("not asked")
			}
			f.look(t)
			if asked.Load() != before {
				t.Error("asked again on the same day")
			}
			aDayLater(t, f.pool)
			if _, empty := f.look(t); empty {
				t.Error("empty")
			}
		})
	}
	close(hang)
}

// Only the disk with the files is away, and the marks are on another one.
func TestAStorageWhoseFilesVanishStays(t *testing.T) {
	f := newLeftFixture(t)
	disk := f.addDisk(t, "left", leftFile, "bundles/1/a/x")
	next := func(files int64, reason string, wantEmpty bool) {
		t.Helper()
		status, empty := f.look(t)
		wantKept(t, status, files, reason)
		if empty != wantEmpty {
			t.Errorf("empty %v, want %v", empty, wantEmpty)
		}
		aDayLater(t, f.pool)
	}
	next(2, "", false)
	mount := unmount(t, disk, "replay")
	next(1, "files_vanished", false) // the bundle is still there
	f.delete(t, "bundles/1/a/")
	for range 3 {
		next(0, "files_vanished", false)
	}
	mount()
	next(1, "", false)
	f.delete(t, leftFile)
	next(0, "", false)
	next(0, "", true)
}

// The style sheets that the count itself deletes are no reason to keep the storage.
func TestAStorageWithoutItsLastStyleSheetIsEmpty(t *testing.T) {
	pool, blobs, siteID, now := newRetentionFixture(t, 30, 1<<20)
	f := leftFixtureOf(t, pool, blobs.(*DiskStore))
	sheet := []byte("a")
	putCSSBlob(t, f.addDisk(t, "left"), siteID, sheet, now.AddDate(0, 0, -3))
	var empty []LeftStorage
	for i, files := range []int64{1, 0, 0} {
		var err error
		if empty, err = LookAtLeft(t.Context(), Erasing(blobs, f.left), config.ReplayEnv{}, now.AddDate(0, 0, 30*i)); err != nil {
			t.Fatal(err)
		}
		wantKept(t, must(f.left.Status(t.Context()))[0], files, "")
		aDayLater(t, pool)
	}
	if len(empty) != 1 {
		t.Error("not empty")
	}
}

// The database and the list are the job's own trouble.
func TestALookWithoutTheListIsAnError(t *testing.T) {
	f := newLeftFixture(t)
	f.addDisk(t, "left")
	f.saveRaw(t, `"x"`)
	if _, err := LookAtLeft(t.Context(), Erasing(f.now, f.left), config.ReplayEnv{}, time.Now()); err == nil {
		t.Error("no error")
	}
}

// Up to 0.1.39 a visit past midnight could have two files.
func TestANotedRecordingIsNotAnotherOneOfItsVisit(t *testing.T) {
	ctx := context.Background()
	pool, blobs, siteID, now := newRetentionFixture(t, 30, 1<<20)
	f := leftFixtureOf(t, pool, blobs.(*DiskStore))
	expired := SessionKey(siteID, now.AddDate(0, 0, -2), 1)
	kept := addReplaySession(t, pool, blobs, siteID, 1, now.AddDate(0, 0, -1), 10, nil)
	left := f.addDisk(t, "left", expired, kept)
	mustExec(t, pool, `insert into old_storage_deletions(storage, name) select 'left', unnest($1::text[])`, []string{expired, kept})
	if err := DeleteRecorded(ctx, pool, Erasing(blobs, f.left), recordingNotes(f)); err != nil {
		t.Fatal(err)
	}
	assertBlobMissing(t, ctx, left, expired)
	assertBlob(t, ctx, left, kept, "text")
	if got := notes(t, pool); got != "" {
		t.Errorf("notes %q", got)
	}
}

// A network folder that does not answer holds each call for ever.
func TestAFolderThatHangsIsNotAdded(t *testing.T) {
	f := newLeftFixture(t)
	f.left.probeWait = 50 * time.Millisecond
	hang := make(chan struct{})
	free := sync.OnceFunc(func() { close(hang) })
	t.Cleanup(free)
	var calls atomic.Int32
	f.left.stat = func(dir string) (os.FileInfo, error) {
		if dir != "/away" {
			return os.Stat(dir)
		}
		calls.Add(1)
		<-hang
		return nil, fs.ErrNotExist
	}
	for i := range leftStoreCalls + 3 {
		if _, err := f.left.NewLeft(t.Context(), StoredStorage{Backend: "disk", Dir: "/away" + strings.Repeat("/", i)}, time.Now()); !errors.Is(err, ErrLeftUnreachable) {
			t.Fatalf("error = %v", err)
		}
	}
	if got := calls.Load(); got != leftStoreCalls {
		t.Errorf("%d calls hang, want %d", got, leftStoreCalls)
	}
	// Other storages can be added in the meantime.
	f.left.probeWait = 10 * time.Second
	if _, err := f.left.NewLeft(t.Context(), StoredStorage{Backend: "disk", Dir: t.TempDir()}, time.Now()); err != nil {
		t.Errorf("another folder: %v", err)
	}
	bucket := S3Settings{Endpoint: newFakeS3(t).URL(), Bucket: "replays", Region: "r", AccessKey: "a", SecretKey: "s"}
	if _, err := f.left.NewLeft(t.Context(), StoredStorage{Backend: "s3", S3: bucket}, time.Now()); err != nil {
		t.Errorf("a bucket: %v", err)
	}
	// Once the disk answers, the folder is asked again and nothing is remembered of it.
	free()
	deadline := time.Now().Add(10 * time.Second)
	for left := 1; left > 0; time.Sleep(time.Millisecond) {
		f.left.mu.Lock()
		left = len(f.left.adding)
		f.left.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatalf("%d folders are still counted", left)
		}
	}
	if _, err := f.left.NewLeft(t.Context(), StoredStorage{Backend: "disk", Dir: "/away"}, time.Now()); !errors.Is(err, ErrLeftEmpty) {
		t.Errorf("after the disk is back: %v", err)
	}
}

// A recording that waits for its upload to the bucket is a file of it.
func TestABucketWithAWaitingRecordingIsNotEmpty(t *testing.T) {
	fake := newFakeS3(t)
	store, err := NewS3Store(S3Settings{Endpoint: fake.URL(), Bucket: "replays", Region: "r", AccessKey: "a", SecretKey: "s"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	putBlobs(t, store, "own-id\n", installationKey, markerKey("left"))
	if empty, err := onlyMarks(t.Context(), store, "left", "own-id"); err != nil || !empty {
		t.Fatalf("empty %v, %v", empty, err)
	}
	if _, err := store.Append(t.Context(), leftFile, strings.NewReader("part")); err != nil {
		t.Fatal(err)
	}
	if empty, err := onlyMarks(t.Context(), store, "left", "own-id"); err != nil || empty {
		t.Errorf("empty %v, %v with a waiting recording", empty, err)
	}
}

func TestNotesAboutRecordingsWithAnEntry(t *testing.T) {
	pool, blobs, siteID, now := newRetentionFixture(t, 30, 1<<20)
	key := addReplaySession(t, pool, blobs, siteID, 1, now, 10, nil)
	day := fmt.Sprintf("replay/%d/%s/", siteID, now.Format(time.DateOnly))
	mustExec(t, pool, `insert into app_remote_symbols(source, debug_file, debug_id, state, cache_key, size, fetched_at, last_used_at) values ('electron','f','i','ok','remote-symbols/electron/i',1,now(),now())`)
	unknown := []string{SessionKey(siteID, now, 2), SessionKey(siteID+1, now, 1), fmt.Sprintf("replay/%d/2026-10-01/", siteID), "remote-symbols/electron/j", fmt.Sprintf("replay/%d/", siteID)}
	got, err := UnneededFiles(context.Background(), pool, append([]string{key, day, "remote-symbols/electron/i"}, unknown...))
	if err != nil || !slices.Equal(got, unknown) {
		t.Errorf("%q, %v; want %q", got, err, unknown)
	}
}
