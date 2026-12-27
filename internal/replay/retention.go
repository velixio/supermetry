package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/config"
	"supermetry/internal/localday"
	"supermetry/internal/sites"
)

const replayRetentionIdleTimeout = 30 * time.Minute

type retentionSite struct {
	id       int32
	orgCap   *int
	location *time.Location
	settings SiteSettings
}

type retainedReplay struct {
	sessionID int64
	startedAt time.Time
	lastSeen  time.Time
	day       time.Time
	bytes     int64
	blobKey   string
	profileID *int64
}

// RunRetention applies the stored per-site replay retention and quota values.
func RunRetention(ctx context.Context, pool *pgxpool.Pool, store BlobStore, now time.Time) error {
	return RunRetentionConfigured(ctx, pool, store, now, config.ReplayEnv{})
}

// RunRetentionConfigured applies per-site values after environment overrides.
func RunRetentionConfigured(ctx context.Context, pool *pgxpool.Pool, store BlobStore, now time.Time, environment config.ReplayEnv) error {
	if pool == nil {
		return fmt.Errorf("run replay retention: database pool is nil")
	}
	if store == nil {
		return fmt.Errorf("run replay retention: blob store is nil")
	}
	siteRows, err := pool.Query(ctx, `
		select s.id, s.timezone, coalesce(s.settings->'replay', '{}'::jsonb), o.replay_retention_cap_days
		from sites s join orgs o on o.id = s.org_id
		where s.deleted_at is null order by s.id`)
	if err != nil {
		return fmt.Errorf("load replay retention sites: %w", err)
	}
	var retentionSites []retentionSite
	var failed []error // the other projects go on
	for siteRows.Next() {
		var siteID int32
		var timezone string
		var raw json.RawMessage
		var orgCap *int
		if err := siteRows.Scan(&siteID, &timezone, &raw, &orgCap); err != nil {
			siteRows.Close()
			return fmt.Errorf("scan replay retention site: %w", err)
		}
		input, err := sites.ParseReplaySiteInput(raw)
		if err != nil {
			failed = append(failed, fmt.Errorf("parse replay settings for site %d: %w", siteID, err))
			continue
		}
		input.OrgRetentionCapDays = orgCap
		location, err := time.LoadLocation(timezone)
		if err != nil {
			failed = append(failed, fmt.Errorf("load timezone for replay site %d: %w", siteID, err))
			continue
		}
		retentionSites = append(retentionSites, retentionSite{
			id: siteID, orgCap: orgCap, location: location, settings: ResolveSite(environment, input),
		})
	}
	if err := siteRows.Err(); err != nil {
		siteRows.Close()
		return fmt.Errorf("iterate replay retention sites: %w", err)
	}
	siteRows.Close()

	merger := newMerger(pool, store, now)
	for _, site := range retentionSites {
		if err := retainSite(ctx, pool, store, site, now, merger); err != nil {
			failed = append(failed, err)
		}
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(failed...)
}

func retainSite(ctx context.Context, pool *pgxpool.Pool, store BlobStore, site retentionSite, now time.Time, merger *merger) error {
	rows, err := loadRetainedReplays(ctx, pool, site.id)
	if err != nil {
		return err
	}
	rows, err = deleteOrphanedProfileReplays(ctx, pool, store, site.id, rows)
	if err != nil {
		return err
	}
	localNow := now.In(site.location)
	oldest := time.Date(localNow.Year(), localNow.Month(), localNow.Day()-site.settings.RetentionDays.V, 0, 0, 0, 0, time.UTC)

	firstKept := 0
	for firstKept < len(rows) && rows[firstKept].day.Before(oldest) {
		day := rows[firstKept].day
		end := dayGroupEnd(rows, firstKept)
		if err := deleteReplayDay(ctx, replayIndex{pool}, store, site.id, day); err != nil {
			return err
		}
		firstKept = end
	}
	expired := firstKept
	rows = rows[firstKept:]
	logRetention(site, expired, len(rows))
	rows, mergeErr := merger.merge(ctx, site.id, rows)

	var total int64
	for _, row := range rows {
		if row.bytes < 0 {
			return fmt.Errorf("a recording for site %d has negative bytes", site.id)
		}
		if row.bytes > int64(^uint64(0)>>1)-total {
			return fmt.Errorf("replay byte total overflows for site %d", site.id)
		}
		total += row.bytes
	}
	rows, err = applyQuota(ctx, replayIndex{pool}, store, site, now, rows, total)
	if err != nil {
		return err
	}
	return errors.Join(mergeErr, garbageCollectCSS(ctx, store, site.id, rows, localday.Start(oldest, site.location)))
}

type replayDeleter interface {
	forgetRecordings(context.Context, BlobStore, func([]string) []string, string, ...any) error
}

func applyQuota(ctx context.Context, pool replayDeleter, store BlobStore, site retentionSite, now time.Time, rows []retainedReplay, total int64) ([]retainedReplay, error) {
	quota := site.settings.QuotaBytes.V
	if total <= quota {
		return rows, nil
	}
	// Older servers could leave several index entries for the same file.
	active := make(map[string]bool)
	idleBefore := now.Add(-replayRetentionIdleTimeout)
	for _, row := range rows {
		if row.lastSeen.After(idleBefore) {
			active[row.blobKey] = true
		}
	}

	kept := rows[:0]
	for total > quota && len(rows) != 0 {
		end := dayGroupEnd(rows, 0)
		day := rows[:end]
		rows = rows[end:]
		if len(rows) != 0 && !slices.ContainsFunc(day, func(row retainedReplay) bool { return active[row.blobKey] }) {
			if err := deleteReplayDay(ctx, pool, store, site.id, day[0].day); err != nil {
				return nil, err
			}
			total -= replayBytes(day)
			continue
		}
		for _, row := range day {
			if total > quota && !active[row.blobKey] {
				if err := deleteReplaySession(ctx, pool, store, site.id, row); err != nil {
					return nil, err
				}
				total -= row.bytes
				continue
			}
			kept = append(kept, row)
		}
	}
	if total > quota {
		slog.WarnContext(ctx, "replay quota temporarily exceeded because only active recordings remain",
			"site_id", site.id, "bytes", total, "quota_bytes", quota)
	}
	return append(kept, rows...), nil
}

// logRetention writes one line per site per run, with counts only. An
// organization cap that lowers retention deletes older recordings at the next
// run, so the line records the effective days and whether the cap is set.
func logRetention(site retentionSite, expired, kept int) {
	level := slog.LevelDebug
	if expired > 0 || site.orgCap != nil {
		level = slog.LevelInfo
	}
	orgCap := 0 // 0 means the organization has no cap
	if site.orgCap != nil {
		orgCap = *site.orgCap
	}
	slog.Log(context.Background(), level, "replay retention",
		"site_id", site.id, "retention_days", site.settings.RetentionDays.V,
		"org_cap_days", orgCap, "expired_sessions_deleted", expired, "sessions_kept", kept)
}

func garbageCollectCSS(ctx context.Context, store BlobStore, siteID int32, rows []retainedReplay, cutoff time.Time) error {
	prefix := "replay/" + strconv.FormatInt(int64(siteID), 10) + "/css/"
	blobs, err := store.List(ctx, prefix)
	if err != nil {
		return fmt.Errorf("list replay CSS for site %d: %w", siteID, err)
	}
	if len(blobs) == 0 {
		return nil
	}
	referenced := make(map[string]struct{})
	incomplete := 0
	for _, row := range rows {
		skipped, err := collectReplayCSSReferences(ctx, store, row.blobKey, referenced)
		if skipped.Any() {
			incomplete++
		}
		if errors.Is(err, fs.ErrNotExist) {
			// The recording file is already gone, so it references no CSS. One
			// missing blob must not stop retention for the whole site.
			continue
		}
		if err != nil {
			return fmt.Errorf("collect CSS references of a recording for site %d: %w", siteID, kindError{err})
		}
	}
	if incomplete > 0 {
		// Every hour the same ones, so not in a normal log. The playback warns.
		slog.DebugContext(ctx, "looked for the style sheets of recordings that cannot be read completely", "site_id", siteID, "recordings", incomplete)
	}
	for _, blob := range blobs {
		hash := strings.TrimSuffix(strings.TrimPrefix(blob.Key, prefix), ".gz")
		if !validCSSHash(hash) || !blob.Modified.Before(cutoff) {
			continue
		}
		if _, ok := referenced[hash]; ok {
			continue
		}
		if _, err := store.Delete(ctx, blob.Key); err != nil {
			return fmt.Errorf("delete unreferenced replay CSS %q: %w", blob.Key, err)
		}
	}
	return nil
}

func collectReplayCSSReferences(ctx context.Context, store BlobStore, key string, references map[string]struct{}) (Skipped, error) {
	reader, err := store.Open(ctx, key)
	if err != nil {
		return Skipped{}, err
	}
	defer reader.Close()
	// Read the recording the way playback does: only the whole events of a part that is not
	// complete (zero padding or a cut-off part after an unclean stop), and up to the same
	// limits. CSS that only the rest refers to is not playable either, so it is safe to treat
	// it as unreferenced.
	parts := NewConcatReader(reader)
	err = collectCSSReferences(parts, references)
	return parts.Skipped(), err
}

// cssReference finds what the recorder writes for a style sheet. Looking for it in the text
// takes a fraction of the time that decoding all events takes. A match in the text of a page
// only keeps a file longer.
var cssReference = regexp.MustCompile(`"_cssRef"\s*:\s*"([0-9a-f]{64})"`)

func collectCSSReferences(r io.Reader, references map[string]struct{}) error {
	const overlap = 256 // a reference can be cut in two
	buf := make([]byte, 0, 256<<10)
	for {
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err != nil || len(buf) == cap(buf) {
			for _, match := range cssReference.FindAllSubmatch(buf, -1) {
				references[string(match[1])] = struct{}{}
			}
			buf = buf[:copy(buf, buf[max(0, len(buf)-overlap):])]
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func loadRetainedReplays(ctx context.Context, pool *pgxpool.Pool, siteID int32) ([]retainedReplay, error) {
	rows, err := pool.Query(ctx, `
		select session_id, started_at, last_seen_at, day, bytes, blob_key, profile_id
		from replay_sessions where site_id=$1
		order by day, started_at, session_id`, siteID)
	if err != nil {
		return nil, fmt.Errorf("load replay sessions for site %d: %w", siteID, err)
	}
	defer rows.Close()
	var result []retainedReplay
	for rows.Next() {
		var row retainedReplay
		if err := rows.Scan(&row.sessionID, &row.startedAt, &row.lastSeen, &row.day, &row.bytes, &row.blobKey, &row.profileID); err != nil {
			return nil, fmt.Errorf("scan replay session for site %d: %w", siteID, err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate replay sessions for site %d: %w", siteID, err)
	}
	return result, nil
}

func deleteOrphanedProfileReplays(ctx context.Context, pool *pgxpool.Pool, store BlobStore, siteID int32, rows []retainedReplay) ([]retainedReplay, error) {
	profileIDs := make([]int64, 0)
	seen := make(map[int64]struct{})
	for _, row := range rows {
		if row.profileID == nil {
			continue
		}
		if _, exists := seen[*row.profileID]; !exists {
			seen[*row.profileID] = struct{}{}
			profileIDs = append(profileIDs, *row.profileID)
		}
	}
	if len(profileIDs) == 0 {
		return rows, nil
	}
	existingRows, err := pool.Query(ctx, `select id from profiles where site_id=$1 and id=any($2::bigint[])`, siteID, profileIDs)
	if err != nil {
		return nil, fmt.Errorf("load replay profiles for site %d: %w", siteID, err)
	}
	existing := make(map[int64]struct{}, len(profileIDs))
	for existingRows.Next() {
		var profileID int64
		if err := existingRows.Scan(&profileID); err != nil {
			existingRows.Close()
			return nil, fmt.Errorf("scan replay profile for site %d: %w", siteID, err)
		}
		existing[profileID] = struct{}{}
	}
	if err := existingRows.Err(); err != nil {
		existingRows.Close()
		return nil, fmt.Errorf("iterate replay profiles for site %d: %w", siteID, err)
	}
	existingRows.Close()

	kept := rows[:0]
	for _, row := range rows {
		if row.profileID != nil {
			if _, exists := existing[*row.profileID]; !exists {
				if err := deleteReplaySession(ctx, replayIndex{pool}, store, siteID, row); err != nil {
					return nil, err
				}
				continue
			}
		}
		kept = append(kept, row)
	}
	return kept, nil
}

func deleteReplayDay(ctx context.Context, pool replayDeleter, store BlobStore, siteID int32, day time.Time) error {
	prefix := "replay/" + strconv.FormatInt(int64(siteID), 10) + "/" + day.Format(time.DateOnly) + "/"
	if _, err := store.DeletePrefix(ctx, prefix); err != nil {
		return fmt.Errorf("delete replay day %s for site %d: %w", day.Format(time.DateOnly), siteID, err)
	}
	if err := pool.forgetRecordings(ctx, store, func(files []string) []string {
		if len(files) > 0 && time.Since(day) > recordingsEnded {
			return []string{prefix}
		}
		return files
	}, `delete from replay_sessions where site_id=$1 and day=$2 returning blob_key`, siteID, day); err != nil {
		return fmt.Errorf("delete replay index day %s for site %d: %w", day.Format(time.DateOnly), siteID, err)
	}
	return nil
}

// recordingsEnded is after how long no recording begins on a day any more. Before that, a note
// about the folder of the day would be about new recordings too.
const recordingsEnded = 72 * time.Hour

type replayIndex struct{ *pgxpool.Pool }

// forgetRecordings deletes entries whose files the storage in use has deleted. The storages of the
// list can have the files too, and nothing else tells their names: they are noted together with it,
// see RecordDeletions. A MovingStore has asked the old storage itself.
func (pool replayIndex) forgetRecordings(ctx context.Context, store BlobStore, names func(files []string) []string, sql string, args ...any) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		files, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		return RecordDeletions(ctx, tx, Opened(store), names(files)...)
	})
}

func deleteReplaySession(ctx context.Context, pool replayDeleter, store BlobStore, siteID int32, row retainedReplay) error {
	if _, err := store.Delete(ctx, row.blobKey); err != nil {
		return fmt.Errorf("delete a recording for site %d: %w", siteID, kindError{err})
	}
	if err := pool.forgetRecordings(ctx, store, func(files []string) []string { return files },
		`delete from replay_sessions where site_id=$1 and session_id=$2 and started_at=$3 returning blob_key`, siteID, row.sessionID, row.startedAt); err != nil {
		return fmt.Errorf("delete the index entry of a recording for site %d: %w", siteID, err)
	}
	return nil
}

// EraseSite removes all replay blobs and index rows belonging to a site.
func EraseSite(ctx context.Context, pool *pgxpool.Pool, store BlobStore, siteID int32) error {
	if pool == nil || store == nil {
		return fmt.Errorf("erase replay site %d: database pool and blob store are required", siteID)
	}
	prefix := "replay/" + strconv.FormatInt(int64(siteID), 10) + "/"
	files := NewDeletions(store)
	_, oldErr, err := files.DeletePrefix(ctx, prefix)
	if err != nil || files.oldErr != nil { // the move still needs the index
		return fmt.Errorf("erase replay blobs for site %d: %w", siteID, errors.Join(oldErr, err))
	}
	// A storage that is left can be away for long, and the folder has all that is to be deleted there.
	if _, err := pool.Exec(ctx, `delete from replay_sessions where site_id=$1`, siteID); err != nil {
		return fmt.Errorf("erase replay index for site %d: %w", siteID, errors.Join(oldErr, err))
	}
	if oldErr != nil {
		return fmt.Errorf("erase replay blobs for site %d: %w", siteID, oldErr)
	}
	return nil
}

// EraseSessions removes selected replay blobs and index rows for a site.
func EraseSessions(ctx context.Context, pool *pgxpool.Pool, store BlobStore, siteID int32, sessionIDs []int64) error {
	if len(sessionIDs) == 0 {
		return nil
	}
	if pool == nil || store == nil {
		return fmt.Errorf("erase replay sessions for site %d: database pool and blob store are required", siteID)
	}
	return eraseSessions(ctx, pool, store, siteID, sessionIDs)
}

type replayEraserDB interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func eraseSessions(ctx context.Context, database replayEraserDB, store BlobStore, siteID int32, sessionIDs []int64) error {
	ids := append([]int64(nil), sessionIDs...)
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	rows, err := database.Query(ctx, `
		select session_id, started_at, last_seen_at, day, bytes, blob_key, profile_id
		from replay_sessions where site_id=$1 and session_id=any($2::bigint[])
		order by started_at, session_id`, siteID, ids)
	if err != nil {
		return fmt.Errorf("load replay sessions for erasure at site %d: %w", siteID, err)
	}
	var selected []retainedReplay
	for rows.Next() {
		var row retainedReplay
		if err := rows.Scan(&row.sessionID, &row.startedAt, &row.lastSeen, &row.day, &row.bytes, &row.blobKey, &row.profileID); err != nil {
			rows.Close()
			return fmt.Errorf("scan replay session for erasure at site %d: %w", siteID, err)
		}
		selected = append(selected, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate replay sessions for erasure at site %d: %w", siteID, err)
	}
	rows.Close()
	for _, row := range selected {
		if _, err := store.Delete(ctx, row.blobKey); err != nil {
			return fmt.Errorf("delete a recording for site %d: %w", siteID, kindError{err})
		}
		if _, err := database.Exec(ctx, `delete from replay_sessions where site_id=$1 and session_id=$2 and started_at=$3`, siteID, row.sessionID, row.startedAt); err != nil {
			return fmt.Errorf("delete the index entry of a recording for site %d: %w", siteID, err)
		}
	}
	return nil
}

// EraseSessionsTx removes selected replay blobs and index rows as part of a
// caller-owned database transaction. Blob deletion happens before each index
// row is removed so a storage failure leaves the row available for a retry
// when the transaction is rolled back.
func EraseSessionsTx(ctx context.Context, tx pgx.Tx, store BlobStore, siteID int32, sessionIDs []int64) error {
	if len(sessionIDs) == 0 {
		return nil
	}
	if tx == nil || store == nil {
		return fmt.Errorf("erase replay sessions for site %d: database transaction and blob store are required", siteID)
	}
	return eraseSessions(ctx, tx, store, siteID, sessionIDs)
}

func dayGroupEnd(rows []retainedReplay, start int) int {
	day := rows[start].day.Format(time.DateOnly)
	end := start + 1
	for end < len(rows) && rows[end].day.Format(time.DateOnly) == day {
		end++
	}
	return end
}

func replayBytes(rows []retainedReplay) int64 {
	var total int64
	for _, row := range rows {
		total += row.bytes
	}
	return total
}
