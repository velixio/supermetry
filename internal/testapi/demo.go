package testapi

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/alerts"
	"supermetry/internal/closer"
	"supermetry/internal/demo"
	"supermetry/internal/platform/authz"
	analyticsquery "supermetry/internal/query"
	"supermetry/internal/replay"
)

// DemoSite creates a web project with the visits, profiles, events, orders, recordings and
// clicks of the given number of days up to Now, and closes all days but the last.
func (e *Env) DemoSite(t testing.TB, org Org, days int) Site {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	index := replay.NewIndexWriter(e.Pool, 5*time.Millisecond, nil)
	done := make(chan error, 1)
	go func() { done <- index.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("close replay index: %v", err)
		}
	}()
	if err := e.dictionary.Load(ctx); err != nil {
		t.Fatalf("load dictionary: %v", err)
	}
	service := demo.New(demo.Deps{
		Pool: e.Pool, Registry: e.registry, Dict: e.dictionary,
		Authz: func(context.Context, authz.Principal, int64) error { return nil },
		Audit: func(context.Context, pgx.Tx, authz.Principal, int64, int32) error { return nil },
		Blobs: e.blobs, Index: index, Alerts: alerts.New(e.data, nil, nil), Definitions: e.definitions,
		Now: func() time.Time { return e.Now }, Seed: 123, Visitors: 40, Window: days,
	})
	defer service.Close()
	created, err := service.Create(ctx, authz.Principal{UserID: org.Owner.ID, OrgID: org.ID, Role: authz.RoleOwner}, org.ID, "UTC")
	if err != nil {
		t.Fatalf("seed demo site: %v", err)
	}
	service.Wait()
	return Site{ID: created.ID, PublicID: created.PublicID, OrgID: org.ID}
}

// Blobs is the storage of the recordings.
func (e *Env) Blobs() replay.BlobStore { return e.blobs }

// NewEngine returns the reports of another server, on its own connections.
func (e *Env) NewEngine(pool *pgxpool.Pool) *analyticsquery.Engine {
	return analyticsquery.NewEngine(pool, e.dictionary, e.registry, e.definitions)
}

// ForgetPlans makes the next report ask which days have only totals. A server does so after
// some seconds by itself.
func (e *Env) ForgetPlans(site Site) { e.engine.InvalidateSite(site.ID) }

// RemoveDetails leaves only the totals of closed days of a project: it stores them, marks the
// days and deletes their single visits and events.
func (e *Env) RemoveDetails(t testing.TB, site Site, days ...time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := closer.NewRollupBackfill(e.Pool, analyticsquery.CurrentRollupLayout(), nil).Run(ctx); err != nil {
		t.Fatal(err)
	}
	for _, day := range days {
		version, err := e.engine.WriteDetailTotals(ctx, site.ID, day)
		if err != nil {
			t.Fatal(err)
		}
		if err := closer.MarkDetailsRemoved(ctx, e.Pool, analyticsquery.CurrentRollupLayout(), site.ID, day, version, closer.Marker{By: "test"}); err != nil {
			t.Fatalf("mark %s of site %d: %v", day.Format(time.DateOnly), site.ID, err)
		}
		for table, column := range map[string]string{
			"events": "local_day", "sessions": "local_day", "sessions_closed": "day", "custom_closed": "day", "verified_page_sessions": "day",
		} {
			if _, err := e.Pool.Exec(ctx, `delete from `+table+` where site_id=$1 and `+column+`=$2`, site.ID, day); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.engine.InvalidateSite(site.ID)
}
