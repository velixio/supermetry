package appingest

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appissues"
	"supermetry/internal/apprelease"
	"supermetry/internal/db"
	"supermetry/internal/dbretry"
	"supermetry/internal/lateerase"
)

const (
	defaultBatchSize  = 500
	defaultFlushEvery = time.Second
	shutdownTimeout   = 15 * time.Second
	silenceTimeout    = 10 * time.Second // below shutdownTimeout, so a stop can still learn the outcome
	fkViolation       = "23503"
)

// WriterConfig tunes a Writer. Zero values use the defaults.
type WriterConfig struct {
	Stored     func(siteID int32)
	BatchSize  int
	FlushEvery time.Duration
}

// Writer drains an Intake's queue into Postgres: it creates missing hash
// secrets, upserts issues (with regression detection) and copies the events.
// It is the only goroutine that touches the database for app events.
type Writer struct {
	stored     func(siteID int32)
	pool       *pgxpool.Pool
	in         *Intake
	batchSize  int
	flushEvery time.Duration

	// runTx runs fn in a transaction that rolls back on error. Tests replace it.
	runTx func(ctx context.Context, fn func(pgx.Tx) error) error
	// attemptLimit bounds the first attempt at a batch, shutdownLimit the whole
	// shutdown. Tests shorten them.
	attemptLimit, shutdownLimit time.Duration
	tries                       dbretry.Tries // Run sets it
	// silenceLimit is how long the database waits for the next statement of a
	// transaction before it ends it.
	silenceLimit time.Duration
	// unclear counts events of batches whose commit got no answer before the
	// writer stopped: they may be stored or not.
	unclear int

	waiting   waiting
	waitLimit time.Duration
	witness   *Queued // an event the database took, to test the database with
	// When the database last took events, and events of an issue among them.
	storedAt, issueStoredAt time.Time

	oldest atomic.Pointer[time.Time] // see noteOldest

	mu         sync.Mutex
	secrets    map[int32][]byte
	partitions map[time.Time]struct{}

	oldBuilds *oldBuilds
}

// NewWriter builds a writer for in's queue.
func NewWriter(pool *pgxpool.Pool, in *Intake, cfg WriterConfig) *Writer {
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = defaultBatchSize
	}
	if cfg.FlushEvery <= 0 {
		cfg.FlushEvery = defaultFlushEvery
	}
	w := &Writer{
		stored: cfg.Stored, pool: pool, in: in, batchSize: cfg.BatchSize, flushEvery: cfg.FlushEvery,
		attemptLimit: firstAttempt, shutdownLimit: shutdownTimeout, silenceLimit: silenceTimeout,
		waiting: waiting{bySite: map[int32][]Queued{}}, waitLimit: longestWait,
		secrets: map[int32][]byte{}, partitions: map[time.Time]struct{}{},
		oldBuilds: newOldBuilds(),
	}
	w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
		return pgx.BeginTxFunc(ctx, w.pool, lateerase.TxOptions, fn)
	}
	return w
}

type issueGroup struct {
	key                        string // see groupKey
	siteID                     int32
	fingerprint, kind, errType string
	title                      string
	firstSeen, lastSeen        time.Time
	firstRelease, lastRelease  string
	count                      int64
	releases                   map[string]struct{}
	id                         int64
	lockedFirst                int64 // see sortAsLocked
	status                     string
	resolvedIn                 *string
	resolvedNext               bool
	inserted                   bool // the upsert created the issue
	level, culprit             string
	groupingVersion            int16
	alias                      string // see Event.GroupingAlias
	aliased                    bool   // an existing issue took the group: fingerprint and groupingVersion are that issue's
	owner                      int64  // ownership-rule candidate; applied only when the upsert creates the issue
}

// groupKey tells apart events of one fingerprint with another alias: they
// may belong to different existing issues.
func groupKey(q Queued) string {
	return fmt.Sprint(q.SiteID) + "\x00" + q.Event.Fingerprint + "\x00" + q.Event.GroupingAlias
}

func (g *issueGroup) upsertArgs() []any {
	return []any{g.siteID, g.fingerprint, g.kind, g.errType, g.title,
		g.firstSeen, g.lastSeen, g.firstRelease, g.lastRelease, g.count, g.level, g.culprit, g.groupingVersion, g.alias}
}

// scanUpsert reads upsertIssueSQL's row. When an existing issue holds one of
// the aliases, the group takes over that issue's fingerprint and version, so
// its events are stored, merged and unmerged like the issue's older ones.
func (g *issueGroup) scanUpsert(row pgx.Row) error {
	var fingerprint string
	var version int16
	if err := row.Scan(&g.id, &g.status, &g.resolvedIn, &g.resolvedNext, &g.inserted, &fingerprint, &version); err != nil {
		return err
	}
	if fingerprint != g.fingerprint {
		g.aliased, g.fingerprint, g.groupingVersion = true, fingerprint, version
	}
	return nil
}

// limitSilence makes the database end a transaction whose client has vanished
// behind a dead network path. Until then its rows stay locked and the outcome of
// its commit unknown, which without this takes as long as TCP does: hours.
//
// It also takes the lock that erasures wait for, see lateerase.Lock.
var limitSilence = `select ` + db.SilenceSettings + `, set_config('idle_in_transaction_session_timeout', $1, true), ` + lateerase.LockSQL

// errRehearsed ends a write that was only a test of the database.
var errRehearsed = errors.New("rolled back on purpose")

func (w *Writer) flush(ctx context.Context, batch []Queued) error {
	return w.write(ctx, batch, false)
}

// write stores a batch in one transaction. A rehearsal does all of it but the
// commit, and returns errRehearsed when that worked.
func (w *Writer) write(ctx context.Context, batch []Queued, rehearsal bool) error {
	if len(batch) == 0 {
		return nil
	}
	secrets := map[int32][]byte{}
	live := make([]Queued, 0, len(batch))
	for _, q := range batch {
		secret, ok := secrets[q.SiteID]
		if !ok {
			var err error
			secret, ok, err = w.secretFor(ctx, q.SiteID, q.Secret)
			if err != nil {
				return err
			}
			if !ok {
				secret = nil // the site is gone; its events are dropped
			}
			secrets[q.SiteID] = secret
		}
		if secret != nil {
			live = append(live, q)
		}
	}
	if len(live) == 0 {
		return nil
	}
	if err := w.ensurePartitions(ctx, live); err != nil {
		return err
	}

	groups := map[string]*issueGroup{}
	var order []*issueGroup
	for _, q := range live {
		e := q.Event
		if e.Kind == "session" || e.Fingerprint == "" {
			continue
		}
		key := groupKey(q)
		g := groups[key]
		if g == nil {
			g = &issueGroup{
				key: key, siteID: q.SiteID, fingerprint: e.Fingerprint, kind: e.Kind, errType: e.ErrorType,
				title: issueTitle(e), firstSeen: e.TS, lastSeen: e.TS,
				firstRelease: e.Release, lastRelease: e.Release, releases: map[string]struct{}{},
				level: e.Level, culprit: e.Culprit, groupingVersion: groupingVersion(e),
				alias: e.GroupingAlias,
			}
			groups[key] = g
			order = append(order, g)
		}
		if g.owner == 0 {
			g.owner = e.OwnerUserID
		}
		if e.TS.Before(g.firstSeen) {
			g.firstSeen, g.firstRelease = e.TS, e.Release
		}
		if e.TS.After(g.lastSeen) {
			g.lastSeen, g.lastRelease = e.TS, e.Release
			if e.Level != "" {
				g.level = e.Level
			}
			if e.Culprit != "" {
				g.culprit = e.Culprit
			}
		}
		g.count += int64(e.Occurrences)
		g.releases[e.Release] = struct{}{}
	}

	var xid string // set once everything but the commit has succeeded
	var looked []oldBuild
	waited := 0
	if rehearsal {
		waited = len(live)
	}
	store := func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, limitSilence, strconv.FormatInt(w.silenceLimit.Milliseconds(), 10)); err != nil {
			return err
		}
		live, err := withoutErased(ctx, tx, live, secrets, &waited)
		if err != nil {
			return err
		}
		if len(order) > 0 {
			if err := sortAsLocked(ctx, tx, order); err != nil {
				return err
			}
			pgBatch := &pgx.Batch{}
			for _, g := range order {
				pgBatch.Queue(upsertIssueSQL, g.upsertArgs()...)
			}
			results := tx.SendBatch(ctx, pgBatch)
			var again []*issueGroup
			for _, g := range order {
				if err := g.scanUpsert(results.QueryRow()); err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						again = append(again, g) // a merge committed under the statement
						continue
					}
					_ = results.Close()
					return fmt.Errorf("upsert issue: %w", err)
				}
			}
			if err := results.Close(); err != nil {
				return err
			}
			for _, g := range again {
				if err := g.scanUpsert(tx.QueryRow(ctx, upsertIssueSQL, g.upsertArgs()...)); err != nil {
					return fmt.Errorf("upsert issue after merge: %w", err)
				}
			}
			if err := recordIssueHashes(ctx, tx, order); err != nil {
				return err
			}
			for _, g := range order {
				if g.inserted {
					if err := appissues.RecordSystem(ctx, tx, g.siteID, g.id, appissues.KindFirstSeen, map[string]any{"release": g.firstRelease}); err != nil {
						return err
					}
					if g.owner > 0 {
						if err := appissues.AssignOwner(ctx, tx, g.siteID, g.id, g.owner); err != nil {
							return err
						}
					}
				}
			}
		}
		rows := make([][]any, 0, len(live))
		for _, q := range live {
			e := q.Event
			var issueID any
			if g := groups[groupKey(q)]; g != nil && e.Kind != "session" {
				issueID = g.id
				if g.aliased {
					e.Fingerprint, e.GroupingVersion = g.fingerprint, g.groupingVersion
				}
			}
			var sourceSite any
			if e.SourceSiteID != 0 {
				sourceSite = e.SourceSiteID
			}
			secret := secrets[q.SiteID]
			rows = append(rows, []any{
				q.SiteID, e.TS, q.ReceivedAt, e.ID, issueID, e.Kind, e.Level, e.Handled,
				e.Release, e.Build, e.Environment, e.Platform, e.OSVersion, e.Arch, e.DeviceClass, e.Runtime,
				e.ErrorType, e.ExitReason, e.Signal, e.ExitCode, e.Frames, e.Fingerprint, int32(e.Occurrences),
				mac(secret, e.InstallID), mac(secret, e.SessionID), e.Tags,
				e.MessageHash, e.Culprit, e.Transaction, e.TraceID, e.SpanID, e.UserHash, e.SDKName, e.SDKVersion, e.Dist, e.Symbolication, groupingVersion(e),
				sourceSite,
			})
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"app_events"}, eventColumns, pgx.CopyFromRows(rows)); err != nil {
			return err
		}
		if looked, err = regress(ctx, tx, order, live, w.oldBuilds.known(order)); err != nil {
			return err
		}
		if rehearsal {
			return errRehearsed
		}
		return tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&xid)
	}
	err := w.runTx(ctx, store)
	for errors.Is(err, errErasedFirst) {
		if err = lateerase.Wait(ctx, w.pool); err != nil {
			err = &uncheckedError{err}
			break
		}
		err = w.runTx(ctx, store)
	}
	if err != nil && xid != "" {
		err = &unclearCommit{xid: xid, sample: live[0], cause: err}
	}
	// Retention may have dropped a partition. PostgreSQL then refuses the row with
	// a clear error, so an unclear one is no reason to ask for them again.
	if err != nil && !refusedForGood(err) && blame(err) != faultUnsure {
		w.mu.Lock()
		clear(w.partitions)
		w.mu.Unlock()
	}
	if err == nil {
		if w.stored != nil {
			for id, secret := range secrets {
				if secret != nil {
					w.stored(id)
				}
			}
		}
		w.oldBuilds.add(looked) // only now: a batch that is written again has to look again
	}
	return err
}

// lockedFirstSQL returns for each group the issue that upsertIssueSQL locks first, and the
// highest ID if there is none yet. It has to find the issue as that statement does.
const lockedFirstSQL = `
select coalesce((select coalesce(i.merged_into, i.id) from app_issues i
  where i.site_id = g.site_id and i.fingerprint in (g.fingerprint, g.alias) order by i.id + 0 limit 1), 9223372036854775807)
from unnest($1::int[], $2::text[], $3::text[]) with ordinality g(site_id, fingerprint, alias, n) order by g.n`

// sortAsLocked puts the groups into the order in which all servers, and the changes of several
// issues in the dashboard, lock issues: by ID, and new ones last. In different orders, two
// transactions wait for each other until PostgreSQL ends one of them. That is still possible
// when an issue is created, merged or unmerged between this look and the upserts.
func sortAsLocked(ctx context.Context, tx pgx.Tx, groups []*issueGroup) error {
	if len(groups) < 2 {
		return nil
	}
	sites := make([]int32, len(groups))
	fingerprints, aliases := make([]string, len(groups)), make([]string, len(groups))
	for i, g := range groups {
		sites[i], fingerprints[i], aliases[i] = g.siteID, g.fingerprint, g.alias
	}
	rows, err := tx.Query(ctx, lockedFirstSQL, sites, fingerprints, aliases)
	if err != nil {
		return fmt.Errorf("find the issues of a batch: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("find the issues of a batch: %w", err)
	}
	for i, g := range groups {
		g.lockedFirst = ids[i]
	}
	slices.SortFunc(groups, func(a, b *issueGroup) int {
		return cmp.Or(cmp.Compare(a.lockedFirst, b.lockedFirst), strings.Compare(a.key, b.key))
	})
	return nil
}

// recordIssueHashes stores each (version, fingerprint hash) to issue pair of
// the batch in one statement. Existing pairs are kept, so a pair that was
// pointed at another issue (a merge) is never overwritten by ingestion.
func recordIssueHashes(ctx context.Context, tx pgx.Tx, groups []*issueGroup) error {
	sites := make([]int32, len(groups))
	hashes := make([][]byte, len(groups))
	versions := make([]int16, len(groups))
	ids := make([]int64, len(groups))
	for i, g := range groups {
		sum := sha256.Sum256([]byte(g.fingerprint))
		sites[i], hashes[i], versions[i], ids[i] = g.siteID, sum[:], g.groupingVersion, g.id
	}
	_, err := tx.Exec(ctx, `insert into app_issue_hashes (site_id, hash, grouping_version, issue_id)
select * from unnest($1::int[], $2::bytea[], $3::smallint[], $4::bigint[])
on conflict (site_id, grouping_version, hash) do nothing`, sites, hashes, versions, ids)
	if err != nil {
		return fmt.Errorf("record issue hashes: %w", err)
	}
	return nil
}

var eventColumns = []string{
	"site_id", "ts", "received_at", "event_id", "issue_id", "kind", "level", "handled",
	"release", "build", "environment", "platform", "os_version", "arch", "device_class", "runtime",
	"error_type", "exit_reason", "signal", "exit_code", "frames", "fingerprint", "occurrences",
	"install_hash", "session_hash", "tags",
	"message_hash", "culprit", "transaction", "trace_id", "span_id", "user_hash", "sdk_name", "sdk_version", "dist", "symbolication", "grouping_version",
	"source_site_id",
}

// issueTitle prefers the normaliser's title.
func issueTitle(e Event) string {
	if e.Title != "" {
		return e.Title
	}
	return IssueTitle(e.Kind, e.ErrorType, e.Frames)
}

// groupingVersion is the event's grouping version, defaulting to 1.
func groupingVersion(e Event) int16 {
	if e.GroupingVersion == 0 {
		return 1
	}
	return e.GroupingVersion
}

// upsertIssueSQL creates or updates an issue. Timestamps only widen, so late
// events keep first_seen and last_seen right. It never changes the status:
// regress decides that with the release ordering, which SQL cannot do.
//
// $14 is the fingerprint's alias, or empty. The oldest issue that has either takes
// the event, so a new grouping version never opens a second issue beside an
// existing one, whatever its status. This is part of the same statement: no extra round trip.
// (id + 0 keeps the planner from walking the primary key to serve the limit.)
//
// A fingerprint whose issue was merged (merged_into set) is redirected to the
// merge target inside the same statement, so the redirect costs no extra round
// trip: the redirect branch updates the target, and the insert branch skips the
// merged row. Merging always points at an unmerged target, so one level is
// enough. An unmerge can commit while the redirect branch waits for the target. The
// event then stays with the target, and the insert branch does nothing, although the
// issue is not merged any more: the event must count once. When a merge commits between this statement's snapshot and its row
// locks neither branch returns a row, and the caller runs the statement again.
const upsertIssueSQL = `
with src as (
  select fingerprint, grouping_version, merged_into from app_issues
  where site_id = $1 and fingerprint in ($2, $14) order by id + 0 limit 1
), redirected as (
  update app_issues t set
    first_seen    = least(t.first_seen, $6),
    last_seen     = greatest(t.last_seen, $7),
    first_release = case when $6 < t.first_seen then $8 else t.first_release end,
    last_release  = case when $7 >= t.last_seen then $9 else t.last_release end,
    level         = case when $7 >= t.last_seen and $11 <> '' then $11 else t.level end,
    culprit       = case when $7 >= t.last_seen and $12 <> '' then $12 else t.culprit end,
    event_count   = t.event_count + $10
  where t.id = (select merged_into from src) and t.merged_into is null
  returning t.id, t.status, t.resolved_in_release, t.resolved_next, false as inserted
), upserted as (
  insert into app_issues (site_id, fingerprint, kind, error_type, title, first_seen, last_seen, first_release, last_release, event_count, level, culprit, grouping_version)
  select $1::integer, coalesce((select fingerprint from src), $2), $3, $4, $5, $6::timestamptz, $7::timestamptz, $8, $9, $10::bigint, $11, $12, coalesce((select grouping_version from src), $13::smallint)
  where not exists (select from redirected)
  on conflict (site_id, fingerprint) do update set
    first_seen    = least(app_issues.first_seen, excluded.first_seen),
    last_seen     = greatest(app_issues.last_seen, excluded.last_seen),
    first_release = case when excluded.first_seen < app_issues.first_seen then excluded.first_release else app_issues.first_release end,
    last_release  = case when excluded.last_seen >= app_issues.last_seen then excluded.last_release else app_issues.last_release end,
    level         = case when excluded.last_seen >= app_issues.last_seen and excluded.level <> '' then excluded.level else app_issues.level end,
    culprit       = case when excluded.last_seen >= app_issues.last_seen and excluded.culprit <> '' then excluded.culprit else app_issues.culprit end,
    event_count   = app_issues.event_count + excluded.event_count
  where app_issues.merged_into is null
  returning id, status, resolved_in_release, resolved_next, (xmax = 0) as inserted
)
select r.*, coalesce((select fingerprint from src), $2), coalesce((select grouping_version from src), $13)
from (select * from redirected union all select * from upserted) r`

// shouldRegress applies the regression rule to the releases of a batch's
// events for a resolved issue. With no recorded release any event from after the
// resolution regresses; regress compares the times.
// A release recorded by "resolve in next release" is the newest release that
// had the bug: events from it or an older build are expected (old builds keep
// running), so only a strictly later release regresses. An explicit fix
// release R regresses on any event from R or a later release. An event whose order
// is not known does not count.
func shouldRegress(releases []string, resolvedIn *string, next bool, times releaseTimes) bool {
	if resolvedIn == nil {
		return true
	}
	for _, r := range releases {
		c, known := apprelease.CompareToFix(r, *resolvedIn, times.seen)
		if next && apprelease.CameAfter(r, *resolvedIn, times.seen, times.oneOrder) || !next && known && c >= 0 {
			return true
		}
	}
	return false
}

// uncheckedClockLimit is how long after a resolution an event is taken for an
// older one by a sender's clock that nothing confirms.
const uncheckedClockLimit = 24 * time.Hour

// happenedBefore reports whether an event is from before its issue was resolved.
// The time of arrival is our own clock's, so an event received before that is
// older in any case. The time of the event is the sender's, whose clock can be
// behind: without a check it counts for a limited time only, so that such a sender
// cannot keep an issue resolved that is back.
func happenedBefore(q Queued, resolved time.Time) bool {
	if q.ReceivedAt.Before(resolved) {
		return true
	}
	return q.Event.TS.Before(resolved) && (q.Event.ClockChecked || q.ReceivedAt.Before(resolved.Add(uncheckedClockLimit)))
}

// onlyOlderEvents reports whether all events of a resolved issue in the batch are
// from before it was resolved. The issue's row is locked, so the resolution is the
// current one.
func onlyOlderEvents(ctx context.Context, tx pgx.Tx, g *issueGroup, batch []Queued) (bool, error) {
	resolved, known, err := resolvedAt(ctx, tx, g)
	if err != nil || !known {
		return false, err
	}
	for _, q := range batch {
		if q.Event.Kind != "session" && groupKey(q) == g.key && !happenedBefore(q, resolved) {
			return false, nil
		}
	}
	return true, nil
}

// resolvedAt returns when an issue was resolved. It is not known if that was
// before there was a timeline.
func resolvedAt(ctx context.Context, tx pgx.Tx, g *issueGroup) (at time.Time, known bool, err error) {
	err = tx.QueryRow(ctx, `select at from app_issue_activity
where issue_id = $1 and kind = $2 and data->>'to' = 'resolved' order by at desc limit 1`, g.id, appissues.KindStatus).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return at, false, nil
	}
	if err != nil {
		return at, false, fmt.Errorf("read issue resolution: %w", err)
	}
	return at, true, nil
}

// releaseLookup names the releases of a site whose first events have to be read,
// or all of them.
type releaseLookup struct {
	names map[string]struct{}
	all   bool
}

// releaseTimes has the first event of releases by the time it happened and by the
// time it arrived. OneOrder is set only if all releases of the site were read.
type releaseTimes struct {
	seen, received map[string]time.Time
	oneOrder       bool
}

// releasesByTime returns what to read for each site. Reading takes long, and most
// orders do not need it: versions mostly compare as versions, and an issue without a
// release compares nothing. Only a higher version than the one of an issue resolved
// in the next release needs all releases, and mostly it then reopens the issue. What
// is in old is not read again.
func releasesByTime(resolved []*issueGroup, old map[oldBuild]bool) map[int32]*releaseLookup {
	bySite := map[int32]*releaseLookup{}
	for _, g := range resolved {
		if g.resolvedIn == nil {
			continue
		}
		for r := range g.releases {
			if !needsTimes(g, r) || old[oldBuildOf(g, r)] {
				continue
			}
			higher := g.resolvedNext && apprelease.HigherVersion(r, *g.resolvedIn)
			l := bySite[g.siteID]
			if l == nil {
				l = &releaseLookup{names: map[string]struct{}{}}
				bySite[g.siteID] = l
			}
			l.names[r] = struct{}{}
			l.names[*g.resolvedIn] = struct{}{}
			l.all = l.all || higher
		}
	}
	return bySite
}

// needsTimes reports whether the names alone do not tell if an event from release
// reopens an issue that was resolved in a release.
func needsTimes(g *issueGroup, release string) bool {
	if g.resolvedNext {
		return apprelease.MaybeNewer(release, *g.resolvedIn)
	}
	return apprelease.NeedsFirstSeen(release, *g.resolvedIn)
}

func readReleaseTimes(ctx context.Context, tx pgx.Tx, siteID int32, l *releaseLookup) (releaseTimes, error) {
	out := releaseTimes{seen: map[string]time.Time{}, received: map[string]time.Time{}}
	names := make([]string, 0, len(l.names))
	for r := range l.names {
		names = append(names, r)
	}
	query, args := `select release, min(ts), min(received_at) from app_events where site_id = $1 and release = any($2) group by release`, []any{siteID, apprelease.WithOldNames(names)}
	if l.all {
		query, args = `select release, min(ts), min(received_at) from app_events where site_id = $1 group by release`, []any{siteID}
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return out, fmt.Errorf("read release first seen: %w", err)
	}
	defer rows.Close()
	var known []string // an event without a release does not count, as for the newest one
	for rows.Next() {
		var name string
		var seen, received time.Time
		if err := rows.Scan(&name, &seen, &received); err != nil {
			return out, err
		}
		out.seen[name], out.received[name] = seen, received
		if name != "" {
			known = append(known, name)
		}
	}
	out.oneOrder = l.all && apprelease.OneOrder(known)
	return out, rows.Err()
}

// newSinceResolved reports whether a release had sent nothing before an issue was
// resolved in the next release, unless its version says that it is older. Its events
// can have an earlier time than the release of the issue, by a sender's clock that is
// behind or because the older events of the other release are gone. Then nothing tells
// it from an old build, and the issue is better reopened than kept.
func newSinceResolved(ctx context.Context, tx pgx.Tx, g *issueGroup, releases []string, times releaseTimes) (bool, error) {
	if g.resolvedIn == nil || !g.resolvedNext {
		return false, nil
	}
	releases = slices.DeleteFunc(slices.Clone(releases), func(r string) bool {
		return !apprelease.MaybeNewer(r, *g.resolvedIn)
	})
	if len(releases) == 0 {
		return false, nil
	}
	resolved, known, err := resolvedAt(ctx, tx, g)
	if err != nil || !known {
		return false, err
	}
	return slices.ContainsFunc(releases, func(r string) bool { return apprelease.StartedAt(r, times.received).After(resolved) }), nil
}

// withoutUnclear returns releases without those of which nothing tells whether they are
// the one a resolved issue is fixed in: one of the two names is the old name of the
// other, see apprelease, and the issue has events with the old name. So a build with
// that name had the bug, and it need not be the build with the fix. Equal versions
// are clear in any case.
func withoutUnclear(ctx context.Context, tx pgx.Tx, g *issueGroup, releases []string) ([]string, error) {
	if g.resolvedIn == nil || g.resolvedNext {
		return releases, nil
	}
	var kept []string
	for _, r := range releases {
		if old := apprelease.OldNameOf(r, *g.resolvedIn); old != "" && !apprelease.SameVersion(r, *g.resolvedIn) {
			var unclear bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from app_events where site_id = $1 and issue_id = $2 and release = $3)`, g.siteID, g.id, old).Scan(&unclear); err != nil {
				return nil, fmt.Errorf("read old release name: %w", err)
			}
			if unclear {
				continue
			}
		}
		kept = append(kept, r)
	}
	return kept, nil
}

// regress marks resolved issues that received events from a regressing
// release, or with no recorded release, events from after the resolution. It runs
// after the events are copied, so first-seen times include the batch. The releases in
// old do not count. It returns the others that took a look and do not reopen their issue.
func regress(ctx context.Context, tx pgx.Tx, groups []*issueGroup, batch []Queued, old map[oldBuild]bool) (looked []oldBuild, err error) {
	var resolved []*issueGroup
	for _, g := range groups {
		if g.status == "resolved" {
			resolved = append(resolved, g)
		}
	}
	if len(resolved) == 0 {
		return nil, nil
	}
	times := map[int32]releaseTimes{}
	for id, l := range releasesByTime(resolved, old) {
		t, err := readReleaseTimes(ctx, tx, id, l)
		if err != nil {
			return nil, err
		}
		times[id] = t
	}
	for _, g := range resolved {
		releases := make([]string, 0, len(g.releases))
		for r := range g.releases {
			if g.resolvedIn == nil || !old[oldBuildOf(g, r)] {
				releases = append(releases, r)
			}
		}
		if len(releases) == 0 {
			continue // g.releases is never empty
		}
		sort.Strings(releases)
		releases, err := withoutUnclear(ctx, tx, g, releases)
		if err != nil {
			return nil, err
		}
		if !shouldRegress(releases, g.resolvedIn, g.resolvedNext, times[g.siteID]) {
			if isNew, err := newSinceResolved(ctx, tx, g, releases, times[g.siteID]); err != nil {
				return nil, err
			} else if !isNew {
				for _, r := range releases {
					if g.resolvedIn != nil && needsTimes(g, r) {
						looked = append(looked, oldBuildOf(g, r))
					}
				}
				continue
			}
		}
		if g.resolvedIn == nil {
			if older, err := onlyOlderEvents(ctx, tx, g, batch); err != nil {
				return nil, err
			} else if older {
				continue
			}
		}
		tag, err := tx.Exec(ctx, `update app_issues set status = 'regressed', regressed_at = now() where id = $1 and status = 'resolved'`, g.id)
		if err != nil {
			return nil, fmt.Errorf("mark issue regressed: %w", err)
		}
		if tag.RowsAffected() == 1 {
			if err := appissues.RecordSystem(ctx, tx, g.siteID, g.id, appissues.KindRegressed, map[string]any{"release": g.lastRelease}); err != nil {
				return nil, err
			}
		}
	}
	return looked, nil
}

func mac(secret []byte, value string) []byte {
	if value == "" {
		return nil
	}
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(value))
	return h.Sum(nil)
}

// secretFor returns the app's hash secret, creating it on first use. ok is
// false when the site no longer exists.
func (w *Writer) secretFor(ctx context.Context, siteID int32, hint []byte) ([]byte, bool, error) {
	w.mu.Lock()
	secret, cached := w.secrets[siteID]
	w.mu.Unlock()
	if cached {
		return secret, true, nil
	}
	if len(hint) == 32 {
		w.mu.Lock()
		w.secrets[siteID] = hint
		w.mu.Unlock()
		return hint, true, nil
	}
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return nil, false, fmt.Errorf("generate hash secret: %w", err)
	}
	if _, err := w.pool.Exec(ctx, `insert into app_hash_secrets(site_id, secret) values ($1, $2) on conflict (site_id) do nothing`, siteID, fresh); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == fkViolation {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("create hash secret: %w", err)
	}
	if err := w.pool.QueryRow(ctx, `select secret from app_hash_secrets where site_id = $1`, siteID).Scan(&secret); err != nil {
		return nil, false, fmt.Errorf("read hash secret: %w", err)
	}
	w.mu.Lock()
	w.secrets[siteID] = secret
	w.mu.Unlock()
	return secret, true, nil
}

// ensurePartitions creates the monthly partitions the batch needs; late
// reports can land in a month the regular lookahead never created.
func (w *Writer) ensurePartitions(ctx context.Context, batch []Queued) error {
	months := map[time.Time]struct{}{}
	for _, q := range batch {
		t := q.Event.TS.UTC()
		months[time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)] = struct{}{}
	}
	for month := range months {
		w.mu.Lock()
		_, done := w.partitions[month]
		w.mu.Unlock()
		if done {
			continue
		}
		if err := db.EnsureAppEventPartitions(ctx, w.pool, month, month.AddDate(0, 1, 0)); err != nil {
			return err
		}
		w.mu.Lock()
		w.partitions[month] = struct{}{}
		w.mu.Unlock()
	}
	return nil
}
