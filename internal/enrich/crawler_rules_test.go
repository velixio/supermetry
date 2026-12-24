package enrich

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestCrawlerRulesCompile(t *testing.T) {
	crawler, err := loadCrawlers()
	if err != nil {
		t.Fatal(err)
	}
	rules := crawler.rules()
	if len(rules) < 1000 {
		t.Fatalf("got %d crawler rules, want the whole list", len(rules))
	}
	if again, _ := loadCrawlers(); again.pattern != crawler.pattern || &again.rules()[0] != &rules[0] {
		t.Fatal("the crawler list was built more than once")
	}
}

// A refresh of the list can rename a pattern; then IsCrawlerUA would drop events again.
func TestHTTPClientPatternsAreInTheList(t *testing.T) {
	patterns, err := crawlerPatterns()
	if err != nil {
		t.Fatal(err)
	}
	for pattern := range httpClientPatterns {
		if !slices.Contains(patterns, pattern) {
			t.Errorf("%q is not in the crawler list", pattern)
		}
	}
}

// Plain-text rules must name the same crawler as the expression they replace.
func TestCrawlerRulesMatchLikeExpressions(t *testing.T) {
	crawler, err := loadCrawlers()
	if err != nil {
		t.Fatal(err)
	}
	rules := crawler.rules()
	var agents []string
	for i := 0; i < len(rules); i += 25 {
		name := rules[i].name
		agents = append(agents, name, strings.ToUpper(name)+"/1.0", "Mozilla/5.0 (compatible; "+strings.ToLower(name)+")")
	}
	agents = append(agents, "Goog\u017fbot", "Bing\u212aBot", "Spider\u017f", "Mozilla/5.0 (Windows NT 10.0) Chrome/140.0 Safari/537.36")
	plain := 0
	for _, rule := range rules {
		if rule.pattern != nil {
			continue
		}
		plain++
		expression := regexp.MustCompile(`(?i)(?:` + rule.name + `)`)
		for _, ua := range agents {
			if got, want := rule.match(ua, foldUA(ua)), expression.MatchString(ua); got != want {
				t.Fatalf("rule %q on %q = %v, the expression says %v", rule.name, ua, got, want)
			}
		}
	}
	if plain < 1000 {
		t.Fatalf("only %d plain rules", plain)
	}
}

func BenchmarkFirstCrawlerRule(b *testing.B) {
	crawler, err := loadCrawlers()
	if err != nil {
		b.Fatal(err)
	}
	patterns := make([]string, 0)
	for _, rule := range crawler.rules() {
		patterns = append(patterns, rule.name)
	}
	for b.Loop() {
		crawlerRules(patterns)
	}
}
