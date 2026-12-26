package appmonitors

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/dropstats"
)

type fakeRecorder struct {
	mu      sync.Mutex
	got     []CheckIn
	err     error
	release chan struct{}
}

func (f *fakeRecorder) Record(_ context.Context, ci CheckIn) error {
	if f.release != nil {
		<-f.release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, ci)
	return f.err
}

type countStats struct {
	mu sync.Mutex
	m  map[string]uint64
}

func (c *countStats) Add(k string, n uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]uint64{}
	}
	c.m[k] += n
}

func (c *countStats) get(k string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[k]
}

func TestWriterDrainsOnClose(t *testing.T) {
	rec := &fakeRecorder{}
	w := NewWriter(rec, 16, nil, nil)
	for i := 0; i < 5; i++ {
		if !w.Enqueue(CheckIn{Slug: "a"}) {
			t.Fatal("enqueue refused")
		}
	}
	w.Close()
	w.Close() // safe twice
	if len(rec.got) != 5 {
		t.Fatalf("recorded %d, want 5", len(rec.got))
	}
	if w.Enqueue(CheckIn{}) {
		t.Fatal("a closed writer accepts nothing")
	}
}

func TestWriterQueueFullDropsAndCounts(t *testing.T) {
	rec := &fakeRecorder{release: make(chan struct{})}
	stats := &countStats{}
	w := NewWriter(rec, 2, stats, nil)
	w.Enqueue(CheckIn{}) // taken by the loop, which then blocks in Record
	deadline := time.Now().Add(2 * time.Second)
	for len(w.ch) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	accepted := 0
	for i := 0; i < 6; i++ {
		if w.Enqueue(CheckIn{}) {
			accepted++
		}
	}
	if accepted != 2 || stats.get("checkin_queue_full") != 4 {
		t.Fatalf("accepted=%d full=%d, want 2 and 4", accepted, stats.get("checkin_queue_full"))
	}
	close(rec.release)
	w.Close()
}

func TestWriterCountsPermanentFailuresWithoutRetry(t *testing.T) {
	for err, category := range map[error]string{
		ErrUnknownMonitor: "checkin_unknown_monitor", ErrInvalidConfig: "checkin_invalid_config", ErrMonitorLimit: "checkin_monitor_limit",
	} {
		rec := &fakeRecorder{err: err}
		stats := &countStats{}
		w := NewWriter(rec, 4, stats, nil)
		w.Enqueue(CheckIn{})
		w.Close()
		if stats.get(category) != 1 || len(rec.got) != 1 {
			t.Errorf("%v: %s=%d attempts=%d, want 1 and 1", err, category, stats.get(category), len(rec.got))
		}
	}
}

func TestWriterLogsRefusedSettingsOnceAMinute(t *testing.T) {
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(previous)
	w := NewWriter(&fakeRecorder{err: fmt.Errorf("%w: %s", ErrInvalidConfig, strings.Repeat("x", 5000))}, 4, nil, nil)
	w.Enqueue(CheckIn{SiteID: 7, Slug: "nightly"})
	w.Enqueue(CheckIn{SiteID: 7, Slug: "nightly"})
	w.Close()
	if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "monitor=nightly") || len(got) > 500 {
		t.Errorf("%d bytes logged: %.300s", len(got), got)
	}
}

func TestWriterReportsEachRefusedCheckInOnce(t *testing.T) {
	at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for err, want := range map[error]string{
		ErrUnknownMonitor:              "[7 app_checkin_no_schedule]",
		ErrInvalidConfig:               "[7 app_checkin_invalid]",
		ErrMonitorLimit:                "[7 app_checkin_invalid]",
		ErrSettingsRefused:             "[]", // the check-in is stored
		&pgconn.PgError{Code: "23514"}: "[7 app_not_stored]",
		nil:                            "[]",
	} {
		got := []any{}
		w := NewWriter(&fakeRecorder{err: err}, 4, nil, func(siteID int32, when time.Time, reason dropstats.Reason) {
			if !when.Equal(at) {
				t.Errorf("at = %v", when)
			}
			got = append(got, siteID, reason)
		})
		w.Enqueue(CheckIn{SiteID: 7, At: at})
		w.Close()
		if fmt.Sprint(got) != want {
			t.Errorf("%v: reported %v, want %s", err, got, want)
		}
	}
}

// lockedUntil is a recorder whose monitors are locked for a while.
type lockedUntil struct {
	at     time.Time
	stored time.Time
}

func (r *lockedUntil) Record(context.Context, CheckIn) error {
	if time.Now().Before(r.at) {
		return &pgconn.PgError{Code: "55P03"}
	}
	r.stored = time.Now()
	return nil
}

// A check-in that is set aside when the stop begins is stored soon after that is possible, so
// not only when a long pause ends.
func TestAStopTriesWhatIsAsideWithShortPauses(t *testing.T) {
	for away := 100 * time.Millisecond; away < 12*time.Second; away += 700 * time.Millisecond {
		synctest.Test(t, func(t *testing.T) {
			rec := &lockedUntil{at: time.Now().Add(away)}
			w := NewWriter(rec, 4, nil, nil)
			w.Enqueue(CheckIn{SiteID: 7, Slug: "nightly"})
			w.Close()
			if late := rec.stored.Sub(rec.at); rec.stored.IsZero() || late > 500*time.Millisecond {
				t.Errorf("locked for %s: stored %s later", away, late)
			}
		})
	}
}
