package writer

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/db"
	"supermetry/internal/session"
)

// Two servers that lock the same rows in different orders deadlock.
// A server gets its events, visits and clicks in any order.
func TestRowsAreStoredInOneOrder(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value
		select n,1,'order'||lpad(n::text,7,'0'),'Site','UTC',30 from generate_series(2,30) n`); err != nil {
		t.Fatal(err)
	}
	var events []Event
	var visits []session.Snapshot
	cells := map[heatmapCell]int32{}
	for n := 30; n > 0; n-- {
		at := day.Add(9 * time.Hour)
		events = append(events, Event{Hit: session.Hit{SiteID: int32(n), Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: int64(n)},
			SessionID: int64(n), ProfileExternalID: fmt.Sprintf("user-%02d", n)})
		visits = append(visits, session.Snapshot{SiteID: 1, SessionID: int64(n), VisitorID: int64(n), Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Pageviews: 1})
		cells[heatmapCell{siteID: 1, day: day, pathID: 2, device: DeviceDesktop, gx: 3, gy: int32(n)}] = 1
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := upsertProfiles(ctx, tx, events); err != nil {
			return err
		}
		return upsertSiteLastEvents(ctx, tx, events)
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.upsertSessions(ctx, visits); err != nil {
		t.Fatal(err)
	}
	if err := w.upsertHeatmaps(ctx, cells); err != nil {
		t.Fatal(err)
	}
	for table, key := range map[string]string{"profiles": "site_id", "site_last_event": "site_id", "sessions": "session_id", "heatmap_cells": "gy"} {
		var sorted bool
		if err := pool.QueryRow(ctx, `select count(*)=30 and array_agg(`+key+` order by ctid)=array_agg(`+key+` order by `+key+`) from `+table).Scan(&sorted); err != nil || !sorted {
			t.Errorf("30 rows of %s in one order: %t, %v", table, sorted, err)
		}
	}
}
