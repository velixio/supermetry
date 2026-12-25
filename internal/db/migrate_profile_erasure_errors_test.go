package db

import (
	"context"
	"testing"

	"supermetry/internal/testpg"
)

// The texts are those of the servers before the migration.
func TestErasureErrorsNameNoFileAfterTheMigration(t *testing.T) {
	t.Parallel()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		if migration.version < 349 {
			if err := applyMigration(ctx, conn, migration); err != nil {
				conn.Release()
				t.Fatal(err)
			}
		}
	}
	conn.Release()
	const (
		generic = "an internal error; the server log has the details"
		old     = `the old storage of the recordings was not cleaned: input/output error (if that storage is gone for good, choose "Stop using the old storage" in the replay storage settings)`
	)
	tests := []struct{ before, open, audit string }{
		{`delete replay blob "replay/1/2026-10-09/987654.gz": delete replay blob: unlinkat replay/1/2026-10-09/987654.gz: permission denied`,
			generic, `delete replay blob [file]: delete replay blob: unlinkat [file]: permission denied`},
		{`delete replay blob "replay/1/2026-10-09/987654.gz": remove /var/lib/my server/replays/replay/1/2026-10-09/987654.gz: input/output error`,
			generic, `delete replay blob [file]: remove [file]: input/output error`},
		{`delete replay blob "replay/1/2026-10-09/987654.gz": open replay disk directory: open /var/lib/supermetry/replays: no such file or directory`,
			generic, `delete replay blob [file]: open replay disk directory: open [file]: no such file or directory`},
		{`delete replay blob "replay/1/2026-10-09/987654.gz": stat replay S3 object: Head "https://s3.example.test/bucket/replay/1/2026-10-09/987654.gz": dial tcp 192.0.2.7:443: connect: connection refused`,
			generic, `delete replay blob [file]: stat replay S3 object: Head [file]: dial tcp 192.0.2.7:443: connect: connection refused`},
		{`delete replay blob "replay/1/2026-10-09/987654.gz": delete replay S3 object: Access Denied.`,
			generic, `delete replay blob [file]: delete replay S3 object: Access Denied.`},
		{`complete replay blob work "replay/1/2026-10-09/987654.gz": profile erasure request not found`,
			generic, `complete replay blob work [file]: profile erasure request not found`},
		{`delete replay blob "replay/1/2026-10-09/987654.gz": delete replay blob: unlinkat replay\1\2026-10-09\987654.gz: Access is denied.`,
			generic, `delete replay blob [file]: delete replay blob: unlinkat [file]: Access is denied.`},
		{`delete replay blob "replay/1/2026-10-09/987654.gz": open replay disk directory: open C:\Program Files\sm\replays: The system cannot find the path specified.`,
			generic, `delete replay blob [file]: open replay disk directory: open [file]: The system cannot find the path specified.`},
		{`erase sessions: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)`, generic, `erase sessions: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)`},
		{`worker lease expired too many times`, `worker lease expired too many times`, `worker lease expired too many times`},
		{generic, generic, generic},
		{old, old, old},
		{`delete replay blob "replay/1/2026-10-09/987654.gz": ` + old, old, `delete replay blob [file]: ` + old},
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values(7,1,'website00001','Site','UTC',30)`); err != nil {
		t.Fatal(err)
	}
	for i, test := range tests {
		if _, err := pool.Exec(ctx, `insert into profile_erasure_requests(site_id,profile_id,external_hash,requested_by,status,last_error)
			values (7,$1::bigint,sha256($1::bigint::text::bytea),'user:1',case when $1::bigint%2=0 then 'failed' else 'pending' end,$2)`, i, test.before); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into audit_log(org_id,action,target_type,target_id,metadata) values (1,'profile.erasure_failed','profile',$1,jsonb_build_object('site_id',7,'attempts',20,'error',$2::text))`, i, test.before); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into profile_erasure_requests(site_id,profile_id,external_hash,requested_by) values (7,100,sha256('100'),'user:1');
insert into audit_log(org_id,action,target_type,target_id,metadata) values (1,'export.failed','site',100,'{"error":"a/b"}'),(1,'profile.erasure_failed','profile',101,'{"site_id":7}')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for i, test := range tests {
		var open, audit string
		var kept bool
		if err := pool.QueryRow(ctx, `select last_error,(select metadata->>'error' from audit_log where action='profile.erasure_failed' and target_id=$1),
			(select metadata-'error'='{"site_id":7,"attempts":20}' from audit_log where action='profile.erasure_failed' and target_id=$1)
			from profile_erasure_requests where profile_id=$1`, i).Scan(&open, &audit, &kept); err != nil {
			t.Fatal(err)
		}
		if open != test.open || audit != test.audit || !kept {
			t.Errorf("%s\n open  %s\n audit %s\n the rest is kept: %v", test.before, open, audit, kept)
		}
	}
	var untouched bool
	if err := pool.QueryRow(ctx, `select (select last_error is null from profile_erasure_requests where profile_id=100)
		and (select metadata='{"error":"a/b"}' from audit_log where target_id=100) and (select metadata='{"site_id":7}' from audit_log where target_id=101)`).Scan(&untouched); err != nil || !untouched {
		t.Errorf("something else was changed (%v)", err)
	}
}
