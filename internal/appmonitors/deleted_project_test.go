package appmonitors

import (
	"context"
	"testing"
)

// The clock does not go on for the monitors of a deleted project: nothing is missed or
// too late there until it is restored.
func TestSweepLeavesDeletedProjectsAlone(t *testing.T) {
	f := newFixture(t)
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, intervalCfg("2 hour", 5, 30)); err != nil {
		t.Fatal(err)
	}
	if err := f.checkin(t, "2026-11-20T10:10:00Z", id2, StatusInProgress, nil); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		set              string
		missed, timeouts int
	}{
		{`update sites set deleted_at=now()`, 0, 0},
		{`update sites set deleted_at=null; update orgs set deleted_at=now()`, 0, 0},
		{`update orgs set deleted_at=null`, 1, 1},
	} {
		if _, err := f.pool.Exec(context.Background(), step.set); err != nil {
			t.Fatal(err)
		}
		if missed, timeouts := f.sweep(t, "2026-11-20T12:20:00Z"); missed != step.missed || timeouts != step.timeouts {
			t.Fatalf("%s: %d missed and %d timeouts, want %d and %d", step.set, missed, timeouts, step.missed, step.timeouts)
		}
	}
}

// A run that was due while the project was deleted is not reported after a restore. The
// first one after the restore counts again.
func TestNoMissedRunForTheTimeOfADelete(t *testing.T) {
	for name, entry := range map[string]string{
		"project":             `(1,'site.restored','site',7,'2026-11-22T09:30:00Z')`,
		"organization":        `(1,'organization.restored','organization',1,'2026-11-22T09:30:00Z')`,
		"by an administrator": `(null,'instance.organization.restored','organization',1,'2026-11-22T09:30:00Z')`,
		"another project":     `(1,'site.restored','site',8,'2026-11-22T09:30:00Z')`,
		"another delete":      `(1,'site.restored','site',7,'2026-11-20T10:30:00Z')`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, intervalCfg("2 hour", 5, 30)); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pool.Exec(context.Background(), `insert into audit_log(org_id,action,target_type,target_id,created_at) values `+entry); err != nil {
				t.Fatal(err)
			}
			want := []int{0, 0, 1} // due at 11:30 with the margin of 5 minutes
			if name == "another project" || name == "another delete" {
				want[0] = 1
			}
			for i, at := range []string{"2026-11-22T09:31:00Z", "2026-11-22T11:34:00Z", "2026-11-22T12:10:00Z"} {
				if missed, _ := f.sweep(t, at); missed != want[i] {
					t.Errorf("%s: %d missed, want %d", at, missed, want[i])
				}
			}
		})
	}
}
