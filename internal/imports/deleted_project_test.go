package imports

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func (s *Store) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

// An import from another service pauses while its project is deleted, and goes on where
// it was after a restore.
func TestPullPausesWhileTheProjectIsDeleted(t *testing.T) {
	for name, set := range map[string][2]string{
		"project":      {`update sites set deleted_at=now()`, `update sites set deleted_at=null`},
		"organization": {`update orgs set deleted_at=now()`, `update orgs set deleted_at=null`},
	} {
		t.Run(name, func(t *testing.T) {
			store, siteID, userID := newImportStore(t)
			ctx := context.Background()
			fake := newPlausibleFake(t, "key-1")
			svc := newTestPullService(t, store, PullOptions{HTTP: PullHTTPOptions{AllowPrivate: true}})
			imp, err := svc.Create(ctx, siteID, orgOfSite(t, store, siteID), userID, plausibleRequest(fake.URL, "2026-01-01", "2026-03-15"))
			if err != nil {
				t.Fatal(err)
			}
			run := func() Import {
				t.Helper()
				if err := store.SetRunning(ctx, imp.ID); err != nil {
					t.Fatal(err)
				}
				if err := svc.RunPull(ctx, imp.ID); err != nil {
					t.Fatal(err)
				}
				got, err := store.Get(ctx, imp.ID)
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			// It is deleted while the second of three parts is loaded.
			fake.before = func(_ http.ResponseWriter, r plausibleRecorded, _ int) bool {
				if r.From == "2026-02-01" {
					store.exec(t, set[0])
				}
				return false
			}
			if got := run(); got.Status != StatusPending || got.Progress.CursorDay == nil || *got.Progress.CursorDay != "2026-01-31" {
				t.Fatalf("after the delete: %s %+v", got.Status, got.Progress)
			}
			if n := count(t, store, `select count(*) from imported_day`); n != 31 {
				t.Fatalf("%d days stored, want 31", n)
			}
			fake.before = nil
			seen := len(fake.requests)
			if got := run(); got.Status != StatusPending || len(fake.requests) != seen {
				t.Fatalf("deleted: %s, %d requests", got.Status, len(fake.requests)-seen)
			}
			if ids, err := svc.Recover(ctx); err != nil || len(ids) != 0 {
				t.Fatalf("a start queues %v of a deleted project (%v)", ids, err)
			}
			if n := count(t, store, `select count(*) from import_pulls where credentials is not null`); n != 1 {
				t.Fatal("the key is lost")
			}
			store.exec(t, set[1])
			if ids, err := svc.Waiting(ctx); err != nil || len(ids) != 1 {
				t.Fatalf("restored: %v wait (%v)", ids, err)
			}
			if got := run(); got.Status != StatusCompleted || got.Progress.DoneDays != 74 {
				t.Fatalf("restored: %s %+v", got.Status, got.Progress)
			}
		})
	}
}

// The server queues imports that wait, for example after a restore, by itself.
func TestManagerRunsWaitingPulls(t *testing.T) {
	store, siteID, userID := newImportStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	fake := newPlausibleFake(t, "key-1")
	svc := newTestPullService(t, store, PullOptions{HTTP: PullHTTPOptions{AllowPrivate: true}})
	imp, err := svc.Create(ctx, siteID, orgOfSite(t, store, siteID), userID, plausibleRequest(fake.URL, "2026-01-01", "2026-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(store, 1)
	manager.SetPullRunner(svc)
	manager.waitingEvery = 10 * time.Millisecond
	done := make(chan struct{})
	go func() { _ = manager.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	waitStatus(t, store, imp.ID, StatusCompleted)
}

// GA4 is asked neither for a new access token nor for data.
func TestGA4PullOfADeletedProject(t *testing.T) {
	store, siteID, userID := newImportStore(t)
	ctx := context.Background()
	orgID := orgOfSite(t, store, siteID)
	fake := newGoogleFake(t)
	svc := newTestPullService(t, store, PullOptions{GA4: fake.config(), HTTP: PullHTTPOptions{AllowPrivate: true}})
	connection := ga4Connect(t, svc, fake, userID, orgID, siteID)
	imp, err := svc.Create(ctx, siteID, orgID, userID, PullRequest{Method: MethodGA4API, Property: "properties/123", ConnectionID: connection, From: "2026-01-01", To: "2026-01-02"})
	if err != nil {
		t.Fatal(err)
	}
	store.exec(t, `update sites set deleted_at=now()`)
	if err := store.SetRunning(ctx, imp.ID); err != nil {
		t.Fatal(err)
	}
	seen := fake.total()
	if err := svc.RunPull(ctx, imp.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.Get(ctx, imp.ID); got.Status != StatusPending || fake.total() != seen {
		t.Fatalf("deleted: %s, %d requests", got.Status, fake.total()-seen)
	}
}

func (f *googleFake) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.tokenForms) + len(f.reports)
}
