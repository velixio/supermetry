package detailremoval

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StoredSetting reads the setting of a project for Deps.Setting. Only 'totals' turns it on. A
// project that is not there, or a value that this version does not know, is an error.
func StoredSetting(ctx context.Context, tx pgx.Tx, siteID int32) (Setting, error) {
	var value string
	var since *time.Time
	var demo bool
	if err := tx.QueryRow(ctx, `select detail_retention,detail_removal_since,is_demo from sites where id=$1`, siteID).Scan(&value, &since, &demo); err != nil {
		return Setting{}, fmt.Errorf("read what the project keeps of old days: %w", err)
	}
	switch {
	case value == "keep" || demo:
		return Setting{}, nil
	case value != "totals":
		return Setting{}, fmt.Errorf("the project has the unknown setting %q for old days", value)
	}
	setting := Setting{On: true}
	if since != nil {
		setting.Since = *since
	}
	return setting, nil
}

// StoredProjects returns the projects for Deps.Projects: all whose setting is not off.
func StoredProjects(pool *pgxpool.Pool) func(context.Context) ([]int32, error) {
	return func(ctx context.Context) ([]int32, error) {
		rows, err := pool.Query(ctx, `select id from sites where detail_retention is distinct from 'keep' and deleted_at is null order by id`)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[int32])
	}
}
