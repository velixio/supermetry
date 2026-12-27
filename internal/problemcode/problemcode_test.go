package problemcode

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestOf(t *testing.T) {
	for text, want := range map[string]string{
		"issue not found":                              "issue_not_found map[]",
		"a site can have at most 500 links":            "link_limit map[count:500]",
		"this file was already imported on 2026-10-01": "import_duplicate map[date:2026-10-01]",
		"the goal was added or changed after the details of this range were removed, so there is no number for it: details are available from 2026-10-01": "goal_changed map[date:2026-10-01]",
		"limit must be between 1 and 100":      " map[]",
		`invalid site: invalid host "a b"`:     "site_domain_invalid map[]",
		"invalid shared link or password":      "share_settings_invalid map[]",
		"invalid shared dashboard or password": "share_password_wrong map[]",
		"a user session is required":           "user_session_required map[]",
		"invalid invitation":                   "invitation_details_invalid map[]",
		"the invitation is invalid or expired": "invitation_invalid map[]",
		"site limit reached: this organization already has 50 sites; ask an instance admin to add more": "project_limit map[]",
		"ghstars: repository limit reached: this organization may track 1 repository":                   "repository_limit map[]",
		"xa site can have at most 500 links or issue not found":                                         " map[]",
	} {
		code, params := Of(text)
		if params == nil {
			params = map[string]string{}
		}
		values := []string{}
		for _, name := range slices.Sorted(maps.Keys(params)) {
			values = append(values, name+":"+params[name])
		}
		if got := code + " map[" + strings.Join(values, " ") + "]"; got != want {
			t.Errorf("Of(%q) = %s, want %s", text, got, want)
		}
	}
}

func TestCodesAreUnique(t *testing.T) {
	var entries [][]string
	if err := json.Unmarshal(source, &entries); err != nil {
		t.Fatal(err)
	}
	valid := regexp.MustCompile(`^[a-z][a-z0-9_]{2,40}$`)
	seen := map[string]bool{}
	for _, entry := range entries {
		if len(entry) < 2 || !valid.MatchString(entry[0]) {
			t.Errorf("%q is not a code with its texts", entry)
		}
		for _, text := range entry {
			if seen[text] {
				t.Errorf("%q is in codes.json twice", text)
			}
			seen[text] = true
		}
	}
}

// The codes that handlers of the platform give themselves, with writeProblemCode.
func ownCodes(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("../platform/http/*.go")
	if err != nil {
		t.Fatal(err)
	}
	constants, codes := map[string]string{}, []string{}
	var given []ast.Expr
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.ValueSpec:
				for i, name := range node.Names {
					if i < len(node.Values) {
						if literal, ok := node.Values[i].(*ast.BasicLit); ok && literal.Kind == token.STRING {
							constants[name.Name], _ = strconv.Unquote(literal.Value)
						}
					}
				}
			case *ast.CallExpr:
				if name, ok := node.Fun.(*ast.Ident); ok && name.Name == "writeProblemCode" && len(node.Args) == 5 {
					given = append(given, node.Args[4])
				}
			}
			return true
		})
	}
	for _, argument := range given {
		code := ""
		switch argument := argument.(type) {
		case *ast.BasicLit:
			code, _ = strconv.Unquote(argument.Value)
		case *ast.Ident:
			code = constants[argument.Name]
		}
		if code == "" {
			t.Errorf("a code given to writeProblemCode is neither a text nor a constant")
		}
		codes = append(codes, code)
	}
	return codes
}

// docs/api-errors.md promises that a code keeps its name and its meaning.
func TestDocsListEachCode(t *testing.T) {
	page, err := os.ReadFile("../../docs/api-errors.md")
	if err != nil {
		t.Fatal(err)
	}
	promised := map[string]string{}
	for _, row := range regexp.MustCompile("(?m)^\\| `([a-z0-9_]+)` \\| (.+) \\|$").FindAllStringSubmatch(string(page), -1) {
		promised[row[1]] = row[2]
	}
	var entries [][]string
	if err := json.Unmarshal(source, &entries); err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, entry := range entries {
		known[entry[0]] = true
		if text, ok := promised[entry[0]]; !ok {
			t.Errorf("docs/api-errors.md does not list %s", entry[0])
		} else if !slices.Contains(entry[1:], text) {
			t.Errorf("docs/api-errors.md: %q is not a text of %s", text, entry[0])
		}
	}
	for _, code := range ownCodes(t) {
		known[code] = true
		if _, ok := promised[code]; !ok {
			t.Errorf("docs/api-errors.md does not list %s", code)
		}
	}
	for code := range promised {
		if !known[code] {
			t.Errorf("the code %s is in docs/api-errors.md, but the server has it no more: API clients may use it, so do not rename or remove it", code)
		}
	}
}

// problemText finds the error text in a call that answers with a problem.
var problemText = map[string]int{"writeProblem": 3, "badRequest": 0, "forbidden": 0, "notFound": 0}

// A new error text of the API either gets a code, and a text in the catalogue
// serverErrors of the dashboard, or a place in testdata/technical.txt.
func TestEachErrorTextHasACodeOrIsTechnical(t *testing.T) {
	data, err := os.ReadFile("testdata/technical.txt")
	if err != nil {
		t.Fatal(err)
	}
	technical := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		technical[line] = false
	}
	found := 0
	for _, dir := range []string{"../api", "../platform/http"} {
		files, err := filepath.Glob(dir + "/*.go")
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			set := token.NewFileSet()
			file, err := parser.ParseFile(set, path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				name, _ := call.Fun.(*ast.Ident)
				if name == nil {
					return true
				}
				index, ok := problemText[name.Name]
				if !ok || len(call.Args) <= index {
					return true
				}
				literal, ok := call.Args[index].(*ast.BasicLit)
				if !ok {
					return true
				}
				text, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				found++
				code, _ := Of(text)
				_, known := technical[text]
				switch {
				case code == "" && !known:
					t.Errorf("%s: %q has no code: add one to codes.json, or the text to testdata/technical.txt if users of the dashboard cannot see it", set.Position(literal.Pos()), text)
				case code != "" && known:
					t.Errorf("%q has the code %s and is in testdata/technical.txt", text, code)
				}
				if known {
					technical[text] = true
				}
				return true
			})
		}
	}
	for text, used := range technical {
		if !used {
			t.Errorf("testdata/technical.txt: %q is not used any more", text)
		}
	}
	if found < 300 {
		t.Errorf("only %d error texts found", found)
	}
}
