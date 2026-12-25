package replay

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"supermetry/internal/testpg"
)

// The old server and the move have a store each, as in serve.go. The old server can
// still be stopping when the move begins.
func TestMoveSeesThePartsOfTheOldServer(t *testing.T) {
	ctx := context.Background()
	for name, test := range map[string]struct {
		before, during, after func(*testing.T, partsFixture)
		moved                 string // in the new place
		left                  int
		old                   string // stays in the old place, counted
	}{
		"waits before the move": {
			before: func(t *testing.T, f partsFixture) { f.add(t, f.S3Store, "two ") },
			moved:  "one two ",
		},
		"arrives during the copy": {
			during: func(t *testing.T, f partsFixture) { f.add(t, f.S3Store, "two ") },
			moved:  "one ", left: 1, old: "two ",
		},
		"arrives and is uploaded during the copy": {
			during: func(t *testing.T, f partsFixture) {
				f.add(t, f.S3Store, "two ")
				f.upload(t, f.S3Store)
			},
			moved: "one two ",
		},
		"is uploaded after the move of the file": {
			after: func(t *testing.T, f partsFixture) {
				f.add(t, f.S3Store, "two ")
				f.upload(t, f.S3Store)
			},
			moved: "one ", left: 1, old: "two ",
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			f := newPartsFixture(t)
			f.add(t, f.S3Store, "one ")
			f.upload(t, f.S3Store)
			if test.before != nil {
				test.before(t, f)
			}
			const last = "replay/9/2026-10-08/1.gz" // after the recording in the order of the move
			putBlobs(t, f.S3Store, "text", last)
			disk := newMigrationDiskStore(t)
			copies := map[string]int{}
			to := afterCopy{disk, func(key string) {
				copies[key]++
				if key == f.key && copies[key] == 1 && test.during != nil {
					test.during(t, f)
				}
				if key == last && copies[key] == 1 && test.after != nil {
					test.after(t, f)
				}
			}}
			var state migrationCheckpoint
			for range 5 { // the job runs every minute until the move is complete
				if err := moveAll(ctx, pool, &MoveRequest{}, f.open(t, f.dir), to); err != nil {
					t.Fatal(err)
				}
				conn, err := pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				state, err = loadMigrationCheckpoint(ctx, conn)
				conn.Release()
				if err != nil {
					t.Fatal(err)
				}
				if state.Complete {
					break
				}
			}
			if !state.Complete {
				t.Error("the move is not complete")
			}
			assertBlob(t, ctx, disk, f.key, test.moved)
			assertLeft(t, pool, test.left)
			if got := string(f.fake.object(f.key)); got != test.old {
				t.Errorf("the old place has %q, want %q", got, test.old)
			}
			if files, err := os.ReadDir(f.dir); err != nil || len(files) != 0 {
				t.Errorf("%d waiting parts are left, %v", len(files), err)
			}
		})
	}
}

func TestSpillFolders(t *testing.T) {
	a := S3Settings{Endpoint: "https://s3.example.com", Bucket: "a", Prefix: "p", AccessKey: "1"}
	folder := func(change func(*S3Settings)) string {
		t.Helper()
		storage := a
		change(&storage)
		dir, err := SpillDir("root", storage)
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	first := folder(func(*S3Settings) {})
	for name, change := range map[string]func(*S3Settings){
		"credentials": func(s *S3Settings) { s.AccessKey, s.SecretKey = "2", "3" },
		"spelling":    func(s *S3Settings) { s.Endpoint, s.Prefix = "https://S3.example.com:443/", "/p/" },
	} {
		if got := folder(change); got != first {
			t.Errorf("%s: another folder", name)
		}
	}
	for name, change := range map[string]func(*S3Settings){
		"host":   func(s *S3Settings) { s.Endpoint = "https://s4.example.com" },
		"bucket": func(s *S3Settings) { s.Bucket = "b" },
		"prefix": func(s *S3Settings) { s.Prefix = "p/q" },
	} {
		if folder(change) == first {
			t.Errorf("another %s: the same folder", name)
		}
	}
}

func TestTakeSharedSpills(t *testing.T) {
	storage := S3Settings{Endpoint: "https://s3.example.com", Bucket: "a"}
	f := newPartsFixture(t)
	if err := TakeSharedSpills(filepath.Join(f.dir, "missing"), storage); err != nil {
		t.Errorf("no folder: %v", err)
	}
	dir, err := SpillDir(f.dir, storage)
	if err != nil {
		t.Fatal(err)
	}
	f.add(t, f.S3Store, "one ")
	for range 2 { // every start
		if err := TakeSharedSpills(f.dir, storage); err != nil {
			t.Fatal(err)
		}
	}
	f.want(t, f.open(t, dir), "one ", "")
	if left := f.open(t, f.dir).spills.keys(); len(left) != 0 {
		t.Errorf("%d parts are left in the shared folder", len(left))
	}

	// A part is never replaced.
	f.add(t, f.open(t, f.dir), "two ")
	if err := TakeSharedSpills(f.dir, storage); err == nil || !strings.Contains(err.Error(), "1 waiting parts") {
		t.Errorf("error = %v, want one for the part that is there already", err)
	}
	f.want(t, f.open(t, f.dir), "two ", "")
	f.want(t, f.open(t, dir), "one ", "")
	for _, test := range []struct {
		used []string
		want int
	}{{nil, 2}, {[]string{dir}, 1}} {
		if got, folders, err := OtherSpills(f.dir, test.used...); err != nil || got != test.want || len(folders) != test.want {
			t.Errorf("OtherSpills(%v) = %d in %v, %v; want %d", test.used, got, folders, err, test.want)
		}
	}
}

// A whole move between two S3 storages with a store for each role, as in serve.go: the
// old server, the new one, and the one of the move for the old storage.
func TestMoveBetweenTwoS3Storages(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	old := newPartsFixture(t)
	next := partsFixture{fake: newFakeS3(t), dir: t.TempDir(), key: old.key}
	const whole, onlyWaiting = "replay/8/2026-10-08/1.gz", "replay/9/2026-10-08/1.gz"
	putBlobs(t, old.S3Store, "whole", whole, CSSKey(8, "abcdef"))
	old.add(t, old.S3Store, "one ")
	old.upload(t, old.S3Store)
	old.add(t, old.S3Store, "two ")
	if _, err := old.Append(ctx, onlyWaiting, strings.NewReader("waits")); err != nil {
		t.Fatal(err)
	}

	// The old server stops without an upload. The visit goes on at the new one.
	server := next.open(t, next.dir)
	next.add(t, server, "three ")
	for range 2 {
		if err := moveAll(ctx, pool, &MoveRequest{}, old.open(t, old.dir), server); err != nil {
			t.Fatal(err)
		}
	}
	next.want(t, server, "one two three ", "one two ")
	next.upload(t, server)
	next.want(t, server, "one two three ", "one two three ")
	assertBlob(t, ctx, server, whole, "whole")
	assertBlob(t, ctx, server, CSSKey(8, "abcdef"), "whole")
	assertBlob(t, ctx, server, onlyWaiting, "waits")
	assertLeft(t, pool, 0)
	if rest, err := old.open(t, old.dir).List(ctx, "replay"); err != nil || len(rest) != 0 {
		t.Errorf("the old storage still has %v, %v", rest, err)
	}
}
