package rowbatch

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/dbretry"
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

// With a keeper the rows wait for the database, and only its refusals cost rows.
func TestKeeperWaitsForTheDatabase(t *testing.T) {
	away, writes := 3, 0
	var stored, lost []int
	b := Batch[item]{
		Site:   func(r *item) int32 { return r.site },
		Keeper: &dbretry.Keeper{},
		Lost: func(rows []item) {
			for _, r := range rows {
				lost = append(lost, r.n)
			}
		},
		Write: func(_ context.Context, part []item) error {
			writes++
			if writes == 1 || writes == 4 || away > 0 {
				away--
				return io.ErrUnexpectedEOF
			}
			for _, r := range part {
				if r.bad {
					return errors.New("not known, so perhaps the row")
				}
			}
			for _, r := range part {
				stored = append(stored, r.n)
			}
			return nil
		},
	}
	n, err := b.Store(t.Context(), []item{{site: 1, n: 1}, {site: 1, n: 2, bad: true}, {site: 2, n: 3}, {site: 1, n: 4}})
	slices.Sort(stored)
	if n != 1 || err == nil || !slices.Equal(stored, []int{1, 3, 4}) || !slices.Equal(lost, []int{2}) {
		t.Errorf("stored %v, lost %d %v, %v", stored, n, lost, err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	away, stored, lost = 1000, nil, nil
	if n, err := b.Store(ctx, []item{{site: 1, n: 1}, {site: 2, n: 2}}); n != 2 || err == nil || len(stored) != 0 || !slices.Equal(lost, []int{1, 2}) {
		t.Errorf("at the end: stored %v, lost %d %v, %v", stored, n, lost, err)
	}
}

// A batch that is too large for the time a statement may take is written in parts, and
// nothing of it is lost but the row that the database refuses.
func TestKeeperSplitsWhatIsTooSlow(t *testing.T) {
	var stored, lost []int
	tooSlow := 0
	b := Batch[item]{
		Site: func(r *item) int32 { return r.site }, Keeper: &dbretry.Keeper{},
		Lost: func(rows []item) {
			for _, r := range rows {
				lost = append(lost, r.n)
			}
		},
		Write: func(_ context.Context, part []item) error {
			if len(part) > 2 {
				tooSlow++
				return &pgconn.PgError{Code: "57014"}
			}
			if slices.ContainsFunc(part, func(r item) bool { return r.bad }) {
				return errRefused
			}
			for _, r := range part {
				stored = append(stored, r.n)
			}
			return nil
		},
	}
	var rows []item
	for i := range 8 {
		rows = append(rows, item{site: int32(i % 3), n: i, bad: i == 5})
	}
	n, err := b.Store(t.Context(), rows)
	slices.Sort(stored)
	if n != 1 || !Refused(err) || !slices.Equal(stored, []int{0, 1, 2, 3, 4, 6, 7}) || !slices.Equal(lost, []int{5}) {
		t.Errorf("stored %v, lost %d %v, %v", stored, n, lost, err)
	}
	// The size that works is found once, by halves from 8, and tried larger only now and then.
	if tooSlow > 9 {
		t.Errorf("%d writes were too slow", tooSlow)
	}
}
