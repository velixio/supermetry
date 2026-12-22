package enrich

import "testing"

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
