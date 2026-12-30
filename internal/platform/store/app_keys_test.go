package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/platform/appkeys"
	"supermetry/internal/platform/store"
	"supermetry/internal/testpg"
)

func newAppKeyStore(t *testing.T) (*store.Store, int32) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var orgID int64
	if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values ('K','keys-org') returning id`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	var siteID int32
	if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,kind,timezone,allowed_hosts,retention_class) values ($1,'keyssite0001','K','app','UTC','{}',90) returning id`, orgID).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	return &store.Store{Pool: pool}, siteID
}

func TestSaveAppKey(t *testing.T) {
	s, siteID := newAppKeyStore(t)
	ctx := t.Context()
	rotate := func() (string, [32]byte) {
		t.Helper()
		plain, prefix, hash, err := appkeys.New()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.RotateAppKey(ctx, siteID, nil, prefix, hash, time.Now()); err != nil {
			t.Fatal(err)
		}
		return plain, hash
	}
	old, oldHash := rotate()
	plain, hash := rotate()
	if saved, err := s.SaveAppKey(ctx, siteID, hash, old); err == nil || saved {
		t.Fatal("accepted mismatched plaintext")
	}
	check := func(id int32, digest [32]byte, key string, want bool) {
		t.Helper()
		if saved, err := s.SaveAppKey(ctx, id, digest, key); err != nil || saved != want {
			t.Fatalf("saved=%v, want %v, err=%v", saved, want, err)
		}
	}
	check(siteID+1, hash, plain, false)
	check(siteID, oldHash, old, false)
	check(siteID, hash, plain, true)
	check(siteID, hash, plain, false)
	rows, err := s.ListAppKeys(ctx, siteID)
	if err != nil || len(rows) != 2 || rows[0].PublicKey != plain || rows[1].PublicKey != "" {
		t.Fatalf("unexpected public key listing: %v", err)
	}
	active, err := s.ActiveAppKeys(ctx)
	if err != nil || len(active) != 2 {
		t.Fatalf("active keys: %d, err=%v", len(active), err)
	}
	for _, row := range active {
		if row.Saved != (row.Hash == hash) || row.PublicKey != "" {
			t.Fatal("incorrect registry key metadata")
		}
	}
}

func TestRotateAppKeyGrace(t *testing.T) {
	s, siteID := newAppKeyStore(t)
	ctx := t.Context()
	pool := s.Pool
	h := func(b byte) [32]byte { var x [32]byte; x[0] = b; return x }
	expiry := func(b byte) *time.Time {
		var e *time.Time
		hb := h(b)
		if err := pool.QueryRow(ctx, `select expires_at from app_ingest_keys where hash=$1`, hb[:]).Scan(&e); err != nil {
			t.Fatalf("key %d: %v", b, err)
		}
		return e
	}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	week := 7 * 24 * time.Hour

	prev, err := s.RotateAppKey(ctx, siteID, nil, "aaaaaaaa", h(1), t0)
	if err != nil || prev != nil {
		t.Fatalf("first rotate prev=%v err=%v", prev, err)
	}
	t1 := t0.Add(time.Hour)
	prev, err = s.RotateAppKey(ctx, siteID, nil, "bbbbbbbb", h(2), t1)
	if err != nil || prev == nil || !prev.Equal(t1.Add(week)) {
		t.Fatalf("second rotate prev=%v err=%v", prev, err)
	}
	if e := expiry(1); e == nil || !e.Equal(t1.Add(week)) {
		t.Fatalf("first expiry=%v", e)
	}
	t2 := t0.Add(2 * time.Hour)
	if _, err = s.RotateAppKey(ctx, siteID, nil, "cccccccc", h(3), t2); err != nil {
		t.Fatal(err)
	}
	if e := expiry(1); e == nil || !e.Equal(t1.Add(week)) {
		t.Fatalf("first expiry changed: %v", e)
	}
	if e := expiry(2); e == nil || !e.Equal(t2.Add(week)) {
		t.Fatalf("second expiry=%v", e)
	}
	if e := expiry(3); e != nil {
		t.Fatalf("current key expiry=%v", e)
	}
	if _, err = s.RotateAppKey(ctx, siteID, nil, "dddddddd", h(4), t1.Add(week+time.Second)); err != nil {
		t.Fatal(err)
	}
	var n int
	hOne := h(1)
	if err := pool.QueryRow(ctx, `select count(*) from app_ingest_keys where hash=$1`, hOne[:]).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired key rows=%d err=%v", n, err)
	}
	// ListAppKeys/ActiveAppKeys use now(); all remaining test keys expire in 2026-01, so only the current key is listed.
	list, err := s.ListAppKeys(ctx, siteID)
	if err != nil || len(list) != 1 || list[0].Prefix != "dddddddd" {
		t.Fatalf("list=%+v err=%v", list, err)
	}
	active, err := s.ActiveAppKeys(ctx)
	if err != nil || len(active) != 1 || active[0].SiteID != siteID || active[0].Hash != h(4) {
		t.Fatalf("active=%+v err=%v", active, err)
	}
}

func TestRotateAppKeyConcurrentKeepsOneCurrent(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var orgID int64
	if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values ('K','keys-race') returning id`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	var siteID int32
	if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,kind,timezone,allowed_hosts,retention_class) values ($1,'keysrace0001','K','app','UTC','{}',90) returning id`, orgID).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	s := &store.Store{Pool: pool}
	now := time.Now()
	if _, err := s.RotateAppKey(ctx, siteID, nil, "seedseed", [32]byte{9}, now); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.RotateAppKey(ctx, siteID, nil, "racerace", [32]byte{byte(i + 1)}, now); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var current int
	if err := pool.QueryRow(ctx, `select count(*) from app_ingest_keys where site_id=$1 and expires_at is null`, siteID).Scan(&current); err != nil || current != 1 {
		t.Fatalf("current keys=%d err=%v", current, err)
	}
}
