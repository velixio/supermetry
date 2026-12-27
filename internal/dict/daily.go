package dict

import (
	"strings"
	"sync"
	"time"
)

const (
	dailyValues        = 10_000
	dailyCompactValues = 200 // versions, languages and hostnames
)

// DailyLimit bounds the different values that one site can add per local day and kind,
// for web and app projects alike.
type DailyLimit struct{ values, compact *valueCap }

// NewDailyLimit builds a DailyLimit. A limit above zero replaces the one of every kind.
func NewDailyLimit(limit int) *DailyLimit {
	values, compact := dailyValues, dailyCompactValues
	if limit > 0 {
		values, compact = limit, limit
	}
	// UTC+14 and UTC-11 can have current dates two days apart.
	return &DailyLimit{newValueCap(values, 2), newValueCap(compact, 2)}
}

// Admit returns value, or OtherValue once the site has used up its limit for the day.
func (l *DailyLimit) Admit(site int32, localDay time.Time, kind Kind, value string) string {
	switch kind {
	case EventName:
		// Only fixed names may bypass the cap. VisitEventSQL needs the exact
		// Web Vitals label to exclude measurements when rebuilding visits.
		switch value {
		case "Web Vitals", "Outbound Link: Click", "File Download", "Form: Submit", "404",
			"identify", "$app_open", "Stripe: Purchase", "Stripe: Renewal", "Stripe: Payment":
			return value
		}
	case BrowserVersion, OSVersion, Language, Hostname:
		return l.compact.Admit(site, localDay, kind, value)
	}
	return l.values.Admit(site, localDay, kind, value)
}

type capKey struct {
	site int32
	day  int32
	kind Kind
}

// valueCap bounds distinct dimension values per site, local day and kind in
// process memory. The closer makes the closed day exact (top 200 by sessions).
type valueCap struct {
	mu       sync.Mutex
	limit    int
	newest   int32
	lookback int32
	seen     map[capKey]map[string]struct{}
}

func newValueCap(limit int, lookback int32) *valueCap {
	return &valueCap{limit: limit, lookback: lookback, seen: make(map[capKey]map[string]struct{})}
}

// Admit returns value, or OtherValue once limit other values were admitted.
func (c *valueCap) Admit(site int32, localDay time.Time, kind Kind, value string) string {
	if value == "" {
		return ""
	}
	year, month, dayOfMonth := localDay.Date()
	day := int32(time.Date(year, month, dayOfMonth, 0, 0, 0, 0, time.UTC).Unix() / 86400)

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seen) == 0 || day > c.newest {
		c.newest = day
		for key := range c.seen {
			if key.day < day-c.lookback {
				delete(c.seen, key)
			}
		}
	}
	if day < c.newest-c.lookback {
		return value
	}
	key := capKey{site: site, day: day, kind: kind}
	set := c.seen[key]
	if set == nil {
		set = make(map[string]struct{})
		c.seen[key] = set
	}
	if _, ok := set[value]; !ok {
		if len(set) >= c.limit {
			return OtherValue
		}
		set[strings.Clone(value)] = struct{}{} // it can be a part of a longer text
	}
	return value
}
