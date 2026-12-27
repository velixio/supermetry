package detailremoval

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"supermetry/internal/closer"
)

// Everything that holds the removal is named, and nothing that has ended since the last run.
func TestSiteReasons(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	at := func(ago time.Duration) *time.Time { then := now.Add(-ago); return &then }
	ran := at(time.Hour)
	for name, test := range map[string]struct {
		all     Status
		project ProjectStatus
		want    []Reason
	}{
		"nothing":                     {all: Status{LastRun: ran, WaitsUntil: at(time.Minute)}},
		"never ran":                   {want: []Reason{WaitsAgain}},
		"first 7 days, behind a pool": {all: Status{LastRun: ran, Reason: WaitsAgain, WaitsUntil: at(-time.Hour), Servers: ServersState{Pooled: 1}}, want: []Reason{WaitsAgain, ServersUnknown}},
		"waited since the last run":   {all: Status{LastRun: ran, Reason: WaitsAgain, WaitsUntil: at(time.Minute)}},
		"pooler of the last run":      {all: Status{LastRun: ran, Reason: ServersUnknown}, want: []Reason{ServersUnknown}},
		"older server now":            {all: Status{LastRun: ran, Servers: ServersState{now: []string{"supermetry"}}}, want: []Reason{OlderServer}},
		"older server long ago":       {all: Status{LastRun: ran, Reason: OlderServer, Servers: ServersState{OlderAt: at(25 * time.Hour)}}},
		"update and older server":     {all: Status{LastRun: ran, Reason: OlderServer, Servers: ServersState{older: true, recent: true}}, want: []Reason{OlderServer, UpdateRecent}},
		"other version":               {all: Status{LastRun: ran, Reason: UpdateRecent}, want: []Reason{UpdateRecent}},
		"paused after the last run":   {all: Status{LastRun: ran, PausedAt: at(0)}, want: []Reason{Paused}},
		"goes on after the last run":  {all: Status{LastRun: ran, Reason: Paused}, project: ProjectStatus{Reason: Paused}},
		"project paused":              {all: Status{LastRun: ran}, project: ProjectStatus{PausedAt: at(0)}, want: []Reason{Paused}},
		"restored":                    {all: Status{LastRun: ran, Reason: Restored, PausedAt: at(0), PauseReason: Restored}, want: []Reason{Restored}},
		"restored since the last run": {all: Status{LastRun: ran, PausedAt: at(0), PauseReason: Restored}, want: []Reason{Restored}},
		"goes on after a restore":     {all: Status{LastRun: ran, Reason: Restored, WaitsUntil: at(-time.Hour)}, want: []Reason{WaitsAgain}},
		"a day of the project":        {all: Status{LastRun: ran}, project: ProjectStatus{Reason: TotalsDiffer}, want: []Reason{TotalsDiffer}},
		"no run any more":             {all: Status{LastRun: at(4 * time.Hour)}, want: []Reason{NotRunning}},
	} {
		if got := siteReasons(test.all, test.project, now); !slices.Equal(got, test.want) {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
}

func (f *fixture) siteStatus() SiteStatus {
	f.t.Helper()
	f.exec(`update server_state set changed_at=clock_timestamp()-interval '2 days'`)
	status, err := f.job().SiteStatus(f.t.Context(), f.removing.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	// The connections of a test have no name.
	status.Reasons = slices.DeleteFunc(status.Reasons, func(reason Reason) bool { return reason == OlderServer })
	return status
}

// Three days whose totals differ stop all marks of the project, days with late events only do not.
func TestSiteStatusOfManyDifferingDays(t *testing.T) {
	f := newFixture(t)
	f.longerClass()
	keep := func(found string, days ...int) {
		for _, n := range days {
			f.exec(`insert into detail_removal_day_kept(site_id,day,version,reason,found,checked_at)
				select site_id,day,version,'totals_differ',$3,clock_timestamp() from day_close where site_id=$1 and day=$2
				on conflict (site_id,day) do update set found=excluded.found`, f.removing.ID, day(n), found)
		}
	}
	stops := func(when string, want bool) {
		t.Helper()
		if got := slices.Contains(f.siteStatus().Reasons, ManyDaysDiffer); got != want {
			t.Errorf("%s: %v, want %v", when, got, want)
		}
	}
	keep(closer.RawEvents, 1, 2, 3)
	stops("late events only", false)
	keep("visits", 1, 2)
	stops("two days", false)
	keep("visits", 3)
	stops("three days", true)
	f.exec(`update detail_removal_day_kept set accepted_by='x' where day='2026-10-02'`)
	stops("one accepted", false)
	f.exec(`update detail_removal_day_kept set accepted_by=null where site_id=$1`, f.removing.ID)
	stops("three days again", true)
	f.exec(`update day_close set version=version+1 where site_id=$1 and day=$2`, f.removing.ID, day(2))
	stops("one day closed again", false)
}

func TestSiteStatusOfLateEventsNearDeletion(t *testing.T) {
	f := newFixture(t)
	f.longerClass()
	f.run(f.job())
	f.age()
	f.exec(`delete from detail_removal_day where site_id=$1 and day=$2`, f.removing.ID, day(2))
	f.exec(`insert into detail_removal_day_kept(site_id,day,version,reason,found,checked_at)
		select site_id,day,version,'totals_differ',$3,clock_timestamp() from day_close where site_id=$1 and day=$2`, f.removing.ID, day(3), closer.RawEvents)

	for _, n := range []int{1, 5, 6} {
		f.exec(`update detail_removal_day set day=$2, began_at=clock_timestamp() where site_id=$1`, f.removing.ID, day(n))
		status := f.siteStatus()
		if status.Begun != 1 || len(status.Kept) != 1 {
			t.Fatalf("deletion on day %d: %+v", n, status)
		}
		kept := status.Kept[0]
		if !kept.Late || kept.CanCount != (n == 6) || kept.CountUntil != nil {
			t.Errorf("deletion on day %d, late events on day 3: %+v", n, kept)
		}
	}
}

func TestSiteStatusOfDays(t *testing.T) {
	f := newFixture(t)
	f.longerClass()
	f.exec(fmt.Sprintf(lateRows, 0), f.removing.ID)
	f.exec(`update sessions set pageviews=pageviews+3 where site_id=$1 and session_id=(select session_id from `+aVisit+` v)`, f.removing.ID)
	f.run(f.job())
	status := f.siteStatus()
	if !slices.Equal(status.Reasons, []Reason{TotalsDiffer}) || status.Since == nil || status.LastRun == nil || status.Marked != 1 || status.Finished != 0 {
		t.Errorf("after the mark: %+v", status)
	}
	if status.NextDeletion == nil || time.Until(*status.NextDeletion) < 6*24*time.Hour {
		t.Errorf("next deletion: %v", status.NextDeletion)
	}
	if status.KeptTotal != 1 || len(status.Kept) != 1 || !status.Kept[0].Day.Equal(day(1)) || status.Kept[0].Reason != TotalsDiffer || !status.Kept[0].Late || status.Kept[0].Accepted {
		t.Fatalf("kept: %+v", status.Kept)
	}
	// The day beside it is marked, so its details can begin to go when it is due.
	if kept := status.Kept[0]; !kept.CanCount || kept.CountUntil == nil || !kept.CountUntil.Equal(*status.NextDeletion) {
		t.Errorf("late events count until %v, want %v", kept.CountUntil, status.NextDeletion)
	}

	// A day that waits beside a due one is shown at once, and any other after a day.
	f.age()
	// It is due, but nothing has begun: closing the day again still counts them.
	if kept := f.siteStatus().Kept[0]; !kept.CanCount || kept.CountUntil == nil || kept.CountUntil.After(time.Now()) {
		t.Errorf("beside a day that is due: %+v", kept)
	}
	f.exec(`update detail_removal_day set began_at=clock_timestamp()`)
	if kept := f.siteStatus().Kept[0]; !kept.Late || kept.CanCount || kept.CountUntil != nil {
		t.Errorf("beside a day whose deletion has begun: %+v", kept)
	}
	f.exec(`update detail_removal_day set began_at=null`)
	f.exec(`insert into dirty_day(site_id,day,reason,created_at) values ($1,'2026-10-03','test',clock_timestamp()),($1,'2026-10-09','test',clock_timestamp()),
		($1,'2026-10-10','test',clock_timestamp()-interval '25 hours'),($2,'2026-10-10','test',clock_timestamp()-interval '25 hours')`, f.removing.ID, f.other.ID)
	status = f.siteStatus()
	if status.WaitingTotal != 2 || len(status.Waiting) != 2 || !status.Waiting[0].Day.Equal(day(3)) || !status.Waiting[0].Holds || !status.Waiting[1].Day.Equal(day(10)) || status.Waiting[1].Holds {
		t.Errorf("waiting: %+v", status.Waiting)
	}
	f.exec(`delete from dirty_day`)
	f.run(f.job())
	f.exec(`update detail_removal_day set came_back='{"events":3,"sessions":1}', came_back_at=clock_timestamp()`)
	status = f.siteStatus()
	if status.Finished != 1 || status.Marked != 0 || status.NextDeletion != nil || len(status.CameBack) != 1 || status.CameBack[0].Rows != 4 {
		t.Errorf("in the end: %+v", status)
	}

	// Another project, and one that the job has never seen.
	other, err := f.job().SiteStatus(t.Context(), f.other.ID)
	if err != nil || other.Marked+other.Finished+other.KeptTotal+len(other.CameBack) != 0 || other.WaitingTotal != 0 {
		t.Errorf("the other project: %+v, %v", other, err)
	}
}

func TestSiteStatusPendingRecordings(t *testing.T) {
	f := newFixture(t)
	prefix := "replay/" + f.removing.String()
	f.exec(`insert into old_storage_deletions(storage,name) values ('old',$1),('old','chunks/a')`, prefix+"0/2026-10-01/1.gz")
	if f.siteStatus().RecordingDeletionsPending {
		t.Fatal("another project's recording")
	}
	for _, suffix := range []string{"/2026-10-01/1.gz", "/2026-10-01/"} {
		f.exec(`insert into old_storage_deletions(storage,name) values ('old',$1)`, prefix+suffix)
		if !f.siteStatus().RecordingDeletionsPending {
			t.Errorf("missing note for %s", suffix)
		}
		f.exec(`delete from old_storage_deletions where name=$1`, prefix+suffix)
		if f.siteStatus().RecordingDeletionsPending {
			t.Fatal("still pending after deletion")
		}
	}
}
