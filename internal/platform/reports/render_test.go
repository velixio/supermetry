package reports

import (
	"html"
	"strings"
	"testing"
	"time"

	"supermetry/internal/sites"
)

func TestRenderIncludesMetricsBreakdownsAndChanges(t *testing.T) {
	t.Parallel()

	message := Render(sites.Site{PublicID: "example-site", TZ: time.UTC}, Summary{
		Cadence:   Weekly,
		Visitors:  120,
		Pageviews: 300,
		Pages: []Breakdown{
			{Value: "/one", Visitors: 50, Pageviews: 80},
			{Value: "/two", Visitors: 40, Pageviews: 70},
			{Value: "/three", Visitors: 30, Pageviews: 60},
			{Value: "/four", Visitors: 20, Pageviews: 50},
			{Value: "/five", Visitors: 10, Pageviews: 40},
			{Value: "/six", Visitors: 5, Pageviews: 10},
		},
		Sources: []Breakdown{
			{Value: "Google", Visitors: 70, Pageviews: 140},
			{Value: "Direct", Visitors: 50, Pageviews: 160},
		},
	}, Summary{Visitors: 100, Pageviews: 250})

	if message.Subject != "example-site — weekly report" {
		t.Fatalf("Subject = %q", message.Subject)
	}
	for _, want := range []string{"120 visitors", "+20.0%", "300 pageviews", "/one", "/five", "Google", "Direct"} {
		if !strings.Contains(message.Text, want) {
			t.Errorf("text does not contain %q:\n%s", want, message.Text)
		}
		if !strings.Contains(html.UnescapeString(message.HTML), want) {
			t.Errorf("HTML does not contain %q:\n%s", want, message.HTML)
		}
	}
	if strings.Contains(message.Text, "/six") || strings.Contains(message.HTML, "/six") {
		t.Fatal("rendered more than five pages")
	}
}

func TestRenderNamesEmptyValuesLikeTheDashboard(t *testing.T) {
	t.Parallel()

	const direct, unknown = "Direct / none", "Direct or unknown"
	for name, test := range map[string]struct {
		site      sites.Site
		want, not string
	}{
		"profiles on":  {sites.Site{ProfilesEnabled: true}, direct, unknown},
		"demo":         {sites.Site{Demo: true}, direct, unknown},
		"profiles off": {sites.Site{}, unknown, direct}, // the project does not keep where visits came from
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test.site.PublicID, test.site.TZ = "example-site", time.UTC
			message := Render(test.site, Summary{
				Cadence: Monthly,
				Pages:   []Breakdown{{Visitors: 3, Pageviews: 4}},
				Sources: []Breakdown{{Visitors: 50, Pageviews: 160}, {Value: "Google", Visitors: 7, Pageviews: 9}},
			}, Summary{})

			for _, want := range []string{"- Unknown: 3 visitors, 4 pageviews", "- " + test.want + ": 50 visitors, 160 pageviews", "- Google: 7 visitors, 9 pageviews"} {
				if !strings.Contains(message.Text, want) {
					t.Errorf("text does not contain %q:\n%s", want, message.Text)
				}
			}
			text := html.UnescapeString(message.HTML)
			for _, want := range []string{"Unknown", test.want, "Google"} {
				if !strings.Contains(text, want) {
					t.Errorf("HTML does not contain %q:\n%s", want, text)
				}
			}
			if strings.Contains(message.Text+text, test.not) {
				t.Errorf("the report says %q", test.not)
			}
		})
	}
}

func TestRenderWithoutPreviousData(t *testing.T) {
	t.Parallel()

	message := Render(sites.Site{PublicID: "example-site"}, Summary{Visitors: 20}, Summary{})
	for name, body := range map[string]string{"text": message.Text, "HTML": html.UnescapeString(message.HTML)} {
		if strings.Count(body, "(no previous data to compare)") != 2 || strings.Contains(body, "0.0%") {
			t.Errorf("%s should explain both missing comparisons", name)
		}
	}
}
