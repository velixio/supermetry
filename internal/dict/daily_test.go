package dict

import (
	"fmt"
	"testing"
	"time"
)

func TestValueCapFoldsAfterLimitPerSiteAndDay(t *testing.T) {
	c := newValueCap(200, 1)
	day1 := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 1)
	for i := 1; i <= 200; i++ {
		value := fmt.Sprintf("Chrome %d", i)
		if got := c.Admit(1, day1, BrowserVersion, value); got != value {
			t.Fatalf("value %d folded early: %q", i, got)
		}
	}
	tests := []struct {
		name  string
		site  int32
		day   time.Time
		kind  Kind
		value string
		want  string
	}{
		{name: "201st folds", site: 1, day: day1, kind: BrowserVersion, value: "Chrome 201", want: OtherValue},
		{name: "admitted value stays", site: 1, day: day1, kind: BrowserVersion, value: "Chrome 7", want: "Chrome 7"},
		{name: "kinds independent", site: 1, day: day1, kind: Language, value: "en", want: "en"},
		{name: "sites independent", site: 2, day: day1, kind: BrowserVersion, value: "Chrome 201", want: "Chrome 201"},
		{name: "next day resets", site: 1, day: day2, kind: BrowserVersion, value: "Chrome 201", want: "Chrome 201"},
		{name: "empty stays empty", site: 1, day: day2, kind: BrowserVersion, value: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := c.Admit(tt.site, tt.day, tt.kind, tt.value); got != tt.want {
				t.Errorf("Admit() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestValueCapRetainsOnlyCurrentAndPreviousDays(t *testing.T) {
	c := newValueCap(200, 1)
	day1 := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 1)
	day3 := day2.AddDate(0, 0, 1)

	c.Admit(1, day1, Language, "en")
	c.Admit(1, day2, Language, "fr")
	c.Admit(1, day3, Language, "de")
	c.Admit(2, day1, Language, "hi")

	for key := range c.seen {
		if key.day < c.newest-1 {
			t.Fatalf("stale cap day %d retained with newest %d", key.day, c.newest)
		}
	}
	if len(c.seen) != 2 {
		t.Fatalf("retained %d cap sets, want current and previous days only", len(c.seen))
	}
}

func TestDailyLimitAcrossDateLine(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 30, 0, 0, time.UTC)
	local := func(zone string) time.Time {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		return now.In(loc)
	}
	limit := NewDailyLimit(0)
	east, west := local("Pacific/Kiritimati"), local("Pacific/Pago_Pago")
	limit.Admit(1, east, BrowserVersion, "1")
	for i := 1; i <= 200; i++ {
		value := fmt.Sprint(i)
		if got := limit.Admit(2, west, BrowserVersion, value); got != value {
			t.Fatalf("version %d became %q", i, got)
		}
	}
	if got := limit.Admit(2, west, BrowserVersion, "201"); got != OtherValue {
		t.Fatalf("201st version = %q", got)
	}
}

func TestDailyLimitEvictsDatesOutsideTimeZoneSpread(t *testing.T) {
	limit := NewDailyLimit(1)
	start := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	for i := range 4 {
		limit.Admit(1, start.AddDate(0, 0, i), City, "one")
	}
	if got := len(limit.values.seen); got != 3 {
		t.Fatalf("retained %d dates, want 3", got)
	}
	if got := limit.Admit(1, start.AddDate(0, 0, 1), City, "two"); got != OtherValue {
		t.Fatalf("oldest current date lost its limit: %q", got)
	}
}

func TestDailyLimitReservesBuiltInEventNames(t *testing.T) {
	day := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	for _, name := range []string{
		"Web Vitals", "Outbound Link: Click", "File Download", "Form: Submit", "404",
		"identify", "$app_open", "Stripe: Purchase", "Stripe: Renewal", "Stripe: Payment",
	} {
		t.Run(name, func(t *testing.T) {
			limit := NewDailyLimit(1)
			limit.Admit(2, day, EventName, "Signup")
			if got := limit.Admit(2, day, EventName, name); got != name {
				t.Errorf("%q after the limit = %q", name, got)
			}
			for _, tt := range []struct {
				kind        Kind
				value, want string
			}{
				{EventName, name, name},
				{EventName, "Signup", "Signup"},
				{EventName, "Purchase", OtherValue},
				{EventName, "Signup", "Signup"},
				{Path, "/first", "/first"},
				{Path, name, OtherValue},
			} {
				if got := limit.Admit(1, day, tt.kind, tt.value); got != tt.want {
					t.Errorf("kind %d value %q = %q, want %q", tt.kind, tt.value, got, tt.want)
				}
			}
		})
	}
}

func TestDailyLimitMatchesBuiltInEventNamesExactly(t *testing.T) {
	limit := NewDailyLimit(1)
	day := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	limit.Admit(1, day, EventName, "Signup")
	for _, name := range []string{"web vitals", " Web Vitals", "Web Vitals ", "Web  Vitals", "Stripe: Custom", "$app_open_1"} {
		if got := limit.Admit(1, day, EventName, name); got != OtherValue {
			t.Errorf("%q bypassed the daily limit", name)
		}
	}
}
