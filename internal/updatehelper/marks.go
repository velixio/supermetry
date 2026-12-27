package updatehelper

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// marksMigration is the last migration of the first version that knows that a day can have only
// its totals, see db.Knows. An older version shows 0 for such days in most reports.
const marksMigration = 358

// MarkedDays are the days that have only their totals.
type MarkedDays struct {
	Waiting int64 // their single visits are still there, so the mark can be taken back
	Emptied int64 // their single visits are deleted, or some of them are
}

// MarkedDaysSQL reads both numbers in one row. It needs the tables of the version with
// marksMigration. A day whose deletion has begun counts even if its mark was lost.
const MarkedDaysSQL = `select count(*) filter (where r.began_at is null and r.day is not null), count(*) filter (where r.began_at is not null or r.day is null)
from day_close d full join detail_removal_day r on r.site_id=d.site_id and r.day=d.day where d.detail_removed_at is not null or r.began_at is not null`

// ParseMarkedDays reads the row as psql prints it.
func ParseMarkedDays(output string) (days MarkedDays, err error) {
	waiting, emptied, found := strings.Cut(strings.TrimSpace(output), "|")
	if !found {
		return days, errors.New("the number of days without single visits is invalid")
	}
	var second error
	days.Waiting, err = strconv.ParseInt(waiting, 10, 64)
	days.Emptied, second = strconv.ParseInt(emptied, 10, 64)
	if err != nil || second != nil || days.Waiting < 0 || days.Emptied < 0 {
		return MarkedDays{}, errors.New("the number of days without single visits is invalid")
	}
	return days, nil
}

func (s Schema) has(migration int64) bool {
	if s.Migrations == nil {
		return s.Version >= migration
	}
	return slices.Contains(s.Migrations, migration)
}

// CheckMarks is asked before the previous version, which ran with the schema s, starts again.
// It returns ErrRecoveryRequired with the way out if days have only their totals and that version
// does not know it, and another error if that cannot be read now.
func (s Schema) CheckMarks(ctx context.Context, now Schema, version string, read func(context.Context) (MarkedDays, error)) error {
	if s.has(marksMigration) || !now.has(marksMigration) {
		return nil
	}
	days, err := read(ctx)
	if err != nil {
		return fmt.Errorf("look for days without single visits: %w", err)
	}
	if days.Waiting+days.Emptied == 0 {
		return nil
	}
	way := "start the new version again"
	if days.Waiting > 0 {
		way += fmt.Sprintf(`, or first take the marks back while its program is there: for each project "supermetry detail-removal unmark PROJECT" (%d days still have their visits)`, days.Waiting)
	}
	if days.Emptied > 0 {
		way += fmt.Sprintf("; the visits of %d days are deleted, and only a backup from before brings them back", days.Emptied)
	}
	return errors.Join(ErrRecoveryRequired, fmt.Errorf("%s does not know that days can have only their totals and would show 0 for %d days, so it is not started: %s", version, days.Waiting+days.Emptied, way))
}
