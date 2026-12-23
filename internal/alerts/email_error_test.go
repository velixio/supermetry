package alerts

import (
	"context"
	"strings"
	"testing"
	"time"

	"supermetry/internal/config"
	"supermetry/internal/platform/mail"
	"supermetry/internal/sites"
)

// The delivery history has the whole error of a failed email. What is logged,
// by the failure callback and by the scheduler, names only the step.
func TestFailedAlertEmailIsLoggedAsAStep(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	repo := &fakeRepository{
		alerts:   []Alert{{ID: 7, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{1}, Enabled: true}},
		channels: []DeliveryChannel{{ID: 1, Kind: ChannelEmail, Recipients: []string{"someone@example.test"}, Enabled: true}},
	}
	// Nothing listens on port 1.
	mailer := mail.NewManager(config.SMTP{Host: "127.0.0.1", Port: 1, From: "supermetry@example.com"}, nil, nil)
	var logged []string
	evaluator := NewEvaluator(repo, &fakeMetricSource{}, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 2},
		NewDispatcher(mailer, nil, nil), func() time.Time { return now }, func(_, _ int64, _ ChannelKind, err error) { logged = append(logged, err.Error()) })
	err := evaluator.Run(context.Background())
	if err == nil {
		t.Fatal("the delivery did not fail")
	}
	if len(logged) != 1 {
		t.Fatalf("logged %q", logged)
	}
	for _, line := range append(logged, err.Error()) {
		if !strings.Contains(line, "send alert email: connect SMTP") || strings.Contains(line, "127.0.0.1") {
			t.Errorf("logged %q", line)
		}
	}
	if last := repo.records[len(repo.records)-1]; !strings.Contains(last.ErrorText, "send alert email: connect SMTP: dial tcp 127.0.0.1") {
		t.Errorf("history %q", last.ErrorText)
	}
}
