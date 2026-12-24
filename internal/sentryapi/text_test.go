package sentryapi

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Text that PostgreSQL cannot hold is a mistake of the client, not of the server.
func TestUnstorableText(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	if s, _ := e.json(t, "POST", relBase, token, map[string]any{"version": "1.0"}); s != 201 {
		t.Fatalf("create = %d", s)
	}
	for _, bad := range []string{"%00", "1.0%00", "%ff", "%C3%28"} {
		for _, c := range []struct{ method, path string }{
			{"GET", relBase + bad + "/"}, {"PUT", relBase + bad + "/"}, {"DELETE", relBase + bad + "/"},
			{"GET", relBase + bad + "/commits/"}, {"GET", relBase + bad + "/previous-with-commits/"},
			{"GET", relBase + bad + "/deploys/"}, {"POST", relBase + bad + "/deploys/"},
			{"GET", projBase + "10/releases/" + bad + "/"},
			{"GET", projBase + bad + "/"}, {"GET", "/api/0/organizations/" + bad + "/"},
			{"GET", "/api/0/organizations/" + bad + "/releases/"},
		} {
			if s, _ := e.do(t, c.method, c.path, token, strings.NewReader(`{"environment":"production"}`)); s != 404 {
				t.Errorf("%s %s = %d, want 404", c.method, c.path, s)
			}
		}
		if s, _ := e.do(t, "GET", relBase+"?query="+bad, token, nil); s != 400 {
			t.Errorf("query %s = %d, want 400", bad, s)
		}
	}
	sum := strings.Repeat("a", 40)
	for _, c := range []struct{ method, path, body string }{
		{"POST", relBase, `{"version":"2.0\u0000"}`},
		{"POST", relBase, `{"version":"2.0","ref":"\u0000"}`},
		{"POST", relBase, `{"version":"2.0","url":"\u0000"}`},
		{"PUT", relBase + "1.0/", `{"ref":"\u0000"}`},
		{"PUT", relBase + "1.0/", `{"url":"\u0000"}`},
		{"POST", relBase + "1.0/deploys/", `{"environment":"\u0000"}`},
		{"POST", relBase + "1.0/deploys/", `{"environment":"production","name":"\u0000"}`},
		{"POST", relBase + "1.0/deploys/", `{"environment":"production","url":"\u0000"}`},
		{"POST", "/api/0/organizations/acme/artifactbundle/assemble/", `{"checksum":"` + sum + `","chunks":["` + sum + `"],"version":"\u0000"}`},
		{"POST", "/api/0/organizations/acme/artifactbundle/assemble/", `{"checksum":"` + sum + `","chunks":["` + sum + `"],"dist":"\u0000"}`},
		{"POST", projBase + "10/files/difs/assemble/", `{"` + sum + `":{"name":"\u0000","chunks":["` + sum + `"]}}`},
	} {
		if s, body := e.do(t, c.method, c.path, token, strings.NewReader(c.body)); s != 400 {
			t.Errorf("%s %s %s = %d %s, want 400", c.method, c.path, c.body, s, body)
		}
	}
	// JSON replaces invalid UTF-8 itself.
	if s, _ := e.do(t, "POST", relBase, token, strings.NewReader("{\"version\":\"3.0\xff\"}")); s != 201 {
		t.Errorf("invalid UTF-8 in JSON = %d, want 201", s)
	}
	if got := e.releaseSites(t, "1.0"); len(got) != 0 {
		t.Errorf("sites = %v", got)
	}
}

// Requests that add the same project at the same time add it once.
func TestParallelRequestsAddAProjectOnce(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	for _, version := range []string{"1", "2", "3", "4", "5"} {
		if s, _ := e.json(t, "POST", projBase+"10/releases/", token, map[string]any{"version": version}); s != 201 {
			t.Fatalf("create = %d", s)
		}
		tx, err := e.deps.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		// Hold the release until all of them wait for it, so that they go on together.
		if _, err := tx.Exec(context.Background(), `select 1 from app_releases where version=$1 for update`, version); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				if s, _ := e.do(t, "POST", projBase+"20/releases/", token, strings.NewReader(`{"version":"`+version+`"}`)); s != 208 {
					t.Errorf("add = %d", s)
				}
			})
		}
		for waiting, start := 0, time.Now(); waiting < 3; time.Sleep(5 * time.Millisecond) {
			if time.Since(start) > 30*time.Second {
				t.Fatalf("%d of 3 requests wait", waiting)
			}
			// A transaction sees pg_stat_activity as it was at its first look.
			if _, err := tx.Exec(context.Background(), `select pg_stat_clear_snapshot()`); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(context.Background(), `select count(*) from pg_stat_activity where datname=current_database() and wait_event_type='Lock'`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Rollback(context.Background()); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if got := e.releaseSites(t, version); !slices.Equal(got, []int32{10, 20}) {
			t.Errorf("sites = %v", got)
		}
	}
}
