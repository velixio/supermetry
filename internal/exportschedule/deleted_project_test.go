package exportschedule

import (
	"slices"
	"testing"
)

func (r *rig) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := r.pool.Exec(r.ctx, sql); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) row(t *testing.T, id int64) (s string) {
	t.Helper()
	if err := r.pool.QueryRow(r.ctx, `select s::text from export_schedules s where id=$1`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Nothing is exported from a deleted project. Its schedule stays due, so after a
// restore the days of the time between follow.
func TestSchedulesOfDeletedProjectsWait(t *testing.T) {
	for name, set := range map[string][2]string{
		"project":      {`update sites set deleted_at=now() where id=7`, `update sites set deleted_at=null`},
		"organization": {`update orgs set deleted_at=now() where id=1; update sites set deleted_at=now() where org_id=1`, `update orgs set deleted_at=null; update sites set deleted_at=null`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			s, err := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
			if err != nil {
				t.Fatal(err)
			}
			r.exec(t, set[0])
			r.exec(t, `update export_schedules set next_run_at='2026-10-10'`)
			before := r.row(t, s.ID)
			if err := r.svc.RunDue(r.ctx); err != nil {
				t.Fatal(err)
			}
			if r.s3.Requests != 0 || len(r.exp.calls) != 0 || len(r.mail.sent) != 0 || r.row(t, s.ID) != before {
				t.Fatalf("deleted: %d requests, exported %v, %d emails", r.s3.Requests, r.exp.calls, len(r.mail.sent))
			}
			r.exec(t, set[1])
			if err := r.svc.RunDue(r.ctx); err != nil {
				t.Fatal(err)
			}
			if want := []call{{7, "2026-10-01", "2026-10-09"}}; !slices.Equal(r.exp.calls, want) {
				t.Fatalf("restored: exported %v, want %v", r.exp.calls, want)
			}
		})
	}
}

// An organization's schedule leaves out a project that is deleted while it runs. A
// schedule of the project itself stays due.
func TestScheduleStopsWhenTheProjectIsDeleted(t *testing.T) {
	r := newRig(t, nil)
	all, err := r.svc.Create(r.ctx, 1, 11, r.input(nil))
	if err != nil {
		t.Fatal(err)
	}
	r.exp.onWrite = func() { r.exec(t, `update sites set deleted_at=now() where id=8`) }
	r.runNow(t, all.ID)
	if want := []call{{7, "2026-10-01", "2026-10-09"}}; !slices.Equal(r.exp.calls, want) {
		t.Fatalf("exported %v, want %v", r.exp.calls, want)
	}
	if got, _ := r.svc.Get(r.ctx, 1, all.ID); got.LastStatus == nil || *got.LastStatus != "succeeded" {
		t.Fatalf("schedule = %+v", got)
	}
	own, err := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RunNow(r.ctx, 1, own.ID); err != nil {
		t.Fatal(err)
	}
	r.exec(t, `update sites set deleted_at=now()`)
	requests, before := r.s3.Requests, r.row(t, own.ID)
	var version string
	if err := r.pool.QueryRow(r.ctx, "select xmin::text from export_schedules where id=$1", own.ID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	r.svc.runSchedule(r.ctx, queuedSchedule{own.ID, version}) // was due before the delete
	if r.s3.Requests != requests || r.row(t, own.ID) != before {
		t.Fatalf("%d requests; schedule %s, before %s", r.s3.Requests-requests, r.row(t, own.ID), before)
	}
}
