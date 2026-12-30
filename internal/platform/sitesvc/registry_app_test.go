package sitesvc

import (
	"bytes"
	"context"
	"testing"
	"time"

	"supermetry/internal/platform/appkeys"
	coresites "supermetry/internal/sites"
)

func TestCreateAppInsertsHashSecret(t *testing.T) {
	service, registry, principal, pool := newSites(t)
	ctx := context.Background()
	app, err := service.Create(ctx, principal, CreateInput{Name: "App", Kind: coresites.KindApp, Timezone: "UTC", RetentionDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	loaded, _ := registry.Site(app.ID)
	if loaded.App == nil || len(loaded.App.HashSecret) != 32 {
		t.Fatalf("a new app carries a 32-byte secret: %+v", loaded.App)
	}
	web, err := service.Create(ctx, principal, CreateInput{Name: "Web", Hosts: []string{"example.com"}, Timezone: "UTC", RetentionDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from app_hash_secrets where site_id = $1`, web.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("web site secrets=%d err=%v", n, err)
	}
}

func TestRegistryLoadsAppHashSecret(t *testing.T) {
	service, registry, principal, pool := newSites(t)
	ctx := context.Background()
	app, err := service.Create(ctx, principal, CreateInput{Name: "App", Kind: coresites.KindApp, Timezone: "UTC", RetentionDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	secret := bytes.Repeat([]byte{7}, 32)
	if _, err := pool.Exec(ctx, `update app_hash_secrets set secret = $2 where site_id = $1`, app.ID, secret); err != nil {
		t.Fatal(err)
	}
	if err := registry.Invalidate(); err != nil {
		t.Fatal(err)
	}
	loaded, _ := registry.Site(app.ID)
	if loaded.App == nil || !bytes.Equal(loaded.App.HashSecret, secret) {
		t.Fatalf("secret not loaded: %+v", loaded.App)
	}
}

func TestRegistryRefreshAfterAppKeySave(t *testing.T) {
	service, registry, principal, _ := newSites(t)
	ctx := t.Context()
	app, err := service.Create(ctx, principal, CreateInput{Name: "App", Kind: coresites.KindApp, Timezone: "UTC", RetentionDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	plain, prefix, hash, err := appkeys.New()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.store.RotateAppKey(ctx, app.ID, nil, prefix, hash, time.Now()); err != nil {
		t.Fatal(err)
	}
	check := func(saved bool) {
		t.Helper()
		if err := registry.Invalidate(); err != nil {
			t.Fatal(err)
		}
		site, ok := registry.Site(app.ID)
		if !ok || site.App == nil || len(site.App.Keys) != 1 || site.App.Keys[0] != (coresites.AppKey{Hash: hash, Saved: saved}) {
			t.Fatalf("expected current key with Saved=%v", saved)
		}
	}
	check(false)
	if changed, err := registry.store.SaveAppKey(ctx, app.ID, hash, plain); err != nil || !changed {
		t.Fatalf("save key: changed=%v err=%v", changed, err)
	}
	check(true)
}

func TestRegistryByDSNKey(t *testing.T) {
	service, registry, principal, pool := newSites(t)
	ctx := context.Background()
	app, err := service.Create(ctx, principal, CreateInput{Name: "App", Kind: coresites.KindApp, Timezone: "UTC", RetentionDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	const live, revoked, expired = "0123456789abcdef0123456789abcdef", "11111111111111111111111111111111", "22222222222222222222222222222222"
	for _, key := range []string{live, revoked, expired} {
		if _, err := pool.Exec(ctx, `insert into app_ingest_keys(site_id,prefix,hash,kind,public_key,allowed_origins,expires_at,revoked_at)
			values ($1,$2,sha256(convert_to($3::text,'UTF8')),'dsn',$3,'{https://a.example.test}',
			case when $3=$4 then now()-interval '1 hour' end, case when $3=$5 then now() end)`,
			app.ID, key[:8], key, expired, revoked); err != nil {
			t.Fatal(err)
		}
	}
	// A native key must not be reachable as a DSN key.
	if _, err := pool.Exec(ctx, `insert into app_ingest_keys(site_id,prefix,hash) values ($1,'abcdefgh',sha256('x'))`, app.ID); err != nil {
		t.Fatal(err)
	}
	if err := registry.Invalidate(); err != nil {
		t.Fatal(err)
	}
	site, key, ok := registry.ByDSNKey(live)
	if !ok || site.ID != app.ID || key.PublicKey != live || len(key.AllowedOrigins) != 1 || key.AllowedOrigins[0] != "https://a.example.test" {
		t.Fatalf("live key: ok=%v site=%d key=%+v", ok, site.ID, key)
	}
	if _, _, ok := registry.ByDSNKey(revoked); ok {
		t.Error("revoked key resolved")
	}
	if _, _, ok := registry.ByDSNKey(expired); ok {
		t.Error("expired key resolved")
	}
	if _, _, ok := registry.ByDSNKey("abcdefgh"); ok {
		t.Error("native key resolved as DSN key")
	}
	loaded, _ := registry.Site(app.ID)
	if len(loaded.App.Keys) != 1 {
		t.Fatalf("native keys = %d, want 1 (DSN keys must not load as native keys)", len(loaded.App.Keys))
	}
	if _, _, ok := registry.ByDSNKey("33333333333333333333333333333333"); ok {
		t.Error("unknown key resolved")
	}
}
