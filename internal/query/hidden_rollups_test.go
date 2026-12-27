package query_test

import (
	"context"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/query"
	"supermetry/internal/testpg"
)

// The names of the visits in rollupDays. Those with "rare" have fewer than five visitors in the 7 days
// that count for each of the first days, the others many. "/a rare page", which only one visitor opens,
// stays: a page needs no number of visitors but for a long number. "/new/12345678" has one on 1 October
// and many on the days after it.
var (
	rollupSources   = []string{"", "google", "google", "news", "news", "rare source", "another rare source", "ann@example.com", "Other"}
	rollupCampaigns = []string{"", "spring", "spring", "rare campaign", "order 12345678"}
	rollupMediums   = []string{"", "cpc", "cpc", "bob%40example.com", "a rare medium"}
	rollupPages     = []string{"/", "/", "/pricing", "/blog", "/user/ann@example.com", "/product/12345678"}
)

const hiddenInRollups = `(kind=0 and value in ('/user/ann@example.com','/orders/87654321')) or (kind=2 and value in ('rare source','another rare source','ann@example.com'))
	or (kind=3 and value='bob%40example.com') or (kind=4 and value in ('rare campaign','order 12345678'))`

// rollupDays has a project with visits on the first four days of October 2026, and closes the whole month.
// Visitors come more than once, with other names, pages, countries and browsers each time. On the
// days of replaced, the raw rows have "Other" for the names that a removed day must not keep:
// closing such a day gives what the mark has to leave.
func rollupDays(t *testing.T, replaced ...string) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, day("2026-10-01"), day("2026-10-31")); err != nil {
		t.Fatal(err)
	}
	detailExec(t, pool, `insert into orgs(name,slug) values ('names','names')`)
	detailExec(t, pool, `insert into sites(id,org_id,public_id,name,timezone,retention_class,slug) overriding system value select 1,id,'names0000001','names','UTC',7,'names' from orgs`)
	id := func(kind dict.Kind, name string) (id int32) {
		if name != "" {
			if err := pool.QueryRow(ctx, `insert into dict(kind,value) values ($1,$2) on conflict (kind,value) do update set value=excluded.value returning id`, kind, name).Scan(&id); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	random := rand.New(rand.NewPCG(1, 2))
	pick := func(names []string) string { return names[random.IntN(len(names))] }
	session := 0
	for on := 1; on <= 4; on++ {
		for range 160 {
			session++
			visitor := on*1000 + random.IntN(60)
			source, campaign := pick(rollupSources), pick(rollupCampaigns)
			if strings.Contains(source+campaign, "rare") {
				visitor = 1 + random.IntN(4)
			}
			at := time.Date(2026, 10, on, 8, 0, random.IntN(40000), 0, time.UTC)
			var pages []int32
			for range random.IntN(5) {
				pages = append(pages, id(dict.Path, pick(rollupPages)))
			}
			if visitor == 1 {
				pages = append(pages, id(dict.Path, "/orders/87654321"), id(dict.Path, "/a rare page"))
			}
			if on > 1 && session%4 == 0 || visitor == 2 {
				pages = append(pages, id(dict.Path, "/new/12345678"))
			}
			entry, exit := int32(0), int32(0)
			if len(pages) > 0 {
				entry, exit = pages[0], pages[len(pages)-1]
			}
			events, engagement := random.IntN(2), 0
			if len(pages) == 0 {
				events = 1
			}
			country, browser, device := []string{"DE", "US"}[random.IntN(2)], 1+random.IntN(2), random.IntN(2)
			tagged := pick(rollupSources[:5])
			if random.IntN(2) == 0 {
				tagged = source
			}
			attribution := []any{id(dict.Source, source), id(dict.Source, tagged), id(dict.Medium, pick(rollupMediums)), id(dict.Campaign, campaign), country, browser, device}
			event := func(after, kind int, name, path int32, engaged int, scroll int) {
				detailExec(t, pool, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,engagement_ms,scroll_pct,source_id,utm_source_id,utm_medium_id,campaign_id,country,browser_id,device)
					values (1,7,$1::date,$1::timestamptz+$2*interval '1 second',$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`, append([]any{at, after, visitor, session, kind, name, path, engaged, scroll}, attribution...)...)
			}
			for index, page := range pages {
				event(10*index, 0, 0, page, 0, 0)
				if random.IntN(3) > 0 {
					engaged := 100 * (1 + random.IntN(50))
					event(10*index+5, 2, 0, page, engaged, 10*random.IntN(10))
					engagement += engaged
				}
			}
			if events > 0 {
				event(60, 1, id(dict.EventName, "click"), exit, 0, 0)
			}
			detailExec(t, pool, `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events,engagement_ms,bounce,source_id,utm_source_id,utm_medium_id,campaign_id,country,browser_id,device)
				values (1,7,$1,$2,$3::timestamptz,$3::timestamptz+$4*interval '1 second',$3::date,$5,$6,$7,$8,$9,$7=1 and $8=0,$10,$11,$12,$13,$14,$15,$16)`,
				append([]any{session, visitor, at, 60 * events, entry, exit, len(pages), events, engagement}, attribution...)...)
		}
	}
	for _, on := range replaced {
		detailExec(t, pool, `insert into dict(kind,value) select kind,'Other' from generate_series(0,4) kind where kind<>1 on conflict do nothing`)
		for kind, columns := range map[dict.Kind]string{dict.Path: "path_id", dict.Source: "source_id utm_source_id", dict.Medium: "utm_medium_id", dict.Campaign: "campaign_id"} {
			for _, column := range strings.Fields(columns) {
				replace := func(table, column string) {
					detailExec(t, pool, `update `+table+` set `+column+`=(select id from dict where kind=$1 and value='Other')
						where local_day=$2 and `+column+` in (select id from dict where kind=$1 and (`+hiddenInRollups+`))`, kind, day(on))
				}
				replace("events", column)
				if kind == dict.Path {
					replace("sessions", "entry_path")
					replace("sessions", "exit_path")
				} else {
					replace("sessions", column)
				}
			}
		}
	}
	if _, err := closer.NewRollupBackfill(pool, query.CurrentRollupLayout(), nil).Run(ctx); err != nil {
		t.Fatal(err)
	}
	for n := range 31 {
		closeDayOf(t, pool, day("2026-10-01").AddDate(0, 0, n))
	}
	return pool
}

func closeDayOf(t *testing.T, pool *pgxpool.Pool, on time.Time) {
	t.Helper()
	if _, err := closer.CloseDay(t.Context(), pool, []int32{1}, on); err != nil {
		t.Fatal(err)
	}
}

// rollupsOf is everything that the rollups have, with the names and not their ids.
func rollupsOf(t *testing.T, pool *pgxpool.Pool) (all string) {
	t.Helper()
	const name = `coalesce((select value from dict d where d.id=r.value_id and d.kind=case when r.dim in (1,7,8) then 0 when r.dim in (2,11) then 2 when r.dim=17 then 3 when r.dim=18 then 4 end),r.value_id::text)`
	if err := pool.QueryRow(t.Context(), `select string_agg(line,E'\n' order by line collate "C") from (
		select 'day '||r::text as line from rollup_day r
		union all select 'visitors '||r::text from visitor_day r
		union all select concat_ws(' ','names',day,dim,`+name+`,(to_jsonb(r)-'value_id')::text) from rollup_day_dim r
		union all select concat_ws(' ','block',k,start_day,dim,`+name+`,(to_jsonb(r)-'value_id')::text) from rollup_block_dim r
		union all select concat_ws(' ','month',month,dim,`+name+`,(to_jsonb(r)-'value_id')::text) from rollup_month_dim r
		union all select 'done '||r::text from rollup_block_done r
		union all select concat_ws(' ','cube',day,coalesce((select value from dict d where d.kind=2 and d.id=r.source_id),''),(to_jsonb(r)-'source_id')::text) from cube_day r
	) l`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	return all
}

func sameRollups(t *testing.T, what, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	has := func(text string) map[string]bool {
		lines := map[string]bool{}
		for line := range strings.Lines(text) {
			lines[strings.TrimSpace(line)] = true
		}
		return lines
	}
	shown := 0
	for sign, pair := range map[string][2]map[string]bool{"only now ": {has(got), has(want)}, "only wanted ": {has(want), has(got)}} {
		for line := range pair[0] {
			if !pair[1][line] && shown < 20 {
				shown++
				t.Log(sign + line)
			}
		}
	}
	t.Errorf("%s: the rollups are not as wanted", what)
}

func differingRollups(t *testing.T, pool *pgxpool.Pool, engine *query.Engine, on string) []string {
	t.Helper()
	found, err := closer.DifferingTotals(t.Context(), pool, 1, day(on), func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountDetailTotals(ctx, tx, 1, day(on))
	})
	if err != nil {
		t.Fatal(err)
	}
	return found.Differ
}

// The mark leaves in every rollup what closing the day would have given if the visits had never had
// the names, and nothing brings the names back but taking back the mark.
func TestMarkHidesNamesInRollups(t *testing.T) {
	pool := rollupDays(t)
	engine := detailEngine(t, pool, revenueGoalLookup{})
	before := rollupsOf(t, pool)
	one, both := rollupsOf(t, rollupDays(t, "2026-10-01")), rollupsOf(t, rollupDays(t, "2026-10-01", "2026-10-02"))
	if before == one || one == both {
		t.Fatal("the fixture has no names to hide")
	}
	ask := func(by string, metrics []api.Metric, filters ...api.Filter) api.QueryResponse {
		t.Helper()
		request := queryRequestRange("2026-10-01", "2026-10-04", []string{by}, filters)
		request.Metrics = metrics
		return mustQuery(t, detailEngine(t, pool, revenueGoalLookup{}), request)
	}
	reports := map[string]func() api.QueryResponse{
		"source":       func() api.QueryResponse { return ask("source", []api.Metric{api.Visitors, api.Visits}) },
		"utm_source":   func() api.QueryResponse { return ask("utm_source", []api.Metric{api.Visitors, api.Visits}) },
		"utm_medium":   func() api.QueryResponse { return ask("utm_medium", []api.Metric{api.Visitors, api.Visits}) },
		"utm_campaign": func() api.QueryResponse { return ask("utm_campaign", []api.Metric{api.Visitors, api.Visits}) },
		"page":         func() api.QueryResponse { return ask("page", []api.Metric{api.Visitors, api.Pageviews}) },
		"entry":        func() api.QueryResponse { return ask("entry", []api.Metric{api.Visitors, api.Visits}) },
		"exit":         func() api.QueryResponse { return ask("exit", []api.Metric{api.Visitors, api.Visits}) },
		"countries of a source": func() api.QueryResponse {
			return ask("country", []api.Metric{api.Visits}, api.Filter{Dimension: "source", Operator: api.Is, Values: []string{"google"}})
		},
	}
	totals := map[string]string{}
	for name, report := range reports {
		response := report()
		if response.Meta.NamesGrouped != nil {
			t.Errorf("%s says before the mark that names share a row", name)
		}
		response.Rows, response.NextCursor = nil, nil
		totals[name] = answerOf(t, response)
	}

	// It is tried before the mark, which changes nothing.
	writeNames(t, pool, engine, "2026-10-01")
	if differ := differingRollups(t, pool, engine, "2026-10-01"); len(differ) > 0 {
		t.Errorf("%v differ", differ)
	}
	sameRollups(t, "compared", rollupsOf(t, pool), before)

	// A server that stops at the end of the mark leaves no part of it.
	detailExec(t, pool, `create function stop() returns trigger language plpgsql as $$ begin raise exception 'stopped'; end $$;
		create trigger stop before insert on detail_removal_day for each row execute function stop()`)
	version, err := engine.WriteDetailTotals(t.Context(), 1, day("2026-10-01"))
	if err != nil {
		t.Fatal(err)
	}
	if err := closer.MarkDetailsRemoved(t.Context(), pool, query.CurrentRollupLayout(), 1, day("2026-10-01"), version, closer.Marker{By: "test"}); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("the mark says %v", err)
	}
	sameRollups(t, "stopped", rollupsOf(t, pool), before)
	detailExec(t, pool, `drop trigger stop on detail_removal_day`)

	markDetails(t, pool, engine, "2026-10-01")
	sameRollups(t, "marked", rollupsOf(t, pool), one)
	var left, differ int
	if err := pool.QueryRow(t.Context(), `select count(*) from detail_totals_day where kind='hidden_name'`).Scan(&left); err != nil || left > 0 {
		t.Errorf("%d hidden names are still noted, %v", left, err)
	}
	// The stored totals hide the same names, so they have the same rows.
	if err := pool.QueryRow(t.Context(), `with rollups as (
		select case dim when 11 then 'utm_source' when 17 then 'utm_medium' else 'utm_campaign' end as kind, d.value as key, visitors::bigint, visits::bigint, pageviews::bigint, bounces::bigint, duration_ms, engagement_ms
		from rollup_day_dim r join dict d on d.id=r.value_id and d.kind=case dim when 11 then 2 when 17 then 3 else 4 end where day='2026-10-01' and dim in (11,17,18)
	), stored as (
		select kind, key, visitors, visits, pageviews, bounces, duration_ms, engagement_ms from detail_totals_day where kind in ('utm_source','utm_medium','utm_campaign') and key<>''
	) select count(*) from ((table rollups except all table stored) union all (table stored except all table rollups)) d`).Scan(&differ); err != nil || differ > 0 {
		t.Errorf("%d rows of the stored totals are not as in the rollups, %v", differ, err)
	}
	for name, report := range reports {
		response := report()
		if response.Meta.NamesGrouped == nil || !*response.Meta.NamesGrouped {
			t.Errorf("%s does not say that names share a row", name)
		}
		for _, row := range response.Rows {
			if page := row["page"]; page == "/a rare page" || page == "/product/12345678" || page == "/new/12345678" {
				left++
			}
		}
		response.Rows, response.NextCursor, response.Meta.NamesGrouped = nil, nil, nil
		if got := answerOf(t, response); got != totals[name] {
			t.Errorf("%s has the totals\n%s\nbefore\n%s", name, got, totals[name])
		}
	}
	if left != 3 {
		t.Errorf("%d of 3 pages that stay have a row of their own", left)
	}

	// What counts days again leaves the marked one alone, and the sums that hold it.
	if _, err := closer.RecomputeRollups(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	closeDayOf(t, pool, day("2026-10-01"))
	closeDayOf(t, pool, day("2026-10-02"))
	sameRollups(t, "rebuilt", rollupsOf(t, pool), one)

	if again, err := closer.UnmarkDetails(t.Context(), pool, 1, day("2026-10-01")); err != nil || again {
		t.Fatalf("unmark: %v, %v", again, err)
	}
	sameRollups(t, "taken back", rollupsOf(t, pool), before)

	// One day without its visits, one that is only marked, and two that keep their names.
	removeDetails(t, pool, engine, "2026-10-01")
	closeDayOf(t, pool, day("2026-10-02"))
	sameRollups(t, "removed", rollupsOf(t, pool), one)
	markDetails(t, pool, engine, "2026-10-02")
	sameRollups(t, "both", rollupsOf(t, pool), both)
	closeDayOf(t, pool, day("2026-10-03"))
	sameRollups(t, "a day between them closed again", rollupsOf(t, pool), both)
	if _, err := closer.UnmarkDetails(t.Context(), pool, 1, day("2026-10-02")); err != nil {
		t.Fatal(err)
	}
	sameRollups(t, "the second taken back", rollupsOf(t, pool), one)
}

// A person has accepted totals that the visits do not have. The names go all the same, no number is lost,
// and taking back the mark does not put the numbers of the visits in place of the accepted ones.
func TestMarkHidesNamesInAcceptedRollups(t *testing.T) {
	pool := rollupDays(t)
	engine := detailEngine(t, pool, revenueGoalLookup{})
	detailExec(t, pool, `insert into dict(kind,value) values (2,'gone'),(2,'gone but common')`)
	// Two names whose visits are lost, one of them with many visitors, and more visits of a rare one.
	detailExec(t, pool, `insert into rollup_day_dim(site_id,day,dim,value_id,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n)
		select 1,'2026-10-01',2,id,case value when 'gone' then 2 else 9 end,10,20,0,0,0,0,0 from dict where value like 'gone%'`)
	detailExec(t, pool, `update rollup_day_dim set visits=visits+7 where day='2026-10-01' and dim=2 and value_id=(select id from dict where kind=2 and value='rare source')`)
	// The same for pages with a long number, and fewer visitors than there were of a common one.
	detailExec(t, pool, `insert into dict(kind,value) values (0,'/gone/12345678'),(0,'/gone but common/12345678')`)
	detailExec(t, pool, `insert into rollup_day_dim(site_id,day,dim,value_id,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n)
		select 1,'2026-10-01',dim,id,case value when '/gone/12345678' then 2 else 9 end,10,20,0,0,0,0,0 from dict, unnest(array[1,7,8]) dim where value like '/gone%'`)
	detailExec(t, pool, `update rollup_day_dim set visitors=1 where day='2026-10-01' and dim in (1,7,8) and value_id=(select id from dict where kind=0 and value='/product/12345678')`)
	sum := func() (visits int64, names string) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select sum(visits), string_agg(value,',' order by value collate "C") from rollup_day_dim join dict on id=value_id and kind=2 where day='2026-10-01' and dim=2`).Scan(&visits, &names); err != nil {
			t.Fatal(err)
		}
		return visits, names
	}
	visits, _ := sum()
	version, err := engine.WriteDetailTotals(t.Context(), 1, day("2026-10-01"))
	if err != nil {
		t.Fatal(err)
	}
	mark := func(accept ...string) error {
		return closer.MarkDetailsRemoved(t.Context(), pool, query.CurrentRollupLayout(), 1, day("2026-10-01"), version, closer.Marker{By: "test", Accept: accept})
	}
	if err := mark(); err != closer.StoredDiffer {
		t.Fatalf("without a decision the mark says %v", err)
	}
	if now, names := sum(); now != visits || !strings.Contains(names, "rare source") {
		t.Fatalf("a refused mark has changed the names: %s", names)
	}
	if err := mark("rollup_day_dim"); err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"marked", "taken back"} {
		if now, names := sum(); now != visits || names != "Other,gone but common,google,news" {
			t.Errorf("%s: %d visits of %s, want %d", when, now, names, visits)
		}
		var pages string
		if err := pool.QueryRow(t.Context(), `select string_agg(value||' '||dims,',' order by value collate "C") from (
			select value, count(*) as dims from rollup_day_dim join dict on id=value_id and kind=0 where day='2026-10-01' and dim in (1,7,8) and value ~ 'gone|product|Other' group by value) p`).Scan(&pages); err != nil {
			t.Fatal(err)
		}
		if pages != "/gone but common/12345678 3,/product/12345678 3,Other 3" {
			t.Errorf("%s: the pages are %s", when, pages)
		}
		if when == "marked" {
			if _, err := closer.UnmarkDetails(t.Context(), pool, 1, day("2026-10-01")); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// The same if the accepted numbers of two names differ and their sum does not.
func TestMarkKeepsAcceptedNamesWhenTakenBack(t *testing.T) {
	pool := rollupDays(t)
	engine := detailEngine(t, pool, revenueGoalLookup{})
	detailExec(t, pool, `update rollup_day_dim r set visits=visits+case value when 'news' then 1 else -1 end from dict d
		where d.id=value_id and d.kind=2 and d.value in ('news','google') and day='2026-10-01' and dim=2`)
	const date = "2026-10-01"
	check := func(when string, grouped bool) {
		t.Helper()
		for _, by := range []string{"source", "page", "utm_campaign"} {
			request := queryRequestRange(date, date, []string{by}, nil)
			request.Metrics = []api.Metric{api.Visits}
			flag := mustQuery(t, detailEngine(t, pool, revenueGoalLookup{}), request).Meta.NamesGrouped
			if (flag != nil && *flag) != grouped {
				t.Errorf("%s: %s grouped should be %v", when, by, grouped)
			}
		}
	}
	var marked string
	for _, when := range []string{"first", "second"} {
		version, err := engine.WriteDetailTotals(t.Context(), 1, day(date))
		if err != nil {
			t.Fatal(err)
		}
		if when == "second" {
			check("written again", true)
			if differ := differingRollups(t, pool, engine, date); slices.Contains(differ, "detail_totals_day") {
				t.Errorf("the grouping note made the totals differ: %v", differ)
			}
		}
		if err := closer.MarkDetailsRemoved(t.Context(), pool, query.CurrentRollupLayout(), 1, day(date), version, closer.Marker{By: "test", Accept: []string{"rollup_day_dim"}}); err != nil {
			t.Fatal(err)
		}
		check(when+" mark", true)
		if when == "first" {
			marked = rollupsOf(t, pool)
		} else {
			sameRollups(t, "marked again", rollupsOf(t, pool), marked)
		}
		if _, err := closer.UnmarkDetails(t.Context(), pool, 1, day(date)); err != nil {
			t.Fatal(err)
		}
		sameRollups(t, when+" taken back", rollupsOf(t, pool), marked)
		check(when+" taken back", true)
		if err := closer.DeleteUnmarkedTotals(t.Context(), pool, 1); err != nil {
			t.Fatal(err)
		}
		check("totals deleted", true)
	}
	if _, manifest := exportFiles(t, pool, date, date); !manifest.NamesGrouped || manifest.SchemaVersion != 1 || manifest.DetailsAvailableFrom != "" {
		t.Errorf("after unmark: names grouped %v, version %d, details from %q", manifest.NamesGrouped, manifest.SchemaVersion, manifest.DetailsAvailableFrom)
	}
	closeDayOf(t, pool, day(date))
	check("closed again", false)
	if _, manifest := exportFiles(t, pool, date, date); manifest.NamesGrouped {
		t.Error("export still says names are grouped after closing again")
	}
}

// The rows of another day are lost. The block and the month still have its numbers, and marking a day
// beside it does not add the days up again without them.
func TestMarkLeavesTheNumbersOfOtherDays(t *testing.T) {
	pool := rollupDays(t)
	engine := detailEngine(t, pool, revenueGoalLookup{})
	detailExec(t, pool, `delete from rollup_day_dim where day='2026-10-03'`)
	sums := func() (sums string) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select string_agg(line,E'\n' order by line) from (
			select concat_ws(' ','block',k,start_day,dim,sum(pageviews),sum(bounces),case when dim<>1 then sum(visits) end) as line from rollup_block_dim group by k, start_day, dim
			union all select concat_ws(' ','month',dim,sum(pageviews),sum(bounces),case when dim<>1 then sum(visits) end) from rollup_month_dim group by dim) l`).Scan(&sums); err != nil {
			t.Fatal(err)
		}
		return sums
	}
	want, before := sums(), rollupsOf(t, pool)
	version, err := engine.WriteDetailTotals(t.Context(), 1, day("2026-10-02"))
	if err != nil {
		t.Fatal(err)
	}
	if differ := differingRollups(t, pool, engine, "2026-10-02"); strings.Join(differ, ",") != "rollup_block_dim,rollup_month_dim" {
		t.Errorf("%v differ, want the sums that hold the lost rows", differ)
	}
	if err := closer.MarkDetailsRemoved(t.Context(), pool, query.CurrentRollupLayout(), 1, day("2026-10-02"), version, closer.Marker{By: "test", Accept: []string{"rollup_block_dim", "rollup_month_dim"}}); err != nil {
		t.Fatal(err)
	}
	if got := sums(); got != want {
		t.Errorf("the sums changed from\n%s\nto\n%s", want, got)
	}
	var names int
	if err := pool.QueryRow(t.Context(), `select count(*) from rollup_day_dim r join dict d on d.id=r.value_id and d.kind=0 where r.day='2026-10-02' and r.dim=1 and d.value like '%ann@example.com'`).Scan(&names); err != nil || names > 0 {
		t.Errorf("%d pages of a person, %v", names, err)
	}
	if _, err := closer.UnmarkDetails(t.Context(), pool, 1, day("2026-10-02")); err != nil {
		t.Fatal(err)
	}
	sameRollups(t, "taken back", rollupsOf(t, pool), before)
}

// The rows of a day are as its visits give them, but a visit contradicts itself: it has a single page
// view, which is not marked as its first of that page. So the row of the page lacks a bounce that the
// visit has, and putting pages together would change the sum. The comparison says so while the names
// are all there, and the mark refuses it as well.
func TestComparisonTriesToHideNames(t *testing.T) {
	pool := rollupDays(t)
	engine := detailEngine(t, pool, revenueGoalLookup{})
	var changed int
	if err := pool.QueryRow(t.Context(), `with changed as (update sessions_closed set seq=array[seq[1]-(seq[1]&2)] where session_id=(
		select min(session_id) from sessions_closed join dict on kind=0 and value='/user/ann@example.com' and id=entry_path where day='2026-10-01' and pageviews=1 and custom=0) returning 1)
		select count(*) from changed`).Scan(&changed); err != nil || changed != 1 {
		t.Fatal(changed, err)
	}
	if _, err := closer.RecomputeRollups(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	version, err := engine.WriteDetailTotals(t.Context(), 1, day("2026-10-01"))
	if err != nil {
		t.Fatal(err)
	}
	if differ := differingRollups(t, pool, engine, "2026-10-01"); strings.Join(differ, ",") != "rollup_day_dim" {
		t.Errorf("%v differ, want the names", differ)
	}
	if err := closer.MarkDetailsRemoved(t.Context(), pool, query.CurrentRollupLayout(), 1, day("2026-10-01"), version, closer.Marker{By: "test"}); err != closer.StoredDiffer {
		t.Errorf("the mark says %v", err)
	}
}

func damageBlockAndMonth(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, table := range []string{"rollup_block_dim", "rollup_month_dim"} {
		detailExec(t, pool, `update `+table+` set bounces=0, visitors=0, visits=1
			where dim=2 and value_id=(select id from dict where kind=2 and value='rare source')`)
	}
}

func TestUnmarkRestoresAcceptedBlockAndMonth(t *testing.T) {
	pool := rollupDays(t)
	engine := detailEngine(t, pool, revenueGoalLookup{})
	damageBlockAndMonth(t, pool)
	const date = "2026-10-02"
	before := rollupsOf(t, pool)
	version, err := engine.WriteDetailTotals(t.Context(), 1, day(date))
	if err != nil {
		t.Fatal(err)
	}
	accept := []string{"rollup_block_dim", "rollup_month_dim"}
	if got := differingRollups(t, pool, engine, date); strings.Join(got, ",") != strings.Join(accept, ",") {
		t.Fatalf("%v differ, want %v", got, accept)
	}
	if err := closer.MarkDetailsRemoved(t.Context(), pool, query.CurrentRollupLayout(), 1, day(date), version, closer.Marker{By: "test", Accept: accept}); err != nil {
		t.Fatal(err)
	}
	if _, err := closer.UnmarkDetails(t.Context(), pool, 1, day(date)); err != nil {
		t.Fatal(err)
	}
	sameRollups(t, "taken back", rollupsOf(t, pool), before)
}

func TestUnmarkAfterRebuildingAcceptedBlockAndMonth(t *testing.T) {
	ctx := t.Context()
	pool, control := rollupDays(t), rollupDays(t)
	damageBlockAndMonth(t, pool)
	damageBlockAndMonth(t, control)
	engine := detailEngine(t, pool, revenueGoalLookup{})
	on := day("2026-10-02")
	version, err := engine.WriteDetailTotals(ctx, 1, on)
	if err != nil {
		t.Fatal(err)
	}
	accept := []string{"rollup_block_dim", "rollup_month_dim"}
	if err := closer.MarkDetailsRemoved(ctx, pool, query.CurrentRollupLayout(), 1, on, version, closer.Marker{By: "test", Accept: accept}); err != nil {
		t.Fatal(err)
	}
	checksum, err := closer.TotalsChecksum(ctx, pool, 1, on)
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []*pgxpool.Pool{pool, control} {
		closeDayOf(t, db, day("2026-10-01"))
		closeDayOf(t, db, day("2026-10-03"))
	}
	if got, err := closer.TotalsChecksum(ctx, pool, 1, on); err != nil || got != checksum {
		t.Fatalf("checksum after rebuild: %q, %v, want %q", got, err, checksum)
	}
	before := differingRollups(t, pool, engine, "2026-10-03")
	if _, err := closer.UnmarkDetails(ctx, pool, 1, on); err != nil {
		t.Fatal(err)
	}
	after := differingRollups(t, pool, engine, "2026-10-03")
	for _, table := range accept {
		if slices.Contains(after, table) && !slices.Contains(before, table) {
			t.Errorf("%s differs after unmark: before %v, after %v", table, before, after)
		}
	}
	// A smaller block still has the damage, so the larger one has 35 visits from the rare source.
	for table, want := range map[string][2]int{
		"rollup_month_dim where month='2026-10-01'":             {69, 71},
		"rollup_block_dim where k=3 and start_day='2026-10-02'": {35, 50},
	} {
		var got [2]int
		if err := pool.QueryRow(ctx, `select sum(visits) filter (where value='rare source'), sum(visits) filter (where value='Other')
			from (select * from `+table+` and site_id=1 and dim=2) r join dict d on d.id=r.value_id and d.kind=2`).Scan(&got[0], &got[1]); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: visits from rare source and Other %v, want %v", table, got, want)
		}
	}
	sameRollups(t, "rebuilt without a mark", rollupsOf(t, pool), rollupsOf(t, control))
}

func TestMarkRefusesUnexplainedHiddenNames(t *testing.T) {
	for _, table := range []string{"rollup_block_dim", "rollup_month_dim"} {
		t.Run(table, func(t *testing.T) {
			pool := rollupDays(t)
			engine := detailEngine(t, pool, revenueGoalLookup{})
			on := day("2026-10-02")
			where := "dim=2 and value_id=(select id from dict where kind=2 and value='ann@example.com')"
			if table == "rollup_block_dim" {
				where += " and k=1 and start_day='2026-10-02'"
			}
			detailExec(t, pool, "update "+table+" set visits=visits+1 where "+where)
			before := rollupsOf(t, pool)
			version, err := engine.WriteDetailTotals(t.Context(), 1, on)
			if err != nil {
				t.Fatal(err)
			}
			if got := differingRollups(t, pool, engine, "2026-10-02"); !slices.Equal(got, []string{table}) {
				t.Fatalf("%v differ, want %s", got, table)
			}
			if err := closer.MarkDetailsRemoved(t.Context(), pool, query.CurrentRollupLayout(), 1, on, version, closer.Marker{By: "test", Accept: []string{table}}); err != closer.StoredDiffer {
				t.Fatalf("mark with excess visits: %v, want StoredDiffer", err)
			}
			sameRollups(t, "refused mark", rollupsOf(t, pool), before)
		})
	}
}

func TestUnmarkAfterRebuildingOppositeHalf(t *testing.T) {
	ctx := t.Context()
	pool, control := rollupDays(t), rollupDays(t)
	damageBlockAndMonth(t, pool)
	damageBlockAndMonth(t, control)
	on := day("2026-10-02")
	version, err := detailEngine(t, pool, revenueGoalLookup{}).WriteDetailTotals(ctx, 1, on)
	if err != nil {
		t.Fatal(err)
	}
	accept := []string{"rollup_block_dim", "rollup_month_dim"}
	if err := closer.MarkDetailsRemoved(ctx, pool, query.CurrentRollupLayout(), 1, on, version, closer.Marker{By: "test", Accept: accept}); err != nil {
		t.Fatal(err)
	}
	for _, db := range []*pgxpool.Pool{pool, control} {
		closeDayOf(t, db, day("2026-10-20")) // opposite half of the month
		closeDayOf(t, db, day("2026-10-04")) // opposite half of the four-day block
	}
	if _, err := closer.UnmarkDetails(ctx, pool, 1, on); err != nil {
		t.Fatal(err)
	}
	sameRollups(t, "blocks from halves and month from days", rollupsOf(t, pool), rollupsOf(t, control))
}
