package dbretry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestOutlastGoesOnUntilTheTimeOfTheStop(t *testing.T) {
	for name, tt := range map[string]struct {
		by   time.Duration
		want time.Duration
	}{"named": {47 * time.Second, 47 * time.Second}, "not named": {0, 10 * time.Second}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancelCause(t.Context())
				child, cancel := context.WithCancel(ctx) // the parts can get one that was derived
				defer cancel()
				work, end := Outlast(child, 10*time.Second)
				defer end()
				time.Sleep(time.Minute)
				if work.Err() != nil {
					t.Fatal("ended before the stop")
				}
				began := time.Now()
				var cause error
				if tt.by > 0 {
					cause = fmt.Errorf("stop: %w", StopBy(began.Add(tt.by)))
				}
				stop(cause)
				<-work.Done()
				if took := time.Since(began); took != tt.want {
					t.Errorf("went on for %s, want %s", took, tt.want)
				}
			})
		})
	}
}

// Connections that stay silent are given up one after the other, each after more time, and
// the write ends with the stop.
func TestLastWriteGivesUpSilentConnections(t *testing.T) {
	for name, back := range map[string]time.Duration{"the database comes back": 25 * time.Second, "it stays away": time.Hour} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				work, end := context.WithTimeout(t.Context(), 47*time.Second)
				defer end()
				began := time.Now()
				var starts []time.Duration
				err := LastWrite(work, "rows", func(ctx context.Context) error {
					starts = append(starts, time.Since(began).Round(time.Second))
					if time.Since(began) >= back {
						return nil
					}
					<-ctx.Done() // also when the database is back meanwhile: this connection is lost
					return ctx.Err()
				})
				want := []time.Duration{0, 5 * time.Second, 15 * time.Second, 35 * time.Second}
				if !slices.Equal(starts, want) {
					t.Errorf("attempts at %v, want %v", starts, want)
				}
				if took := time.Since(began); (err == nil) != (back < time.Hour) || took > 47*time.Second {
					t.Errorf("%v after %s", err, took)
				}
			})
		})
	}
}

func TestLastWriteTriesWhileTheDatabaseIsAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		if err := LastWrite(t.Context(), "rows", func(context.Context) error {
			if time.Since(began) < 25*time.Second {
				return io.EOF
			}
			return nil
		}); err != nil || time.Since(began) > 31*time.Second {
			t.Errorf("%v after %s", err, time.Since(began))
		}
		refused, tries := &pgconn.PgError{Code: "22021"}, 0
		if err := LastWrite(t.Context(), "rows", func(context.Context) error { tries++; return refused }); !errors.Is(err, refused) || tries != 1 {
			t.Errorf("%v after %d attempts at rows that the database refuses", err, tries)
		}
	})
}
