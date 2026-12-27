package rawclass

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// These read or change the rows of all sites or of one day in the background, or
// make test data. Everything else that reads events or sessions is a report.
var notReports = []string{
	"internal/appfixture", "internal/approllup", "internal/closer", "internal/datapurge", "internal/dict",
	"internal/minutes", "internal/profileerasure", "internal/rawclass", "internal/rehydrate", "internal/siteexport",
	"internal/testenv", "cmd/supermetry/load.go",
}

// These functions return the conditions of a query on "events e".
var conditionsOfEvents = map[string]bool{"exploreBaseSQL": true, "profileTimelineWhereSQL": true}

// Queries that cannot name a class.
var allowed = map[string]string{
	"internal/imports/days.go ChosenDaysSQL":                  "its callers pass the class of both tables",
	"internal/query/raw_range.go rawSamplesSQL":               "finds the class of a visit, within one month",
	"internal/query/retention.go appRetentionSQL":             "its caller puts the class into where",
	"internal/query/retention.go buildRetentionSQLFor":        "two queries share one where with the class",
	"internal/deletedvisits/rows.go DeleteRows":               "a deletion must reach all classes, within a few days",
	"internal/deletedvisits/rows.go Shared":                   "a deletion must reach all classes, within a few days",
	"internal/writer/writer.go storedEvent":                   "looks for one row that was just written, with its class",
	"internal/platform/sitesvc/overview.go loadHourlyFigures": "reads projects of several classes, within a few days",
	"internal/platform/sitesvc/overview.go loadDailyFigures":  "reads projects of several classes, within the days shown",
	"internal/query/raw_range.go rawSamplesSQL":               "finds the class of a visit, within one month",
	"internal/query/retention.go appRetentionSQL":             "its caller puts the class into where",
	"internal/query/retention.go buildRetentionSQLFor":        "two queries share one where with the class",
	"internal/deletedvisits/rows.go DeleteRows":               "a deletion must reach all classes, within a few days",
	"internal/deletedvisits/rows.go Shared":                   "a deletion must reach all classes, within a few days",
	"internal/writer/writer.go storedEvent":                   "looks for one row that was just written, with its class",
}

var (
	readsTable = regexp.MustCompile(`(?i)\b(?:from|join)\s+(?:sessions|events)(?:\s+(?:as\s+)?([a-z]\w*))?(?:$|[^\w])`)
	fromList   = regexp.MustCompile(`(?i)\bfrom\s+[a-z_]\w*(?:\s+(?:as\s+)?[a-z]\w*)?(?:\s*,\s*[a-z_]\w*(?:\s+(?:as\s+)?[a-z]\w*)?)+`)
	inList     = regexp.MustCompile(`(?i),\s*(?:sessions|events)\b(?:\s+(?:as\s+)?([a-z]\w*))?`)
	startsWith = regexp.MustCompile(`^(?:sessions|events) ([a-z]{1,2})\b`) // a "from" put together in Go
	filters    = regexp.MustCompile(`(?:\b(\w+)\.|(^|[^.\w]))retention_class\s*=\s*any\(`)
	notAlias   = regexp.MustCompile(`(?i)^(where|join|left|cross|on|group|order|limit|using|union|set)$`)
)

// unfiltered lists the tables that a declaration reads without naming the
// retention classes of each. One class is not enough, not even that of the visit:
// after a change of the retention, a site has rows of several. It counts per alias, because one function can build
// several queries.
func unfiltered(decl ast.Node) (missing []string) {
	reads, named := map[string]int{}, map[string]int{}
	ast.Inspect(decl, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			name := ""
			switch fun := node.Fun.(type) {
			case *ast.Ident:
				name = fun.Name
			case *ast.SelectorExpr:
				name = fun.Sel.Name
			}
			if name == "inClasses" && len(node.Args) == 1 {
				if literal, ok := node.Args[0].(*ast.BasicLit); ok {
					alias, _ := strconv.Unquote(literal.Value)
					named[alias]++
				}
			}
			if conditionsOfEvents[name] {
				named["e"]++
			}
		case *ast.BasicLit:
			if node.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(node.Value)
			if err != nil {
				return true
			}
			tables := readsTable.FindAllStringSubmatch(text, -1)
			for _, list := range fromList.FindAllString(text, -1) {
				tables = append(tables, inList.FindAllStringSubmatch(list, -1)...)
			}
			for _, match := range tables {
				alias := match[1]
				if notAlias.MatchString(alias) {
					alias = ""
				}
				reads[alias]++
			}
			if match := startsWith.FindStringSubmatch(text); match != nil {
				reads[match[1]]++
			}
			for _, match := range filters.FindAllStringSubmatch(text, -1) {
				named[match[1]]++
			}
		}
		return true
	})
	for alias, count := range reads {
		if named[alias] < count {
			missing = append(missing, fmt.Sprintf("%d reads as %q, %d with the class", count, alias, named[alias]))
		}
	}
	return missing
}

func TestReportsNameTheRetentionClass(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	checked, found := 0, map[string]bool{}
	for _, folder := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, folder), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			name, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			name = filepath.ToSlash(name)
			for _, skip := range notReports {
				if name == skip || strings.HasPrefix(name, skip+"/") {
					return nil
				}
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				var nodes []ast.Node
				var names []string
				switch decl := decl.(type) {
				case *ast.FuncDecl:
					nodes, names = []ast.Node{decl}, []string{decl.Name.Name}
				case *ast.GenDecl:
					for _, spec := range decl.Specs {
						if value, ok := spec.(*ast.ValueSpec); ok {
							nodes, names = append(nodes, value), append(names, value.Names[0].Name)
						}
					}
				}
				for i, node := range nodes {
					checked++
					place := name + " " + names[i]
					missing := unfiltered(node)
					if len(missing) > 0 {
						found[place] = true
					}
					if len(missing) > 0 && allowed[place] == "" {
						t.Errorf("%s: %s. Without it, the query opens the partitions of all classes; see sqlBuilder.inClasses and Finder.Classes",
							place, strings.Join(missing, "; "))
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for place := range allowed {
		if !found[place] {
			t.Errorf("%s needs no exception any more", place)
		}
	}
	if checked < 1000 {
		t.Errorf("only %d declarations checked", checked)
	}
}

func TestUnfilteredFindsQueries(t *testing.T) {
	for source, want := range map[string]bool{
		"\"select 1 from events where site_id=$1\"":                                                                true,
		"\"select 1 from events where site_id=$1 and retention_class=any($2)\"":                                    false,
		"\"select 1 from events where site_id=$1 and retention_class=$2\"":                                         true,
		"\"select 1 from sessions s join events e on e.id=s.id where s.retention_class=any($1)\"":                  true,
		"\"from sessions s join events e on e.retention_class=s.retention_class where s.retention_class=any($1)\"": true,
		"\"from sessions s where \" + b.inClasses(\"s\")":                                                          false,
		"\"from events e where e.retention_class=any($1) and exists (select 1 from events e where e.x=1)\"":        true,
		"add(\"events e\", \"e.site_id=$1\")":                                                                      true,
		"\"from sessions_closed s join app_events a on true\"":                                                     false,
		"\"SELECT 1\\nFROM\\n  events AS x\"":                                                                      true,
		"\"from events e \" + exploreBaseSQL(b)":                                                                   false,
		"\"insert into events(site_id,retention_class) values (1,2)\" + \"delete from events where x=1\"":          true,
		"\"from sessions s, events e where s.retention_class=any($1)\"":                                            true,
		"\"from sites x, sessions, events e where e.retention_class=any($1) and retention_class=any($1)\"":         false,
		"\"from sites x,\\n events where x.id=1\"":                                                                 true,
	} {
		expression, err := parser.ParseExpr(source)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(unfiltered(expression)) > 0; got != want {
			t.Errorf("%s: missing = %v, want %v", source, got, want)
		}
	}
}
