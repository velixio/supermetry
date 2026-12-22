package search

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

func TestParseGrammar(t *testing.T) {
	cases := []struct {
		in   string
		want []Term
	}{
		{"", nil},
		{"   \t ", nil},
		{"timeout", []Term{{Value: "timeout"}}},
		{`"null pointer"`, []Term{{Value: "null pointer"}}},
		{"!flaky", []Term{{Value: "flaky", Negate: true}}},
		{"is:unresolved", []Term{{Key: "is", Value: "unresolved"}}},
		{"IS:Resolved !is:ignored", []Term{{Key: "is", Value: "resolved"}, {Key: "is", Value: "ignored", Negate: true}}},
		{"is:archived is:snoozed is:assigned is:unassigned", []Term{{Key: "is", Value: "archived"}, {Key: "is", Value: "snoozed"}, {Key: "is", Value: "assigned"}, {Key: "is", Value: "unassigned"}}},
		{"assigned:me assigned:none assigned:Ann@Example.com", []Term{{Key: "assigned", Value: "me"}, {Key: "assigned", Value: "none"}, {Key: "assigned", Value: "ann@example.com"}}},
		{`release:"1.2 beta" environment:prod platform:linux level:error`, []Term{{Key: "release", Value: "1.2 beta"}, {Key: "environment", Value: "prod"}, {Key: "platform", Value: "linux"}, {Key: "level", Value: "error"}}},
		{"kind:crash priority:high", []Term{{Key: "kind", Value: "crash"}, {Key: "priority", Value: "high"}}},
		{"first-seen:-24h last-seen:+30d first-seen:2026-11-01", []Term{{Key: "first-seen", Op: ">=", Value: "-24h"}, {Key: "last-seen", Op: "<=", Value: "+30d"}, {Key: "first-seen", Op: "=", Value: "2026-11-01"}}},
		{"events:>10 events:<=5 users:>=2 users:<3 events:7", []Term{{Key: "events", Op: ">", Value: "10"}, {Key: "events", Op: "<=", Value: "5"}, {Key: "users", Op: ">=", Value: "2"}, {Key: "users", Op: "<", Value: "3"}, {Key: "events", Op: "=", Value: "7"}}},
		{`release:"a\"b\\c"`, []Term{{Key: "release", Value: `a"b\c`}}},
		{`tag:plan:enterprise !tag:plan:"free trial" TAG:Plan:x`, []Term{{Key: "tag", Tag: "plan", Value: "enterprise"}, {Key: "tag", Tag: "plan", Value: "free trial", Negate: true}, {Key: "tag", Tag: "Plan", Value: "x"}}},
		{`tag:url:https://x/y tag:"my key:\"1\"":v tag:a.b-c_d:[num]`, []Term{{Key: "tag", Tag: "url", Value: "https://x/y"}, {Key: "tag", Tag: `my key:"1"`, Value: "v"}, {Key: "tag", Tag: "a.b-c_d", Value: "[num]"}}},
		{`user:4821 user.id:"a b" !User.ID:x`, []Term{{Key: "user", Value: "4821"}, {Key: "user", Value: "a b"}, {Key: "user", Value: "x", Negate: true}}},
		{"user.go:12 user.idea:1 user.", []Term{{Value: "user.go:12"}, {Value: "user.idea:1"}, {Value: "user."}}},
		{"'; drop table app_issues; -- é日本", []Term{{Value: "';"}, {Value: "drop"}, {Value: "table"}, {Value: "app_issues;"}, {Value: "--"}, {Value: "é日本"}}},
	}
	for _, c := range cases {
		q, err := Parse(c.in)
		if err != nil {
			t.Errorf("Parse(%q): %v", c.in, err)
			continue
		}
		if !reflect.DeepEqual(q.Terms, c.want) {
			t.Errorf("Parse(%q) = %+v, want %+v", c.in, q.Terms, c.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		in   string
		pos  int
		frag string
	}{
		{"timeout bogus:1", 8, `unknown search key "bogus"`},
		{"plan:enterprise", 0, "use tag:plan:value"},
		{"tag:", 4, "tag: needs a tag name"},
		{"tag:plan", 4, "tag: needs a tag name"},
		{"tag::x", 4, "tag: needs a tag name"},
		{"tag:plan:", 9, "needs a value"},
		{`tag:"plan`, 4, "tag: needs a tag name"},
		{`tag:"plan"x`, 4, "tag: needs a tag name"},
		{"tag:a\x01b:x", 4, "control"},
		{"tag:" + strings.Repeat("k", 65) + ":x", 4, "at most 64 bytes"},
		{"user:", 5, "needs a value"},
		{"x user.email:ann@example.com", 2, "user.email is not stored"},
		{"!user.ip_address:1.2.3.4", 1, "user.ip_address is not stored"},
		{"!nope:x", 0, `unknown search key "nope"`},
		{"is:", 3, "needs a value"},
		{"is:weird", 3, "is: must be"},
		{"priority:urgent", 9, "priority:"},
		{"kind:meteor", 5, "kind:"},
		{"assigned:bob", 9, "assigned:"},
		{"events:lots", 7, "events:"},
		{"events:>-1", 7, "events:"},
		{"users:>=", 6, "users:"},
		{"first-seen:yesterday", 11, "first-seen:"},
		{"last-seen:-7", 10, "last-seen:"},
		{"first-seen:2026-13-45", 11, "first-seen:"},
		{`release:"open`, 8, "unterminated quote"},
		{`release:"a"b`, 11, "after the closing quote"},
		{"a\x00b", 1, "control"},
		{"ok \xff", 3, "UTF-8"},
		{"!", 0, "empty"},
		{`""`, 0, "empty"},
		{strings.Repeat("a ", 100) + "x", 200, "longer than 200"},
		{strings.Repeat("é", 201), 200, "longer than 200"},
		{strings.TrimSpace(strings.Repeat("a ", 21)), 40, "more than 20 terms"},
	}
	for _, c := range cases {
		_, err := Parse(c.in)
		var pe *ParseError
		if !errors.As(err, &pe) {
			t.Errorf("Parse(%q): err = %v, want *ParseError", c.in, err)
			continue
		}
		if pe.Pos != c.pos || !strings.Contains(pe.Msg, c.frag) {
			t.Errorf("Parse(%q) = pos %d %q, want pos %d containing %q", c.in, pe.Pos, pe.Msg, c.pos, c.frag)
		}
	}
	if _, err := Parse(strings.TrimSpace(strings.Repeat("a ", 20))); err != nil {
		t.Errorf("20 terms must parse: %v", err)
	}
	if _, err := Parse(strings.Repeat("a", 200)); err != nil {
		t.Errorf("200 characters must parse: %v", err)
	}
}

func lookup(email string) (int64, bool) {
	if email == "ann@example.com" {
		return 7, true
	}
	return 0, false
}

// Not everyone may search by user, so no error message suggests it.
func TestErrorsDoNotSuggestUserSearch(t *testing.T) {
	for _, in := range []string{"bogus:1", "user.email:ann@example.com"} {
		_, err := Parse(in)
		var pe *ParseError
		if !errors.As(err, &pe) {
			t.Fatalf("Parse(%q) = %v", in, err)
		}
		if strings.Contains(pe.Msg+",", "user,") || strings.Contains(pe.Msg, "user:") {
			t.Errorf("Parse(%q) suggests user: %s", in, pe.Msg)
		}
	}
}

func TestCompile(t *testing.T) {
	cases := []struct {
		in       string
		wantArgs []any
		frag     string
	}{
		{"", nil, "true"},
		{"Boom", []any{"Boom"}, "strpos(lower(i.title), lower($3))"},
		{"!is:resolved", nil, "not (i.status = 'resolved')"},
		{"is:unresolved", nil, "i.status in ('open', 'regressed')"},
		{"is:snoozed", nil, "i.snooze_until is not null"},
		{"assigned:me", []any{int64(5)}, "i.assignee_user_id = $3"},
		{"assigned:none", nil, "i.assignee_user_id is null"},
		{"assigned:ann@example.com", []any{int64(7)}, "i.assignee_user_id = $3"},
		{"assigned:zed@example.com", nil, "false"},
		{"release:1.0", []any{"release", "1.0"}, "t.key = $3 and t.value = $4"},
		{"process:gpu", []any{"process", "gpu"}, "t.key = $3 and t.value = $4"},
		{"!level:error", []any{"level", "error"}, "not (exists"},
		{"kind:crash", []any{"crash"}, "i.kind = $3"},
		{"priority:low", []any{"low"}, "i.priority = $3"},
		{"events:>=4", []any{int64(4)}, "a.events >= $3"},
		{"users:<2", []any{int64(2)}, "a.users < $3"},
		{"first-seen:-24h", []any{now.Add(-24 * time.Hour)}, "i.first_seen >= $3"},
		{"last-seen:+30d", []any{now.Add(-30 * 24 * time.Hour)}, "i.last_seen <= $3"},
		{"first-seen:2026-11-01", []any{time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)}, "i.first_seen >= $3 and i.first_seen < $4"},
	}
	for _, c := range cases {
		q, err := Parse(c.in)
		if err != nil {
			t.Fatalf("Parse(%q): %v", c.in, err)
		}
		sql, args, err := Compile(q, now, 5, lookup, nil, 2)
		if err != nil {
			t.Fatalf("Compile(%q): %v", c.in, err)
		}
		if !strings.Contains(sql, c.frag) {
			t.Errorf("Compile(%q) sql %q lacks %q", c.in, sql, c.frag)
		}
		if !reflect.DeepEqual(args, c.wantArgs) {
			t.Errorf("Compile(%q) args = %#v, want %#v", c.in, args, c.wantArgs)
		}
	}
	q, _ := Parse("assigned:me")
	if _, _, err := Compile(q, now, 0, nil, nil, 0); !errors.Is(err, ErrNoUser) {
		t.Errorf("assigned:me without a user: err = %v", err)
	}
}

// liveFor pretends that every rolled-up term was seen in issue 1 just now.
func liveFor(q Query) [][]int64 {
	var out [][]int64
	for range q.RolledUp() {
		out = append(out, []int64{1})
	}
	return out
}

// Issues found in the events younger than the rollup go to their own term.
func TestCompileLive(t *testing.T) {
	q, err := Parse("release:1.0 Boom !process:gpu level:error")
	if err != nil {
		t.Fatal(err)
	}
	conds, args := CompileLive(q.RolledUp(), 2)
	if got := strings.Join(conds, " | "); got != "release = $3 | (tags ->> 'process') = $4 | level = $5" || !reflect.DeepEqual(args, []any{"1.0", "gpu", "error"}) {
		t.Errorf("CompileLive = %q %v", got, args)
	}
	sql, args, err := Compile(q, now, 1, nil, [][]int64{{7}, {8, 9}, nil}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"or i.id = any($3))", "not ((exists", "or i.id = any($7))"} {
		if !strings.Contains(sql, want) {
			t.Errorf("sql %q lacks %q", sql, want)
		}
	}
	if !reflect.DeepEqual(args[2], []int64{7}) || !reflect.DeepEqual(args[6], []int64{8, 9}) || len(args) != 9 {
		t.Errorf("args = %v", args)
	}
}

func hashOf(id string) ([]byte, error) { return []byte("hash of " + id), nil }

func TestCompileEvents(t *testing.T) {
	q, err := Parse(`tag:plan:enterprise is:resolved !user:42`)
	if err != nil {
		t.Fatal(err)
	}
	if !q.NamesUser() {
		t.Error("NamesUser = false")
	}
	issue, events := q.Split()
	if len(issue.Terms) != 1 || issue.Terms[0].Key != "is" || len(events) != 2 {
		t.Fatalf("Split = %+v, %+v", issue, events)
	}
	conds, args, err := CompileEvents(events, hashOf, 6)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"(tags ->> $7::text) = $8", "user_hash = $9"}; !reflect.DeepEqual(conds, want) {
		t.Errorf("conds = %q", conds)
	}
	if want := []any{"plan", "enterprise", []byte("hash of 42")}; !reflect.DeepEqual(args, want) {
		t.Errorf("args = %#v", args)
	}
	// A project that never hashed a user matches nobody.
	if conds, args, err = CompileEvents(events[1:], func(string) ([]byte, error) { return nil, nil }, 0); err != nil || len(args) != 0 || conds[0] != "false" {
		t.Errorf("no secret: %q %v %v", conds, args, err)
	}
	if _, _, err := CompileEvents(issue.Terms, hashOf, 0); err == nil {
		t.Error("an issue term must not compile as an event term")
	}
	if _, _, err := Compile(q, now, 1, nil, nil, 0); err == nil {
		t.Error("an event term must not compile as an issue term")
	}
}

// onlyFixedSQL holds for every compiled fragment: placeholders and fixed
// vocabulary only, no quotes beyond the status literals, no comments.
var allowedSQL = regexp.MustCompile(`^[a-z0-9_ .,()$<>=':-]*$`)

func checkSQL(t testing.TB, base int, in string, q Query, sql string, args []any) {
	t.Helper()
	if !allowedSQL.MatchString(sql) {
		t.Fatalf("input %q compiled to SQL with unexpected characters: %q", in, sql)
	}
	for _, s := range []string{";", "--", "/*"} {
		if strings.Contains(sql, s) {
			t.Fatalf("input %q compiled to SQL containing %q: %q", in, s, sql)
		}
	}
	max := 0
	for _, m := range regexp.MustCompile(`\$([0-9]+)`).FindAllStringSubmatch(sql, -1) {
		n := 0
		for _, c := range m[1] {
			n = n*10 + int(c-'0')
		}
		if n > max {
			max = n
		}
	}
	if len(args) > 0 && max != base+len(args) || len(args) == 0 && max != 0 {
		t.Fatalf("input %q: SQL uses %d placeholders but has %d args: %q", in, max, len(args), sql)
	}
	// The SQL must not depend on any user text: replacing every free-text
	// value by a fixed string compiles to the identical SQL.
	canon := Query{}
	for _, term := range q.Terms {
		switch {
		case term.Key == "" || textKeys[term.Key]:
			term.Value = "x"
		case term.Key == "assigned" && strings.Contains(term.Value, "@"):
			term.Value = "x@example.com"
		}
		canon.Terms = append(canon.Terms, term)
	}
	again, _, err := Compile(canon, now, 1, nil, liveFor(q), base)
	if err != nil {
		t.Fatalf("input %q: canonical compile: %v", in, err)
	}
	if got, _, _ := Compile(q, now, 1, nil, liveFor(q), base); got != again {
		t.Fatalf("input %q: SQL depends on input text:\n%q\n%q", in, got, again)
	}
}

// checkEventSQL checks the conditions of event terms: fixed text that depends
// on the keys and the placeholder numbers only.
func checkEventSQL(t testing.TB, base int, in string, events []Term) string {
	t.Helper()
	conds, args, err := CompileEvents(events, hashOf, base)
	if err != nil {
		t.Fatalf("CompileEvents(%q): %v", in, err)
	}
	n := base
	for i, term := range events {
		want := fmt.Sprintf("user_hash = $%d", n+1)
		if term.Key == "tag" {
			want = fmt.Sprintf("(tags ->> $%d::text) = $%d", n+1, n+2)
			n++
		}
		n++
		if conds[i] != want {
			t.Fatalf("input %q compiled to %q, want %q", in, conds[i], want)
		}
	}
	if len(args) != n-base {
		t.Fatalf("input %q: %d args for %d placeholders", in, len(args), n-base)
	}
	return strings.Join(conds, " ")
}

func TestCompileNeverEmbedsInput(t *testing.T) {
	for _, in := range []string{
		`zzzzzzzz' or 1=1 --`, `"zzzzzzzz'); drop table app_issues; --"`, `release:"qqqqqqqq' union select 1"`,
		`!environment:"\"; select pg_sleep(9)"`, `tag:"zzzzzzzz' --":"qqqqqqqq'"`, `!user:"zzzzzzzz' or true"`, `日本語日本語 assigned:mallory@example.com`, `%_%_%_%_ \\\\`,
	} {
		q, err := Parse(in)
		if err != nil {
			t.Fatalf("Parse(%q): %v", in, err)
		}
		q, events := q.Split()
		sql, args, err := Compile(q, now, 1, lookup, liveFor(q), 0)
		if err != nil {
			t.Fatal(err)
		}
		checkSQL(t, 0, in, q, sql, args)
		sql += checkEventSQL(t, 0, in, events)
		for _, marker := range []string{"zzzzzzzz", "qqqqqqqq", "pg_sleep", "mallory", "drop table", "日本語"} {
			if strings.Contains(sql, marker) {
				t.Errorf("input %q: SQL text contains %q: %s", in, marker, sql)
			}
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"", "is:unresolved", `release:"a b" !level:error`, "events:>10", "first-seen:-24h", "'; drop table x; --", "assigned:me", `tag:"a b":c !user:7`, "user.email:x", "\x00", `"`, "!", "a:b:c", strings.Repeat("a ", 30)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		q, err := Parse(in)
		if err != nil {
			var pe *ParseError
			if !errors.As(err, &pe) {
				t.Fatalf("error %v is not a *ParseError", err)
			}
			if pe.Pos < 0 || pe.Pos > len([]rune(in)) {
				t.Fatalf("Parse(%q): position %d outside the input", in, pe.Pos)
			}
			return
		}
		if len(q.Terms) > MaxTerms {
			t.Fatalf("%d terms accepted", len(q.Terms))
		}
		for _, term := range q.Terms {
			if strings.ContainsRune(term.Value, 0) {
				t.Fatalf("NUL accepted in %q", in)
			}
		}
		q, events := q.Split()
		sql, args, err := Compile(q, now, 1, lookup, liveFor(q), 3)
		if err != nil {
			t.Fatalf("Compile(%q): %v", in, err)
		}
		checkSQL(t, 3, in, q, sql, args)
		checkEventSQL(t, 3, in, events)
	})
}
