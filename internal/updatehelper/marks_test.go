package updatehelper

import (
	"context"
	"errors"
	"strings"
	"testing"

	"supermetry/internal/testpg"
)

func TestParseMarkedDays(t *testing.T) {
	t.Parallel()
	if days, err := ParseMarkedDays("3|12\n"); err != nil || days != (MarkedDays{3, 12}) {
		t.Errorf("got %v, %v", days, err)
	}
	for _, output := range []string{"", "3", "3|", "|", "a|1", "1|a", "-1|0", "1|2|3", "1|2\n3|4"} {
		if days, err := ParseMarkedDays(output); err == nil {
			t.Errorf("%q: %v", output, days)
		}
	}
}

func TestMarkedDaysAreCounted(t *testing.T) {
	pool, _ := testpg.New(t)
	for _, sql := range []string{
		`insert into day_close(site_id,day,status,version,detail_removed_at) select 1,date '2026-10-01'+n,'done',1,case when n<4 then now() end from generate_series(0,5) n`,
		`insert into detail_removal_day(site_id,day,marked_at,marked_by,due_at,began_at,version,program,checksum,marked_with,own_day)
			select 1,date '2026-10-01'+n,now(),'job',now()+interval '168 hours',case when n in (0,5,7) then now() end,1,'test','1:','{}',true from unnest('{0,1,2,4,5,7}'::int[]) n`,
	} {
		if _, err := pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	var days MarkedDays
	if err := pool.QueryRow(t.Context(), MarkedDaysSQL).Scan(&days.Waiting, &days.Emptied); err != nil || days != (MarkedDays{Waiting: 2, Emptied: 4}) {
		t.Errorf("got %+v, %v", days, err) // a mark without a record counts as emptied, and so does a deletion without a mark
	}
}

func TestCheckMarksNamesTheWayOut(t *testing.T) {
	t.Parallel()
	before, now := Schema{Version: 41}, Schema{Version: 358, Migrations: []int64{1, 358}}
	check := func(days MarkedDays, err error) error {
		return before.CheckMarks(context.Background(), now, "v0.2.2", func(context.Context) (MarkedDays, error) { return days, err })
	}
	if err := check(MarkedDays{}, nil); err != nil {
		t.Error(err)
	}
	if err := check(MarkedDays{}, errors.New("away")); err == nil || errors.Is(err, ErrRecoveryRequired) {
		t.Errorf("the database is away: %v, want another try", err)
	}
	for days, words := range map[MarkedDays][]string{
		{Waiting: 2}:             {"0 for 2 days", "detail-removal unmark"},
		{Emptied: 3}:             {"0 for 3 days", "only a backup"},
		{Waiting: 2, Emptied: 3}: {"0 for 5 days", "detail-removal unmark", "only a backup"},
	} {
		err := check(days, nil)
		if !errors.Is(err, ErrRecoveryRequired) {
			t.Fatalf("%v: %v", days, err)
		}
		for _, word := range words {
			if !strings.Contains(err.Error(), word) {
				t.Errorf("%v: %q is not in %v", days, word, err)
			}
		}
	}
}
