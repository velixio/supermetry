package rowbatch

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

type item struct {
	site int32
	n    int
	bad  bool
}

var errRefused = &pgconn.PgError{Code: "22021"}

func store(rows []item, write func([]item) error) (stored []item, writes, lost int, err error) {
	b := Batch[item]{
		Site: func(r *item) int32 { return r.site },
		Write: func(_ context.Context, part []item) error {
			writes++
			if write != nil {
				if err := write(part); err != nil {
					return err
				}
			}
			if slices.ContainsFunc(part, func(r item) bool { return r.bad }) {
				return errRefused
			}
			stored = append(stored, part...)
			return nil
		},
	}
	lost, err = b.Store(context.Background(), rows)
	return stored, writes, lost, err
}

func TestOnlyRefusedRowsAreLost(t *testing.T) {
	var rows []item
	for i := range 5000 {
		rows = append(rows, item{site: int32(i % 3), n: i, bad: i == 1 || i == 3001})
	}
	stored, _, lost, err := store(rows, nil)
	if lost != 2 || !Refused(err) || len(stored) != 4998 {
		t.Fatalf("stored %d, lost %d, %v", len(stored), lost, err)
	}
	last := map[int32]int{}
	for _, r := range stored {
		if r.n < last[r.site] {
			t.Fatal("a project's rows changed their order")
		}
		last[r.site] = r.n
	}
}

func TestAProjectWithOnlyRefusedRowsCostsLittle(t *testing.T) {
	var rows []item
	for i := range 5000 {
		rows = append(rows, item{site: 1, n: i, bad: true})
	}
	rows = append(rows, item{site: 2})
	stored, writes, lost, err := store(rows, nil)
	if lost != 5000 || !Refused(err) || len(stored) != 1 || stored[0].site != 2 {
		t.Fatalf("stored %d, lost %d, %v", len(stored), lost, err)
	}
	if writes > 2*maxRefused {
		t.Fatalf("%d writes", writes)
	}
}

func TestARefusalThatPassesLosesNothing(t *testing.T) {
	first := true
	stored, _, lost, err := store([]item{{site: 1}}, func([]item) error {
		if first {
			first = false
			return &pgconn.PgError{Code: "23514"} // for example a partition that is created again
		}
		return nil
	})
	if lost != 0 || err != nil || len(stored) != 1 {
		t.Fatalf("stored %d, lost %d, %v", len(stored), lost, err)
	}
}

func TestOtherFailuresAreTriedOnceMore(t *testing.T) {
	down := errors.New("database down")
	calls := 0
	_, writes, lost, err := store([]item{{site: 1}, {site: 2}}, func([]item) error { calls++; return down })
	if writes != 2 || lost != 2 || !errors.Is(err, down) {
		t.Fatalf("writes %d, lost %d, %v", writes, lost, err)
	}
	// Down while a refused row is searched: every row is counted, few waits.
	var rows []item
	for i := range 100 {
		rows = append(rows, item{site: int32(i), bad: true})
	}
	first := true
	_, writes, lost, err = store(rows, func([]item) error {
		if first {
			first = false
			return nil
		}
		return down
	})
	if writes != 5 || lost != 100 || !errors.Is(err, down) {
		t.Fatalf("writes %d, lost %d, %v", writes, lost, err)
	}
}

func TestAFinalFailureIsNotRepeated(t *testing.T) {
	unknown := errors.New("commit outcome unknown")
	calls := 0
	b := Batch[item]{
		Site:  func(r *item) int32 { return r.site },
		Write: func(context.Context, []item) error { calls++; return errors.Join(unknown, errRefused) },
		Final: func(err error) bool { return errors.Is(err, unknown) },
	}
	if lost, err := b.Store(context.Background(), []item{{}, {}}); calls != 1 || lost != 2 || err == nil {
		t.Fatalf("calls %d, lost %d, %v", calls, lost, err)
	}
}
