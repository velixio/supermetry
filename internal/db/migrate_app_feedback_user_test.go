package db

import (
	"context"
	"testing"

	"supermetry/internal/testpg"
)

func TestAppFeedbackUserMigrationLeavesTheCopyToTheServer(t *testing.T) {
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
		if migration.version >= 345 {
			break
		}
		if err := applyMigration(ctx, conn, migration); err != nil {
			conn.Release()
			t.Fatal(err)
		}
	}
	conn.Release()
	if _, err := pool.Exec(ctx, `insert into orgs(id,name,slug) overriding system value values (1,'Feedback','feedback');
		insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values (7,1,'feedback0007','Seven','UTC',30);
		update instance_settings set settings='{"other": 1}';
		insert into app_feedback(site_id,event_id,at,message) values (7,'e',now(),'text')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var settings string
	if err := pool.QueryRow(ctx, `select settings::text from instance_settings`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	if want := `{"other": 1, "app_feedback_user_copy": {"after": 0}}`; settings != want {
		t.Fatalf("settings = %s, want %s", settings, want)
	}

	fresh, _ := testpg.New(t)
	if err := Migrate(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if err := fresh.QueryRow(ctx, `select settings::text from instance_settings`).Scan(&settings); err != nil || settings != "{}" {
		t.Fatalf("settings of a new database = %s (%v), want nothing to copy", settings, err)
	}
}
