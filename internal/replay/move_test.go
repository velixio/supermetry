package replay

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"supermetry/internal/testpg"
)

// After the restart a visit that goes on starts a new file in the new place.
func TestMoveJoinsTheParts(t *testing.T) {
	ctx := context.Background()
	const recording = "replay/1/2026-10-08/1.gz"
	disk := func(t *testing.T) BlobStore { return newMigrationDiskStore(t) }
	s3 := func(t *testing.T) BlobStore { return newPartsFixture(t).S3Store }
	for name, places := range map[string][2]func(*testing.T) BlobStore{
		"disk to disk": {disk, disk}, "disk to S3": {disk, s3}, "S3 to disk": {s3, disk},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, to := places[0](t), places[1](t)
			putBlobs(t, from, "one ", recording)
			putBlobs(t, to, "two ", recording)
			if err := moveAll(ctx, pool, &MoveRequest{}, from, to); err != nil {
				t.Fatal(err)
			}
			assertBlob(t, ctx, to, recording, "one two ")
			assertBlobMissing(t, ctx, from, recording)
			assertLeft(t, pool, 0)
			for name, store := range map[string]BlobStore{"old": from, "new": to} {
				if rest, err := store.List(ctx, moveFolder); err != nil || len(rest) != 0 {
					t.Errorf("the %s place still has %v, %v", name, rest, err)
				}
			}
		})
	}
}

func TestTake(t *testing.T) {
	ctx := context.Background()
	const recording = "replay/1/2026-10-08/1.gz"
	stores := map[string]func(*testing.T) taker{
		"disk": func(t *testing.T) taker { return newMigrationDiskStore(t) },
		"S3":   func(t *testing.T) taker { return newPartsFixture(t).S3Store },
		"S3 without conditions": func(t *testing.T) taker {
			f := newPartsFixture(t)
			f.fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodPut || r.Header.Get("If-Match")+r.Header.Get("If-None-Match") == "" {
					return false
				}
				w.WriteHeader(http.StatusNotImplemented)
				return true
			})
			return f.S3Store
		},
	}
	part := func(n int) string { return string(gzipBody(t, []byte(strings.Repeat(strconv.Itoa(n), 100)+"\n"))) }
	large := strings.Repeat("0123456789abcdef", 8<<10) // several reads
	for store, open := range stores {
		for name, test := range map[string]struct {
			has, source string
			mode        takeMode
			want        string
		}{
			"nothing there":               {"-", "one ", takeJoin, "one "},
			"empty":                       {"-", "", takeJoin, ""},
			"join":                        {"two ", "one ", takeJoin, "one two "},
			"joined before a stop":        {"one two ", "one ", takeJoin, "one two "},
			"the same":                    {"one ", "one ", takeJoin, "one "},
			"cut off":                     {"on", "one ", takeJoin, "one "},
			"cut off, name of content":    {"on", "one ", takeKeep, "one "},
			"name of the content":         {"two ", "one ", takeKeep, "two "},
			"large, joined":               {"two ", large, takeJoin, large + "two "},
			"large, joined before a stop": {large + "two ", large, takeJoin, large + "two "},
			"large, cut off":              {large[:100000], large, takeJoin, large},
			"large, differs at the end":   {large + "a", large + "b", takeJoin, large + "b" + large + "a"},
			// Until the end of the parts that both have. The others begin with the same bytes too.
			"the same first part":     {part(1) + part(3), part(1) + part(2), takeJoin, part(1) + part(2) + part(3)},
			"the same first parts":    {part(1) + part(2) + part(3), part(1) + part(2) + part(4), takeJoin, part(1) + part(2) + part(4) + part(3)},
			"other parts":             {part(1) + part(2), part(3) + part(4), takeJoin, part(3) + part(4) + part(1) + part(2)},
			"the same after one cut":  {part(1)[:20] + part(2) + part(3), part(1)[:20] + part(2) + part(4), takeJoin, part(1)[:20] + part(2) + part(4) + part(3)},
			"the source ends in one":  {part(1) + part(2), part(1) + part(3)[:len(part(3))-2], takeJoin, part(1) + part(3)[:len(part(3))-2] + part(2)},
			"the same part, compared": {part(1) + part(2), part(1), takeJoin, part(1) + part(2)},
		} {
			t.Run(store+"/"+name, func(t *testing.T) {
				to := open(t)
				if test.has != "-" {
					if s3, ok := to.(*S3Store); ok {
						s3.noConditions.Store(store != "S3")
						if err := errors.Join(putPart(s3, recording, test.has), s3.CloseSession(ctx, recording)); err != nil {
							t.Fatal(err)
						}
						s3.noConditions.Store(false)
					} else {
						putBlobs(t, to, test.has, recording)
					}
				}
				source := func() (io.ReadCloser, error) {
					return io.NopCloser(strings.NewReader(test.source + "added meanwhile")), nil
				}
				if _, err := to.take(ctx, recording, source, int64(len(test.source)), test.mode); err != nil {
					t.Fatal(err)
				}
				assertBlob(t, ctx, to, recording, test.want)
			})
		}
		t.Run(store+"/source cut off", func(t *testing.T) {
			to := open(t)
			source := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("one")), nil }
			if _, err := to.take(ctx, recording, source, 4, takeJoin); err == nil {
				t.Fatal("no error")
			}
			assertBlobMissing(t, ctx, to, recording)
		})
	}
}

func putPart(store *S3Store, key, text string) error {
	_, err := store.Append(context.Background(), key, strings.NewReader(text))
	return err
}

// A visit goes on while its parts are joined.
func TestPartsThatArriveDuringTheJoinAreKept(t *testing.T) {
	ctx := context.Background()
	const recording = "replay/1/2026-10-08/1.gz"
	for name, open := range map[string]func(*testing.T) taker{
		"disk": func(t *testing.T) taker { return newMigrationDiskStore(t) },
		"S3":   func(t *testing.T) taker { return newPartsFixture(t).S3Store },
	} {
		t.Run(name, func(t *testing.T) {
			to := open(t)
			upload := func() {
				if s3, ok := to.(*S3Store); ok {
					if err := s3.CloseSession(ctx, recording); err != nil {
						t.Error(err)
					}
				}
			}
			if _, err := to.Append(ctx, recording, strings.NewReader("0,")); err != nil {
				t.Fatal(err)
			}
			upload()
			var wg sync.WaitGroup
			begin := make(chan struct{})
			const parts = 200
			wg.Go(func() {
				<-begin
				for i := 1; i <= parts; i++ {
					if _, err := to.Append(ctx, recording, strings.NewReader(strconv.Itoa(i)+",")); err != nil {
						t.Error(err)
					}
					if i%10 == 0 {
						upload()
					}
				}
			})
			const files = 20
			wg.Go(func() {
				close(begin)
				for i := files; i > 0; i-- { // each one before the last
					part := "f" + strconv.Itoa(i) + ","
					source := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(part)), nil }
					_, err := to.take(ctx, recording, source, int64(len(part)), takeJoin)
					for errors.Is(err, errObjectChanges) { // the next run of the job tries again
						_, err = to.take(ctx, recording, source, int64(len(part)), takeJoin)
					}
					if err != nil {
						t.Errorf("take = %v", err)
					}
				}
			})
			wg.Wait()
			upload()
			var want strings.Builder
			for i := 1; i <= files; i++ {
				want.WriteString("f" + strconv.Itoa(i) + ",")
			}
			for i := 0; i <= parts; i++ {
				want.WriteString(strconv.Itoa(i) + ",")
			}
			assertBlob(t, ctx, to, recording, want.String())
		})
	}
}

// The folder of a disk that is not mounted is empty. That is not a finished move.
func TestMoveStopsIfTheOldStorageIsNotThere(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	const first, second = "replay/1/2026-10-08/1.gz", "replay/1/2026-10-08/2.gz"
	putBlobs(t, from, "text", first, second)
	if err := moveAll(ctx, pool, &MoveRequest{}, from, &failAfterStore{taker: to, remaining: 1}); err == nil {
		t.Fatal("the move goes on after an error")
	}
	if err := moveAll(ctx, pool, &MoveRequest{}, newMigrationDiskStore(t), to); err == nil || !strings.Contains(err.Error(), "mounted") {
		t.Fatalf("error = %v, want one about the disk", err)
	}
	if err := moveAll(ctx, pool, &MoveRequest{}, from, to); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, to, first, "text")
	assertBlob(t, ctx, to, second, "text")
	assertLeft(t, pool, 0)
}

// Some storages refuse conditional uploads.
func TestMoveWithoutConditions(t *testing.T) {
	ctx := context.Background()
	const recording = "replay/1/2026-10-08/1.gz"
	for name, refusal := range map[string]struct {
		status int
		code   string
	}{"501": {http.StatusNotImplemented, "NotImplemented"}, "400": {http.StatusBadRequest, "InvalidArgument"}} {
		for _, toS3 := range []bool{false, true} {
			t.Run(name+"/to S3 "+strconv.FormatBool(toS3), func(t *testing.T) {
				pool, _ := testpg.New(t)
				f := newPartsFixture(t)
				var from, to BlobStore = f.S3Store, newMigrationDiskStore(t)
				if toS3 {
					from, to = to, from
				}
				putBlobs(t, from, "one ", recording)
				putBlobs(t, to, "two ", recording)
				f.fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
					if r.Method != http.MethodPut || r.Header.Get("If-Match")+r.Header.Get("If-None-Match") == "" {
						return false
					}
					_, _ = io.Copy(io.Discard, r.Body)
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(refusal.status)
					_, _ = io.WriteString(w, "<Error><Code>"+refusal.code+"</Code></Error>")
					return true
				})
				if err := moveAll(ctx, pool, &MoveRequest{}, from, to); err != nil {
					t.Fatal(err)
				}
				assertBlob(t, ctx, to, recording, "one two ")
				assertBlobMissing(t, ctx, from, recording)
				assertLeft(t, pool, 0)
			})
		}
	}
}

// Unlike the folder of a disk, an S3 storage that shows no files has none.
func TestMoveFromAnEmptyS3Storage(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	addOldUpload(t, pool)
	if err := moveAll(ctx, pool, &MoveRequest{}, newPartsFixture(t).S3Store, newMigrationDiskStore(t)); err != nil {
		t.Fatal(err)
	}
	assertLeft(t, pool, 0)
}

// All files are younger than an hour, and their disk is not mounted.
func TestMoveStopsWithoutTheFilesOfTheLastHour(t *testing.T) {
	ctx := context.Background()
	checksum := strings.Repeat("a", 40)
	for name, test := range map[string]struct {
		key    string
		upload string
	}{
		"recording":  {firstRecording, ""},
		"bundle":     {"bundles/1/" + checksum + "/0", `insert into app_artifact_bundles(org_id, checksum, state) values (1, repeat('a', 40), 'ok')`},
		"debug file": {"difs/1/" + checksum, `insert into app_dif_uploads(org_id, checksum, name, state) values (1, repeat('a', 40), 'app', 'ok')`},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
			putBlobs(t, from, "text", test.key)
			if test.upload == "" {
				mustIndex(t, pool, from)
			} else if _, err := pool.Exec(ctx, `insert into orgs(id, name, slug) overriding system value values (1, 'Org', 'org')`); err != nil {
				t.Fatal(err)
			} else if _, err := pool.Exec(ctx, test.upload); err != nil {
				t.Fatal(err)
			}
			mounted := from.dir
			from.dir = t.TempDir()
			moving := newMoving(pool, &MoveRequest{}, from, to)
			for range 2 {
				if err := moving.Move(ctx); err == nil || !strings.Contains(err.Error(), "mounted") {
					t.Fatalf("error = %v, want one about the disk", err)
				}
			}
			if finished(t, pool) {
				t.Fatal("the move is finished")
			}
			from.dir = mounted
			if err := moving.Move(ctx); err != nil {
				t.Fatal(err)
			}
			assertBlob(t, ctx, to, test.key, "text")
		})
	}
}

// A new server: the old storage never had a file.
func TestMoveFromAnEmptyStorage(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, to, "text", firstRecording)
	mustIndex(t, pool, to)
	if err := newMoving(pool, &MoveRequest{}, from, to).Move(ctx); err != nil {
		t.Fatal(err)
	}
	if !finished(t, pool) {
		t.Error("the move is not finished")
	}
}
