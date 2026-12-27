package detailremoval

import (
	"testing"
	"time"

	"supermetry/internal/closer"
)

// stored lets the job read the setting of the projects as a server does.
func (f *fixture) stored() {
	f.t.Helper()
	f.exec(`update sites set is_demo=false`)
	f.deps.Setting, f.deps.Projects = StoredSetting, StoredProjects(f.env.Pool)
}

// Only 'totals' lets visits be deleted, and 7 days after it was chosen. Whatever else is in
// the row, or nothing at all, does not.
func TestStoredSetting(t *testing.T) {
	f := newFixture(t)
	f.stored()
	removes := func(want bool, why string) {
		t.Helper()
		got, _, err := f.job().settings(t.Context(), f.removing.ID)
		if err != nil || got != want {
			t.Errorf("%s: removes %v, want %v: %v", why, got, want, err)
		}
	}
	unknown := func(why string) {
		t.Helper()
		if got, _, err := f.job().settings(t.Context(), f.removing.ID); err == nil || got {
			t.Errorf("%s: removes %v, %v", why, got, err)
		}
		if err := f.job().Run(t.Context()); err == nil {
			t.Errorf("%s: the run says nothing", why)
		}
		f.want(why+": marked days", `select count(*) from day_close where detail_removed_at is not null`, "0")
	}
	now := func(at time.Time) { f.env.Now = at }
	start := f.env.Now
	removes(false, "a project from before")
	f.exec(`update sites set detail_retention='totals' where id=$1`, f.removing.ID)
	f.want("other project", `select detail_retention from sites where id=`+f.other.String(), "keep")
	f.exec(`update sites set detail_removal_since=$2 where id=$1`, f.removing.ID, start)
	now(start.Add(closer.UnmarkTime - time.Second))
	removes(false, "just before the end of the 7 days")
	now(start.Add(closer.UnmarkTime))
	removes(true, "after 7 days")
	f.exec(`update sites set retention_class=0 where id=$1`, f.removing.ID)
	removes(false, "for ever")
	f.exec(`update sites set retention_class=7 where id=$1 and set_config('supermetry.detail_removal_confirmed','yes',true)='yes'`, f.removing.ID)
	f.want("a shorter period waits again", `select detail_removal_since>now()-interval '1 minute' from sites where id=`+f.removing.String(), "true")
	f.exec(`update sites set detail_retention='keep' where id=$1`, f.removing.ID)
	removes(false, "back")
	now(start)

	// A new project with totals does not wait. The database refuses other values, but a later
	// version could allow them.
	f.exec(`alter table sites drop constraint sites_detail_retention_check, drop constraint sites_detail_retention_demo_check, alter detail_retention drop not null`)
	f.exec(`update sites set detail_retention='totals', detail_removal_since=null where id=$1`, f.removing.ID)
	f.exec(`update sites set detail_removal_since=null where id=$1`, f.removing.ID)
	removes(true, "from the start")
	f.exec(`update sites set is_demo=true where id=$1`, f.removing.ID)
	removes(false, "a demo project")
	f.exec(`update sites set is_demo=false where id=$1`, f.removing.ID)
	for _, value := range []string{"''", "'Totals'", "'totals '", "'totals_and_more'", "null"} {
		f.exec(`update sites set detail_retention=`+value+` where id=$1`, f.removing.ID)
		f.exec(`update sites set detail_removal_since=null where id=$1`, f.removing.ID)
		unknown(value)
	}
	f.exec(`alter table sites rename column detail_retention to something_else`)
	if got, _, err := f.job().settings(t.Context(), f.removing.ID); err == nil || got {
		t.Errorf("without the column: removes %v, %v", got, err)
	}
	if err := f.job().Run(t.Context()); err == nil {
		t.Error("the run without the column says nothing")
	}
	f.want("marked days", `select count(*) from day_close where detail_removed_at is not null`, "0")
}
