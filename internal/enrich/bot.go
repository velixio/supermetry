package enrich

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"supermetry/internal/sites"
)

const MaxReferrerSpamFileBytes = 1 << 20

// BotReason records why traffic was filtered.
type BotReason int8

const (
	BotNone BotReason = iota
	BotUserAgent
	BotHeadless
	BotDatacenter // retired: VPN, proxy and hosting traffic counts as real visitors
	BotSpamReferrer
)

// headlessTexts are looked for in the folded user agent.
var headlessTexts = []string{"headlesschrome", "phantomjs", "electron/", "puppeteer"}

func isHeadless(folded []byte) bool {
	for _, text := range headlessTexts {
		if bytes.Contains(folded, []byte(text)) {
			return true
		}
	}
	return false
}

//go:embed lists/crawler-user-agents.json
var crawlerUserAgentsJSON []byte

//go:embed lists/referrer-spam.txt
var referrerSpam []byte

type crawlerEntry struct {
	Pattern string `json:"pattern"`
}

// maxBotUA is how much of a user agent the bot filter reads, in bytes.
const maxBotUA = 512

func botUA(ua string) string {
	if len(ua) <= maxBotUA {
		return ua
	}
	end := maxBotUA
	for end > maxBotUA-utf8.UTFMax && !utf8.RuneStart(ua[end]) {
		end--
	}
	return ua[:end]
}

// Bot returns the first matching filter reason in precedence order.
func (e *Enricher) Bot(ua string, ip netip.Addr, referrer string) BotReason {
	return e.BotWithBlockedReferrers(ua, ip, referrer, nil)
}

// BotWithBlockedReferrers applies the global and per-site spam-referrer lists.
func (e *Enricher) BotWithBlockedReferrers(ua string, ip netip.Addr, referrer string, blocked []string) BotReason {
	ua = botUA(ua)
	var room [maxBotUA]byte
	folded := foldUA(room[:0], ua)
	switch {
	case isHeadless(folded):
		return BotHeadless
	case ua == "" || e.crawlers.find(ua, folded) >= 0:
		return BotUserAgent
	case e.isSpamReferrer(referrer, blocked):
		return BotSpamReferrer
	default:
		return BotNone
	}
}

// BotRule returns bounded filter metadata for a matched bot. It never returns
// request-provided user-agent or referrer text.
func (e *Enricher) BotRule(ua, _ string, reason BotReason) string {
	switch reason {
	case BotHeadless:
		return "headless"
	case BotSpamReferrer:
		return "spam_referrer"
	case BotUserAgent:
		ua = botUA(ua)
		var room [maxBotUA]byte
		if found := e.crawlers.find(ua, foldUA(room[:0], ua)); found >= 0 {
			return e.crawlers.names[found]
		}
		return "crawler_list"
	default:
		return ""
	}
}

// maxHostname is the length of the longest DNS name, without the dot at its end.
const maxHostname = 253

func (e *Enricher) isSpamReferrer(referrer string, blocked []string) bool {
	u, err := url.Parse(referrer)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := normalizeSpamHost(u.Hostname())
	if len(host) > maxHostname {
		return false
	}
	for {
		if _, ok := e.spam[host]; ok || containsDomain(blocked, host) {
			return true
		}
		dot := strings.IndexByte(host, '.')
		if dot < 0 {
			return false
		}
		host = host[dot+1:]
	}
}

func normalizeSpamHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

func containsDomain(domains []string, host string) bool {
	for _, domain := range domains {
		if host == domain {
			return true
		}
	}
	return false
}

// MergeReferrerSpamFile validates and merges an operator-maintained domain list.
// It is intended for startup use before the Enricher is shared by handlers.
func (e *Enricher) MergeReferrerSpamFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open referrer spam file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat referrer spam file: %w", err)
	}
	if info.Size() > MaxReferrerSpamFileBytes {
		return fmt.Errorf("referrer spam file exceeds %d bytes", MaxReferrerSpamFileBytes)
	}
	lines := make([]string, 0)
	scanner := bufio.NewScanner(io.LimitReader(file, MaxReferrerSpamFileBytes+1))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read referrer spam file: %w", err)
	}
	normalized, err := sites.NormalizeBlockedReferrers(lines, 0)
	if err != nil {
		return fmt.Errorf("validate referrer spam file: %w", err)
	}
	for _, domain := range normalized {
		e.spam[domain] = struct{}{}
	}
	return nil
}

// crawlerPatternOverrides narrows upstream patterns that also match real
// in-app browsers. WhatsApp's link-preview fetcher sends "WhatsApp/2.x", but
// its in-app browser is a normal Android WebView whose user agent merely ends
// with "WhatsApp/2.x"; an unanchored match dropped those visitors as bots.
var crawlerPatternOverrides = map[string]string{
	"WhatsApp": "^WhatsApp/",
}

// httpClientPatterns are the patterns of the list that name an HTTP library or tool
// and not a crawler. Servers, apps and scripts report their own errors with them. The
// value is what still counts as a crawler, if anything.
var httpClientPatterns = map[string]string{
	"[wW]get":               `.wget|^wgetbot`,
	"^Apache-HttpClient":    "",
	"^HTTPie\\/":            "",
	"^PHP-Curl-Class":       "",
	"^curl":                 "",
	"CustomAsyncHttpClient": "",
	"Fetch\\/":              "", // also matches node-fetch/1.0
	"Go-http-client":        "",
	"HttpUrlConnection":     "",
	"Indy Library":          "",
	"Pcore-HTTP":            "",
	"Python-urllib":         "",
	"aiohttp":               "",
	"axios":                 "",
	"http_get":              "",
	"httpx":                 "",
	"libwww-perl":           `.libwww-perl`,
	"lwp-trivial":           "",
	"node-fetch":            "",
	"okhttp":                "",
	"python-requests":       "",
	"sindresorhus\\/got":    "",
	"AHC\\/":                "",
	"Jetty":                 "",
	"AnyEvent":              "",
	"httpunit":              "",
	"Salesforce\\.com":      "",
}

func crawlerPatterns() ([]string, error) {
	var crawlers []crawlerEntry
	if err := json.Unmarshal(crawlerUserAgentsJSON, &crawlers); err != nil {
		return nil, fmt.Errorf("parse crawler list: %w", err)
	}
	patterns := make([]string, 0, len(crawlers))
	for _, crawler := range crawlers {
		pattern := crawler.Pattern
		if override, ok := crawlerPatternOverrides[pattern]; ok {
			pattern = override
		}
		if pattern != "" {
			patterns = append(patterns, pattern)
		}
	}
	return patterns, nil
}

// loadCrawlers builds the crawler matcher once per process; it is immutable and
// shared by every Enricher.
var loadCrawlers = sync.OnceValues(func() (*patternSet, error) {
	patterns, err := crawlerPatterns()
	if err != nil {
		return nil, err
	}
	return newPatternSet(patterns)
})

func loadSpamReferrers() (map[string]struct{}, error) {
	spam := make(map[string]struct{})
	scanner := bufio.NewScanner(bytes.NewReader(referrerSpam))
	for scanner.Scan() {
		domain := normalizeSpamHost(strings.TrimSpace(scanner.Text()))
		if domain != "" && !strings.HasPrefix(domain, "#") {
			spam[domain] = struct{}{}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("parse spam list: %w", err)
	}
	return spam, nil
}

// loadAppCrawlers builds the patterns of IsCrawlerUA with the first app event.
var loadAppCrawlers = sync.OnceValues(func() (*patternSet, error) {
	patterns, err := crawlerPatterns()
	if err != nil {
		return nil, err
	}
	kept := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		if rest, client := httpClientPatterns[pattern]; client {
			pattern = rest
		}
		if pattern != "" {
			kept = append(kept, pattern)
		}
	}
	return newPatternSet(kept)
})

// IsCrawlerUA reports whether an app event with this user agent comes from a
// crawler. Unlike Bot it needs no Enricher and treats an empty user agent as not
// a crawler, because SDKs outside browsers may send none. Sentry SDKs, HTTP
// libraries and headless browsers are none either: servers, scripts and automated
// test runs report their own errors.
func IsCrawlerUA(ua string) bool {
	ua = botUA(ua)
	if ua == "" || strings.HasPrefix(ua, "sentry.") || strings.HasPrefix(ua, "sentry-") {
		return false
	}
	var room [maxBotUA]byte
	folded := foldUA(room[:0], ua)
	if isHeadless(folded) {
		return false
	}
	crawlers, err := loadAppCrawlers()
	return err == nil && crawlers.find(ua, folded) >= 0
}
