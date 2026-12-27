package visitdays_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// These store, count or delete the rows of visits themselves, or make test data. Everything
// else that names their tables is a report.
var notReports = strings.Fields(`internal/appfixture internal/approllup internal/closer internal/datapurge internal/db internal/detailremoval
internal/deletedvisits internal/dict internal/minutes internal/profileerasure internal/rawclass internal/rehydrate internal/retention
internal/storageusage internal/testapi internal/testenv internal/writer cmd/supermetry`)

// reports are the queries on single visits and events, by what happens for a day that has
// only totals. TestEveryRouteSaysWhenVisitsAreMissing shows it for the routes that use them.
var reports = map[string]string{
	"These exclude the stored days whose visits are marked.": `
internal/platform/sitesvc/overview.go loadHourlyFigures
internal/query/sql_hot.go hotCustomSessionJoin
internal/query/revenue_report.go revenueOrderSQL`,
	"Imports use the recorded ownership of a marked day.": `
internal/imports/days.go ChosenDaysSQL
internal/imports/preview.go Preview
internal/siteexport/export.go chosenDaysSQL`,
	"The plan of a query leaves such days to the stored totals, or refuses the range.": `
internal/query/cohorts.go customReportConditions
internal/query/compare_until.go cutSessionsSQL
internal/query/compare_until.go firstEventOf
internal/query/goals.go buildGoalBreakdownSQL
internal/query/goals.go eventGoalCondition
internal/query/goals.go goalBreakdownFilterConditions
internal/query/goals.go pageGoalCondition
internal/query/goals.go scrollGoalCondition
internal/query/sql_closed.go buildClosedSQL
internal/query/sql_closed.go buildUnattributedSQL
internal/query/sql_closed.go closedSpecialConditions
internal/query/sql_closed.go customClosedSQL
internal/query/sql_hot.go buildCustomHotSQL
internal/query/sql_hot.go buildHotSQL
internal/query/sql_hot.go hotSpecialConditions
internal/query/sql_hot.go hotSpecialSemiJoinConditions`,
	"The report refuses a range with such a day, by requireRawRange or api.RequireVisits.": `
internal/query/cohorts.go PowerUsers
internal/query/events_explore.go Suggestions
internal/query/events_explore.go buildEventsExploreBaseSQL
internal/query/funnel.go buildSessionFunnelSQL
internal/query/funnel.go buildTimedFunnelSQL
internal/query/funnel.go funnelPropertyCTEs
internal/query/journey.go buildJourneySQLFor
internal/query/journey.go buildJourneyTierConditions
internal/query/last_day.go visitorWindows
internal/query/retention.go appRetentionSQL
internal/query/retention.go buildRetentionSQLFor
internal/query/revenue_report.go RevenueCustomers
internal/query/sessions_explore.go Session
internal/query/sessions_explore.go buildSessionExploreSources
internal/query/sessions_explore.go buildSessionsSQL
internal/query/sessions_explore.go sessionExploreConditions
internal/query/sessions_explore.go sessionSummarySQL
internal/query/vitals.go buildVitalsCTE
internal/query/vitals.go vitalsFilterRelations
internal/replay/list.go replayListFromSQL
internal/replay/list.go replayListWhere`,
	"It selects the recordings to delete together with the visits of such a day.": `
internal/replay/removed_days.go dayRecordingsSQL
internal/replay/removed_days.go lateRecordingsSQL`,
	"The answer names the first day from which on it has everything.": `
internal/appquery/features.go FeatureAdoption
internal/appquery/product.go engagement
internal/heatmap/query.go scrollSQL
internal/platform/http/handlers_profiles.go getProfile
internal/platform/http/handlers_profiles.go listProfiles
internal/query/cohorts.go EvaluateCohort
internal/query/revenue_report.go loadRevenueOrders
internal/query/revenue_report.go loadRevenueTouches
internal/query/revenue_report.go revenueVisitors
internal/siteexport/export.go writeAttribution
internal/siteexport/export.go writeCustom`,
	"The answer of EvaluateCohort and of each report with a cohort as filter names the first day with all events of the window, by cohortStart.": `
internal/query/cohorts.go windowedCondition`,
	"It reads the open days only; closed days have their own table of totals.": `
internal/platform/sitesvc/overview.go loadDailyFigures
internal/query/verified_paths.go verifiedPathsSQL`,
	"It looks for the first or last day of a project, which day_close or site_last_event has too.": `
internal/query/sql_imported.go firstNativeDay
internal/query/sql_imported.go queryImported
internal/siteexport/export.go writeDaily
internal/siteexport/export.go writeDimension
internal/sites/last_event.go LastEventAt
internal/sites/last_event.go lastRawEvent`,
	"It finds out which days have no raw rows.": `
internal/query/raw_range.go lostActivitySQL
internal/query/raw_range.go rawSamplesSQL`,
	"It writes the totals of a day, before the day is marked.": `
internal/query/compare_reports.go keptReports
internal/query/detail_totals.go writeDetailTotals
internal/query/kept_names.go nameColumns
internal/query/kept_names.go usedNames
internal/query/kept_names.go usedPages`,
	"It only names columns.": `
internal/query/sql_rollup.go CurrentRollupLayout`,
}

// visitTable is a table of visits or events where a statement reads it: after from or join,
// also with only, public., quotes or other tables before it.
const visitTable = `\b(?:sessions_closed|custom_closed|verified_page_sessions)\b|` +
	`\b(?:from|join)\s+(?:[\w."]+(?:\s+(?:as\s+)?\w+)?\s*,\s*)*(?:only\s*\(?\s*)?(?:"?public"?\s*\.\s*)?"?(?:sessions|events)\b`

// namesVisits looks at one string of the source at a time. It does not see a name that is put
// together in code, such as "from " + table. For the routes, TestEveryRouteSaysWhenVisitsAreMissing
// sees those too: it looks at the statements that reach the database.
var namesVisits = regexp.MustCompile(`(?i)` + visitTable + `|^(?:sessions|events) [a-z]{1,2}\b`)

func TestNamesVisits(t *testing.T) {
	for text, want := range map[string]bool{
		"select 1 from events":                                 true,
		"select 1 FROM Sessions s":                             true,
		"select 1 from public.sessions":                        true,
		`select 1 from "public"."events" e`:                    true,
		`select 1 from "events"`:                               true,
		"select 1 from only events":                            true,
		"select 1 from only (events)":                          true,
		"select 1 from only public.events":                     true,
		"select 1 from sites, events":                          true,
		"select 1 from sites s, dict as d,\n\tpublic.events e": true,
		"select 1 from sites join only sessions on true":       true,
		"select 1 from sessions_closed":                        true,
		"events e":                                             true,
		"select 1 from rollup_day":                             false,
		"select 1 from app_events, sites":                      false,
		"select events from rollup_day":                        false,
		"select visits, events from rollup_day":                false,
		"select 1 from sites order by visits, events":          false,
		"select 1 from replay_sessions":                        false,
		"select 1 from public.app_sessions":                    false,
	} {
		if got := namesVisits.MatchString(text); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

// A new query on single visits has to say what it does for a day without them.
func TestReportsSayWhatTheyDoWithoutVisits(t *testing.T) {
	listed := map[string]bool{}
	for _, places := range reports {
		for _, place := range strings.Split(strings.TrimSpace(places), "\n") {
			if listed[place] {
				t.Errorf("%s is listed twice", place)
			}
			listed[place] = true
		}
	}
	found := map[string]bool{}
	for _, folder := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join("../..", folder), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name, err := filepath.Rel("../..", path)
			if err != nil {
				return err
			}
			name = filepath.ToSlash(name)
			if entry.IsDir() {
				if slices.Contains(notReports, name) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				nodes := map[string]ast.Node{}
				switch decl := decl.(type) {
				case *ast.FuncDecl:
					nodes[decl.Name.Name] = decl
				case *ast.GenDecl:
					for _, spec := range decl.Specs {
						if value, ok := spec.(*ast.ValueSpec); ok {
							nodes[value.Names[0].Name] = value
						}
					}
				}
				for declared, node := range nodes {
					ast.Inspect(node, func(node ast.Node) bool {
						if id, ok := node.(*ast.Ident); ok && id.Name != declared {
							switch id.Name {
							case "revenueOrderSQL", "ChosenDaysSQL", "chosenDaysSQL":
								found[name+" "+declared] = true
							}
						}
						if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
							if text, err := strconv.Unquote(literal.Value); err == nil && namesVisits.MatchString(text) {
								found[name+" "+declared] = true
							}
						}
						return true
					})
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for place := range found {
		if !listed[place] {
			t.Errorf("%s reads single visits or events: a day can have only totals (day_close.detail_removed_at). See to it that the answer is right or says so, and add it to reports", place)
		}
	}
	for place := range listed {
		if !found[place] {
			t.Errorf("%s reads no visits any more; remove it from reports", place)
		}
	}
}
