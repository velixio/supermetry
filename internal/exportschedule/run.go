package exportschedule

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/platform/mail"
)

// retryAfterFailure is how long a failed schedule waits before trying again.
const retryAfterFailure = 6 * time.Hour

// noticeAfterStop is how long the emails about a failure may still take after a
// server stop, which waits for them.
const noticeAfterStop = 10 * time.Second

// noticeTimeout limits each of these emails, because the other exports wait too.
const noticeTimeout = 2 * time.Minute

// runSchedule exports every site of a schedule and records the outcome. When ctx
// ends first, as at a server stop, the schedule stays due and runs again; a site
// that had failed before is recorded all the same.
func (s *Service) runSchedule(ctx context.Context, queued queuedSchedule) {
	id := queued.id
	dest, sc, err := s.destination(ctx, id)
	// An edit can leave a schedule due. Only start the version we queued.
	var due bool
	if checkErr := s.pool.QueryRow(ctx, `select exists(select 1 from export_schedules e join orgs o on o.id=e.org_id left join sites s on s.id=e.site_id
		where e.id=$1 and e.xmin::text=$2 and e.enabled and e.next_run_at<=$3 and `+siteActive+`)`, id, queued.version, s.now()).Scan(&due); checkErr != nil || !due {
		if checkErr != nil && ctx.Err() == nil {
			s.log.Error("check due export schedule", "schedule_id", id, "error", checkErr)
		}
		return
	}
	var errs, causes []string // for people, and for the log
	skipped, done, interrupted := 0, 0, false
	destination := false // an error is about the storage or its settings
	if err == nil {
		var client *S3
		client, err = s.newS3(dest)
		if err == nil {
			client.log = s.log.With("schedule_id", id)
			var siteIDs []int32
			siteIDs, err = s.sitesOf(ctx, sc)
			for _, siteID := range siteIDs {
				if ctx.Err() != nil {
					interrupted = true
					break
				}
				status, runErr := s.runSite(ctx, client, sc, siteID)
				switch {
				case errors.Is(runErr, errSiteDeleted) && sc.SiteID != nil:
					return // the schedule stays due
				case errors.Is(runErr, errSiteDeleted):
				case runErr != nil && ctx.Err() != nil:
					interrupted = true
				case runErr != nil:
					errs = append(errs, fmt.Sprintf("site %d: %s", siteID, shown(runErr)))
					causes = append(causes, fmt.Sprintf("site %d: %v", siteID, runErr))
					destination = destination || ofDestination(runErr)
				case status == "skipped":
					skipped++
				default:
					done++
				}
			}
		}
	}
	if err != nil && ctx.Err() != nil {
		interrupted = true
	} else if err != nil {
		errs = append(errs, shown(err))
		causes = append(causes, err.Error())
		destination = destination || ofDestination(err)
	}
	if interrupted {
		s.log.Warn("scheduled export interrupted by a server stop; it runs again after the start", "schedule_id", id)
		if len(errs) == 0 {
			return
		}
	}
	status, message := "succeeded", ""
	switch {
	case len(errs) > 0:
		status, message = "failed", truncate(strings.Join(errs, "; "), 2000)
	case done == 0:
		status = "skipped"
	}
	now := s.now()
	next := NextRun(sc.Frequency, now)
	if status == "failed" {
		next = now.Add(retryAfterFailure)
	}
	if sc.Frequency == "" { // schedule vanished while loading
		return
	}
	if status == "failed" {
		s.log.Warn("scheduled export failed", "schedule_id", id, "error", truncate(strings.Join(causes, "; "), 2000))
		// The email goes first: if the server ends before the failure is
		// recorded, the schedule is still due and the next run sends it.
		_, mailed := s.mailed.Load(id)
		if !mailed && (sc.LastStatus == nil || *sc.LastStatus != "failed") {
			if err := s.notifyFailure(ctx, sc, message, destination); err == nil {
				s.mailed.Store(id, true)
			} else if ctx.Err() != nil {
				return
			}
		}
	}
	if _, execErr := s.pool.Exec(context.WithoutCancel(ctx), `update export_schedules set last_run_at=$2,last_status=$3,last_error=$4,
		next_run_at=case when $6 then next_run_at else $5 end where id=$1`,
		id, now, status, message, next, interrupted); execErr != nil {
		s.log.Error("record export schedule result", "schedule_id", id, "error", execErr)
		return
	}
	s.mailed.Delete(id)
}

func truncate(v string, n int) string {
	if len(v) <= n {
		return v
	}
	return v[:n]
}

func (s *Service) sitesOf(ctx context.Context, sc Schedule) ([]int32, error) {
	if sc.SiteID != nil {
		return []int32{*sc.SiteID}, nil
	}
	rows, err := s.pool.Query(ctx, `select id from sites where org_id=$1 and deleted_at is null and erased_at is null and not is_demo order by id`, sc.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// errSiteDeleted says that a project was deleted, or erased, since the schedule began.
var errSiteDeleted = errors.New("the project is deleted")

// runSite exports the days not yet exported (all days on the first run or for
// non-incremental schedules) up to the last closed day in the site's time zone.
func (s *Service) runSite(ctx context.Context, client *S3, sc Schedule, siteID int32) (string, error) {
	// The closer only fills gaps since creation and within retention. Older
	// imports and retained rollups can be exported without a close marker.
	var from, to time.Time
	err := s.pool.QueryRow(ctx, `
with bounds as (
 select (s.created_at at time zone s.timezone)::date as created,
        ($2::timestamptz at time zone s.timezone)::date as today,
        nullif(s.retention_class,0) as retention, p.exported_through + 1 as next_day
 from sites s join orgs o on o.id=s.org_id
 left join export_schedule_progress p on $3 and p.schedule_id=$4 and p.site_id=s.id
 where s.id=$1 and `+siteActive+`
)
select coalesce(next_day, least(created,
 (select min(day) from day_close where site_id=$1 and detail_removed_at is not null),
 (select min(d.day) from imported_day d join imports i on i.id=d.import_id
  where d.site_id=$1 and i.site_id=$1 and i.status='completed'),
 (select min(d.day) from imported_day_dim d join imports i on i.id=d.import_id
  where d.site_id=$1 and i.site_id=$1 and i.status='completed'))),
 coalesce((select min(today-n) from generate_series(1, today-greatest(created,today-retention,next_day)) n
           where not exists (select 1 from day_close c where c.site_id=$1 and c.day=today-n and c.status='done')),
          today) - 1
from bounds`, siteID, s.now(), sc.Incremental, sc.ID).Scan(&from, &to)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errSiteDeleted
	}
	if err != nil {
		return "", fmt.Errorf("load site: %w", err)
	}
	var runID int64
	if from.After(to) {
		_, err := s.pool.Exec(ctx, `insert into export_runs(schedule_id,site_id,status,finished_at,from_day,to_day) values($1,$2,'skipped',now(),null,$3)`,
			sc.ID, siteID, to)
		return "skipped", err
	}
	key := client.Key(fmt.Sprintf("site-%d/supermetry-site-%d-%s-%s.zip", siteID, siteID, from.Format(time.DateOnly), to.Format(time.DateOnly)))
	if err := s.pool.QueryRow(ctx, `insert into export_runs(schedule_id,site_id,status,from_day,to_day,object_key) values($1,$2,'running',$3,$4,$5) returning id`,
		sc.ID, siteID, from, to, key).Scan(&runID); err != nil {
		return "", err
	}
	size, err := s.upload(ctx, client, key, siteID, from, to)
	bg := context.WithoutCancel(ctx)
	if err != nil && ctx.Err() != nil { // not an attempt: the schedule runs again
		_, _ = s.pool.Exec(bg, `delete from export_runs where id=$1`, runID)
		return "", err
	}
	if err != nil {
		_, _ = s.pool.Exec(bg, `update export_runs set status='failed',finished_at=now(),error=$2 where id=$1`, runID, truncate(shown(err), 1000))
		return "failed", err
	}
	tx, err := s.pool.Begin(bg)
	if err != nil {
		return "failed", err
	}
	defer tx.Rollback(bg)
	if _, err := tx.Exec(bg, `update export_runs set status='succeeded',finished_at=now(),bytes=$2 where id=$1`, runID, size); err != nil {
		return "failed", err
	}
	if _, err := tx.Exec(bg, `insert into export_schedule_progress(schedule_id,site_id,exported_through) values($1,$2,$3)
		on conflict (schedule_id,site_id) do update set exported_through=excluded.exported_through`, sc.ID, siteID, to); err != nil {
		return "failed", err
	}
	if err := tx.Commit(bg); err != nil {
		return "failed", err
	}
	return "succeeded", nil
}

// upload waits for a place and streams the site export straight into the object: the ZIP is never
// held in memory or on disk beyond one multipart part.
func (s *Service) upload(ctx context.Context, client *S3, key string, siteID int32, from, to time.Time) (int64, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	release, err := s.exporter.Begin(ctx, 0)
	if err != nil {
		return 0, err
	}
	pr, pw := io.Pipe()
	upload := &uploadReader{Reader: pr, stall: s.uploadStall}
	upload.timer = time.AfterFunc(s.uploadStall, func() { cancel(errUploadStalled) })
	defer upload.timer.Stop()
	go func() {
		defer release()
		pw.CloseWithError(s.exporter.Write(ctx, pw, siteID, from, to))
	}()
	size, err := client.Put(ctx, key, upload)
	if err != nil && errors.Is(context.Cause(ctx), errUploadStalled) {
		err = errUploadStalled
	} else if err != nil && !upload.failed.Load() {
		err = &StorageError{err}
	}
	pr.CloseWithError(err)
	return size, err
}

var errUploadStalled = errors.New("the storage accepted no data for too long")

// uploadReader stops an upload when the storage takes no data for the time
// stall, because the export holds its place meanwhile. The time in which the
// upload waits for the export does not count.
type uploadReader struct {
	io.Reader
	timer  *time.Timer
	stall  time.Duration
	failed atomic.Bool // the export itself failed, not the storage
}

func (r *uploadReader) Read(p []byte) (int, error) {
	r.timer.Stop()
	defer r.timer.Reset(r.stall)
	n, err := r.Reader.Read(p)
	if err != nil && err != io.EOF {
		r.failed.Store(true)
	}
	return n, err
}

// notifyFailure emails the organization's owners and admins once per failing
// streak, also when ctx ends meanwhile. It fails if nobody could be told. The
// email asks to check the destination only if that is the problem.
func (s *Service) notifyFailure(ctx context.Context, sc Schedule, message string, destination bool) error {
	if s.mailer == nil || !s.mailer.Enabled() {
		return nil
	}
	ctx, cancel := outlive(ctx, noticeAfterStop)
	defer cancel()
	log := s.log.With("schedule_id", sc.ID)
	rows, err := s.pool.Query(ctx, `select u.email from memberships m join users u on u.id=m.user_id
		where m.org_id=$1 and m.role in ('owner','admin') and u.deleted_at is null and u.disabled_at is null and not u.is_system`, sc.OrgID)
	var emails []string
	if err == nil {
		emails, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		log.Warn("could not read who gets the email about a failed scheduled export", "error", err)
		return err
	}
	text := fmt.Sprintf("The scheduled export %q failed.\n\n%s\n\nIt will be retried automatically.\n", sc.Name, message)
	if destination {
		text = fmt.Sprintf("The scheduled export %q could not be written to its destination.\n\n%s\n\nIt will be retried automatically. Check the destination settings under Settings, Exports.\n", sc.Name, message)
	}
	var failed error
	sent := false
	for _, email := range emails {
		sendCtx, done := context.WithTimeout(ctx, noticeTimeout)
		err := s.mailer.Send(sendCtx, mail.Message{To: email, Subject: "Scheduled export failed: " + sc.Name, Text: text})
		done()
		if err != nil {
			log.Warn("email about a failed scheduled export not sent", "error", mail.ErrorStep(err)) // the whole error can name the recipient
			failed = err
		} else {
			sent = true
		}
	}
	if sent {
		return nil
	}
	return failed
}

// outlive returns a context that ends the time d after ctx.
func outlive(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	longer, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(d, cancel) })
	return longer, func() { stop(); cancel() }
}
