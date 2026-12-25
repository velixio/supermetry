package appsessions

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestLateSessionsOfErasedPeopleLoseTheInstall(t *testing.T) {
	pool := fixture(t)
	ctx := context.Background()
	user, device, other := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{3}, 32)
	if _, err := pool.Exec(ctx, `insert into app_erasure_requests(site_id,user_hash,status,requested_by,completed_at) values (7,$1,'done','user:1',now())`, user); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at)
		values (7,1,sha256(convert_to('i:'||encode($1::bytea,'hex'),'UTF8')),'done','user:1',now())`, device); err != nil {
		t.Fatal(err)
	}
	w := newWriter(pool, WriterConfig{}, nil)
	var batch []Update
	for _, s := range []struct {
		name    string
		install []byte
		ago     time.Duration
	}{{"device", device, 10 * time.Minute}, {"new", user, 0}, {"other", other, 10 * time.Minute}, {"user", user, 10 * time.Minute}} {
		u := upd("ok", 0)
		u.SessionHash, u.InstallHash, u.at = []byte(s.name), s.install, time.Now().Add(-s.ago)
		batch = append(batch, u)
	}
	if err := w.upsert(ctx, batch); err != nil {
		t.Fatal(err)
	}
	var stored, named string
	if err := pool.QueryRow(ctx, `select string_agg(convert_from(session_hash,'UTF8'),' ' order by session_hash),
		string_agg(convert_from(session_hash,'UTF8'),' ' order by session_hash) filter (where install_hash is not null) from app_sessions`).Scan(&stored, &named); err != nil {
		t.Fatal(err)
	}
	if stored != "device new other user" || named != "new other" {
		t.Fatalf("stored: %s; with an install: %s", stored, named)
	}
}
