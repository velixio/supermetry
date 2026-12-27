package query

import (
	"strings"
	"testing"

	"supermetry/internal/api"
)

func TestBuildClosedSQLBindsPropertyDimensionKey(t *testing.T) {
	key := "quote'\\unicode-雪--"
	dimension := "prop:" + key
	querySQL, args, err := buildClosedSQL(Normalized{
		SiteID: 1, From: testDate("2026-10-09"), To: testDate("2026-10-09"),
		Dimensions: []string{dimension}, Metrics: []api.Metric{api.Events},
	}, Part{Route: RouteClosed, From: testDate("2026-10-09"), To: testDate("2026-10-09")})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(querySQL, key) || strings.Contains(querySQL, "unicode-雪--") {
		t.Fatalf("closed SQL contains property key literal %q:\n%s", key, querySQL)
	}
	if !strings.Contains(querySQL, "props ->> $") {
		t.Fatalf("closed SQL does not bind property key:\n%s", querySQL)
	}
	if !containsArgument(args, key) {
		t.Fatalf("closed SQL args = %#v, want property key %q", args, key)
	}
}

func TestClosedPropertyFilterMatchesSessionOrLegacyVisitorDay(t *testing.T) {
	part := Part{From: testDate("2026-10-06"), To: testDate("2026-10-07")}
	filters := []api.Filter{{Dimension: "prop:plan", Operator: api.Is, Values: []string{"pro"}}}
	for name, build := range map[string]func(*sqlBuilder, []api.Filter, bool, Part) ([]string, error){
		"journey":  buildJourneyTierConditions,
		"sessions": sessionExploreConditions,
	} {
		t.Run(name, func(t *testing.T) {
			conditions, err := build(&sqlBuilder{}, filters, true, part)
			if err != nil {
				t.Fatal(err)
			}
			sql := strings.Join(conditions, " ")
			for _, fragment := range []string{"c.site_id=s.site_id", "c.day=s.day", "c.day between", "c.visitor_id=s.visitor_id", "(c.session_id=s.session_id or c.session_id is null)"} {
				if !strings.Contains(sql, fragment) {
					t.Fatalf("missing %q in %s", fragment, sql)
				}
			}
		})
	}
}

func containsArgument(args []any, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func TestEntryAndExitNeedPageViews(t *testing.T) {
	on := testDate("2026-10-07")
	for route, build := range map[Route]closedSQLBuilder{RouteClosed: buildClosedSQL, RouteHot: buildHotSQL} {
		for _, by := range [][]string{nil, {"source"}, {"entry"}, {"exit"}} {
			req := Normalized{SiteID: 1, From: on, To: on, Metrics: []api.Metric{api.Visits}, Dimensions: by}
			sql, _, err := build(req, Part{Route: route, From: on, To: on})
			if err != nil {
				t.Fatal(err)
			}
			want := len(by) > 0 && by[0] != "source"
			if strings.Contains(sql, " and s.pageviews>0") != want {
				t.Errorf("%s %v: page view required should be %v in %s", route, by, want, sql)
			}
		}
	}
}
