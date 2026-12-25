// Package rowbatch writes a batch that holds rows of many projects, so that a
// row the database refuses costs only itself.
package rowbatch

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/dbretry"
)

// maxRefused is how many refused writes one project may cause in a batch while
// its refused rows are searched. After that the parts that are still refused
// are given up, so one project cannot hold up the writer. Good rows between more than
// about this many refused ones are then lost as well. That takes something that goes while
// the batch is written, such as the partition of a day: the writers leave out rows without a
// project or a partition before.
const maxRefused = 64

// Refused reports that the database refused the data itself: a value it cannot
// store, a broken constraint or a value over a size limit. Writing the same
// rows again fails again.
func Refused(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || len(pgErr.Code) < 2 {
		return false
	}
	switch pgErr.Code[:2] {
	case "22", "23", "54":
		return true
	}
	return false
}

// Batch says how to write rows of type T.
type Batch[T any] struct {
	// Site is the project a row belongs to.
	Site func(*T) int32
	// Write stores all of the rows or none of them.
	Write func(ctx context.Context, rows []T) error
	// RetryDelay is the pause before a write that failed for another reason
	// than its data is tried a second time.
	RetryDelay time.Duration
	// Retrying, when set, hears of each such failure.
	Retrying func(rows int, err error)
	// Keeper, when set, tries a write that failed because of the database until it
	// succeeds or the context ends, instead of once more after RetryDelay. All other
	// failures then count as refusals: the rows are searched for the one that causes it.
	// Rows that run out of time again and again are written in halves.
	Keeper *dbretry.Keeper
	// Lost, when set, gets the rows that were not stored.
	Lost func(rows []T)
	// Final, when set, reports failures that must not be tried again.
	Final func(error) bool
}

// Store writes rows. When the database refuses them, each project's rows are
// written on their own, and a project's refused rows are searched by halves. It
// returns the number of rows that were not stored and the last error.
func (b Batch[T]) Store(ctx context.Context, rows []T) (lost int, err error) {
	if len(rows) == 0 {
		return 0, nil
	}
	if b.Keeper != nil && b.Keeper.Rows() > 0 && len(rows) > b.Keeper.Rows() {
		for part := rows; len(part) > 0; {
			n := len(part)
			if most := b.Keeper.Rows(); most > 0 {
				n = min(n, most)
			}
			given, e := b.Store(ctx, part[:n])
			lost, err, part = lost+given, cmp.Or(e, err), part[n:]
		}
		return lost, err
	}
	if err = b.write(ctx, rows); err == nil {
		return 0, nil
	}
	if dbretry.Slow(err) { // nothing is wrong with a row, there are too many of them
		return b.Store(ctx, rows) // now in smaller parts
	}
	if !b.refused(err) || b.final(err) {
		return b.lose(rows), err
	}
	failures := 0
	for _, part := range b.bySite(rows) {
		if failures > 1 { // the database is away: do not wait once per project
			lost += b.lose(part)
			continue
		}
		refused := 0
		n, e := b.halves(ctx, part, &refused)
		lost += n
		if e != nil {
			err = e
			if !b.refused(e) {
				failures++
			}
		}
	}
	if lost == 0 {
		return 0, nil
	}
	return lost, err
}

func (b Batch[T]) halves(ctx context.Context, rows []T, refused *int) (lost int, err error) {
	err = b.write(ctx, rows)
	if err == nil {
		return 0, nil
	}
	slow := dbretry.Slow(err)
	if !slow && (!b.refused(err) || b.final(err)) {
		return b.lose(rows), err
	}
	if !slow {
		*refused++
	}
	if len(rows) == 1 || !slow && *refused >= maxRefused {
		return b.lose(rows), err
	}
	mid := len(rows) / 2
	lost, first := b.halves(ctx, rows[:mid], refused)
	if first != nil && !b.refused(first) {
		return lost + b.lose(rows[mid:]), first
	}
	n, second := b.halves(ctx, rows[mid:], refused)
	if second == nil {
		second = first
	}
	return lost + n, second
}

func (b Batch[T]) lose(rows []T) int {
	if b.Lost != nil {
		b.Lost(rows)
	}
	return len(rows)
}

func (b Batch[T]) refused(err error) bool {
	if b.Keeper != nil {
		return !dbretry.Away(err)
	}
	return Refused(err)
}

// write tries once more after a failure that is not about the data.
func (b Batch[T]) write(ctx context.Context, rows []T) error {
	if b.Keeper != nil {
		return b.Keeper.DoOrSplit(ctx, len(rows), func(ctx context.Context) error { return b.Write(ctx, rows) })
	}
	var refused error
	err := Retry(ctx, b.RetryDelay, func(err error) {
		if b.Retrying != nil {
			b.Retrying(len(rows), err)
		}
	}, func() error {
		err := b.Write(ctx, rows)
		if err != nil && (Refused(err) || b.final(err)) {
			refused = err
			return nil
		}
		return err
	})
	if refused != nil {
		return refused
	}
	return err
}

// Retry runs op, and once more after delay when it fails.
func Retry(ctx context.Context, delay time.Duration, retrying func(error), op func() error) error {
	err := op()
	if err == nil {
		return nil
	}
	retrying(err)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return op()
	case <-ctx.Done():
		return err
	}
}

func (b Batch[T]) final(err error) bool { return b.Final != nil && b.Final(err) }

// bySite splits rows by project; projects and rows keep their order.
func (b Batch[T]) bySite(rows []T) [][]T {
	index := map[int32]int{}
	var parts [][]T
	for i := range rows {
		site := b.Site(&rows[i])
		at, ok := index[site]
		if !ok {
			at = len(parts)
			index[site] = at
			parts = append(parts, nil)
		}
		parts[at] = append(parts[at], rows[i])
	}
	return parts
}
