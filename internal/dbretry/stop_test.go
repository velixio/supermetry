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

// However long the database is away, a stop tries again within StopPause after it is back, so
// that there is time left for the write. It does not ask much more often than that.
func TestAStopTriesSoonAfterTheDatabaseIsBack(t *testing.T) {
	const running = 11 * time.Second // until the stop, in the middle of a long pause
	for name, before := range map[string]time.Duration{"the last write": 0, "a write that waits when the stop begins": running} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				for away := 50 * time.Millisecond; away < 47*time.Second; away += 350 * time.Millisecond {
					stopping := make(chan struct{})
					began := time.Now().Add(before)
					time.AfterFunc(before, func() { close(stopping) })
					tries := 0
					write := func(context.Context) error {
						if at := time.Since(began); at < 0 {
							return io.EOF
						} else if tries++; at < away {
							return io.EOF
						}
						return nil
					}
					var err error
					if before == 0 {
						err = LastWrite(t.Context(), "rows", write)
					} else {
						err = (&Keeper{Stopping: stopping}).Do(t.Context(), write)
					}
					if late := time.Since(began) - away; err != nil || late > 500*time.Millisecond {
						t.Errorf("away for %s: %v, stored %s after it was back", away, err, late)
					}
					if most := int(away/(500*time.Millisecond)) + 5; tries > most {
						t.Errorf("away for %s: %d tries, want at most %d", away, tries, most)
					}
				}
			})
		})
	}
}
