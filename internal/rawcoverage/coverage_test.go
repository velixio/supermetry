package rawcoverage_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/appfixture"
	"supermetry/internal/rawcoverage"
)

func TestExpireOnlyMovesForward(t *testing.T) {
	f := appfixture.New(t)
	ctx := t.Context()
	d := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	complete := func(from time.Time, want bool) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
			got, err := rawcoverage.Complete(ctx, tx, "spans", from)
			if err == nil && got != want {
				t.Errorf("complete from %v: %v, want %v", from, got, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Nothing expired yet. A partition that never existed says nothing.
	complete(d.AddDate(-1, 0, 0), true)
	for _, to := range []time.Time{d, d.AddDate(0, 0, -3)} {
		if err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
			return rawcoverage.Expire(ctx, tx, "spans", to)
		}); err != nil {
			t.Fatal(err)
		}
		complete(d, true)
		complete(d.Add(-time.Second), false)
	}
}
