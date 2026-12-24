package enrich

import (
	"net/netip"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode"
)

// expressionList is how the patterns were matched before patternSet: one regular expression
// for the answer, and then one pattern after the other for the name.
type expressionList struct {
	all   *regexp.Regexp
	rules []expressionRule
}

type expressionRule struct {
	name    string
	lower   string
	pattern *regexp.Regexp
}

func (r expressionRule) match(ua, folded string) bool {
	if r.pattern == nil {
		return strings.Contains(folded, r.lower)
	}
	return r.pattern.MatchString(ua)
}

func newExpressionList(patterns []string) *expressionList {
	list := &expressionList{all: regexp.MustCompile(`(?i)(?:` + strings.Join(patterns, "|") + `)`)}
	for _, pattern := range patterns {
		rule := expressionRule{name: pattern}
		if regexp.QuoteMeta(pattern) == pattern {
			rule.lower = strings.ToLower(pattern)
		} else {
			rule.pattern = regexp.MustCompile(`(?i)(?:` + pattern + `)`)
		}
		list.rules = append(list.rules, rule)
	}
	return list
}

// name returns the first pattern that matches, or "". The dotted capital I is no i for a
// regular expression, but the old code took it for one in the name of a plain text.
func (l *expressionList) name(ua string) string {
	folded := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(ua, "\u0130", "\u0131"), "\u017f", "s"))
	for _, rule := range l.rules {
		if rule.match(ua, folded) {
			return rule.name
		}
	}
	return ""
}

func (s *patternSet) name(ua string) string {
	if found := s.find(ua, foldUA(nil, ua)); found >= 0 {
		return s.names[found]
	}
	return ""
}

type bothWays struct {
	old *expressionList
	new *patternSet
}

// matchers returns the lists of the website filter and of App Monitoring, each in the old
// and the new way.
var matchers = sync.OnceValue(func() map[string]bothWays {
	website, err := loadCrawlers()
	if err != nil {
		panic(err)
	}
	app, err := loadAppCrawlers()
	if err != nil {
		panic(err)
	}
	return map[string]bothWays{
		"website": {newExpressionList(website.names), website},
		"app":     {newExpressionList(app.names), app},
	}
})

// sameAnswer compares the verdict and the name. slow also asks the one expression of the
// old way, which takes milliseconds; its answer is that of the single ones.
func sameAnswer(t *testing.T, ua string, slow bool) {
	t.Helper()
	ua = botUA(ua)
	for which, both := range matchers() {
		want, got := both.old.name(ua), both.new.name(ua)
		if got != want {
			t.Errorf("%s: %q is %q, want %q", which, ua, got, want)
		}
		if slow && both.old.all.MatchString(ua) != (got != "") {
			t.Errorf("%s: the old expression does not agree that %q is %q", which, ua, got)
		}
	}
}

// examples returns texts that match the pattern, one for each of its alternatives.
func examples(tree *syntax.Regexp) []string {
	switch tree.Op {
	case syntax.OpLiteral:
		return []string{string(tree.Rune)}
	case syntax.OpCharClass:
		return []string{string(tree.Rune[0]), string(tree.Rune[len(tree.Rune)-1])}
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return []string{"~"}
	case syntax.OpStar, syntax.OpQuest:
		return append([]string{""}, examples(tree.Sub[0])...)
	case syntax.OpCapture, syntax.OpPlus, syntax.OpRepeat:
		return examples(tree.Sub[0])
	case syntax.OpAlternate:
		var all []string
		for _, sub := range tree.Sub {
			all = append(all, examples(sub)...)
		}
		return all
	case syntax.OpConcat:
		all := []string{""}
		for _, sub := range tree.Sub {
			var longer []string
			for _, text := range all {
				for _, more := range examples(sub) {
					longer = append(longer, text+more)
				}
			}
			all = longer
		}
		return all
	}
	return []string{""} // the beginning or the end
}

func patternExamples(t testing.TB, pattern string) []string {
	t.Helper()
	tree, err := syntax.Parse(`(?i)(?:`+pattern+`)`, syntax.Perl)
	if err != nil {
		t.Fatal(err)
	}
	return examples(tree)
}

var browsers = map[string]string{
	"Chrome on Windows":   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36",
	"Edge":                "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36 Edg/143.0.0.0",
	"Opera":               "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36 OPR/125.0.0.0",
	"Firefox":             "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:146.0) Gecko/20100101 Firefox/146.0",
	"Safari on a Mac":     "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.1 Safari/605.1.15",
	"Safari on an iPhone": "Mozilla/5.0 (iPhone; CPU iPhone OS 18_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.1 Mobile/15E148 Safari/604.1",
	"Chrome on Android":   "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Mobile Safari/537.36",
	"Samsung Internet":    "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) SamsungBrowser/29.0 Chrome/136.0.0.0 Mobile Safari/537.36",
	"in WhatsApp":         "Mozilla/5.0 (Linux; Android 13; CPH2381 Build/TP1A.220905.001; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/129.0.6668.81 Mobile Safari/537.36 WhatsApp/2.24.20.89",
	"in Instagram":        "Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 Instagram 385.0.0.47.74 (iPhone15,3; iOS 18_5; de_DE; de; scale=3.00; 1290x2796; 754357320)",
}

// Of each pattern the list has no example, so these are made from the patterns.
func TestPatternSetFindsWhatTheExpressionsFind(t *testing.T) {
	const browser = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"
	for which, both := range matchers() {
		for i, name := range both.new.names {
			tree, err := syntax.Parse(`(?i)(?:`+name+`)`, syntax.Perl)
			if err != nil {
				t.Fatal(err)
			}
			_, _, _, isText := plainPattern(tree) // also with escaped characters
			for j, text := range patternExamples(t, name) {
				sameAnswer(t, text, j == 0 && i%50 == 0)
				if both.new.name(text) == "" {
					t.Errorf("%q does not match its own pattern %q", text, name)
				}
				if which == "app" && isText {
					continue
				}
				for k, ua := range []string{
					strings.ToUpper(text), strings.ToLower(text), swapCase(text),
					text + "/1.0 (+https://example.test/)",
					"Mozilla/5.0 (compatible; " + text + "/1.0)",
					browser + " " + text,
					" " + text + " ",
					text[1:], text[:len(text)-1], text[:len(text)/2] + "\u00e9" + text[len(text)/2:],
					strings.NewReplacer("s", "\u017f", "S", "\u017f", "k", "\u212a", "K", "\u212a").Replace(text),
					strings.Repeat("x", maxBotUA-len(text)) + text, strings.Repeat("x", maxBotUA-len(text)+1) + text,
				} {
					// All of them take half a minute, and minutes with -race, so a plain
					// text gets one of them, each text the next.
					if !isText || (i+k)%13 == 0 {
						sameAnswer(t, ua, false)
					}
				}
			}
		}
	}
	for name, ua := range browsers {
		sameAnswer(t, ua, true)
		if got := matchers()["website"].new.name(ua); got != "" {
			t.Errorf("%s is %q", name, got)
		}
	}
	for _, ua := range unusualAgents {
		sameAnswer(t, ua, true)
	}
}

var unusualAgents = []string{
	"", "a", "bo", "bot", "curl", " curl", "\x00", "\xff\xfe\xfd", "\xe2\x84", "\xc5", "googlebo\xc5", "\xe2\x84\xaaeybot", "\xf0\xe2\x84\xaaeybot",
	"Goog\u017fbot", "Bing\u212aBot", "Spider\u017f", "B\u0130NGBOT", "b\u0131ngbot", "\u041c\u043e\u0437\u0438\u043b\u043b\u0430 \u7206\u866b \U0001f577",
	"AdsBot-Google", "AdsBot-Google-Mobile", "AdsBot-Google-", "AdsBot-Google AdsBot-Google-Mobile", "sentry/1", "asentry/1", "a sentry/1",
	"Contextualbot outcomes.net", "outcomes.net ContextualBot", "ContextualBot\n\u00e9\xff outcomes.net", "ContextualBot ContextualBot",
	"SSL Labs", "SSL Labs ", "a wget", "wget", "\nwget", "wgetbot", " WGETbot", "libwww-perl", "a\nlibwww-perl",
	strings.Repeat("AdsBot-Google-", 60), strings.Repeat("sentry/", 90), strings.Repeat("Bot", 400), strings.Repeat("\u212a", 400),
}

func swapCase(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsUpper(r) {
			return unicode.ToLower(r)
		}
		return unicode.ToUpper(r)
	}, text)
}

// Random texts seldom come near a pattern, so the fuzzer also puts the examples of two
// patterns into its text.
func FuzzPatternSet(f *testing.F) {
	for _, ua := range browsers {
		f.Add(ua, uint16(0), uint16(1), uint16(20))
	}
	for i, ua := range unusualAgents {
		f.Add(ua, uint16(i*31), uint16(i*17), uint16(i))
	}
	f.Fuzz(func(t *testing.T, ua string, first, second, at uint16) {
		sameAnswer(t, ua, false)
		names := matchers()["website"].new.names
		for _, number := range []uint16{first, second} {
			texts := patternExamples(t, names[int(number)%len(names)])
			place := int(at) % (len(ua) + 1)
			ua = ua[:place] + texts[int(at)%len(texts)] + ua[place:]
			sameAnswer(t, ua, false)
		}
	})
}

// What the list does not have today. Each pattern also stands alone, because one before it
// can match the same texts and decide.
func TestPatternSetWithOtherPatterns(t *testing.T) {
	patterns := []string{"ab", "x|yy", "(?:foo|b)ar", "a{2,3}zzz", "^only$", "[0-9]+-bot", "(?-i:Exact)", "\u00fcber", "\u212aelvin", "(one|two) three+", "fo+bar",
		"(?:foobar){0,2}one", "(?:foobar){1,2}two", "(?:foobar)?three", "(?:foobar)*four", "(?:foobar)+five", "(?:abcd|x?)Q", "(?:abcd|efgh)Q", "(?:abcd|)end$", "(?i:mixed)", "^(?-i:Begin)", "z*"}
	texts := []string{
		"", "AB", "a", "X", "yy", "Y", "foobar", "bar", "aazzz", "azzz", "AAAZZZ", "only", "only ", " only", "ONLY", "12-bot", "-bot", "Exact", "exact", "EXACT",
		"\u00fcber", "\u00dcBER", "\u212aelvin", "kelvin", "KELVIN", "two thre", "ONE THREEE", "three", "foooBAR", "fbar", "exact Exact",
		"one", "foobarONE", "two", "foobartwo", "foobar two", "FOUR", "five", "foobarfive", "q", "xq", "abcdq", "ABCD", "efghQ", "efgh", "end", "abcdEND", "end ", "MIXED", "Begin", "begin", " Begin",
	}
	check := func(patterns []string) {
		t.Helper()
		set, err := newPatternSet(patterns)
		if err != nil {
			t.Fatal(err)
		}
		for _, ua := range texts {
			want := ""
			for _, pattern := range patterns {
				if regexp.MustCompile(`(?i)(?:` + pattern + `)`).MatchString(ua) {
					want = pattern
					break
				}
			}
			if got := set.name(ua); got != want {
				t.Errorf("%q: %q is %q, want %q", patterns, ua, got, want)
			}
		}
	}
	for i, pattern := range patterns {
		check([]string{pattern})
		check(patterns[:i+1])
		matched, missed := 0, 0
		for _, ua := range texts {
			if regexp.MustCompile(`(?i)(?:` + pattern + `)`).MatchString(ua) {
				matched++
			} else {
				missed++
			}
		}
		if matched == 0 || missed == 0 && pattern != "z*" {
			t.Errorf("%q matches %d texts and misses %d: the texts do not test it", pattern, matched, missed)
		}
	}
	if _, err := newPatternSet([]string{"good", "(bad"}); err == nil {
		t.Error("no error for an invalid pattern")
	}
	if set, err := newPatternSet(nil); err != nil || set.name("anything") != "" {
		t.Errorf("no patterns: %v", err)
	}
	many := make([]string, 100) // more expressions than find remembers
	for i := range many {
		many[i] = strings.Repeat("y", i+3) + "[0-9]"
	}
	set, err := newPatternSet(many)
	if err != nil {
		t.Fatal(err)
	}
	if got := set.name(strings.Repeat("y", 120) + "7"); got != many[0] {
		t.Errorf("name %q, want the first", got)
	}
	if got := set.name(strings.Repeat("y", 120)); got != "" {
		t.Errorf("name %q, want none", got)
	}
}

func TestCrawlerListIsMostlyText(t *testing.T) {
	crawlers, err := loadCrawlers()
	if err != nil {
		t.Fatal(err)
	}
	if len(crawlers.names) < 1000 {
		t.Fatalf("got %d crawler patterns, want the whole list", len(crawlers.names))
	}
	if again, _ := loadCrawlers(); again != crawlers {
		t.Fatal("the crawler list was built more than once")
	}
	t.Logf("%d patterns, %d texts of %d bytes, %d expressions, %d without a text", len(crawlers.names), len(crawlers.texts), len(crawlers.stored), len(crawlers.expressions), len(crawlers.always)/2)
	if len(crawlers.expressions) > 40 || len(crawlers.always) > 0 {
		t.Errorf("%d expressions, %d of them run for every event: the filter gets slow", len(crawlers.expressions), len(crawlers.always)/2)
	}
}

func TestBotFilterAllocatesNothing(t *testing.T) {
	crawlers, err := loadCrawlers()
	if err != nil {
		t.Fatal(err)
	}
	e := &Enricher{crawlers: crawlers}
	for name, ua := range browsers {
		if got := testing.AllocsPerRun(20, func() { e.Bot(ua, netip.Addr{}, "") }); got > 1 { // the parsed referrer
			t.Errorf("%s: %v allocations", name, got)
		}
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

func BenchmarkBotFilter(b *testing.B) {
	agents := map[string]string{
		"browser": browsers["Chrome on Windows"],
		"phone":   browsers["in Instagram"],
		"crawler": "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
		"512":     strings.Repeat("Mozilla/5.0 (x) ", 32),
	}
	both := matchers()["website"]
	headless := regexp.MustCompile(`(?i)(?:HeadlessChrome|PhantomJS|Electron/|puppeteer)`)
	e := &Enricher{crawlers: both.new}
	for name, ua := range agents {
		b.Run("old/"+name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = headless.MatchString(ua) || both.old.all.MatchString(ua)
			}
		})
		b.Run("new/"+name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				e.Bot(ua, netip.Addr{}, "")
			}
		})
	}
}

func BenchmarkLoadCrawlers(b *testing.B) {
	patterns, err := crawlerPatterns()
	if err != nil {
		b.Fatal(err)
	}
	b.Run("old", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			regexp.MustCompile(`(?i)(?:` + strings.Join(patterns, "|") + `)`)
		}
	})
	b.Run("new", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := newPatternSet(patterns); err != nil {
				b.Fatal(err)
			}
		}
	})
}
