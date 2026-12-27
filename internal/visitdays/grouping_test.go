package visitdays_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"supermetry/internal/dict"
)

type groupedReport struct {
	dimension, metric string
	before, loss      map[string]float64
	tool, overview    bool
}

// The last day of the demo is still open. Only closed days in the retention
// period starting on each removed day count towards the five visitors.
const eventLosses = `
with hits as (
  select local_day, name_id, visitor_id, profile_id
  from events where site_id=$1 and kind=1
), daily as (
  select local_day, name_id, count(*) as n,
    local_day between '2026-10-01' and '2026-10-02' and (
      select count(distinct (profile_id is null, coalesce(profile_id, visitor_id)))
      from hits h where h.name_id=e.name_id and h.local_day >= e.local_day
        and h.local_day < e.local_day + $2::int and h.local_day < '2026-10-12'
    ) < 5 as grouped
  from hits e group by local_day, name_id
)
select d.value, sum(n), coalesce(sum(n) filter(where grouped),0)
from daily join dict d on d.kind=$3 and d.id=name_id group by d.value`

// Each removed day in the demo has just one order, so even a common source loses it.
const revenueLosses = `
with daily as (
  select local_day, source_id, sum(revenue_micros) / 1000000.0 as amount, count(*) as orders
  from events where site_id=$1 and kind=1 and revenue_micros>0 group by local_day, source_id
)
select coalesce(d.value,'(direct)'), sum(amount),
  coalesce(sum(amount) filter(where local_day between '2026-10-01' and '2026-10-02' and orders=1),0)
from daily left join dict d on d.kind=$2 and d.id=source_id group by d.value`

func (s *sweep) expectGrouping(t *testing.T, retention int) {
	t.Helper()
	read := func(dimension, metric, sql string, args ...any) groupedReport {
		t.Helper()
		rows, err := s.env.Pool.Query(t.Context(), sql, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		r := groupedReport{dimension: dimension, metric: metric, before: map[string]float64{}, loss: map[string]float64{}}
		for rows.Next() {
			var name string
			var total, loss float64
			if err := rows.Scan(&name, &total, &loss); err != nil {
				t.Fatal(err)
			}
			r.before[name] = total
			if loss > 0 {
				r.loss[name] = loss
			}
		}
		if rows.Err() != nil {
			t.Fatal(rows.Err())
		}
		return r
	}
	web := read("event", "events", eventLosses, s.web.ID, retention, dict.EventName)
	app := read("event", "events", eventLosses, s.app.ID, retention, dict.EventName)
	app.tool = true
	overview := app
	overview.overview = true
	s.grouping = map[string]groupedReport{
		"GET /stats/breakdown " + eventBreakdown: web,
		"POST /query " + eventQuery:              web,
		"POST /query " + sourceRevenue:           read("source", "total_revenue", revenueLosses, s.web.ID, dict.Source),
		"POST /mcp " + toolCall("get_event_breakdown", `{"site":{app},"period":"30d","by":"event"}`): app,
		"POST /mcp " + toolCall("get_product_overview", `{"site":{app},"period":"30d"}`):             overview,
	}
}

func (r groupedReport) rows(after bool) []any {
	counts := maps.Clone(r.before)
	if after {
		for name, n := range r.loss {
			counts[name] -= n
			if counts[name] == 0 {
				delete(counts, name)
			}
			counts["Other"] += n
		}
	}
	names := slices.SortedFunc(maps.Keys(counts), func(a, b string) int {
		return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a, b))
	})
	if r.overview && len(names) > 5 {
		names = names[:5]
	}
	var rows []any
	for _, name := range names {
		rows = append(rows, map[string]any{r.dimension: name, r.metric: counts[name]})
	}
	return rows
}

func onlyGrouped(before, after []byte, want groupedReport) bool {
	read := func(body []byte, later bool) map[string]any {
		var all map[string]any
		if want.tool {
			var envelope struct {
				Result struct {
					Content []struct{ Text string }
					IsError bool
				}
			}
			if json.Unmarshal(body, &envelope) != nil || envelope.Result.IsError || len(envelope.Result.Content) != 1 {
				return nil
			}
			body = []byte(envelope.Result.Content[0].Text)
		}
		if json.Unmarshal(body, &all) != nil {
			return nil
		}
		from := all
		if !want.tool {
			from, _ = all["meta"].(map[string]any)
			delete(from, "sources_used")
		}
		if flag, ok := from["names_grouped"]; ok != (later && len(want.loss) > 0) || ok && flag != true {
			return nil
		}
		delete(from, "names_grouped")
		key := "rows"
		if want.overview {
			key = "top_events"
			// Engagement uses only the visits still available.
			if later && all["data_available_from"] != available {
				return nil
			}
			delete(all, "data_available_from")
			delete(all, "engagement")
		}
		if !reflect.DeepEqual(all[key], want.rows(later)) {
			return nil
		}
		delete(all, key)
		return all
	}
	was, now := read(before, false), read(after, true)
	return was != nil && reflect.DeepEqual(was, now)
}

func TestOnlyGrouped(t *testing.T) {
	want := groupedReport{
		dimension: "event", metric: "events",
		before: map[string]float64{"Common": 10, "Kept": 4, "Rare": 3},
		loss:   map[string]float64{"Rare": 2},
	}
	const report = `{"columns":["event","events"],"totals":{"events":17},"meta":{%s},"rows":[%s]}`
	const common = `{"event":"Common","events":10},`
	const kept = `{"event":"Kept","events":4},`
	const rare = `{"event":"Rare","events":1}`
	const other = `{"event":"Other","events":2},`
	before := []byte(fmt.Sprintf(report, "", common+kept+`{"event":"Rare","events":3}`))
	grouped := func(rows string) string { return fmt.Sprintf(report, `"names_grouped":true`, rows) }
	valid := grouped(common + kept + other + rare)
	if !onlyGrouped(before, []byte(valid), want) {
		t.Fatal("refused the exact losses")
	}
	for name, after := range map[string]string{
		"too much":      grouped(common + kept + `{"event":"Other","events":3}`),
		"common":        grouped(`{"event":"Common","events":9},` + kept + `{"event":"Other","events":3},` + rare),
		"kept day":      grouped(common + `{"event":"Kept","events":3},{"event":"Other","events":3},` + rare),
		"negative":      grouped(common + kept + `{"event":"Other","events":4},{"event":"Rare","events":-1}`),
		"duplicate":     grouped(common + kept + `{"event":"Other","events":1},{"event":"Other","events":1},` + rare),
		"missing flag":  strings.Replace(valid, `"names_grouped":true`, "", 1),
		"changed total": strings.Replace(valid, `"events":17`, `"events":16`, 1),
	} {
		if onlyGrouped(before, []byte(after), want) {
			t.Errorf("accepted %s", name)
		}
	}
}
