package profileerasure

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/db"
	"supermetry/internal/deletedvisits"
)

// linkedApp returns the app project that a website sends its diagnostic
// reports to and the keyed hash under which the app stores the profile's ID.
// It returns nil when the site has no link. The secret is created when it is
// missing: a report of the person can still be waiting in the app's queue.
func linkedApp(ctx context.Context, tx pgx.Tx, siteID int32, externalID string) (*int32, []byte, error) {
	var appID int32
	err := tx.QueryRow(ctx, `
		select app.id from sites web
		join sites app on app.id=(web.settings->>'app_link')::integer and app.org_id=web.org_id and app.kind='app'
		where web.id=$1 and web.kind='web'`, siteID).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("find linked app: %w", err)
	}
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return nil, nil, fmt.Errorf("generate hash secret: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into app_hash_secrets(site_id,secret) values ($1,$2) on conflict (site_id) do nothing`, appID, fresh); err != nil {
		return nil, nil, fmt.Errorf("create hash secret: %w", err)
	}
	hash, _, err := AppUserHash(ctx, tx, appID, externalID)
	return &appID, hash, err
}

// sourceSiteMigration is the one that added app_events.source_site_id.
const sourceSiteMigration = 346

// linkedBetween is for the reports from before the app stored which website passed them
// on. It returns when the website was first linked to the app, and a day after that column
// came, because an older server can still run for a while and store reports without it; or
// nil for both if those reports cannot be told apart by website: another website is or was
// linked to the app, and its person with the same ID is someone else. Without a time of the
// migration, the end is nil and the rule for one website holds for every report without a
// source.
func (w *Worker) linkedBetween(ctx context.Context, request Request) (since, until *time.Time, err error) {
	var shared bool
	if err := w.pool.QueryRow(ctx, `
		with links as (
			select l.target_id,l.created_at from audit_log l join sites web on web.org_id=l.org_id
			where web.id=$1 and l.action='site.app_link_changed' and l.target_type='site'
			  and (l.metadata->>'app_site_id')::integer=$2
		) select (select min(created_at) from links where target_id=$1),
		         exists(select 1 from links where target_id<>$1)
		         or exists(select 1 from sites where id<>$1 and settings->>'app_link'=$2::integer::text),
		         (select applied_at+interval '1 day' from schema_migrations where version=$3)`,
		request.SiteID, *request.LinkedAppID, sourceSiteMigration).Scan(&since, &shared, &until); err != nil {
		return nil, nil, fmt.Errorf("read app link history: %w", err)
	}
	if shared {
		return nil, nil, nil
	}
	return since, until, nil
}

// eraseLinkedApp takes the person out of the reports that the website passed on
// to its app project. The rows stay, so issue counts and charts keep their
// totals; the hash and the free-form tags go. A report names the website that passed
// it on. An older one does not, but it has the shape below (see
// appingest.MapDiagnostic): whatever the app's own SDK sent has a user, a session, an
// SDK name or the like, and its user IDs need not mean the same people as the
// website's. Those rows are only counted. There is no index on the hash, so each batch
// reads the app's events through (site_id, ts).
//
// The request knows only the app that the website is linked to now. Reports in an app
// that it was linked to before are left as they are: each app has a hash secret of its own.
func (w *Worker) eraseLinkedApp(ctx context.Context, request Request) error {
	if request.LinkedAppID == nil || request.LinkedAppHash == nil {
		return nil
	}
	since, until, err := w.linkedBetween(ctx, request)
	if err != nil {
		return err
	}
	if err := db.DrainBatches(ctx, w.pool, w.lockTimeout, nil, db.SQLBatch(`
		with target as (
			select e.tableoid,e.ctid from app_events e
			where e.site_id=$2 and e.install_hash=$3 and (e.source_site_id=$4
			  or e.source_site_id is null and e.received_at>=$5::timestamptz and ($6::timestamptz is null or e.received_at<$6)
			  and e.kind<>'session' and e.user_hash is null and e.session_hash is null and e.trace_id is null
			  and e.sdk_name='' and e.environment='' and e.os_version='' and e.runtime='')
			limit $7
		), cleared as (
			update app_events e set install_hash=null,tags=(
				select coalesce(jsonb_object_agg(tag.key,tag.value),'{}') from jsonb_each(e.tags) tag
				where tag.key in ('category','error_code','process'))
			from target t where e.tableoid=t.tableoid and e.ctid=t.ctid returning 1
		) update profile_erasure_requests set updated_at=now(),
			linked_app_events_anonymized=coalesce(linked_app_events_anonymized,0)+(select count(*) from cleared)
		where id=$1 and status in ('running','settling') returning (select count(*) from target),(select count(*) from cleared)`,
		request.ID, *request.LinkedAppID, request.LinkedAppHash, request.SiteID, since, until, w.batchSize), w.keepAlive(request.ID)); err != nil {
		return fmt.Errorf("clear linked app reports: %w", err)
	}
	return nil
}

// countLinkedAppRecords records how many rows of the linked app still carry the
// person's hash: error events, sessions, logs, user feedback and product events.
func (w *Worker) countLinkedAppRecords(ctx context.Context, request Request) error {
	if request.LinkedAppID == nil || request.LinkedAppHash == nil {
		return nil
	}
	if err := w.store.Heartbeat(ctx, request.ID); err != nil {
		return fmt.Errorf("heartbeat profile erasure: %w", err)
	}
	if _, err := w.pool.Exec(ctx, `
		update profile_erasure_requests set updated_at=now(),
			linked_app_events_anonymized=coalesce(linked_app_events_anonymized,0),linked_app_records_kept=
			(select count(*) from app_events where site_id=$2 and (install_hash=$3 or user_hash=$3))
			+(select count(*) from app_sessions where site_id=$2 and install_hash=$3)
			+(select count(*) from logs where site_id=$2 and user_hash=$3)
			+(select count(*) from app_feedback where site_id=$2 and user_hash=$3)
			+(select count(*) from profiles p join events e on e.site_id=p.site_id and e.profile_id=p.id
			  where p.site_id=$2 and p.external_id='i:'||encode($3,'hex'))
		where id=$1`, request.ID, *request.LinkedAppID, request.LinkedAppHash); err != nil {
		return fmt.Errorf("count linked app records: %w", err)
	}
	return nil
}

// clearFinished removes what names the person from finished requests: the lists of
// sessions of those that ended deletedvisits.Kept ago, and the names of recordings as
// long after the last look for them. Until then the event writer compares rows with the
// sessions that had to wait, for example for the database, and it can add visits after
// the end.
//
// It also removes what a server of an older version left behind: the hash in the
// linked app, a column it does not know. That server finished the requests without
// looking at the recordings again, so LateRecordingsJob gets them once more. There is no
// index to find any of them by, so this has its own, slower job.
func (w *Worker) clearFinished(ctx context.Context) error {
	kept := int64(deletedvisits.Kept / time.Second)
	var failed error
	for _, step := range []struct {
		name, sql string
		args      []any
	}{
		{"visits", `delete from profile_erasure_sessions work using profile_erasure_requests r
			where r.id=work.request_id and r.status='done' and r.completed_at<now()-$1::bigint*interval '1 second'`, []any{kept}},
		{"recordings", `delete from profile_erasure_blobs b using profile_erasure_requests r
			where r.id=b.request_id and r.status='done' and b.deletions>0 and b.deleted_at<now()-$1::bigint*interval '1 second'`, []any{kept}},
		{"recordings of an older server", `update profile_erasure_blobs b set deleted_at=null,next_at=now() from profile_erasure_requests r
			where r.id=b.request_id and r.status='done' and b.deletions=0 and b.deleted_at is not null`, nil},
		{"hashes", `update profile_erasure_requests set linked_app_hash=null where status='done' and linked_app_hash is not null`, nil},
	} {
		if _, err := w.pool.Exec(ctx, step.sql, step.args...); err != nil {
			failed = errors.Join(failed, fmt.Errorf("clear the %s of finished profile erasures: %w", step.name, err))
		}
	}
	return failed
}
