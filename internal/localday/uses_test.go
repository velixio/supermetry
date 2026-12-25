package localday

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// These may ask time.Date for a midnight in a zone.
var allowed = map[string]string{
	"internal/localday/localday.go":   "this is the helper",
	"internal/cronexpr/cronexpr.go":   "finds the next midnight after a moment, and knows of days without one",
	"internal/approllup/approllup.go": "lastHourMoved asks how older servers did it",
	"internal/appissues/digest.go":    "a Monday; the clocks change at midnight only on Fridays and Sundays",
	"internal/synth/demo.go":          "invented visits",
	"internal/synth/unit.go":          "invented visits",
	"internal/demo/seed.go":           "invented visits",
	"internal/demo/live.go":           "invented visits",
}

// The start of a local day comes from Start or Range. time.Date is right only for days with
// one midnight.
func TestNobodyElseAsksForALocalMidnight(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	found, calls := map[string]bool{}, 0
	for _, folder := range []string{"internal", "cmd"} {
		if err := filepath.WalkDir(filepath.Join(root, folder), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			files := token.NewFileSet()
			file, err := parser.ParseFile(files, path, nil, 0)
			if err != nil {
				return err
			}
			name, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			name = filepath.ToSlash(name)
			ast.Inspect(file, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) != 8 || !is(call.Fun, "time", "Date") {
					return true
				}
				calls++
				if is(call.Args[7], "time", "UTC") || slices.ContainsFunc(call.Args[3:5], func(arg ast.Expr) bool {
					number, ok := arg.(*ast.BasicLit)
					return !ok || number.Value != "0"
				}) {
					return true
				}
				found[name] = true
				if allowed[name] == "" {
					t.Errorf("%s: use localday.Start or localday.Range", files.Position(call.Pos()))
				}
				return true
			})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for name := range allowed {
		if !found[name] {
			t.Errorf("%s needs no exception any more", name)
		}
	}
	if calls < 50 {
		t.Errorf("only %d calls of time.Date seen", calls)
	}
}

func is(expr ast.Expr, pkg, name string) bool {
	selected, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	from, ok := selected.X.(*ast.Ident)
	return ok && from.Name == pkg && selected.Sel.Name == name
}
