package appissues

import (
	"context"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/approllup"
)

// MaxMergeSources caps how many issues one merge takes in.
const MaxMergeSources = 100

// Merge folds the source issues into the target in one transaction: it
// re-points their fingerprint hashes, moves their events, re-sums the daily
// and hourly rollups and recomputes the target's counts from its events. The
// sources stay as hidden rows (merged_into set) so new events with their
// fingerprints land on the target. Targets and sources must belong to the
// site; a source that is itself merged, or a merged target, is rejected.
// Sources that were merge targets keep their own sources, which are re-pointed
// at the new target, so a merge chain is always one level deep.
func (s *Service) Merge(ctx context.Context, siteID int32, targetID int64, sourceIDs []int64, actor Actor) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return s.MergeTx(ctx, tx, siteID, targetID, sourceIDs, actor)
	})
}

// Unmerge splits the events whose fingerprint hash is in hashes (sha256 of the
// fingerprint, as listed by Merged) back out of the target. Each hash must
// belong to a source merged into the target; that source issue is reinstated
// and receives the events. Both issues' counts and rollups are recomputed from
// events. It returns the first reinstated issue's id.
func (s *Service) Unmerge(ctx context.Context, siteID int32, targetID int64, hashes [][]byte, actor Actor) (int64, error) {
	var id int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		id, err = s.UnmergeTx(ctx, tx, siteID, targetID, hashes, actor)
		return err
	})
	return id, err
}

type mergeRow struct {
	id           int64
	mergedTo     *int64
	count        int64
	firstSeen    time.Time
	lastSeen     time.Time
	firstRelease string
	lastRelease  string
}

// lockIssues locks the rows in id order and returns them by id.
func lockIssues(ctx context.Context, tx pgx.Tx, siteID int32, ids []int64) (map[int64]mergeRow, error) {
	rows, err := tx.Query(ctx, `select id, merged_into, event_count, first_seen, last_seen, first_release, last_release
from app_issues where site_id = $1 and id = any($2) order by id for update`, siteID, ids)
	if err != nil {
		return nil, fmt.Errorf("lock issues: %w", err)
	}
	defer rows.Close()
	out := map[int64]mergeRow{}
	for rows.Next() {
		var r mergeRow
		if err := rows.Scan(&r.id, &r.mergedTo, &r.count, &r.firstSeen, &r.lastSeen, &r.firstRelease, &r.lastRelease); err != nil {
			return nil, err
		}
		out[r.id] = r
	}
	return out, rows.Err()
}

// MergeTx is Merge inside the caller's transaction.
func (s *Service) MergeTx(ctx context.Context, tx pgx.Tx, siteID int32, targetID int64, sourceIDs []int64, actor Actor) error {
	srcs := slices.Clone(sourceIDs)
	slices.Sort(srcs)
	srcs = slices.Compact(srcs)
	if len(srcs) == 0 {
		return invalid("no source issues given")
	}
	if len(srcs) > MaxMergeSources {
		return invalid("at most %d issues can be merged at once", MaxMergeSources)
	}
	if slices.Contains(srcs, targetID) {
		return invalid("an issue cannot be merged into itself")
	}
	if err := approllup.LockSite(ctx, tx, siteID); err != nil {
		return err
	}
	all := append([]int64{targetID}, srcs...)
	issues, err := lockIssues(ctx, tx, siteID, all)
	if err != nil {
		return err
	}
	if len(issues) != len(all) {
		return ErrNotFound // unknown, or another site's issue
	}
	target := issues[targetID]
	if target.mergedTo != nil {
		return invalid("the target issue is itself merged into another issue")
	}
	for _, id := range srcs {
		if issues[id].mergedTo != nil {
			return invalid("issue %d is already merged into another issue", id)
		}
	}
	count, err := s.foldRollups(ctx, tx, siteID, targetID, srcs)
	if err != nil {
		return err
	}
	first, last := target, target
	for _, id := range srcs {
		if issues[id].firstSeen.Before(first.firstSeen) {
			first = issues[id]
		}
		if !issues[id].lastSeen.Before(last.lastSeen) {
			last = issues[id]
		}
	}
	// Chains: the sources' own sources now point at the new target.
	if _, err := tx.Exec(ctx, `update app_issues set merged_into = $2 where site_id = $1 and merged_into = any($3)`, siteID, targetID, srcs); err != nil {
		return fmt.Errorf("re-point merged issues: %w", err)
	}
	if _, err := tx.Exec(ctx, `update app_issues set merged_into = $2 where site_id = $1 and id = any($3)`, siteID, targetID, srcs); err != nil {
		return fmt.Errorf("mark merged issues: %w", err)
	}
	if _, err := tx.Exec(ctx, `update app_issue_hashes set issue_id = $2 where site_id = $1 and issue_id = any($3)`, siteID, targetID, srcs); err != nil {
		return fmt.Errorf("re-point issue hashes: %w", err)
	}
	if _, err := tx.Exec(ctx, `update app_events set issue_id = $2 where site_id = $1 and issue_id = any($3)`, siteID, targetID, srcs); err != nil {
		return fmt.Errorf("move events: %w", err)
	}
	if _, err := tx.Exec(ctx, `update app_issues set first_seen = $2, last_seen = $3, event_count = $4, first_release = $5, last_release = $6
where id = $1`, targetID, first.firstSeen, last.lastSeen, count, first.firstRelease, last.lastRelease); err != nil {
		return fmt.Errorf("recount target: %w", err)
	}
	now := s.now()
	if err := record(ctx, tx, siteID, targetID, now, actor.id(), KindMerged, map[string]any{"sources": srcs}); err != nil {
		return err
	}
	for i, id := range srcs {
		if err := record(ctx, tx, siteID, id, now.Add(time.Duration(i+1)*time.Microsecond), actor.id(), KindMerged, map[string]any{"into": targetID}); err != nil {
			return err
		}
	}
	return nil
}

// UnmergeTx is Unmerge inside the caller's transaction.
func (s *Service) UnmergeTx(ctx context.Context, tx pgx.Tx, siteID int32, targetID int64, hashes [][]byte, actor Actor) (int64, error) {
	if len(hashes) == 0 {
		return 0, invalid("no hashes given")
	}
	if len(hashes) > MaxMergeSources {
		return 0, invalid("at most %d hashes can be unmerged at once", MaxMergeSources)
	}
	for _, h := range hashes {
		if len(h) != 32 {
			return 0, invalid("a hash must be 32 bytes (64 hex characters)")
		}
	}
	if err := approllup.LockSite(ctx, tx, siteID); err != nil {
		return 0, err
	}
	target, err := lockIssues(ctx, tx, siteID, []int64{targetID})
	if err != nil {
		return 0, err
	}
	if _, ok := target[targetID]; !ok {
		return 0, ErrNotFound
	}
	if target[targetID].mergedTo != nil {
		return 0, invalid("the issue is itself merged into another issue")
	}
	type source struct {
		id          int64
		fingerprint string
		hash        []byte
	}
	var sources []source
	seen := map[int64]bool{}
	for _, h := range hashes {
		var sc source
		sc.hash = h
		err := tx.QueryRow(ctx, `select id, fingerprint from app_issues
where site_id = $1 and merged_into = $2 and sha256(convert_to(fingerprint, 'UTF8')) = $3 for update`, siteID, targetID, h).Scan(&sc.id, &sc.fingerprint)
		if err != nil {
			if err == pgx.ErrNoRows {
				return 0, invalid("hash %s is not merged into this issue", hex.EncodeToString(h))
			}
			return 0, fmt.Errorf("find merged issue: %w", err)
		}
		if !seen[sc.id] {
			seen[sc.id] = true
			sources = append(sources, sc)
		}
	}
	ids := []int64{targetID}
	var fingerprints []string
	var keys [][]byte
	for _, sc := range sources {
		ids = append(ids, sc.id)
		fingerprints = append(fingerprints, sc.fingerprint)
		keys = append(keys, sc.hash)
	}
	back := ids[1:]
	if _, err := tx.Exec(ctx, `update app_events e set issue_id = s.id
from unnest($3::bigint[], $4::text[]) s(id, fingerprint)
where e.site_id = $1 and e.issue_id = $2 and e.fingerprint = s.fingerprint`, siteID, targetID, back, fingerprints); err != nil {
		return 0, fmt.Errorf("move events back: %w", err)
	}
	if _, err := tx.Exec(ctx, `update app_issue_hashes h set issue_id = s.id
from unnest($3::bigint[], $4::bytea[]) s(id, hash)
where h.site_id = $1 and h.issue_id = $2 and h.hash = s.hash`, siteID, targetID, back, keys); err != nil {
		return 0, fmt.Errorf("re-point issue hashes: %w", err)
	}
	// A report can name an intermediate target in a merge chain. Event
	// bodies expire separately, so use the retained events themselves.
	if _, err := tx.Exec(ctx, `
with reports as materialized (
  select f.id, f.event_id, f.issue_id from app_feedback f
  where f.site_id = $1 and f.event_id is not null and f.issue_id in (
    select id from app_issues where site_id = $1 and merged_into = $2
    union all select $2::bigint
  )
), matches as materialized (
  select event_id, issue_id from app_events
  where exists (select from reports) and site_id = $1 and issue_id = any($3)
    and (event_id in (select event_id from reports)) is true
)
update app_feedback f set issue_id = e.issue_id
from reports r join matches e on e.event_id = r.event_id
where f.id = r.id and r.issue_id <> e.issue_id
  and (r.issue_id = any($4) or e.issue_id = any($4))`, siteID, targetID, ids, back); err != nil {
		return 0, fmt.Errorf("move feedback back: %w", err)
	}
	if err := recountSplit(ctx, tx, siteID, targetID, ids, target[targetID].count); err != nil {
		return 0, err
	}
	if err := s.rebuildRollups(ctx, tx, siteID, ids); err != nil {
		return 0, err
	}
	if err := rebuildTags(ctx, tx, siteID, ids); err != nil {
		return 0, err
	}
	now := s.now()
	if err := record(ctx, tx, siteID, targetID, now, actor.id(), KindUnmerged, map[string]any{"sources": back}); err != nil {
		return 0, err
	}
	for i, sc := range sources {
		if err := record(ctx, tx, siteID, sc.id, now.Add(time.Duration(i+1)*time.Microsecond), actor.id(), KindUnmerged, map[string]any{"from": targetID}); err != nil {
			return 0, err
		}
	}
	return sources[0].id, nil
}

// Count all retained occurrences together so only the target keeps the
// excess. Keep an expired first occurrence unless it belongs to a source
// being split out. Look up releases at the two boundary timestamps by index instead
// of sorting or collecting all the events of a large issue.
func recountSplit(ctx context.Context, tx pgx.Tx, siteID int32, targetID int64, ids []int64, count int64) error {
	_, err := tx.Exec(ctx, `
with retained as materialized (
  select issue_id, sum(occurrences)::bigint as n, min(ts) as first_ts, max(ts) as last_ts
  from app_events where site_id = $1 and issue_id = any($3) and kind <> 'session'
  group by issue_id
), history as (
  select greatest(0, $4::bigint - coalesce(sum(n), 0)) as older, min(first_ts) as oldest
  from retained
), bounds as (
  select i.id, coalesce(r.n, 0) + case when i.id = $2 then h.older else 0 end as n,
    case when h.older > 0 and i.first_seen < h.oldest and (i.id <> $2 or not exists (
      select from app_issues s where s.site_id = $1 and s.id = any($3) and s.id <> $2
        and s.first_seen = i.first_seen and s.first_release = i.first_release
    )) then null else r.first_ts end as first_ts,
    r.last_ts
  from app_issues i cross join history h left join retained r on r.issue_id = i.id
  where i.site_id = $1 and i.id = any($3)
)
update app_issues i set merged_into = null, event_count = b.n,
  first_seen = coalesce(b.first_ts, i.first_seen),
  first_release = coalesce((select release from app_events where site_id = $1 and issue_id = b.id
    and ts = b.first_ts and kind <> 'session' order by received_at, event_id limit 1), i.first_release),
  last_seen = coalesce(b.last_ts, i.last_seen),
  last_release = coalesce((select release from app_events where site_id = $1 and issue_id = b.id
    and ts = b.last_ts and kind <> 'session' order by received_at desc, event_id desc limit 1), i.last_release)
from bounds b where i.id = b.id`, siteID, targetID, ids, count)
	if err != nil {
		return fmt.Errorf("recount split issues: %w", err)
	}
	return nil
}

// MergedSource is one issue merged into a target, identified by the hash of
// its fingerprint, which is what Unmerge takes.
type MergedSource struct {
	IssueID  int64     `json:"issue_id"`
	Hash     string    `json:"hash"`
	Title    string    `json:"title"`
	Kind     string    `json:"kind"`
	Events   int64     `json:"events"`
	LastSeen time.Time `json:"last_seen"`
}

// mergedSQL reads the target's events exactly once: an issue can have hundreds
// of merges and a large share of the project's events. Without "materialized",
// the planner repeats the count for every merged issue when it expects only one,
// as it does right after a large merge.
const mergedSQL = `
with merged as materialized (
  select id, fingerprint, title, kind, last_seen from app_issues
  where site_id = $1 and merged_into = $2 order by last_seen desc, id desc limit 500
), counts as materialized (
  select fingerprint, sum(occurrences) as events from app_events
  where site_id = $1 and issue_id = $2 and kind <> 'session'
  group by fingerprint
)
select m.id, encode(sha256(convert_to(m.fingerprint, 'UTF8')), 'hex'), m.title, m.kind, m.last_seen, coalesce(c.events, 0)::bigint
from merged m left join counts c on c.fingerprint = m.fingerprint
order by m.last_seen desc, m.id desc`

// Merged lists the issues merged into the target, newest first. Events counts
// the target's stored events with that fingerprint.
func (s *Service) Merged(ctx context.Context, siteID int32, targetID int64) ([]MergedSource, error) {
	db, done, err := s.limit.Begin(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	defer done()
	if err := issueExists(ctx, db, siteID, targetID); err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, mergedSQL, siteID, targetID)
	if err != nil {
		return nil, fmt.Errorf("list merged issues: %w", err)
	}
	defer rows.Close()
	out := []MergedSource{}
	for rows.Next() {
		var m MergedSource
		if err := rows.Scan(&m.IssueID, &m.Hash, &m.Title, &m.Kind, &m.LastSeen, &m.Events); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// rebuildTags recomputes the search tag rows of the given issues from their
// retained events, with the same columns as the daily rollup. Issues left
// with no events (merged sources) end up with no tag rows.
func rebuildTags(ctx context.Context, tx pgx.Tx, siteID int32, ids []int64) error {
	if _, err := tx.Exec(ctx, `delete from app_issue_tags where site_id = $1 and issue_id = any($2)`, siteID, ids); err != nil {
		return fmt.Errorf("clear issue tags: %w", err)
	}
	if _, err := tx.Exec(ctx, `
insert into app_issue_tags (site_id, issue_id, key, value, events, last_seen)
select e.site_id, e.issue_id, k.key, left(k.value, 200), sum(e.occurrences), max(e.ts)
from app_events e
cross join lateral (values ('release', e.release), ('environment', e.environment), ('platform', e.platform),
  ('level', e.level), ('process', e.tags->>'process'), ('os', e.os_version), ('device_class', e.device_class),
  ('browser', case when e.platform = 'web' then e.runtime else '' end)) as k(key, value)
where e.site_id = $1 and e.issue_id = any($2) and e.kind <> 'session' and k.value <> ''
group by e.site_id, e.issue_id, k.key, left(k.value, 200)`, siteID, ids); err != nil {
		return fmt.Errorf("rebuild issue tags: %w", err)
	}
	return nil
}
