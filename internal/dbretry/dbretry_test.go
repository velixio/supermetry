package dbretry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/outage"
)

func TestBlame(t *testing.T) {
	for err, want := range map[error]Fault{
		context.DeadlineExceeded:                                             Database,
		io.ErrUnexpectedEOF:                                                  Database,
		&pgconn.ConnectError{}:                                               Database,
		&pgconn.PgError{Code: "57P01"}:                                       Database,
		&pgconn.PgError{Code: "25006"}:                                       Database,
		&pgconn.PgError{Code: "42P01"}:                                       Database,
		&pgconn.PgError{Code: "22021"}:                                       Rows,
		&pgconn.PgError{Code: "23503"}:                                       Rows,
		&pgconn.PgError{Code: "XX000"}:                                       Unsure,
		errors.New("something else"):                                         Unsure,
		&pgconn.PgError{Code: "57014", Message: "COPY from stdin failed: x"}: Unsure,
	} {
		if got := Blame(fmt.Errorf("write: %w", err)); got != want {
			t.Errorf("%v: %v, want %v", err, got, want)
		}
	}
}

func TestDescribeLeavesOutTheData(t *testing.T) {
	for _, err := range []error{&pgconn.PgError{Code: "22P02", Message: "secret-marker", Detail: "secret-marker"}, errors.New("secret-marker")} {
		if s := Describe(fmt.Errorf("write: %w", err)); s == "" || strings.Contains(s, "secret-marker") {
			t.Errorf("%T: %q", err, s)
		}
	}
}

func keeper(stopping chan struct{}) *Keeper {
	return &Keeper{Log: outage.Log{Start: "away", Still: "still", End: "back"}, Stopping: stopping,
		Again: func(err error) bool { return Blame(err) == Database }}
}

func TestKeeperTriesUntilTheDatabaseIsBack(t *testing.T) {
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(previous)
	refused := &pgconn.PgError{Code: "22021"}
	for _, last := range []error{nil, refused} {
		out.Reset()
		n := 0
		err := keeper(nil).Do(t.Context(), func(context.Context) error {
			if n++; n < 4 {
				return io.EOF
			}
			return last
		})
		if err != last || n != 4 || strings.Count(out.String(), "\n") != 2 {
			t.Errorf("err %v after %d attempts, log %s", err, n, &out)
		}
	}
}

func TestKeeperAtTheEnd(t *testing.T) {
	work, end := context.WithCancel(t.Context())
	stopping := make(chan struct{})
	k := keeper(stopping)
	var tries []time.Time
	began := time.Now()
	err := k.Do(work, func(context.Context) error {
		tries = append(tries, time.Now())
		if len(tries) == 5 { // the next pause is 1.6 s
			time.AfterFunc(20*time.Millisecond, func() { close(stopping) })
		}
		if len(tries) == 7 {
			end()
		}
		return io.EOF
	})
	if !errors.Is(err, io.EOF) || len(tries) != 7 {
		t.Fatalf("err %v after %d attempts", err, len(tries))
	}
	if pause := tries[5].Sub(tries[4]); pause > time.Second {
		t.Errorf("a stop did not shorten the pause: %s", pause)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}

// A large write gets more time when the database is slow.
func TestGrowingKeeperGivesMoreTime(t *testing.T) {
	var limits []time.Duration
	k := Keeper{Growing: true}
	err := k.Do(t.Context(), func(ctx context.Context) error {
		end, _ := ctx.Deadline()
		limits = append(limits, time.Until(end).Round(time.Second))
		if len(limits) < 5 {
			return context.DeadlineExceeded
		}
		return nil
	})
	if want := []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, LongestTry, LongestTry}; err != nil || !slices.Equal(limits, want) {
		t.Errorf("%v, limits %v, want %v", err, limits, want)
	}
}

// A connection that has gone silent does not use up the time of a stop, and a write that
// takes longer than the first attempt has gets what is left.
func TestAStopEndsAnAttemptThatHangs(t *testing.T) {
	stopping := make(chan struct{})
	k := keeper(stopping)
	time.AfterFunc(100*time.Millisecond, func() { close(stopping) })
	work, end := context.WithTimeout(t.Context(), 15*time.Second)
	defer end()
	var took []time.Duration
	err := k.Do(work, func(ctx context.Context) error {
		start := time.Now()
		defer func() { took = append(took, time.Since(start).Round(time.Second)) }()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(8 * time.Second):
			return nil
		}
	})
	if want := []time.Duration{StopAttempt, 8 * time.Second}; err != nil || !slices.Equal(took, want) {
		t.Errorf("%v, attempts %v, want %v", err, took, want)
	}
}

// Several rows that never get done in time are given back, one alone is not. Another failure
// in between starts the count again.
func TestKeeperGivesBackWhatIsTooSlow(t *testing.T) {
	timeout, away := &pgconn.PgError{Code: "57014"}, io.EOF
	for name, errs := range map[string][]error{
		"at once":           {timeout, timeout, timeout},
		"with others":       {timeout, timeout, away, timeout, timeout, timeout},
		"of the client too": {timeout, context.DeadlineExceeded, timeout},
	} {
		calls := 0
		write := func(context.Context) error {
			calls++
			if calls <= len(errs) {
				return errs[calls-1]
			}
			return nil
		}
		if err := keeper(nil).DoOrSplit(t.Context(), 2, write); !Slow(err) || !Away(err) || calls != len(errs) {
			t.Errorf("%s: %v after %d calls", name, err, calls)
		}
		calls = 0
		if err := keeper(nil).DoOrSplit(t.Context(), 1, write); err != nil || calls != len(errs)+1 {
			t.Errorf("%s, alone: %v after %d calls", name, err, calls)
		}
	}
}

// The limit of the client ends an attempt too. One that can still grow is no reason to split.
func TestKeeperGivesBackWhatUsesUpItsOwnLimit(t *testing.T) {
	calls := 0
	hang := func(ctx context.Context) error { calls++; <-ctx.Done(); return ctx.Err() }
	k := Keeper{First: 50 * time.Millisecond}
	if err := k.DoOrSplit(t.Context(), 8, hang); !Slow(err) || calls != slowAttempts || k.Rows() != 4 {
		t.Errorf("%v after %d attempts, then %d rows", err, calls, k.Rows())
	}
	calls = 0
	k = Keeper{Growing: true}
	err := k.DoOrSplit(t.Context(), 8, func(context.Context) error { calls++; return context.DeadlineExceeded })
	if want := 3 + slowAttempts; !Slow(err) || calls != want { // 15 s, 30 s, 1 min, then the longest
		t.Errorf("growing: %v after %d attempts, want %d", err, calls, want)
	}
}

// The next write starts with what worked, and quick ones lead back to the default.
func TestKeeperRemembersWhatWorked(t *testing.T) {
	k := Keeper{Growing: true, rows: 100}
	k.learn(100, 50*time.Second, time.Minute)
	if k.limit != time.Minute || k.rows != 100 {
		t.Errorf("after a slow write: %s, %d rows", k.limit, k.rows)
	}
	var limits []time.Duration
	for range 4 {
		if err := k.DoOrSplit(t.Context(), k.Rows(), func(ctx context.Context) error {
			end, _ := ctx.Deadline()
			limits = append(limits, time.Until(end).Round(time.Second))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []time.Duration{time.Minute, 30 * time.Second, FirstAttempt, FirstAttempt}; !slices.Equal(limits, want) || k.rows != 507 {
		t.Errorf("limits %v, want %v; %d rows, want 507", limits, want, k.rows)
	}
	k.learn(3, 0, FirstAttempt) // fewer rows than allowed say nothing about more
	if k.rows != 507 {
		t.Errorf("%d rows after a small write", k.rows)
	}
}
