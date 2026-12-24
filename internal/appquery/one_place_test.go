package appquery_test

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/querylimit"
)

// A request that reads twice waits for one place only. If it waited twice, its
// answer could come after the server has closed the connection. Here another
// read is next in the queue and keeps its place until the end of the test.
func TestReadsOfOneRequestShareAPlace(t *testing.T) {
	e := productSetup(t, "2026-10-08")
	ctx := context.Background()
	for name, read := range map[string]func(*querylimit.Limiter) error{
		"adoption": func(l *querylimit.Limiter) error {
			series, totals, err := e.q.WithLimit(l).AdoptionReport(ctx, e.scope, productRange(), "release")
			if err == nil && (len(series) == 0 || len(totals) == 0) {
				t.Errorf("%d days, %d totals", len(series), len(totals))
			}
			return err
		},
		"active users and engagement": func(l *querylimit.Limiter) error {
			active, _, err := e.q.WithLimit(l).ActiveUsersAndEngagement(ctx, e.scope, productRange())
			if err == nil && active.Distinct == 0 {
				t.Error("no active users")
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			reads := querylimit.New(1, 2*time.Second) // one place
			lock, err := e.p.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback(ctx) //nolint:errcheck
			if _, err := lock.Exec(ctx, `lock table app_active_day in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			got := make(chan error, 1)
			go func() { got <- read(reads) }()
			for blocked := 0; blocked == 0; time.Sleep(5 * time.Millisecond) {
				if err := e.p.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
			}
			next, stop := context.WithTimeout(ctx, 10*time.Second)
			gone := make(chan struct{})
			defer func() { stop(); <-gone }()
			go func() {
				defer close(gone)
				if _, done, err := reads.Begin(next, e.p.Pool); err == nil {
					<-next.Done()
					done()
				}
			}()
			time.Sleep(100 * time.Millisecond) // the other read is in the queue now
			if err := lock.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-got; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The rows of the fixture are of the class 90. After a change of the setting they
// still count.
func TestEngagementAfterAChangeOfRetention(t *testing.T) {
	e := productSetup(t, "2026-10-08")
	ctx := context.Background()
	want, err := e.q.Engagement(ctx, e.scope, productRange())
	if err != nil || want.Sessions == 0 {
		t.Fatalf("%d sessions, %v", want.Sessions, err)
	}
	changed := e.scope
	changed.RetentionDays = 0
	if got, err := e.q.Engagement(ctx, changed, productRange()); err != nil || got.Sessions != want.Sessions {
		t.Errorf("%d sessions after the change, %v; want %d", got.Sessions, err, want.Sessions)
	}
}
