package profileerasure

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// OpenRequest is a request that is not done, with nothing that leads to the person.
type OpenRequest struct {
	ID        int64
	Status    Status
	CreatedAt time.Time
	LastError *string // see Request.ShownError
	// LastAttemptAt is nil before the first attempt, and after a retry until the next one.
	LastAttemptAt *time.Time
	// NextAttemptAt is nil if nothing is planned: the request runs, has failed or is due.
	NextAttemptAt *time.Time

	// ProfileLeft: the profile row goes after the visits.
	ProfileLeft bool
	// RecordingsLeft are the files found so far that were not deleted since.
	RecordingsLeft int64
	LinkedAppID    *int32
	// LinkedAppStarted: some reports in the linked app were cleared, or none were found.
	LinkedAppStarted bool
}

// OpenForSite returns the requests of a site that are not done and have a higher number than
// after, the oldest first.
func (s *Store) OpenForSite(ctx context.Context, siteID int32, after int64, limit int) ([]OpenRequest, error) {
	rows, err := s.pool.Query(ctx, `
		select r.id,r.status,r.created_at,r.last_error,
			case when r.status<>'pending' or r.attempts>0 or r.last_error is not null then r.updated_at end,
			case when r.status in ('pending','settling') then r.settle_after end,
			exists(select 1 from profiles p where p.id=r.profile_id and p.site_id=r.site_id),
			(select count(*) from profile_erasure_blobs b where b.request_id=r.id and b.deletions=0 and b.deleted_at is null),
			r.linked_app_id,r.linked_app_events_anonymized is not null
		from profile_erasure_requests r
		where r.site_id=$1 and r.status<>'done' and r.id>$2
		order by r.id limit $3`, siteID, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OpenRequest, error) {
		request, err := pgx.RowToStructByPos[OpenRequest](row)
		request.LastError = shownError(request.LastError)
		return request, err
	})
}
