package appmonitors

import (
	"context"
	"log/slog"
	"time"

	"supermetry/internal/scheduler"
)

// JobName is the scheduler job that writes missed and timed-out check-ins.
const JobName = "app-monitors"

// sweepWait is how long a sweep waits for the writer while the database can be used. The
// writer stores a full queue in less.
const sweepWait = 2 * time.Minute

// Job returns the app-monitors job: every minute it writes `missed` for
// monitors whose next slot plus margin has passed with no check-in and
// `timeout` for in-progress check-ins older than the max runtime. The
// scheduler holds an advisory lock around it like every job.
//
// Before that it waits until w has written what was received so far: after an outage a
// job that ran on time must not be reported as missed. The wait has a limit, so a writer
// that is stuck delays the reports but does not stop them. w can be nil.
func Job(store *Store, w *Writer) scheduler.Job {
	return scheduler.Job{
		Name:  JobName,
		Every: time.Minute,
		Run: func(ctx context.Context) error {
			now := store.now()
			var waits func(siteID int32, slug, environment string) bool
			if w != nil {
				settled, err := w.settled(ctx, sweepWait, store.writable)
				if err != nil {
					return nil // the server stops
				}
				if !settled {
					slog.Warn("cron monitors are checked although received check-ins are not stored yet", "waited", sweepWait)
				}
				waits = w.keeps
			}
			missed, timeouts, err := store.sweep(ctx, now, waits)
			if missed+timeouts > 0 {
				slog.Info("cron monitors swept", "missed", missed, "timeouts", timeouts)
			}
			return err
		},
	}
}
