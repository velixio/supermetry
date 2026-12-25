package store_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/platform/store"
	"supermetry/internal/testpg"
)

func TestTxRepeatRepeatsOnlyAfterADeadlock(t *testing.T) {
	pool, _ := testpg.New(t)
	s := &store.Store{Pool: pool}
	if _, err := pool.Exec(t.Context(), `create table made(n int)`); err != nil {
		t.Fatal(err)
	}
	deadlock, other := &pgconn.PgError{Code: "40P01"}, errors.New("other")
	for name, c := range map[string]struct {
		errs []error // of the attempts, the last one of all that follow
		runs int
		want error
		rows int
	}{
		"no error":            {[]error{nil}, 1, nil, 1},
		"two deadlocks":       {[]error{deadlock, deadlock, nil}, 3, nil, 1},
		"deadlocks only":      {[]error{deadlock}, 5, deadlock, 0},
		"another error":       {[]error{other}, 1, other, 0},
		"another one of both": {[]error{deadlock, other}, 2, other, 0},
	} {
		if _, err := pool.Exec(t.Context(), `truncate made`); err != nil {
			t.Fatal(err)
		}
		runs := 0
		err := s.TxRepeat(t.Context(), func(tx pgx.Tx) error {
			runs++
			if _, err := tx.Exec(t.Context(), `insert into made values ($1)`, runs); err != nil {
				return err
			}
			return c.errs[min(runs, len(c.errs))-1]
		})
		var rows int
		if e := pool.QueryRow(t.Context(), `select count(*) from made`).Scan(&rows); e != nil {
			t.Fatal(e)
		}
		if runs != c.runs || !errors.Is(err, c.want) || rows != c.rows {
			t.Errorf("%s: %d runs, %d rows, %v", name, runs, rows, err)
		}
	}
}
