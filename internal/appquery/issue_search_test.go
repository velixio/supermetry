package appquery_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appquery"
	"supermetry/internal/appquery/search"
	"supermetry/internal/approllup"
	"supermetry/internal/querylimit"
)

const hashSecret = "0123456789abcdef0123456789abcdef"

func userMAC(id string) []byte {
	h := hmac.New(sha256.New, []byte(hashSecret))
	h.Write([]byte(id))
	return h.Sum(nil)
}

// tagged gives the fixture's events tags and users. I1: e1 plan=enterprise by
// 42, e3 plan=free. I2: e5 plan=free by 43, e10 "my key"="a b". I3: e7
// plan=enterprise by a 200-byte id.
func tagged(t *testing.T) (env, func(string) []string) {
	t.Helper()
	e := setup(t)
	ctx := context.Background()
	if _, err := e.f.Pool.Exec(ctx, `insert into app_hash_secrets(site_id, secret) values (7, $1)`, []byte(hashSecret)); err != nil {
		t.Fatal(err)
	}
	for id, v := range map[string]struct {
		tags string
		user []byte
	}{
		"e1": {`{"plan":"enterprise"}`, userMAC("42")}, "e3": {`{"plan":"free"}`, nil}, "e5": {`{"plan":"free"}`, userMAC("43")},
		"e10": {`{"my key":"a b"}`, nil}, "e7": {`{"plan":"enterprise"}`, userMAC(strings.Repeat("u", 128))},
	} {
		if _, err := e.f.Pool.Exec(ctx, `update app_events set tags = $2::jsonb, user_hash = $3 where event_id = $1`, id, v.tags, v.user); err != nil {
			t.Fatal(err)
		}
	}
	return e, func(in string) []string { return names(t, e, full(), in) }
}

func parsed(t *testing.T, in string) *search.Query {
	t.Helper()
	q, err := search.Parse(in)
	if err != nil {
		t.Fatalf("parse %q: %v", in, err)
	}
	return &q
}

// names lists the issues a search finds and checks the bulk-action match agrees.
func names(t *testing.T, e env, f appquery.Filter, in string) []string {
	t.Helper()
	iq := appquery.IssueQuery{Filter: f, Search: parsed(t, in)}
	out, err := e.q.Issues(context.Background(), e.scope, iq)
	if err != nil {
		t.Fatalf("%q: %v", in, err)
	}
	ids, err := e.q.MatchIssues(context.Background(), e.scope, iq, 100)
	if err != nil {
		t.Fatalf("match %q: %v", in, err)
	}
	var got []string
	for _, r := range out.Issues {
		if !slices.Contains(ids, r.ID) {
			t.Errorf("%q: MatchIssues %v lacks listed issue %d", in, ids, r.ID)
		}
		for k, id := range e.f.Issues {
			if id == r.ID {
				got = append(got, k)
			}
		}
	}
	if len(ids) != len(out.Issues) || out.Total != len(out.Issues) {
		t.Errorf("%q: %d matched, %d listed, total %d", in, len(ids), len(out.Issues), out.Total)
	}
	slices.Sort(got)
	return got
}

func TestIssueSearchByTagAndUser(t *testing.T) {
	_, run := tagged(t)
	for _, c := range []struct {
		in   string
		want string
	}{
		{"tag:plan:enterprise", "I1 I3"},
		{"tag:plan:free", "I1 I2"},
		{"tag:plan:enterprise tag:plan:free", "I1"}, // two events of the issue
		{"!tag:plan:enterprise", "I2"},
		{"!tag:plan:enterprise !tag:plan:free", ""},
		{"tag:plan:free !tag:plan:enterprise", "I2"},
		{"!tag:plan:none", "I1 I2 I3"},
		{`tag:"my key":"a b"`, "I2"},
		{"tag:plan:Enterprise", ""},
		{"tag:plan:%", ""},
		{"tag:nope:enterprise", ""},
		{"tag:plan:enterprise is:resolved", "I3"},
		{"user:42", "I1"},
		{"user.id:43", "I2"},
		{"!user:42", "I2 I3"},
		{"user:42 tag:plan:enterprise", "I1"},
		{"user:44", ""},
		{"user:" + strings.Repeat("u", 180), "I3"}, // the intake cuts ids at 128 bytes
	} {
		if got := strings.Join(run(c.in), " "); got != c.want {
			t.Errorf("%q = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestTagAndUserSearchKeepTheRangeFiltersAndSite(t *testing.T) {
	e, _ := tagged(t)
	ctx := context.Background()
	// e1, the only event of user 42, is on 12 November.
	late := appquery.Filter{From: d("2026-11-14"), To: d("2026-11-15")}
	if got := names(t, e, late, "user:42"); len(got) != 0 {
		t.Errorf("user 42 outside the range = %v", got)
	}
	if got := names(t, e, late, "tag:plan:enterprise"); !slices.Equal(got, []string{"I3"}) {
		t.Errorf("tag in the later range = %v", got)
	}
	mac := full()
	mac.Platform = "macos"
	if got := names(t, e, mac, "tag:plan:enterprise"); !slices.Equal(got, []string{"I3"}) {
		t.Errorf("tag on macos = %v", got)
	}
	// Another project of the organisation, with its own secret and events.
	if _, err := e.f.Pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(8,1,'appfix000002','App 2','UTC',90,'app')`); err != nil {
		t.Fatal(err)
	}
	other := e.scope
	other.SiteID = 8
	for _, in := range []string{"tag:plan:enterprise", "user:42", "!user:42"} {
		out, err := e.q.Issues(ctx, other, appquery.IssueQuery{Filter: full(), Search: parsed(t, in)})
		if err != nil || len(out.Issues) != 0 {
			t.Errorf("%q in another project = %v %v", in, out.Issues, err)
		}
	}
	// An erased user is not found any more.
	if _, err := e.f.Pool.Exec(ctx, `update app_events set user_hash = null where user_hash = $1`, userMAC("42")); err != nil {
		t.Fatal(err)
	}
	if got := names(t, e, full(), "user:42"); len(got) != 0 {
		t.Errorf("erased user = %v", got)
	}
}

func TestSearchEventsReturnsTheEventsThatCarryTheTagOrUser(t *testing.T) {
	e, _ := tagged(t)
	for in, want := range map[string]string{
		"tag:plan:enterprise":               "e7 e1",
		"user:42":                           "e1",
		"tag:plan:free !user:43":            "e3",
		"tag:plan:enterprise tag:plan:free": "",
		"tag:plan:none":                     "",
		"release:1.9.0 tag:plan:enterprise": "e1",
	} {
		hits, err := e.q.SearchEvents(context.Background(), e.scope, appquery.IssueQuery{Filter: full(), Search: parsed(t, in)}, 50)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, h := range hits {
			got = append(got, h.EventID)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q = %v, want %q", in, got, want)
		}
	}
}

// A release or environment is found as soon as its first event is stored, and
// the rollup takes over later.
func TestSearchFindsAReleaseBeforeTheRollupRuns(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if _, err := e.f.Pool.Exec(ctx, `
insert into app_events(site_id,ts,received_at,event_id,issue_id,kind,level,release,environment,platform,occurrences,tags)
values (7,'2026-11-15 09:55+00',now(),'fresh',$1,'error','warning','2.0.0','canary','linux',1,'{"process":"gpu"}')`, e.f.Issues["I2"]); err != nil {
		t.Fatal(err)
	}
	terms := []string{"release:2.0.0", "environment:canary", "level:warning", "process:gpu"}
	for _, in := range terms {
		if got := names(t, e, full(), in); !slices.Equal(got, []string{"I2"}) {
			t.Errorf("%q before the rollup = %v", in, got)
		}
		if got := names(t, e, full(), "!"+in); !slices.Equal(got, []string{"I1", "I3"}) {
			t.Errorf("!%s before the rollup = %v", in, got)
		}
	}
	// Several terms at once, one of them only in an older, rolled-up event.
	if got := names(t, e, full(), strings.Join(terms, " ")+" !release:9.9"); !slices.Equal(got, []string{"I2"}) {
		t.Errorf("all terms before the rollup = %v", got)
	}
	if got := names(t, e, full(), "release:2.0.0 !process:gpu"); len(got) != 0 {
		t.Errorf("a term and a negated one of the same event = %v", got)
	}
	if err := approllup.RecomputeDay(ctx, e.f.Pool, 7, d("2026-11-15")); err != nil {
		t.Fatal(err)
	}
	for _, in := range terms {
		if got := names(t, e, full(), in); !slices.Equal(got, []string{"I2"}) {
			t.Errorf("%q after the rollup = %v", in, got)
		}
	}
}

// A session record is not an error event: its tags, user and release must not
// make an issue match, in the tag and user scan, the scan of recent events or
// the event search.
func TestSearchIgnoresSessionRecords(t *testing.T) {
	e, _ := tagged(t)
	if _, err := e.f.Pool.Exec(context.Background(), `
insert into app_events(site_id,ts,received_at,event_id,issue_id,kind,level,release,environment,platform,occurrences,tags,user_hash)
values (7,'2026-11-15 09:55+00',now(),'sess',$1,'session','error','7.7.7','production','linux',1,'{"plan":"vip","process":"gpu"}',$2)`, e.f.Issues["I2"], userMAC("99")); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{"tag:plan:vip", "user:99", "release:7.7.7", "process:gpu"} {
		if got := names(t, e, full(), in); len(got) != 0 {
			t.Errorf("%q matched the session record: %v", in, got)
		}
		if got := names(t, e, full(), "!"+in); !slices.Contains(got, "I2") {
			t.Errorf("!%s left I2 out because of the session record: %v", in, got)
		}
		hits, err := e.q.SearchEvents(context.Background(), e.scope, appquery.IssueQuery{Filter: full(), Search: parsed(t, in)}, 50)
		if err != nil || len(hits) != 0 {
			t.Errorf("%q events = %v %v", in, hits, err)
		}
	}
}

// A search that cannot work is refused at once, also when no place is free.
func TestWrongSearchDoesNotWait(t *testing.T) {
	e := setup(t)
	limit := querylimit.New(1, time.Minute) // one place
	_, done, err := limit.Begin(context.Background(), e.f.Pool)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	parsed, err := search.Parse("assigned:me") // nobody is signed in
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	q, in := e.q.WithLimit(limit), appquery.IssueQuery{Filter: full(), Search: &parsed}
	for name, read := range map[string]func() error{
		"list":   func() error { _, err := q.Issues(ctx, e.scope, in); return err },
		"match":  func() error { _, err := q.MatchIssues(ctx, e.scope, in, 10); return err },
		"events": func() error { _, err := q.SearchEvents(ctx, e.scope, in, 10); return err },
	} {
		if err := read(); !errors.Is(err, appquery.ErrInvalid) {
			t.Errorf("%s = %v, want an invalid search", name, err)
		}
	}
}
