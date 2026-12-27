package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// unmount leaves the empty folder that a disk is mounted on. mount brings the files back.
func unmount(t *testing.T, disk *DiskStore, folder string) (mount func()) {
	t.Helper()
	path, away := filepath.Join(disk.dir, folder), disk.dir+"-"+folder
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	do(os.Rename(path, away))
	do(os.Mkdir(path, 0o700))
	return func() {
		t.Helper()
		do(os.Remove(path))
		do(os.Rename(away, path))
	}
}

func (f *leftFixture) status(t *testing.T) LeftStatus {
	t.Helper()
	return must(f.left.Status(t.Context()))[0]
}

func wantState(t *testing.T, status LeftStatus, state LeftState, code string, pending int64) {
	t.Helper()
	got := ""
	if status.Error != nil {
		got = *status.Error
	}
	if status.State != state || got != code || status.PendingDeletions != pending {
		t.Errorf("%s, error %q, %d pending; want %s, %q, %d", status.State, got, status.PendingDeletions, state, code, pending)
	}
}

// "The file is not there" ends a deletion only if the disk with the files is there.
func TestDeletionsWaitForFilesThatHaveVanished(t *testing.T) {
	const second, bundle = "replay/1/2026-10-08/2.gz", "bundles/1/a/x"
	for name, seen := range map[string]func(*testing.T, *leftFixture){
		"after a look at the page": func(t *testing.T, f *leftFixture) { f.status(t) },
		"after the confirmation": func(t *testing.T, f *leftFixture) {
			if err := f.left.Confirm(t.Context(), f.list[0]); err != nil {
				t.Fatal(err)
			}
		},
		"after a count":    func(t *testing.T, f *leftFixture) { f.look(t) },
		"after a deletion": func(t *testing.T, f *leftFixture) { f.delete(t, second) },
		"after both":       func(t *testing.T, f *leftFixture) { f.look(t); f.delete(t, second) },
		"after a day of deletions": func(t *testing.T, f *leftFixture) {
			f.look(t)
			f.delete(t, "replay/1/2026-10-08/3.gz", second, "replay/2/")
		},
		"after a start of a server": func(t *testing.T, f *leftFixture) { f.look(t); f.left.opened = map[string]*leftStore{} },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newLeftFixture(t)
			disk := f.addDisk(t, "left", leftFile, second, bundle)
			store := Erasing(f.now, f.left)
			seen(t, f)
			mount := unmount(t, disk, "replay")
			if err := RecordDeletions(ctx, f.pool, store, leftFile, bundle); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := DeleteRecorded(ctx, f.pool, store, all); !OnlyOld(err) || !strings.Contains(err.Error(), errVanished.Error()) {
					t.Fatalf("error = %v", err)
				}
				if got := notes(t, f.pool); got != "left:"+leftFile {
					t.Errorf("notes %q", got)
				}
			}
			// What a person has is deleted without a note, and is not done either.
			for what, remove := range map[string]func(context.Context, string) (int64, error){leftFile: store.Delete, "replay/1/": store.DeletePrefix} {
				if _, err := remove(ctx, what); !OnlyOld(err) || !strings.Contains(err.Error(), errVanished.Error()) {
					t.Errorf("%s: %v", what, err)
				}
			}
			status := f.status(t)
			wantState(t, status, LeftAway, "files_vanished", 1)
			if status.KeptReason == nil || *status.KeptReason != "files_vanished" || !slices.Equal(status.VanishedKinds, []string{"replay"}) {
				t.Errorf("kept reason %v, kinds %q", status.KeptReason, status.VanishedKinds)
			}
			aDayLater(t, f.pool)
			for range 2 {
				if _, empty := f.look(t); empty {
					t.Error("it leaves the list")
				}
				aDayLater(t, f.pool)
			}

			mount()
			status = f.status(t)
			wantState(t, status, LeftOK, "", 1)
			if status.KeptReason != nil || len(status.VanishedKinds) > 0 {
				t.Errorf("kept reason %v, kinds %q with all files", status.KeptReason, status.VanishedKinds)
			}
			if err := DeleteRecorded(ctx, f.pool, store, all); err != nil || notes(t, f.pool) != "" {
				t.Errorf("%v, notes %q", err, notes(t, f.pool))
			}
			assertBlobMissing(t, ctx, disk, leftFile)
		})
	}
}

// Without a doubt about the disk, a file that is not there needs no deletion.
func TestDeletionsOfMissingFilesEnd(t *testing.T) {
	const missing = "replay/1/2026-10-08/3.gz"
	for name, prepare := range map[string]func(*testing.T, *leftFixture, *DiskStore){
		"another file is there":                               func(t *testing.T, f *leftFixture, _ *DiskStore) { f.look(t) },
		"the server has deleted the last one":                 func(t *testing.T, f *leftFixture, _ *DiskStore) { f.look(t); f.delete(t, leftFile) },
		"the server has deleted the last folder":              func(t *testing.T, f *leftFixture, _ *DiskStore) { f.look(t); f.delete(t, "replay/") },
		"the server has deleted the last one without a count": func(t *testing.T, f *leftFixture, _ *DiskStore) { f.delete(t, leftFile) },
		"there never was one": func(t *testing.T, f *leftFixture, disk *DiskStore) {
			if _, err := disk.Delete(t.Context(), leftFile); err != nil {
				t.Fatal(err)
			}
			f.look(t)
		},
		// Another server has deleted the file that this one remembers.
		"another one was there": func(t *testing.T, f *leftFixture, disk *DiskStore) {
			f.look(t)
			if _, err := disk.Delete(t.Context(), leftFile); err != nil {
				t.Fatal(err)
			}
			putBlobs(t, disk, "text", "replay/1/2026-10-08/7.gz")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLeftFixture(t)
			disk := f.addDisk(t, "left", leftFile)
			prepare(t, f, disk)
			f.delete(t, missing, "replay/2/")
			wantState(t, f.status(t), LeftOK, "", 0)
		})
	}
}

// Deletions in a bucket go in the order of its listing: the files are not listed for each.
func TestABucketIsNotListedForEachDeletion(t *testing.T) {
	f, s3 := newLeftFixture(t), newPartsFixture(t)
	var names []string
	for _, letter := range "abcdefghij" {
		names = append(names, "chunks/"+string(letter))
	}
	putBlobs(t, s3.S3Store, "text", append(names, markerKey("left"))...)
	putBlobs(t, s3.S3Store, "own-id\n", installationKey)
	f.add(t, "left", s3.stored("replays"))
	lists := 0
	s3.fake.intercept(func(_ http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("prefix") == "chunks/" {
			lists++
		}
		return false
	})
	f.delete(t, names[:9]...)
	if lists != 1 {
		t.Errorf("listed %d times for 9 deletions", lists)
	}
	f.delete(t, names[9]) // the last one, with a look before and after
	if lists != 3 {
		t.Errorf("listed %d times with the last deletion", lists)
	}
	f.delete(t, names...) // all are gone
	if lists != 3 {
		t.Errorf("listed %d times with 10 deletions of nothing", lists)
	}
}

// A listing that does not answer holds up only the first use of the storage, and not for long.
func TestASlowListingHoldsUpNoDeletions(t *testing.T) {
	f, s3 := newLeftFixture(t), newPartsFixture(t)
	putBlobs(t, s3.S3Store, "text", leftFile, "chunks/a", markerKey("left"))
	putBlobs(t, s3.S3Store, "own-id\n", installationKey)
	f.add(t, "left", s3.stored("replays"))
	var lists atomic.Int32
	slow := true
	s3.fake.intercept(func(_ http.ResponseWriter, r *http.Request) bool {
		if !slow || !r.URL.Query().Has("list-type") {
			return false
		}
		lists.Add(1)
		<-r.Context().Done()
		return true
	})
	began := time.Now()
	wantState(t, f.status(t), LeftOK, "", 0)
	f.delete(t, "chunks/gone", "chunks/gone-too", "chunks/gone-as-well")
	if got := lists.Load(); got != int32(len(movedFolders)) || time.Since(began) > 10*time.Second {
		t.Errorf("listed %d times, %v", got, time.Since(began))
	}
	// The next count sees what the first use did not.
	slow = false
	f.look(t)
	if got := f.kinds(t); got != "chunks, replay" {
		t.Errorf("remembered %q", got)
	}
}

func (f *leftFixture) used(t *testing.T, dir string) {
	t.Helper()
	raw, err := json.Marshal(usedStorage{Storage: sealedStorage(t, StoredStorage{Backend: "disk", Dir: dir}), ID: true})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.pool, `update instance_settings set settings=settings || jsonb_build_object('replay_storage_used', $1::jsonb)`, string(raw))
}

// The page tells when noted deletions wait for a storage that seems to be fine.
func TestTheStatusOfAStorageInUse(t *testing.T) {
	for name, test := range map[string]struct {
		prepare func(*testing.T, *leftFixture)
		code    string
	}{
		"all is well":                    {func(t *testing.T, f *leftFixture) { f.used(t, f.now.dir) }, ""},
		"a later start used another one": {func(t *testing.T, f *leftFixture) { f.used(t, "/another") }, "used_storage_changed"},
		"it has lost the ID": {func(t *testing.T, f *leftFixture) {
			f.used(t, f.now.dir)
			if _, err := f.now.Delete(t.Context(), installationKey); err != nil {
				t.Fatal(err)
			}
		}, "used_storage_lost"},
		"it has another ID": {func(t *testing.T, f *leftFixture) {
			f.used(t, f.now.dir)
			if _, err := f.now.Delete(t.Context(), installationKey); err != nil {
				t.Fatal(err)
			}
			putBlobs(t, f.now, "id-of-another\n", installationKey)
		}, "used_storage_failed"},
		"the start was not checked": {func(t *testing.T, f *leftFixture) { f.used(t, f.now.dir); f.left.HoldAll() }, "not_checked"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLeftFixture(t)
			putBlobs(t, f.now, "own-id\n", installationKey)
			f.add(t, "in-use", StoredStorage{Backend: "disk", Dir: f.now.dir})
			test.prepare(t, f)
			wantState(t, f.status(t), LeftInUse, test.code, 0)
		})
	}
}

// Whether the bucket is the one in use under another address is found out in that one.
func TestTheStatusWhenTheStorageInUseFails(t *testing.T) {
	f, left, inUse := newLeftFixture(t), newPartsFixture(t), newPartsFixture(t)
	putBlobs(t, left.S3Store, "text", markerKey("left"))
	putBlobs(t, left.S3Store, "own-id\n", installationKey)
	f.add(t, "left", left.stored("replays"))
	f.left.running, f.left.inUse = resolveLeft(inUse.stored("replays")), inUse.S3Store
	refuse := true
	inUse.fake.intercept(func(w http.ResponseWriter, _ *http.Request) bool {
		if refuse {
			w.WriteHeader(http.StatusForbidden)
		}
		return refuse
	})
	wantState(t, f.status(t), LeftAway, "used_storage_failed", 0)
	refuse = false
	wantState(t, f.status(t), LeftOK, "", 0)
}

func TestTheStatusOfHeldStorages(t *testing.T) {
	f := newLeftFixture(t)
	f.addDisk(t, "left", leftFile)
	f.list[0].Unconfirmed = true
	f.save(t)
	wantState(t, f.status(t), LeftUnconfirmed, "not_confirmed", 0)
	f.left.HoldAll()
	wantState(t, f.status(t), LeftAway, "not_checked", 0)
}

// kinds returns what the server remembers of all storages.
func (f *leftFixture) kinds(t *testing.T) (kinds string) {
	t.Helper()
	if err := f.pool.QueryRow(t.Context(), `select coalesce(string_agg(kind || case when emptying then ' emptying' else '' end, ', ' order by kind), '') from old_storage_kinds`).Scan(&kinds); err != nil {
		t.Fatal(err)
	}
	return kinds
}

// restart forgets what is only in the memory of a server.
func (f *leftFixture) restart() { f.left.opened = map[string]*leftStore{} }

// changedDisk has a deletion or a listing that is not like that of a disk.
type changedDisk struct {
	*DiskStore
	remove func(context.Context, string, removal) (int64, error)
	walk   func(context.Context, string) error
}

func (s *changedDisk) Delete(ctx context.Context, key string) (int64, error) {
	remove := func(ctx context.Context, _ BlobStore) (int64, error) { return s.DiskStore.Delete(ctx, key) }
	if s.remove == nil {
		return remove(ctx, nil)
	}
	return s.remove(ctx, key, remove)
}

func (s *changedDisk) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	remove := func(ctx context.Context, _ BlobStore) (int64, error) { return s.DiskStore.DeletePrefix(ctx, prefix) }
	if s.remove == nil {
		return remove(ctx, nil)
	}
	return s.remove(ctx, prefix, remove)
}

func (s *changedDisk) Walk(ctx context.Context, prefix string, visit func(BlobInfo) error) error {
	if s.walk != nil {
		if err := s.walk(ctx, prefix); err != nil {
			return err
		}
	}
	return s.DiskStore.Walk(ctx, prefix, visit)
}

// addChangedDisk returns the changes, to be set between two uses.
func (f *leftFixture) addChangedDisk(t *testing.T, keys ...string) (*DiskStore, *changedDisk) {
	t.Helper()
	changed := &changedDisk{}
	f.wrap = func(store BlobStore) BlobStore {
		changed.DiskStore = store.(*DiskStore)
		return changed
	}
	return f.addDisk(t, "left", keys...), changed
}

// The server has deleted the last file, but does not know how that ended. Nothing may wait for it.
func TestTheLastDeletionWithoutAnAnswer(t *testing.T) {
	errLost := errors.New("the answer is lost")
	for name, last := range map[string]func(*testing.T, *leftFixture, *changedDisk){
		"a folder that takes too long": func(t *testing.T, f *leftFixture, disk *changedDisk) {
			f.left.prefixWait = 50 * time.Millisecond
			ended := make(chan struct{})
			disk.remove = func(ctx context.Context, _ string, remove removal) (int64, error) {
				defer close(ended)
				<-ctx.Done()
				return remove(context.WithoutCancel(ctx), nil)
			}
			if _, err := Erasing(f.now, f.left).DeletePrefix(t.Context(), "replay/1/"); !OnlyOld(err) {
				t.Errorf("error = %v", err)
			}
			<-ended
			f.left.prefixWait = time.Minute
		},
		"an answer that is lost": func(t *testing.T, f *leftFixture, disk *changedDisk) {
			disk.remove = func(ctx context.Context, _ string, remove removal) (int64, error) {
				if _, err := remove(ctx, nil); err != nil {
					return 0, err
				}
				return 0, errLost
			}
			disk.walk = func(context.Context, string) error {
				if there, err := blobExists(t.Context(), disk.DiskStore, leftFile); !there || err != nil {
					return errLost
				}
				return nil
			}
			if _, err := Erasing(f.now, f.left).Delete(t.Context(), leftFile); !OnlyOld(err) {
				t.Errorf("error = %v", err)
			}
		},
		"a look that fails": func(t *testing.T, f *leftFixture, disk *changedDisk) {
			disk.walk = func(context.Context, string) error {
				if there, err := blobExists(t.Context(), disk.DiskStore, leftFile); !there || err != nil {
					return errLost
				}
				return nil
			}
			f.delete(t, leftFile)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLeftFixture(t)
			disk, changed := f.addChangedDisk(t, leftFile)
			f.look(t)
			last(t, f, changed)
			assertBlobMissing(t, t.Context(), disk, leftFile)
			if got := f.kinds(t); got != "replay emptying" {
				t.Errorf("kinds %q", got)
			}
			changed.remove, changed.walk = nil, nil
			f.restart()
			mustExec(t, f.pool, `update old_storage_looks set refused_at=refused_at-interval '1 hour'`) // or it is shown for a minute
			f.delete(t, leftFile, "replay/1/")
			wantState(t, f.status(t), LeftOK, "", 0)
			if got := f.kinds(t); got != "" {
				t.Errorf("kinds %q", got)
			}
		})
	}
}

// An empty file frees no bytes.
func TestTheLastFileIsEmpty(t *testing.T) {
	f := newLeftFixture(t)
	disk := f.addDisk(t, "left")
	putBlobs(t, disk, "", "chunks/empty")
	f.look(t)
	f.delete(t, "chunks/empty", "chunks/empty")
	assertBlobMissing(t, t.Context(), disk, "chunks/empty")
	wantState(t, f.status(t), LeftOK, "", 0)
}

// Another server that sees the file ends the note of this one, which is just deleting it.
func TestAnotherServerSeesTheLastFile(t *testing.T) {
	f := newLeftFixture(t)
	disk, changed := f.addChangedDisk(t)
	putBlobs(t, disk, "", "chunks/empty")
	f.look(t)
	other := newFileKinds(f.pool, "left", time.Minute)
	changed.remove = func(ctx context.Context, _ string, remove removal) (int64, error) {
		if state, err := other.settle(ctx, other.of("chunks"), disk, false); state != kindThere || err != nil {
			t.Errorf("state %d, %v", state, err)
		}
		return remove(ctx, nil)
	}
	f.delete(t, "chunks/empty")
	wantState(t, f.status(t), LeftOK, "", 0)
	if got := f.kinds(t); got != "" {
		t.Errorf("kinds %q", got)
	}
}

// Files that are still there end the note about the last deletion, and can vanish after it.
func TestADeletionThatDidNotTakeTheLastFile(t *testing.T) {
	f := newLeftFixture(t)
	disk, changed := f.addChangedDisk(t, leftFile)
	f.look(t)
	changed.remove = func(context.Context, string, removal) (int64, error) { return 0, errors.New("refused") }
	if _, err := Erasing(f.now, f.left).Delete(t.Context(), leftFile); !OnlyOld(err) {
		t.Fatalf("error = %v", err)
	}
	if got := f.kinds(t); got != "replay" {
		t.Errorf("kinds %q", got)
	}
	unmount(t, disk, "replay")
	wantState(t, f.status(t), LeftAway, "files_vanished", 0)
}

func TestDeletionsAtOnceOfTheLastFiles(t *testing.T) {
	f := newLeftFixture(t)
	disk := f.addDisk(t, "left")
	for range 10 {
		var names []string
		for i := range leftStoreCalls {
			names = append(names, fmt.Sprintf("replay/1/2026-10-08/%d.gz", i))
		}
		putBlobs(t, disk, "text", names...)
		f.look(t)
		var all sync.WaitGroup
		for _, name := range names {
			all.Go(func() { _, _ = Erasing(f.now, f.left).Delete(t.Context(), name) }) // it can be busy
		}
		all.Wait()
		f.left.storeOf(f.list[0]).pause(nil, 0)
		f.delete(t, names...)
		f.status(t)
		if got := f.kinds(t); got != "" {
			t.Fatalf("kinds %q", got)
		}
	}
}

// One kind that cannot be read must not hide that another one has vanished.
func TestVanishedFilesNextToAFolderThatCannotBeRead(t *testing.T) {
	const bundle = "bundles/1/a/x"
	f := newLeftFixture(t)
	disk, changed := f.addChangedDisk(t, leftFile, bundle)
	changed.walk = func(_ context.Context, prefix string) error {
		if prefix == "replay/" {
			return errors.New("it cannot be read")
		}
		return nil
	}
	f.look(t)
	mount := unmount(t, disk, "bundles")
	if _, err := Erasing(f.now, f.left).DeletePrefix(t.Context(), "bundles/1/a/"); !OnlyOld(err) || !strings.Contains(err.Error(), errVanished.Error()) {
		t.Errorf("error = %v", err)
	}
	wantState(t, f.status(t), LeftAway, "files_vanished", 0)
	if err := f.left.ConfirmGone(t.Context(), f.list[0], []string{"bundles"}); err != nil {
		t.Errorf("the other kind is in the way: %v", err)
	}
	mount()
	f.delete(t, "bundles/1/a/")
	assertBlobMissing(t, t.Context(), disk, bundle)
}

// The file that the server remembers can be damaged. It is there all the same, and so are others.
func TestARememberedFileThatCannotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read every file")
	}
	f := newLeftFixture(t)
	disk := f.addDisk(t, "left", leftFile, "replay/1/2026-10-08/2.gz")
	f.look(t)
	if err := os.Chmod(filepath.Join(disk.dir, "replay/1/2026-10-08/2.gz"), 0); err != nil {
		t.Fatal(err)
	}
	wantState(t, f.status(t), LeftOK, "", 0)
	f.delete(t, leftFile, "replay/1/2026-10-08/3.gz")
	wantState(t, f.status(t), LeftOK, "", 0)
}

func TestVanishedFilesAreGivenUpNextToAKindThatFails(t *testing.T) {
	f := newLeftFixture(t)
	disk, changed := f.addChangedDisk(t, leftFile, "bundles/1/a/x")
	f.look(t)
	f.restart()
	unmount(t, disk, "bundles")
	changed.walk = func(_ context.Context, prefix string) error {
		if prefix == "replay/" {
			return errors.New("it cannot be read")
		}
		return nil
	}
	for kind, want := range map[string]error{"bundles": nil, "replay": ErrLeftUnreachable} {
		if err := f.left.ConfirmGone(t.Context(), f.list[0], []string{kind}); !errors.Is(err, want) {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

// A deletion waits when the server cannot see whether it takes the last file.
func TestADeletionWithoutALookWaits(t *testing.T) {
	const second = "replay/1/2026-10-08/2.gz"
	f := newLeftFixture(t)
	disk, changed := f.addChangedDisk(t, leftFile, second)
	f.look(t)
	f.restart()
	changed.walk = func(context.Context, string) error { return fs.ErrPermission }
	if _, err := Erasing(f.now, f.left).Delete(t.Context(), leftFile); !OnlyOld(err) {
		t.Errorf("error = %v", err)
	}
	if got := f.kinds(t); got != "replay" {
		t.Errorf("kinds %q", got)
	}
	changed.walk = nil
	f.left.storeOf(f.list[0]).pause(nil, 0)
	mount := unmount(t, disk, "replay")
	if _, err := Erasing(f.now, f.left).Delete(t.Context(), second); !OnlyOld(err) {
		t.Errorf("without the files: %v", err)
	}
	mount()
	f.delete(t, leftFile, second)
	assertBlobMissing(t, t.Context(), disk, second)
}

// Many empty folders can take longer than a look may. What is there is deleted all the same, and what
// is not there waits: the storage could be away.
func TestADeletionWithASlowLook(t *testing.T) {
	const second = "replay/2/2026-10-08/2.gz"
	for _, name := range []string{leftFile, "replay/1/"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeftFixture(t)
			disk, changed := f.addChangedDisk(t, leftFile, second)
			f.look(t)
			f.left.probeWait = 2 * time.Second
			f.restart()
			var fast atomic.Bool
			changed.walk = func(ctx context.Context, prefix string) error {
				if !fast.Load() && prefix == "replay/" {
					<-ctx.Done()
				}
				return ctx.Err()
			}
			f.delete(t, name)
			assertBlobMissing(t, t.Context(), disk, leftFile)
			if got := f.kinds(t); got != "replay" {
				t.Errorf("kinds %q", got)
			}
			if _, err := Erasing(f.now, f.left).Delete(t.Context(), leftFile); !OnlyOld(err) {
				t.Errorf("a file that is not there: %v", err)
			}
			f.left.storeOf(f.list[0]).pause(nil, 0)
			fast.Store(true)
			mount := unmount(t, disk, "replay")
			if _, err := Erasing(f.now, f.left).Delete(t.Context(), second); !OnlyOld(err) || !strings.Contains(err.Error(), errVanished.Error()) {
				t.Errorf("without the files: %v", err)
			}
			mount()
			f.delete(t, leftFile, second)
			assertBlobMissing(t, t.Context(), disk, second)
		})
	}
}

// The daily count has more time than the look of a deletion, and remembers a file for it.
func TestDeletionsInASlowStorageAfterACount(t *testing.T) {
	t.Parallel()
	const second = "replay/2/2026-10-08/2.gz"
	f := newLeftFixture(t)
	disk, changed := f.addChangedDisk(t, leftFile, second)
	f.look(t)
	f.left.probeWait = 2 * time.Second
	f.restart()
	changed.walk = func(ctx context.Context, prefix string) error {
		if prefix == "replay/" {
			select {
			case <-time.After(3 * time.Second):
			case <-ctx.Done():
			}
		}
		return ctx.Err()
	}
	aDayLater(t, f.pool)
	f.look(t)
	f.left.storeOf(f.list[0]).pause(nil, 0)
	f.delete(t, "replay/1/2026-10-08/77.gz", leftFile)
	assertBlobMissing(t, t.Context(), disk, leftFile)
	assertBlob(t, t.Context(), disk, second, "text")
	mount := unmount(t, disk, "replay")
	if _, err := Erasing(f.now, f.left).Delete(t.Context(), second); !OnlyOld(err) {
		t.Errorf("without the disk: %v", err)
	}
	mount()
}

// A mount hangs, and is an empty folder afterwards.
func TestAMountHangsAndIsGone(t *testing.T) {
	t.Parallel()
	f := newLeftFixture(t)
	disk, changed := f.addChangedDisk(t, leftFile)
	f.look(t)
	f.left.probeWait, f.left.fileWait = 2*time.Second, time.Second
	f.restart()
	var answers atomic.Bool
	hang := func(ctx context.Context) error {
		if !answers.Load() {
			<-ctx.Done()
		}
		return ctx.Err()
	}
	changed.walk = func(ctx context.Context, _ string) error { return hang(ctx) }
	changed.remove = func(ctx context.Context, _ string, remove removal) (int64, error) {
		if err := hang(ctx); err != nil {
			return 0, err
		}
		return remove(ctx, nil)
	}
	store := Erasing(f.now, f.left)
	if _, err := store.Delete(t.Context(), leftFile); !OnlyOld(err) {
		t.Errorf("it hangs: %v", err)
	}
	if got := f.kinds(t); got != "replay" {
		t.Errorf("kinds %q", got)
	}
	mount := unmount(t, disk, "replay")
	answers.Store(true)
	f.left.storeOf(f.list[0]).pause(nil, 0)
	for what, remove := range map[string]func(context.Context, string) (int64, error){leftFile: store.Delete, "replay/1/": store.DeletePrefix} {
		if _, err := remove(t.Context(), what); !OnlyOld(err) || !strings.Contains(err.Error(), errVanished.Error()) {
			t.Errorf("%s without the disk: %v", what, err)
		}
	}
	mount()
	f.delete(t, leftFile)
	assertBlobMissing(t, t.Context(), disk, leftFile)
}

// Calls to a disk that is away can hang for ever. They must not use up those for other disks.
func TestAKindThatHangsHoldsUpNoOther(t *testing.T) {
	f := newLeftFixture(t)
	disk, changed := f.addChangedDisk(t, leftFile, "chunks/a", "chunks/b")
	end := make(chan struct{})
	t.Cleanup(func() { close(end) })
	changed.walk = func(_ context.Context, prefix string) error {
		if prefix == "replay/" {
			<-end
		}
		return nil
	}
	for range leftStoreCalls + 2 {
		_, store, err := f.left.reach(t.Context(), f.list[0])
		if err != nil {
			t.Fatal(err)
		}
		kinds := f.left.storeOf(f.list[0]).kinds
		kinds.mu.Lock()
		kinds.surveyAt = time.Time{}
		kinds.mu.Unlock()
		short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		kinds.survey(short, store)
		cancel()
	}
	f.delete(t, "chunks/a", "chunks/gone")
	assertBlobMissing(t, t.Context(), disk, "chunks/a")
	wantState(t, f.status(t), LeftOK, "", 0)
}

// "Vanished" is what a look has found, and not what an earlier one has.
func TestTheStatusWhenVanishedFilesCannotBeLookedFor(t *testing.T) {
	f := newLeftFixture(t)
	disk, changed := f.addChangedDisk(t, leftFile)
	f.look(t)
	mount := unmount(t, disk, "replay")
	wantState(t, f.status(t), LeftAway, "files_vanished", 0)
	changed.walk = func(context.Context, string) error { return fs.ErrPermission }
	wantState(t, f.status(t), LeftAway, "access_denied", 0)
	if err := f.left.ConfirmGone(t.Context(), f.list[0], []string{"replay"}); !errors.Is(err, ErrLeftUnreachable) {
		t.Errorf("error = %v", err)
	}
	changed.walk = nil
	if err := f.left.ConfirmGone(t.Context(), f.list[0], []string{"bundles"}); !errors.Is(err, ErrLeftKinds) {
		t.Errorf("another kind: %v", err)
	}
	if err := f.left.ConfirmGone(t.Context(), f.list[0], []string{"replay"}); err != nil {
		t.Error(err)
	}
	mount()
	if err := f.left.ConfirmGone(t.Context(), f.list[0], []string{"replay"}); !errors.Is(err, ErrLeftKinds) {
		t.Errorf("with the files: %v", err)
	}
	wantState(t, f.status(t), LeftOK, "", 0)
}
