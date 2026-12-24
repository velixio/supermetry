package sitesvc

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/platform/store"
)

// A refresh that fails keeps the old list, so the log has to say why a new project
// does not appear.
func TestFailingScheduledRefreshIsLoggedOnce(t *testing.T) {
	service, _, principal, pool := newSites(t)
	ctx := context.Background()
	site, err := service.Create(ctx, principal, CreateInput{Name: "Shop", Hosts: []string{"shop.supermetry.com"}, Timezone: "UTC", RetentionDays: 30, RevenueCurrency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	set := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, site.ID); err != nil {
			t.Fatal(err)
		}
	}
	var logs lockedBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	registry := NewRegistry(&store.Store{Pool: pool}, 0)
	t.Cleanup(registry.Close)
	lines := func(ctx context.Context) []string {
		logs.Reset()
		registry.scheduledRefresh(ctx)
		registry.scheduledRefresh(ctx)
		return strings.Split(strings.TrimSpace(logs.String()), "\n")
	}

	set(`update sites set settings = settings || '{"replay":{"sample_rate":500}}' where id=$1`)
	if got := lines(ctx); len(got) != 1 || !strings.Contains(got[0], "level=ERROR") || !strings.Contains(got[0], "sample_rate must be") {
		t.Errorf("damaged replay setting: %q", got)
	}
	set(`update sites set settings = settings - 'replay' || '{"exclude_ips":["203.0.113.7x"]}' where id=$1`)
	if got := lines(ctx); len(got) != 1 || !strings.Contains(got[0], "excluded IP address") || strings.Contains(got[0], "203.0.113") {
		t.Errorf("damaged exclusion: %q", got)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if got := lines(ended); got[0] != "" {
		t.Errorf("ended context: %q", got)
	}
	set(`update sites set settings = settings - 'exclude_ips' where id=$1`)
	if got := lines(ctx); len(got) != 1 || !strings.Contains(got[0], "works again") {
		t.Errorf("repaired: %q", got)
	}

	// The refresh in the background uses it too.
	logs.Reset()
	background := NewRegistry(&store.Store{Pool: pool}, 10*time.Millisecond)
	t.Cleanup(background.Close)
	set(`update sites set settings = settings || '{"replay":{"sample_rate":500}}' where id=$1`)
	for end := time.Now().Add(10 * time.Second); !strings.Contains(logs.String(), "sample_rate must be"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the background refresh logs nothing")
		}
	}
}

// lockedBuffer is a log that two goroutines use.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
