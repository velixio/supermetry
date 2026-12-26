package appquery_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"supermetry/internal/appquery"
)

// plainBreakdowns counts every breakdown with a statement of its own and
// count(distinct), the plain way to say what the numbers mean.
func plainBreakdowns(t *testing.T, e env, issue int64, from, to time.Time, f appquery.Filter) map[string][]appquery.Breakdown {
	t.Helper()
	ctx := context.Background()
	out := map[string][]appquery.Breakdown{}
	const where = ` where site_id = $1 and ts >= $2 and ts < $3 and ($4 = '' or release = $4) and ($5 = '' or environment = $5) and ($6 = '' or platform = $6) and issue_id = $7`
	args := []any{e.scope.SiteID, from, to, f.Release, f.Environment, f.Platform, issue}
	read := func(name, sql string, args ...any) {
		rows, err := e.f.Pool.Query(ctx, sql, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out[name] = []appquery.Breakdown{}
		for rows.Next() {
			var b appquery.Breakdown
			if err := rows.Scan(&b.Value, &b.Events, &b.Users); err != nil {
				t.Fatal(err)
			}
			out[name] = append(out[name], b)
		}
		if rows.Err() != nil {
			t.Fatal(rows.Err())
		}
	}
	for _, dim := range []string{"release", "platform", "os_version", "arch", "device_class", "environment"} {
		read(dim, `select `+dim+`, sum(occurrences), count(distinct install_hash) from app_events`+where+` and `+dim+` <> '' group by 1 order by 2 desc, 1 limit 10`, args...)
	}
	rows, err := e.f.Pool.Query(ctx, `select distinct key from app_events, jsonb_object_keys(tags) key`+where+` order by key limit 50`, args...)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	for _, key := range keys {
		read("tag:"+key, `select tags->>$8, sum(occurrences), count(distinct install_hash) from app_events`+where+` and tags ? $8 group by 1 order by 2 desc, 1 limit 10`, append(args[:7:7], key)...)
	}
	return out
}

func TestIssueBreakdownsEqualPlainCounts(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	var issues []int64
	for i := range 3 {
		var id int64
		if err := e.f.Pool.QueryRow(ctx, `insert into app_issues(site_id,fingerprint,title,kind,first_seen,last_seen) values($1,$2,'t','error',$3,$3) returning id`,
			e.f.SiteID, fmt.Sprintf("breakdown-%d", i), d("2026-11-12")).Scan(&id); err != nil {
			t.Fatal(err)
		}
		issues = append(issues, id)
	}
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 1))
	pick := func(name string, n int) string {
		if v := r.IntN(n + 1); v > 0 {
			return fmt.Sprintf("%s%d", name, v)
		}
		return ""
	}
	// Issue 0 has few combinations and rare keys, issue 1 has tags of its own
	// in every event, issue 2 has more keys than the answer.
	for i := range 3000 {
		which := i % 3
		tags := map[string]string{}
		if r.IntN(10) > 0 {
			tags["gpu"] = pick("g", 14)
			tags["Locale"] = pick("ä", 3)
		}
		switch which {
		case 0:
			if r.IntN(20) == 0 {
				tags[pick("rare", 4)] = "Ünicode \"value\""
			}
		case 1:
			tags["request"] = fmt.Sprintf("r%d", i)
		case 2:
			for range 3 {
				tags[pick("key", 70)] = pick("v", 12)
			}
		}
		var install []byte
		if r.IntN(8) > 0 {
			install = []byte(pick("install", 90))
		}
		at := d("2026-11-11").Add(time.Duration(r.IntN(6*24*3600)) * time.Second)
		if _, err := e.f.Pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,issue_id,kind,level,release,environment,platform,os_version,arch,device_class,occurrences,install_hash,tags)
values($1,$2,$2,$3,$4,'error','error',$5,$6,$7,$8,$9,$10,$11,$12,$13)`, e.f.SiteID, at, fmt.Sprintf("breakdown-%d", i), issues[which],
			pick("1.", 13), pick("env", 2), pick("p", 3), pick("10.", 25), pick("arch", 2), pick("class", 1), 1+r.IntN(3), install, tags); err != nil {
			t.Fatal(err)
		}
	}
	for _, sample := range []int{10000, 100} { // with 100, issue 1 counts its tags value by value
		restore := appquery.SetTagSample(sample)
		defer restore()
		for _, zone := range []string{"UTC", "Asia/Kathmandu", "America/St_Johns"} {
			loc, err := time.LoadLocation(zone)
			if err != nil {
				t.Fatal(err)
			}
			scope := e.scope
			scope.TZ = loc
			for _, f := range []appquery.Filter{{}, {Release: "1.3"}, {Environment: "env1", Platform: "p2"}, {Release: "none"}} {
				f.From, f.To = d("2026-11-12"), d("2026-11-14")
				from := time.Date(2026, 11, 12, 0, 0, 0, 0, loc)
				to := time.Date(2026, 11, 15, 0, 0, 0, 0, loc)
				for n, issue := range issues {
					det, err := e.q.Issue(ctx, scope, issue, f)
					if err != nil {
						t.Fatal(err)
					}
					want := plainBreakdowns(t, e, issue, from, to, f)
					if f == (appquery.Filter{From: f.From, To: f.To}) && len(want["release"]) != 10 {
						t.Fatalf("the data has only %d releases", len(want["release"]))
					}
					if !reflect.DeepEqual(det.Breakdowns, want) {
						t.Errorf("sample %d, %s, %+v, issue %d:\n got %v\nwant %v", sample, zone, f, n, det.Breakdowns, want)
					}
				}
			}
		}
		restore()
	}
}

// All statements of a request share a transaction, and only the breakdowns
// want these settings.
func TestIssueBreakdownsSetThePlannerBack(t *testing.T) {
	e := setup(t)
	before, after, err := e.q.PlannerSettings(context.Background(), e.scope, 1, full())
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Errorf("settings before %q, after %q", before, after)
	}
}
