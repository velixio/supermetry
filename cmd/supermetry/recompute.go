package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"supermetry/internal/approllup"
	"supermetry/internal/closer"
	"supermetry/internal/config"
	"supermetry/internal/db"
)

// recomputeRollupsCommand rebuilds every closed day's rollups from the
// closed-session tier. Run it once after upgrading to a release that adds a
// rollup counter (for example engaged_n for time on page). It is idempotent.
//
// For app projects it also rebuilds the daily numbers of the app. One exception:
// stored counts of active installs that are seven or more days old are raised if
// the raw data has more, but never lowered, because part of it may have expired.
func recomputeRollupsCommand(ctx context.Context, args []string, getenv func(string) string) error {
	if len(args) > 0 {
		return errors.New("recompute-rollups takes no arguments")
	}
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	days, err := closer.RecomputeRollups(ctx, pool)
	if err != nil {
		return err
	}
	fmt.Printf("recomputed rollups for %d closed day(s)\n", days)
	appDays, err := approllup.RecomputeAll(ctx, pool, time.Now())
	if err != nil {
		return err
	}
	fmt.Printf("recomputed app rollups for %d app day(s)\n", appDays)
	return nil
}
