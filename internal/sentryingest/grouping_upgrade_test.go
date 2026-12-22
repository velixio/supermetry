package sentryingest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appingest"
	"supermetry/internal/apprules"
	"supermetry/internal/db"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

const groupingV2File = "testdata/grouping-v2.json"

// groupingCases runs every event fixture through the normaliser: as it is,
// with an SDK fingerprint and a project rule that extend the default key, with
// a rule on the frame path, and (one minified frame) through a source map.
func groupingCases(t *testing.T) map[string]appingest.Event {
	t.Helper()
	compile := func(r apprules.GroupingRule) sites.Site {
		m, err := apprules.CompileGrouping([]apprules.GroupingRule{r})
		if err != nil {
			t.Fatal(err)
		}
		site := testSite()
		site.App.Rules = &apprules.Set{Grouping: m}
		return site
	}
	variants := map[string]struct {
		site sites.Site
		fp   []string
	}{
		"":              {site: testSite()},
		"+fingerprint":  {site: testSite(), fp: []string{"{{ default }}", "tenant-x"}},
		"+default-rule": {site: compile(apprules.GroupingRule{Matcher: "error_type", Value: "*", Fingerprint: "{{ default }}-acme"})},
		"+path-rule":    {site: compile(apprules.GroupingRule{Matcher: "path", Value: "*app*", Fingerprint: "app-files"})},
	}
	out := map[string]appingest.Event{}
	for _, f := range loadFixtures(t) {
		for _, it := range eventItems(f) {
			for suffix, v := range variants {
				payload := it.Payload
				if v.fp != nil {
					var m map[string]any
					if err := json.Unmarshal(payload, &m); err != nil {
						t.Fatal(err)
					}
					m["fingerprint"] = v.fp
					payload, _ = json.Marshal(m)
				}
				ev, body, err := Normalise(payload, fixtureCtx(f), v.site, testNow)
				if err != nil {
					t.Fatalf("%s: %v", f.Name, err)
				}
				applyRow(&ev, body.Row)
				out[f.Name+suffix] = ev
			}
		}
	}
	// Errors without a stack group by their text, with its numbers and white
	// space normalised.
	for name, payload := range map[string]string{
		"text/exception": `{"exception":[{"type":"OrderError","value":"Order 12  failed\nafter 350 ms"}]}`,
		"text/message":   `{"message":"Order 12  failed\nafter 350 ms"}`,
	} {
		ev, body := normalise(t, payload)
		applyRow(&ev, body.Row)
		out[name] = ev
	}
	v := loadVite(t)
	store, blobs := newFakeArtifacts(), newMemBlobs()
	blobs.files["k"] = v.mapBytes
	store.addDebug(42, v.debugID, "k")
	s, col := newSymb(t, store, blobs)
	ev, body := jsEvent(t, v, "https://shop.example.com/assets/app.js", "1.0.0", v.debugID)
	applyRow(&ev, body.Row)
	out["vite/minified"] = ev
	s.Submit(ev, body, nil)
	out["vite/symbolicated"], _ = col.wait(t)
	return out
}

func groupingKeys(ev appingest.Event) []string {
	return []string{ev.Fingerprint, ev.GroupingAlias}
}

// TestUpgradeKeepsVersion2Keys compares with the keys the release before
// grouping version 3 computed for the same payloads (recorded in the file by
// that code): an event must still carry its old key, as its own or as an
// alias, or its existing issue would stop receiving it.
func TestUpgradeKeepsVersion2Keys(t *testing.T) {
	raw, err := os.ReadFile(groupingV2File)
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]string
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	cases := groupingCases(t)
	for name, key := range old {
		ev, ok := cases[name]
		if !ok {
			t.Errorf("%s: recorded, but not run", name)
		} else if !slices.Contains(groupingKeys(ev), key) {
			t.Errorf("%s: the version 2 key %s is lost; keys %v", name, key, groupingKeys(ev))
		}
	}
}

// TestUpgradeWithExistingIssues fills a database with the issues the previous
// release made for these payloads, in every state and some merged, then sends
// the payloads again. Each event must land on its old issue (or the issue it
// was merged into) and no issue may appear.
func TestUpgradeWithExistingIssues(t *testing.T) {
	ctx := context.Background()
	pool := groupingDB(t)
	raw, err := os.ReadFile(groupingV2File)
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]string
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	var target int64
	if err := pool.QueryRow(ctx, `insert into app_issues(site_id,fingerprint,kind,first_seen,last_seen,grouping_version) values (42,'target','error',$1,$1,2) returning id`, testNow).Scan(&target); err != nil {
		t.Fatal(err)
	}
	home := map[string]int64{} // old fingerprint to the issue its events belong to
	statuses := []string{"open", "resolved", "ignored", "regressed", "merged"}
	for _, fp := range old {
		if _, ok := home[fp]; ok {
			continue
		}
		status, into := statuses[len(home)%len(statuses)], any(nil)
		if status == "merged" {
			status, into = "open", target
		}
		var id int64
		if err := pool.QueryRow(ctx, `insert into app_issues(site_id,fingerprint,kind,first_seen,last_seen,grouping_version,status,merged_into)
values (42,$1,'error',$2,$2,2,$3,$4) returning id`, fp, testNow, status, into).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if into != nil {
			id = target
		}
		home[fp] = id
	}

	in := appingest.NewIntake(appingest.Config{})
	want := map[string][]int64{}
	n, v3 := 0, 0
	for name, ev := range groupingCases(t) {
		if _, recorded := old[name]; !recorded {
			continue // a fixture newer than version 3
		}
		n++
		ev.ID = fmt.Sprintf("%032x", n)
		if ev.GroupingVersion == appingest.GroupingVersionV3 {
			v3++
		}
		if res := in.Accept(testSite(), "k", testNow, ev); res.Reason != "" {
			t.Fatalf("%s: %+v", name, res)
		}
		want[ev.ID] = []int64{home[old[name]]}
		// A project rule on a frame path now also matches a thread's frames. When
		// the rule's own issue exists too, the older of the two takes the event.
		if own, ok := home[ev.Fingerprint]; ok && own != home[old[name]] {
			if !strings.HasSuffix(name, "+path-rule") {
				t.Errorf("%s: two old issues fit", name)
			}
			want[ev.ID] = append(want[ev.ID], own)
		}
	}
	if v3 < 10 {
		t.Fatalf("only %d version 3 events: the test proves little", v3)
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if err := appingest.NewWriter(pool, in, appingest.WriterConfig{}).Run(done); err != nil {
		t.Fatal(err)
	}
	var issues int
	if err := pool.QueryRow(ctx, `select count(*) from app_issues`).Scan(&issues); err != nil || issues != len(home)+1 {
		t.Fatalf("%d issues, want %d (%v)", issues, len(home)+1, err)
	}
	rows, err := pool.Query(ctx, `select event_id, issue_id from app_events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var id string
		var issue int64
		if err := rows.Scan(&id, &issue); err != nil {
			t.Fatal(err)
		}
		seen++
		if !slices.Contains(want[id], issue) {
			t.Errorf("event %s on issue %d, want %v", id, issue, want[id])
		}
	}
	if rows.Err() != nil || seen != n {
		t.Fatalf("%d events stored, want %d (%v)", seen, n, rows.Err())
	}
}

func groupingDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(42,1,'appsite00042','App','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	return pool
}

// TestLateSourceMapDoesNotMergeErrors stores an error from before the source
// map, then errors with the same text from three functions of the bundle.
func TestLateSourceMapDoesNotMergeErrors(t *testing.T) {
	ctx := context.Background()
	pool := groupingDB(t)
	v := loadVite(t)
	js, err := os.ReadFile(viteDir + "app.js")
	if err != nil {
		t.Fatal(err)
	}
	store, blobs := newFakeArtifacts(), newMemBlobs()
	blobs.files["k"] = v.mapBytes
	s, col := newSymb(t, store, blobs, func(c *SymbolicatorConfig) { c.LookupTTL = -1 })
	in := appingest.NewIntake(appingest.Config{})
	send := func(at string) string {
		v := v
		if v.col = strings.Index(string(js), at); v.col < 0 {
			t.Fatalf("%s is not in the bundle", at)
		}
		ev, body := jsEvent(t, v, "https://shop.example.com/assets/app-BcD3f9a1.js", "1.0.0", v.debugID)
		applyRow(&ev, body.Row)
		s.Submit(ev, body, nil)
		got, _ := col.wait(t)
		if res := in.Accept(testSite(), "k", testNow, got); res.Reason != "" {
			t.Fatalf("%+v", res)
		}
		return got.Symbolication
	}
	places := []string{"r+=n.price", "throw new Error(\"cart", "return d(t)"}
	for _, want := range []string{"missing", "ok"} {
		for _, at := range places {
			if got := send(at); got != want {
				t.Fatalf("%s: symbolication %q, want %q", at, got, want)
			}
		}
		store.addDebug(42, v.debugID, "k")
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if err := appingest.NewWriter(pool, in, appingest.WriterConfig{}).Run(done); err != nil {
		t.Fatal(err)
	}
	var counts []int64
	if err := pool.QueryRow(ctx, `select array_agg(event_count order by id) from app_issues`).Scan(&counts); err != nil {
		t.Fatal(err)
	}
	slices.Sort(counts)
	if !slices.Equal(counts, []int64{1, 1, 1, 3}) {
		t.Fatalf("events per issue %v, want the three from before the map together and one issue for each function", counts)
	}
}
