package store

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/platform/lifecycle"
)

const demoPublicIDAttempts = 8

var (
	ErrDemoExists        = errors.New("demo site already exists")
	ErrNotRestorable     = errors.New("site is not restorable")
	ErrNotFound          = errors.New("not found")
	demoPublicIDEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)
)

func SiteReplaySettings(ctx context.Context, data *Store, orgID int64, id int32) ([]byte, error) {
	var raw []byte
	err := data.Pool.QueryRow(ctx, `
		select coalesce(settings->'replay', '{}'::jsonb)
		from sites where id=$1 and org_id=$2 and deleted_at is null`, id, orgID).Scan(&raw)
	if err != nil {
		return nil, fmt.Errorf("load site replay settings: %w", err)
	}
	return raw, nil
}

// OrgReplayRetentionCap returns the organization's replay retention cap in
// days, or nil when it has none.
func OrgReplayRetentionCap(ctx context.Context, data *Store, orgID int64) (*int, error) {
	var capDays *int
	if err := data.Pool.QueryRow(ctx, `select replay_retention_cap_days from orgs where id=$1`, orgID).Scan(&capDays); err != nil {
		return nil, fmt.Errorf("load org replay retention cap: %w", err)
	}
	return capDays, nil
}

// SetSiteReplaySettings replaces the settings and returns those stored before and after. The limits
// that the new settings leave out keep their values: the dashboard leaves out what a rule of the
// instance or the organization decides, and the value of the project has to outlive that rule.
func SetSiteReplaySettings(ctx context.Context, tx pgx.Tx, orgID int64, id int32, settings []byte) (before, after []byte, err error) {
	err = tx.QueryRow(ctx, `
		select coalesce(settings->'replay', '{}'::jsonb)
		from sites where id=$1 and org_id=$2 and deleted_at is null for no key update`, id, orgID).Scan(&before)
	if err != nil {
		return nil, nil, fmt.Errorf("load site replay settings: %w", err)
	}
	err = tx.QueryRow(ctx, `
		update sites
		set settings=jsonb_set(settings, '{replay}', (
			select coalesce(jsonb_object_agg(key, value), '{}'::jsonb)
			from jsonb_each(coalesce(nullif(settings->'replay', 'null'::jsonb), '{}'::jsonb))
			where key in ('mask', 'sample_rate', 'retention_days', 'quota_bytes')) || $2::jsonb)
		where id=$1
		returning settings->'replay'`, id, settings).Scan(&after)
	if err != nil {
		return nil, nil, fmt.Errorf("update site replay settings: %w", err)
	}
	return before, after, nil
}

func InstanceReplayStorage(ctx context.Context, data *Store) ([]byte, error) {
	var raw []byte
	err := data.Pool.QueryRow(ctx, `select coalesce(settings->'replay_storage', '{}'::jsonb) from instance_settings where id=true`).Scan(&raw)
	if err != nil {
		return nil, fmt.Errorf("load instance replay storage: %w", err)
	}
	return raw, nil
}

// ReplayStorageState is what the instance settings have about the storage for recordings. What
// is not there is nil.
type ReplayStorageState struct {
	Storage, Move []byte
	Left          []byte // the storages with files left in them
	Used          []byte // the storage of the last start; not for StopOldReplayStorage
}

// ReplayStorageSave is what is stored with the new settings of the storage.
type ReplayStorageSave struct {
	Move []byte // the request to move the files, or nil for none
	Left []byte // the list of the storages with files left in them, or nil for none
	// Notes is the key that the notes about the storage in use get, or "", see
	// moveStorageNotes.
	Notes string
	// Changed is what the audit entry says of the save, or nil if nothing changed.
	Changed map[string]any
	// Ended is the same for an old storage whose use the save ends, or nil.
	Ended map[string]any
	// NewLeft is the same for each storage that is new on the list.
	NewLeft []map[string]any
}

// SetInstanceReplayStorage saves the settings together with the request to move the files.
// decide gets what is stored now.
func SetInstanceReplayStorage(ctx context.Context, data *Store, actorUserID int64, settings []byte, failure string, decide func(ReplayStorageState) (ReplayStorageSave, error)) error {
	return pgx.BeginFunc(ctx, data.Pool, func(tx pgx.Tx) error {
		stored, err := replayStorageAtStart(ctx, tx, " for update")
		if err != nil {
			return err
		}
		save, err := decide(stored)
		if err != nil {
			return err
		}
		if err := moveStorageNotes(ctx, tx, save.Notes); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			update instance_settings
			set settings=jsonb_set(settings, '{replay_storage}', $1::jsonb) - 'replay_migration' - 'replay_left_storages'
				|| case when $2::jsonb is null then '{}' else jsonb_build_object('replay_migration', $2::jsonb) end
				|| case when $3::jsonb is null then '{}' else jsonb_build_object('replay_left_storages', $3::jsonb) end,
				updated_at=now()
			where id`, settings, save.Move, save.Left)
		if err != nil {
			return fmt.Errorf("update instance replay storage: %w", err)
		}
		if err := dropStorageKinds(ctx, tx); err != nil {
			return err
		}
		if save.Changed != nil {
			if err := WriteInstanceAudit(ctx, tx, InstanceAuditEntry{
				ActorUserID: actorUserID, Action: "instance.replay_storage.updated", TargetType: "instance", TargetID: 1, Metadata: save.Changed,
			}); err != nil {
				return err
			}
		}
		if err := auditLeftReplayStorages(ctx, tx, actorUserID, "instance.replay_storage.left", save.NewLeft); err != nil {
			return err
		}
		if save.Ended == nil {
			return nil
		}
		save.Ended["listed"] = true // see NoteEarlierReplayStorages
		return oldReplayStorageEnded(ctx, tx, actorUserID, "instance.replay_storage.old_stopped", failure, save.Ended)
	})
}

// InstanceReplayMove returns the stored request to move the files, or nil.
func InstanceReplayMove(ctx context.Context, data *Store) ([]byte, error) {
	var raw []byte
	if err := data.Pool.QueryRow(ctx, `select settings->'replay_migration' from instance_settings where id`).Scan(&raw); err != nil {
		return nil, fmt.Errorf("load replay migration request: %w", err)
	}
	return raw, nil
}

// StopOldReplayStorage removes the request to move the files: the server no longer reads the
// old storage. stop gets what is stored and returns the list on which that storage is from
// now on, because deletions still have to reach it, and what the audit entry says.
func StopOldReplayStorage(ctx context.Context, data *Store, actorUserID int64, failure string, stop func(ReplayStorageState) (left []byte, metadata map[string]any, err error)) error {
	return pgx.BeginFunc(ctx, data.Pool, func(tx pgx.Tx) error {
		var stored ReplayStorageState
		if err := tx.QueryRow(ctx, `select settings->'replay_migration', settings->'replay_left_storages' from instance_settings where id for update`).Scan(&stored.Move, &stored.Left); err != nil {
			return fmt.Errorf("load replay migration request: %w", err)
		}
		left, metadata, err := stop(stored)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update instance_settings
			set settings=settings - 'replay_migration' - 'replay_left_storages'
				|| case when $1::jsonb is null then '{}' else jsonb_build_object('replay_left_storages', $1::jsonb) end,
				updated_at=now()
			where id`, left); err != nil {
			return fmt.Errorf("remove replay migration request: %w", err)
		}
		if err := dropStorageKinds(ctx, tx); err != nil {
			return err
		}
		metadata["listed"] = true // see NoteEarlierReplayStorages
		return oldReplayStorageEnded(ctx, tx, actorUserID, "instance.replay_storage.old_stopped", failure, metadata)
	})
}

// LeftReplayStorageChange is a change that an administrator makes to a storage with files left
// in it.
type LeftReplayStorageChange struct {
	Left     []byte // the new list
	Action   string // of the audit entry
	Metadata map[string]any
	// Gone is the storage that no longer exists: what is noted about it goes.
	Gone *GoneReplayStorage
	// Unasked: no person has said so. Then nothing that waits may be given up.
	Unasked bool
	// Emptied has the kinds of files of which a person says that they are gone for good.
	Emptied *EmptiedReplayStorage
	// Resume starts the erasures again that failed because of a storage used before.
	Resume bool
}

type EmptiedReplayStorage struct {
	Key   string
	Kinds []string
}

type GoneReplayStorage struct {
	ID, Key string
	// Pending is how many noted deletions the administrator has agreed to give up.
	Pending int64
}

// ErrStorageAwaited says that a move, or the deletion of a person or a project, is not done yet.
var ErrStorageAwaited = errors.New("a move or a deletion can still need this storage")

// ErrPendingDeletions says that more or fewer deletions are noted than the administrator has seen.
var ErrPendingDeletions = errors.New("the number of deletions that wait for this storage has changed: load the page again")

// ChangeLeftReplayStorages changes the list of the storages with files left in them. change gets
// the stored one.
func ChangeLeftReplayStorages(ctx context.Context, data *Store, actorUserID int64, failure string, change func(left []byte) (LeftReplayStorageChange, error)) error {
	return pgx.BeginFunc(ctx, data.Pool, func(tx pgx.Tx) error {
		var stored []byte
		if err := tx.QueryRow(ctx, `select settings->'replay_left_storages' from instance_settings where id for update`).Scan(&stored); err != nil {
			return fmt.Errorf("load the storages with files left in them: %w", err)
		}
		next, err := change(stored)
		if err != nil {
			return err
		}
		if next.Unasked {
			var awaited bool
			if err := tx.QueryRow(ctx, `
				select (select settings ? 'replay_migration' from instance_settings where id)
				    or exists (select 1 from profile_erasure_requests where status <> 'done')
				    or exists (select 1 from sites where erased_at is null and (erasure_started_at is not null or settings ? 'rows_erased'))`).Scan(&awaited); err != nil {
				return fmt.Errorf("look for deletions that wait: %w", err)
			}
			if awaited {
				return ErrStorageAwaited
			}
		}
		if next.Emptied != nil {
			if _, err := tx.Exec(ctx, `delete from old_storage_kinds where storage=$1 and kind=any($2)`, next.Emptied.Key, next.Emptied.Kinds); err != nil {
				return fmt.Errorf("forget files in a storage: %w", err)
			}
		}
		if next.Gone != nil {
			notes, err := tx.Exec(ctx, `delete from old_storage_deletions where storage=$1`, next.Gone.Key)
			if err != nil {
				return fmt.Errorf("remove the notes about a storage: %w", err)
			}
			if notes.RowsAffected() != next.Gone.Pending {
				return ErrPendingDeletions
			}
			if _, err := tx.Exec(ctx, `delete from old_storage_looks where storage=$1`, next.Gone.ID); err != nil {
				return fmt.Errorf("remove the state of a storage: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `
			update instance_settings
			set settings=settings - 'replay_left_storages'
				|| case when $1::jsonb is null then '{}' else jsonb_build_object('replay_left_storages', $1::jsonb) end,
				updated_at=now()
			where id`, next.Left); err != nil {
			return fmt.Errorf("store the storages with files left in them: %w", err)
		}
		if err := dropStorageKinds(ctx, tx); err != nil {
			return err
		}
		if _, err := forgetEarlierStorage(ctx, tx, next.Metadata["place"]); err != nil {
			return err
		}
		if next.Resume {
			return oldReplayStorageEnded(ctx, tx, actorUserID, next.Action, failure, next.Metadata)
		}
		return auditLeftReplayStorages(ctx, tx, actorUserID, next.Action, []map[string]any{next.Metadata})
	})
}

// EarlierReplayStorage is a storage that a version without the list of the storages with files
// left in them has left. The server knows no more of it, and deletes nothing there.
type EarlierReplayStorage struct {
	Backend string    `json:"backend"`
	Place   string    `json:"place"`
	LeftAt  time.Time `json:"left_at"`
}

// EarlierReplayStorages returns those that nobody has added to the list or dismissed.
func EarlierReplayStorages(ctx context.Context, data *Store) ([]EarlierReplayStorage, error) {
	var raw []byte
	if err := data.Pool.QueryRow(ctx, `select coalesce(settings->'replay_earlier_storages', '[]') from instance_settings where id`).Scan(&raw); err != nil {
		return nil, fmt.Errorf("load the storages of earlier versions: %w", err)
	}
	earlier := []EarlierReplayStorage{}
	if err := json.Unmarshal(raw, &earlier); err != nil {
		return nil, fmt.Errorf("decode the storages of earlier versions: %w", err)
	}
	return earlier, nil
}

// NoteEarlierReplayStorages looks in the audit log for storages that a version up to 0.2.1 has
// left, also after a return to one: it has written no list. known tells which of them the server
// uses or has on the list. Each entry of the log is looked at once. It returns the new ones.
func NoteEarlierReplayStorages(ctx context.Context, data *Store, known func(state ReplayStorageState, place string) bool) (noted []EarlierReplayStorage, err error) {
	err = pgx.BeginFunc(ctx, data.Pool, func(tx pgx.Tx) error {
		state, err := replayStorageAtStart(ctx, tx, " for update")
		if err != nil {
			return err
		}
		var seen, last int64
		var raw []byte
		if err := tx.QueryRow(ctx, `
			select coalesce((settings->>'replay_earlier_seen')::bigint, 0), coalesce(settings->'replay_earlier_storages', '[]'),
			       (select coalesce(max(id), 0) from audit_log where org_id is null)
			from instance_settings where id`).Scan(&seen, &raw, &last); err != nil {
			return fmt.Errorf("load the storages of earlier versions: %w", err)
		}
		if last <= seen {
			return nil
		}
		var earlier []EarlierReplayStorage
		if err := json.Unmarshal(raw, &earlier); err != nil {
			return fmt.Errorf("decode the storages of earlier versions: %w", err)
		}
		rows, err := tx.Query(ctx, `
			select metadata->>'backend', metadata->>'place', max(created_at) from audit_log
			where org_id is null and id > $1 and action='instance.replay_storage.old_stopped' and not metadata ? 'listed'
			  and metadata->>'backend' in ('disk', 's3') and metadata->>'place' <> ''
			group by 1, 2 order by 3`, seen)
		if err != nil {
			return fmt.Errorf("look for storages of earlier versions: %w", err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[EarlierReplayStorage])
		if err != nil {
			return fmt.Errorf("look for storages of earlier versions: %w", err)
		}
		for _, storage := range found {
			if known(state, storage.Place) || slices.ContainsFunc(earlier, func(other EarlierReplayStorage) bool { return other.Place == storage.Place }) {
				continue
			}
			noted = append(noted, storage)
		}
		if _, err := tx.Exec(ctx, `
			update instance_settings set settings=settings || jsonb_build_object('replay_earlier_seen', $1::bigint, 'replay_earlier_storages', $2::jsonb), updated_at=now()
			where id`, last, append(earlier, noted...)); err != nil {
			return fmt.Errorf("store the storages of earlier versions: %w", err)
		}
		return nil
	})
	return noted, err
}

// DismissEarlierReplayStorage is for an administrator who says that no files are there.
func DismissEarlierReplayStorage(ctx context.Context, data *Store, actorUserID int64, place string) error {
	return pgx.BeginFunc(ctx, data.Pool, func(tx pgx.Tx) error {
		known, err := forgetEarlierStorage(ctx, tx, place)
		if err != nil || !known {
			return err
		}
		return auditLeftReplayStorages(ctx, tx, actorUserID, "instance.replay_storage.earlier_dismissed", []map[string]any{{"place": place}})
	})
}

func forgetEarlierStorage(ctx context.Context, tx pgx.Tx, place any) (known bool, err error) {
	changed, err := tx.Exec(ctx, `
		update instance_settings
		set settings=jsonb_set(settings, '{replay_earlier_storages}', (
				select coalesce(jsonb_agg(e), '[]') from jsonb_array_elements(settings->'replay_earlier_storages') e where e->>'place' <> $1)),
			updated_at=now()
		where id and settings->'replay_earlier_storages' @> jsonb_build_array(jsonb_build_object('place', $1::text))`, place)
	if err != nil {
		return false, fmt.Errorf("forget a storage of an earlier version: %w", err)
	}
	return changed.RowsAffected() > 0, nil
}

// ReplayStorageStart is what a start of the server stores about the storage for recordings.
type ReplayStorageStart struct {
	Left, Used []byte
	Notes      string // as in ReplayStorageSave
	EndsMove   bool   // the request to move files goes
	// Again and New are what the audit entries say of each storage that is taken off the list,
	// and of each new one.
	Again, New []map[string]any
}

// ReplayStorageAtStart returns what is stored before StartReplayStorage.
func ReplayStorageAtStart(ctx context.Context, data *Store) (ReplayStorageState, error) {
	return replayStorageAtStart(ctx, data.Pool, "")
}

func replayStorageAtStart(ctx context.Context, from interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, lock string) (state ReplayStorageState, err error) {
	if err := from.QueryRow(ctx, `
		select settings->'replay_storage', settings->'replay_migration', settings->'replay_left_storages', settings->'replay_storage_used'
		from instance_settings where id`+lock).Scan(&state.Storage, &state.Move, &state.Left, &state.Used); err != nil {
		return state, fmt.Errorf("load the storages for recordings: %w", err)
	}
	return state, nil
}

// StartReplayStorage stores which storage the server uses now, and what that changes on the
// list of the storages with files left in them. change gets what is stored, and returns nil if
// nothing changes.
func StartReplayStorage(ctx context.Context, data *Store, change func(ReplayStorageState) (*ReplayStorageStart, error)) error {
	return pgx.BeginFunc(ctx, data.Pool, func(tx pgx.Tx) error {
		state, err := replayStorageAtStart(ctx, tx, " for update")
		if err != nil {
			return err
		}
		start, err := change(state)
		if err != nil || start == nil {
			return err
		}
		if err := moveStorageNotes(ctx, tx, start.Notes); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update instance_settings
			set settings=settings - 'replay_left_storages' - case when $3 then 'replay_migration' else '' end
				|| case when $1::jsonb is null then '{}' else jsonb_build_object('replay_left_storages', $1::jsonb) end
				|| jsonb_build_object('replay_storage_used', $2::jsonb),
				updated_at=now()
			where id`, start.Left, start.Used, start.EndsMove); err != nil {
			return fmt.Errorf("store the storages with files left in them: %w", err)
		}
		if err := dropStorageKinds(ctx, tx); err != nil {
			return err
		}
		if err := auditLeftReplayStorages(ctx, tx, 0, "instance.replay_storage.used_again", start.Again); err != nil {
			return err
		}
		return auditLeftReplayStorages(ctx, tx, 0, "instance.replay_storage.left", start.New)
	})
}

// dropStorageKinds forgets the kinds of files of the storages that are neither on the list nor the
// old one of a request to move files. One that is used again deletes files without a note of them.
func dropStorageKinds(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `
		delete from old_storage_kinds k using instance_settings i
		where i.id and k.storage is distinct from i.settings->'replay_migration'->>'id'
		  and not coalesce(jsonb_path_exists(i.settings->'replay_left_storages', '$[*] ? (@.marker == $marker)', jsonb_build_object('marker', k.storage)), false)`); err != nil {
		return fmt.Errorf("forget the files in a storage used before: %w", err)
	}
	return nil
}

// moveStorageNotes gives the notes about the storage in use the key that it gets now, see
// internal/replay/roles.go. They are those whose key neither the list nor the request to move
// files has, so it is to be called before these change.
func moveStorageNotes(ctx context.Context, tx pgx.Tx, key string) error {
	if key == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		with moved as (
			delete from old_storage_deletions d using instance_settings i
			where i.id and d.storage <> $1 and d.storage is distinct from i.settings->'replay_migration'->>'id'
			  and not coalesce(jsonb_path_exists(i.settings->'replay_left_storages', '$[*] ? (@.marker == $marker)', jsonb_build_object('marker', d.storage)), false)
			returning d.name)
		insert into old_storage_deletions(storage, name) select distinct $1::text, name from moved
		on conflict do nothing`, key); err != nil {
		return fmt.Errorf("move the notes about the storage in use: %w", err)
	}
	return nil
}

func auditLeftReplayStorages(ctx context.Context, tx pgx.Tx, actorUserID int64, action string, entries []map[string]any) error {
	for _, entry := range entries {
		if err := WriteInstanceAudit(ctx, tx, InstanceAuditEntry{
			ActorUserID: actorUserID, Action: action, TargetType: "instance", TargetID: 1, Metadata: entry,
		}); err != nil {
			return err
		}
	}
	return nil
}

// oldReplayStorageEnded writes the audit entry, with the IDs of the open profile erasures:
// they can still have files in the old storage. Those that failed because of that storage, or
// wait for it, start again now. It also counts the deleted projects that
// only wait for the erasure of their recordings.
func oldReplayStorageEnded(ctx context.Context, tx pgx.Tx, actorUserID int64, action, failure string, metadata map[string]any) error {
	open, projects := []int64{}, 0
	if err := tx.QueryRow(ctx, `
		select (select coalesce(array_agg(id order by id), '{}') from profile_erasure_requests where status <> 'done'),
		       (select count(*) from sites where deleted_at is not null and erased_at is null and settings ? 'rows_erased')`).Scan(&open, &projects); err != nil {
		return fmt.Errorf("list open erasures: %w", err)
	}
	started, err := tx.Exec(ctx, `
		update profile_erasure_requests
		set status='pending', attempts=0, last_error=null, settle_after=null, updated_at=now()
		where status in ('failed','pending') and strpos(last_error, $1) > 0`, failure)
	if err != nil {
		return fmt.Errorf("start profile erasures again: %w", err)
	}
	metadata["open_erasures"], metadata["open_erasure_ids"] = len(open), open
	metadata["projects_waiting_for_recordings"] = projects
	metadata["erasures_started_again"] = started.RowsAffected()
	return WriteInstanceAudit(ctx, tx, InstanceAuditEntry{
		ActorUserID: actorUserID, Action: action, TargetType: "instance", TargetID: 1, Metadata: metadata,
	})
}

type Site struct {
	ID                    int32
	OrgID                 int64
	PublicID              string
	Kind                  string
	Slug                  string
	Name                  string
	AllowedHosts          []string
	Timezone              string
	RetentionClass        int16
	ExcludeIPs            []string
	ExcludePaths          []string
	ExcludeCountries      []string
	Tracker               []byte
	ProfilesEnabled       bool
	HeatmapsEnabled       bool
	RespectPrivacySignals bool
	StrictOrigin          bool
	BlockedReferrers      []string
	IconURL               string
	IconCheckedAt         string
	RevenueCurrency       string
	RevenueCurrencyState  string
	CreatedAt             time.Time
	DeletedAt             *time.Time
	IsDemo                bool
	DemoSeededAt          *time.Time
	DemoStartedAt         *time.Time
	DetailRetention       string     // KeepDetails or KeepTotals
	DetailRemovalSince    *time.Time // when KeepTotals was chosen or its period made shorter; nil if from the start
}

// What a project keeps of the days that are older than its retention period.
const (
	KeepDetails = "keep"
	KeepTotals  = "totals"
)

type DemoState struct {
	SiteID      int32
	SeededAt    *time.Time
	LiveThrough *time.Time
}

type DeletedSite struct {
	ID        int32
	PublicID  string
	Name      string
	DeletedAt time.Time
	PurgeAt   time.Time
	WithOrg   bool
}

func CreateSite(ctx context.Context, tx pgx.Tx, site Site) (Site, error) {
	if site.Kind == "" {
		site.Kind = "web"
	}
	if site.RevenueCurrencyState == "" {
		site.RevenueCurrencyState = "configured"
	}
	if site.DetailRetention == "" {
		site.DetailRetention = KeepDetails
	}
	err := tx.QueryRow(ctx, `
		insert into sites (org_id, public_id, name, allowed_hosts, timezone, retention_class, revenue_currency, revenue_currency_state, settings, kind, detail_retention)
		values ($1, $2, $3, $4, $5, $6, nullif($7, ''), $8, '{"profiles_enabled": true}'::jsonb, $9, $10)
		on conflict (public_id) do nothing
		returning id, slug, created_at, retention_class, detail_retention`,
		site.OrgID, site.PublicID, site.Name, site.AllowedHosts, site.Timezone, site.RetentionClass, site.RevenueCurrency, site.RevenueCurrencyState, site.Kind, site.DetailRetention,
	).Scan(&site.ID, &site.Slug, &site.CreatedAt, &site.RetentionClass, &site.DetailRetention)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Site{}, pgx.ErrNoRows
		}
		return Site{}, fmt.Errorf("insert site: %w", err)
	}
	return site, nil
}

func SiteForUpdate(ctx context.Context, tx pgx.Tx, orgID int64, id int32) (Site, error) {
	row := tx.QueryRow(ctx, `
		select id, org_id, public_id, slug, name, allowed_hosts, timezone, retention_class,
		       coalesce(settings->'exclude_ips', '[]'::jsonb),
		       coalesce(settings->'exclude_paths', '[]'::jsonb),
		       coalesce(settings->'exclude_countries', '[]'::jsonb),
		       coalesce(settings->'tracker', '{}'::jsonb),
		       coalesce(settings->'profiles_enabled' = 'true'::jsonb, false),
		       coalesce(settings->'heatmaps_enabled' = 'true'::jsonb, false),
		       coalesce(settings->'respect_privacy_signals' = 'true'::jsonb, true),
		       coalesce(settings->'strict_origin' = 'true'::jsonb, false),
		       coalesce(settings->'blocked_referrers', '[]'::jsonb),
		       coalesce(settings->>'icon_url', ''), coalesce(settings->>'icon_checked_at', ''),
		       coalesce(revenue_currency::text, ''), revenue_currency_state, created_at, deleted_at,
		       is_demo, demo_seeded_at, demo_started_at, kind, detail_retention, detail_removal_since
		from sites
		where id = $1 and org_id = $2 and deleted_at is null
		for update`, id, orgID)
	return scanSite(row)
}

func UpdateSite(ctx context.Context, tx pgx.Tx, site Site) (Site, error) {
	err := tx.QueryRow(ctx, `
		update sites
		set name = $3, allowed_hosts = $4, timezone = $5, retention_class = $6,
		    slug = coalesce(nullif($16::text, ''), slug),
		    detail_retention = coalesce(nullif($17::text, ''), detail_retention),
		    settings = jsonb_set(
		        jsonb_set(
		            jsonb_set(
		                jsonb_set(
		                    jsonb_set(settings, '{exclude_ips}', coalesce(to_jsonb($7::text[]), '[]'::jsonb)),
		                    '{exclude_paths}', coalesce(to_jsonb($8::text[]), '[]'::jsonb)),
		                '{exclude_countries}', coalesce(to_jsonb($9::text[]), '[]'::jsonb)),
		            '{tracker}', coalesce($10::jsonb, '{}'::jsonb)),
		        '{profiles_enabled}', to_jsonb($11::boolean)) ||
		        jsonb_build_object(
		            'heatmaps_enabled', $12::boolean,
		            'respect_privacy_signals', $13::boolean,
		            'strict_origin', $14::boolean,
		            'blocked_referrers', coalesce(to_jsonb($15::text[]), '[]'::jsonb))
		where id = $1 and org_id = $2 and deleted_at is null
		returning id, org_id, public_id, slug, name, allowed_hosts, timezone, retention_class,
		          coalesce(settings->'exclude_ips', '[]'::jsonb),
		          coalesce(settings->'exclude_paths', '[]'::jsonb),
		          coalesce(settings->'exclude_countries', '[]'::jsonb),
		          coalesce(settings->'tracker', '{}'::jsonb),
		          coalesce(settings->'profiles_enabled' = 'true'::jsonb, false),
		          coalesce(settings->'heatmaps_enabled' = 'true'::jsonb, false),
		          coalesce(settings->'respect_privacy_signals' = 'true'::jsonb, true),
		          coalesce(settings->'strict_origin' = 'true'::jsonb, false),
		          coalesce(settings->'blocked_referrers', '[]'::jsonb),
		          coalesce(settings->>'icon_url', ''), coalesce(settings->>'icon_checked_at', ''),
		          coalesce(revenue_currency::text, ''), revenue_currency_state, created_at, deleted_at,
		          is_demo, demo_seeded_at, demo_started_at, kind, detail_retention, detail_removal_since`,
		site.ID, site.OrgID, site.Name, site.AllowedHosts, site.Timezone, site.RetentionClass,
		site.ExcludeIPs, site.ExcludePaths, site.ExcludeCountries, string(site.Tracker), site.ProfilesEnabled, site.HeatmapsEnabled,
		site.RespectPrivacySignals, site.StrictOrigin, site.BlockedReferrers, site.Slug, site.DetailRetention,
	).Scan(
		&site.ID, &site.OrgID, &site.PublicID, &site.Slug, &site.Name, &site.AllowedHosts,
		&site.Timezone, &site.RetentionClass, &site.ExcludeIPs, &site.ExcludePaths, &site.ExcludeCountries, &site.Tracker, &site.ProfilesEnabled,
		&site.HeatmapsEnabled, &site.RespectPrivacySignals, &site.StrictOrigin, &site.BlockedReferrers, &site.IconURL, &site.IconCheckedAt,
		&site.RevenueCurrency, &site.RevenueCurrencyState,
		&site.CreatedAt, &site.DeletedAt, &site.IsDemo, &site.DemoSeededAt, &site.DemoStartedAt, &site.Kind,
		&site.DetailRetention, &site.DetailRemovalSince,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Site{}, pgx.ErrNoRows
		}
		return Site{}, fmt.Errorf("update site: %w", err)
	}
	return site, nil
}

func SoftDeleteSite(ctx context.Context, tx pgx.Tx, orgID int64, id int32) error {
	return SoftDeleteSiteAt(ctx, tx, orgID, id, time.Now())
}

func SoftDeleteSiteAt(ctx context.Context, tx pgx.Tx, orgID int64, id int32, deletedAt time.Time) error {
	command, err := tx.Exec(ctx, `
		update sites
		set deleted_at = $3, deleted_with_org = false,
		    deletion_notified_at = null, deletion_reminded_at = null
		where id = $1 and org_id = $2 and deleted_at is null`, id, orgID, deletedAt)
	if err != nil {
		return fmt.Errorf("soft-delete site: %w", err)
	}
	if command.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

type siteRowsQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func SitesDueForErasure(ctx context.Context, q siteRowsQuerier, now time.Time) ([]int32, error) {
	rows, err := q.Query(ctx, `
		select id
		from sites
		where deleted_at is not null
		  and erased_at is null
		  and (erasure_started_at is not null or is_demo or deleted_at <= $1::timestamptz - interval '7 days')
		order by id`, now)
	if err != nil {
		return nil, fmt.Errorf("query sites due for erasure: %w", err)
	}
	defer rows.Close()
	result := make([]int32, 0)
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan site due for erasure: %w", err)
		}
		result = append(result, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sites due for erasure: %w", err)
	}
	return result, nil
}

func ClaimSiteErasure(ctx context.Context, q DBTX, id int32, now time.Time) (bool, error) {
	var claimedID int32
	err := q.QueryRow(ctx, `
		update sites
		set erasure_started_at=coalesce(erasure_started_at,$2)
		where id=$1 and erased_at is null and deleted_at is not null
		  and (erasure_started_at is not null or is_demo or deleted_at <= $2::timestamptz - interval '7 days')
		returning id`, id, now).Scan(&claimedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim site %d for erasure: %w", id, err)
	}
	return true, nil
}

// MarkWaitingForRecordings notes that a project has no rows left of what version names, and
// that its erase only waits for the storage of its recordings. MarkSiteErased takes the note
// away.
func MarkWaitingForRecordings(ctx context.Context, q DBTX, id int32, version string) error {
	if _, err := q.Exec(ctx, `update sites set settings=settings||jsonb_build_object('rows_erased',$2::text)
		where id=$1 and erased_at is null and erasure_started_at is not null`, id, version); err != nil {
		return fmt.Errorf("mark rows of site %d erased: %w", id, err)
	}
	return nil
}

// SitesWaitingForRecordings returns those of the projects that have this note.
func SitesWaitingForRecordings(ctx context.Context, q siteRowsQuerier, ids []int32, version string) ([]int32, error) {
	rows, err := q.Query(ctx, `select id from sites where id=any($1) and erased_at is null and settings->>'rows_erased'=$2 order by id`, ids, version)
	if err != nil {
		return nil, fmt.Errorf("query sites that wait for their recordings: %w", err)
	}
	waiting, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return nil, fmt.Errorf("read sites that wait for their recordings: %w", err)
	}
	return waiting, nil
}

// MarkSiteErased ends the erase of a deleted project. Of its row stay the ID, the public
// ID, the organization, the time zone and the dates; the name, the readable address, the
// domains and the settings go. version names what was erased, and at is when that began.
// The audit log says once that the project was erased. For a project that was already
// erased it does the same again, but keeps the date.
//
// If the organization was deleted during the erase, the date is not before that: the
// project was still there then, so the organization has a waiting time (OrgWaits). The
// lock on the organization keeps the two apart.
func MarkSiteErased(ctx context.Context, q DBTX, id int32, at time.Time, version string) error {
	var marked bool
	err := q.QueryRow(ctx, `
		with org as (
			select id,deleted_at from orgs where id=(select org_id from sites where id=$1) for share
		), done as (
			update sites
			set erased_at=coalesce(erased_at,greatest($2,org.deleted_at)), name='Erased project', slug='erased-'||sites.id, allowed_hosts='{}',
			    settings=jsonb_build_object('erased_at',coalesce(settings->>'erased_at',$3::text),'erase_version',$4::text,'erase_checked_at',$5::text)
			from org
			where sites.id=$1 and sites.org_id=org.id and sites.deleted_at is not null
			returning sites.id,sites.org_id,sites.erased_at
		), entry as (
			insert into audit_log(org_id,action,target_type,target_id,metadata)
			select org_id,'site.erased','site',id,jsonb_build_object('erased_at',to_char(erased_at at time zone 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"')) from done
			where not exists(select 1 from audit_log a where a.org_id=done.org_id and a.action='site.erased' and a.target_id=done.id)
		)
		select exists(select 1 from done)`, id, at, at.UTC().Format(time.RFC3339), version, at.UTC().Format(time.RFC3339Nano)).Scan(&marked)
	if err != nil {
		return fmt.Errorf("mark site %d erased: %w", id, err)
	}
	if !marked {
		return pgx.ErrNoRows
	}
	return nil
}

// ErasedSite is an erased project from which something can be left.
type ErasedSite struct {
	ID   int32
	Rows bool // look for rows and recordings, not only for recordings
}

// ErasedSites lists the erased projects from which something can be left: those that
// another version erased, those that were not looked at since one of the times in again
// has passed after their erase, because a part of the server can have written a last row or
// file, and those whose recordings were not looked for the last time, because their storage
// did not answer. A deleted project that waits for its erase is never among them.
func ErasedSites(ctx context.Context, q siteRowsQuerier, version string, now time.Time, again ...time.Duration) ([]ErasedSite, error) {
	rows, err := q.Query(ctx, `
		select id, due from (
		  select id, settings ? 'recordings_erased' as recordings_erased, settings->>'erase_version' is distinct from $1 or exists(
		    select 1 from unnest($3::interval[]) as look
		    where erased_at+look <= $2 and coalesce((settings->>'erase_checked_at')::timestamptz,erased_at) < erased_at+look) as due
		  from sites where deleted_at is not null and erased_at is not null) erased
		where due or not recordings_erased
		order by id`, version, now, again)
	if err != nil {
		return nil, fmt.Errorf("query erased sites: %w", err)
	}
	erased, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ErasedSite])
	if err != nil {
		return nil, fmt.Errorf("read erased sites: %w", err)
	}
	return erased, nil
}

// MarkRecordingsErased notes that the storage has no recordings of an erased project left.
// Each MarkSiteErased takes the note away, so that every look at the rows comes with one at
// the recordings.
func MarkRecordingsErased(ctx context.Context, q DBTX, id int32) error {
	if _, err := q.Exec(ctx, `update sites set settings=settings||'{"recordings_erased":true}' where id=$1 and erased_at is not null`, id); err != nil {
		return fmt.Errorf("mark recordings of site %d erased: %w", id, err)
	}
	return nil
}

func DeletedSites(ctx context.Context, q siteRowsQuerier, orgID int64, now time.Time) ([]DeletedSite, error) {
	rows, err := q.Query(ctx, `
		select s.id,s.public_id,s.name,s.deleted_at,s.deleted_with_org
		from sites s
		join orgs o on o.id=s.org_id
		where s.org_id=$1
		  and s.deleted_at is not null
		  and s.deleted_at > $2
		  and s.erased_at is null
		  and not s.is_demo
		  and o.deleted_at is null
		order by s.deleted_at,s.id`, orgID, now.Add(-lifecycle.DeletionGrace))
	if err != nil {
		return nil, fmt.Errorf("query deleted sites: %w", err)
	}
	defer rows.Close()
	result := make([]DeletedSite, 0)
	for rows.Next() {
		var site DeletedSite
		if err := rows.Scan(&site.ID, &site.PublicID, &site.Name, &site.DeletedAt, &site.WithOrg); err != nil {
			return nil, fmt.Errorf("scan deleted site: %w", err)
		}
		site.PurgeAt = lifecycle.PurgeAt(site.DeletedAt)
		result = append(result, site)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deleted sites: %w", err)
	}
	return result, nil
}

func RestoreSite(ctx context.Context, tx pgx.Tx, orgID int64, id int32, now time.Time) error {
	var deletedAt *time.Time
	var erasedAt, erasureStartedAt *time.Time
	var demo bool
	err := tx.QueryRow(ctx, `
		select s.deleted_at,s.erased_at,s.erasure_started_at,s.is_demo
		from sites s join orgs o on o.id=s.org_id
		where s.id=$1 and s.org_id=$2 and o.deleted_at is null
		for update of s`, id, orgID).Scan(&deletedAt, &erasedAt, &erasureStartedAt, &demo)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotRestorable
	}
	if err != nil {
		return fmt.Errorf("lock site for restore: %w", err)
	}
	if deletedAt == nil || erasedAt != nil || erasureStartedAt != nil || demo || !deletedAt.After(now.Add(-lifecycle.DeletionGrace)) {
		return ErrNotRestorable
	}
	if _, err := tx.Exec(ctx, `
		update sites set deleted_at=null,deleted_with_org=false,
		deletion_notified_at=null,deletion_reminded_at=null
		where id=$1`, id); err != nil {
		return fmt.Errorf("restore site: %w", err)
	}
	return nil
}

func ActiveSites(ctx context.Context, data *Store) ([]Site, error) {
	rows, err := data.Pool.Query(ctx, `
		select s.id, s.org_id, s.public_id, s.slug, s.name, s.allowed_hosts, s.timezone, s.retention_class,
		       coalesce(s.settings->'exclude_ips', '[]'::jsonb),
		       coalesce(s.settings->'exclude_paths', '[]'::jsonb),
		       coalesce(s.settings->'exclude_countries', '[]'::jsonb),
		       coalesce(s.settings->'tracker', '{}'::jsonb),
		       coalesce(s.settings->'profiles_enabled' = 'true'::jsonb, false),
		       coalesce(s.settings->'heatmaps_enabled' = 'true'::jsonb, false),
		       coalesce(s.settings->'respect_privacy_signals' = 'true'::jsonb, true),
		       coalesce(s.settings->'strict_origin' = 'true'::jsonb, false),
		       coalesce(s.settings->'blocked_referrers', '[]'::jsonb),
		       coalesce(s.settings->>'icon_url', ''), coalesce(s.settings->>'icon_checked_at', ''),
		       coalesce(s.revenue_currency::text, ''), s.revenue_currency_state, s.created_at, s.deleted_at,
		       s.is_demo, s.demo_seeded_at, s.demo_started_at, s.kind, s.detail_retention, s.detail_removal_since
		from sites s
		join orgs o on o.id = s.org_id
		where s.deleted_at is null and o.deleted_at is null
		order by s.id`)
	if err != nil {
		return nil, fmt.Errorf("query active sites: %w", err)
	}
	defer rows.Close()
	return scanSites(rows)
}

func ListSites(ctx context.Context, data *Store, orgID int64, siteIDs []int32, after int32, limit int) ([]Site, error) {
	rows, err := data.Pool.Query(ctx, `
		select id, org_id, public_id, slug, name, allowed_hosts, timezone, retention_class,
		       coalesce(settings->'exclude_ips', '[]'::jsonb),
		       coalesce(settings->'exclude_paths', '[]'::jsonb),
		       coalesce(settings->'exclude_countries', '[]'::jsonb),
		       coalesce(settings->'tracker', '{}'::jsonb),
		       coalesce(settings->'profiles_enabled' = 'true'::jsonb, false),
		       coalesce(settings->'heatmaps_enabled' = 'true'::jsonb, false),
		       coalesce(settings->'respect_privacy_signals' = 'true'::jsonb, true),
		       coalesce(settings->'strict_origin' = 'true'::jsonb, false),
		       coalesce(settings->'blocked_referrers', '[]'::jsonb),
		       coalesce(settings->>'icon_url', ''), coalesce(settings->>'icon_checked_at', ''),
		       coalesce(revenue_currency::text, ''), revenue_currency_state, created_at, deleted_at,
		       is_demo, demo_seeded_at, demo_started_at, kind, detail_retention, detail_removal_since
		from sites
		where org_id = $1 and deleted_at is null and id > $2
		  and ($3::integer[] is null or id = any($3))
		order by id
		limit $4`, orgID, after, siteIDs, limit)
	if err != nil {
		return nil, fmt.Errorf("list sites: %w", err)
	}
	defer rows.Close()
	return scanSites(rows)
}

type siteScanner interface {
	Scan(dest ...any) error
}

func scanSite(row siteScanner) (Site, error) {
	var site Site
	if err := row.Scan(
		&site.ID, &site.OrgID, &site.PublicID, &site.Slug, &site.Name, &site.AllowedHosts,
		&site.Timezone, &site.RetentionClass, &site.ExcludeIPs, &site.ExcludePaths, &site.ExcludeCountries, &site.Tracker, &site.ProfilesEnabled,
		&site.HeatmapsEnabled, &site.RespectPrivacySignals, &site.StrictOrigin, &site.BlockedReferrers, &site.IconURL, &site.IconCheckedAt,
		&site.RevenueCurrency, &site.RevenueCurrencyState,
		&site.CreatedAt, &site.DeletedAt, &site.IsDemo, &site.DemoSeededAt, &site.DemoStartedAt, &site.Kind,
		&site.DetailRetention, &site.DetailRemovalSince,
	); err != nil {
		return Site{}, err
	}
	return site, nil
}

func SetSiteIcon(ctx context.Context, data *Store, orgID int64, id int32, iconURL string, checkedAt time.Time) (Site, error) {
	row := data.Pool.QueryRow(ctx, `
		update sites
		set settings = settings ||
			case when $3::text = '' then '{}'::jsonb else jsonb_build_object('icon_url', $3::text) end ||
			jsonb_build_object('icon_checked_at', $4::text)
		where id = $1 and org_id = $2 and deleted_at is null
		returning id, org_id, public_id, slug, name, allowed_hosts, timezone, retention_class,
		          coalesce(settings->'exclude_ips', '[]'::jsonb),
		          coalesce(settings->'exclude_paths', '[]'::jsonb),
		          coalesce(settings->'exclude_countries', '[]'::jsonb),
		          coalesce(settings->'tracker', '{}'::jsonb),
		          coalesce(settings->'profiles_enabled' = 'true'::jsonb, false),
		          coalesce(settings->'heatmaps_enabled' = 'true'::jsonb, false),
		          coalesce(settings->'respect_privacy_signals' = 'true'::jsonb, true),
		          coalesce(settings->'strict_origin' = 'true'::jsonb, false),
		          coalesce(settings->'blocked_referrers', '[]'::jsonb),
		          coalesce(settings->>'icon_url', ''), coalesce(settings->>'icon_checked_at', ''),
		          coalesce(revenue_currency::text, ''), revenue_currency_state, created_at, deleted_at,
		          is_demo, demo_seeded_at, demo_started_at, kind, detail_retention, detail_removal_since`,
		id, orgID, iconURL, checkedAt.UTC().Format(time.RFC3339),
	)
	site, err := scanSite(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Site{}, pgx.ErrNoRows
	}
	if err != nil {
		return Site{}, fmt.Errorf("update site icon: %w", err)
	}
	return site, nil
}

func scanSites(rows pgx.Rows) ([]Site, error) {
	sites := make([]Site, 0)
	for rows.Next() {
		site, err := scanSite(rows)
		if err != nil {
			return nil, fmt.Errorf("scan site: %w", err)
		}
		sites = append(sites, site)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sites: %w", err)
	}
	return sites, nil
}

// CreateDemoSite inserts the organization's single active demo project.
func CreateDemoSite(ctx context.Context, tx pgx.Tx, site Site, createdAt time.Time) (Site, error) {
	if site.AllowedHosts == nil {
		site.AllowedHosts = []string{}
	}
	for attempt := 0; attempt < demoPublicIDAttempts; attempt++ {
		publicID := site.PublicID
		if publicID == "" || attempt > 0 {
			var err error
			publicID, err = newDemoPublicID()
			if err != nil {
				return Site{}, err
			}
		}
		err := tx.QueryRow(ctx, `
			insert into sites (
				org_id, public_id, name, allowed_hosts, timezone, retention_class,
				settings, revenue_currency, revenue_currency_state, created_at, is_demo, demo_started_at
			)
			values (
				$1, $2, $3, $4, $5, $6,
				jsonb_build_object(
					'profiles_enabled', true,
					'heatmaps_enabled', true,
					'replay', jsonb_build_object('enabled', true, 'sample_rate', 100)
				),
				'USD', 'configured', $7, true, now()
			)
			on conflict (public_id) do nothing
			returning id, public_id, slug, created_at, demo_started_at, retention_class, detail_retention`,
			site.OrgID, publicID, site.Name, site.AllowedHosts, site.Timezone, site.RetentionClass, createdAt,
		).Scan(&site.ID, &site.PublicID, &site.Slug, &site.CreatedAt, &site.DemoStartedAt, &site.RetentionClass, &site.DetailRetention)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.ConstraintName == "sites_one_demo_per_org" {
				return Site{}, ErrDemoExists
			}
			return Site{}, fmt.Errorf("insert demo site: %w", err)
		}
		site.IsDemo = true
		site.ProfilesEnabled = true
		site.HeatmapsEnabled = true
		site.RevenueCurrency = "USD"
		site.RevenueCurrencyState = "configured"
		return site, nil
	}
	return Site{}, errors.New("generate unique demo site public ID")
}

func DemoSiteForOrg(ctx context.Context, q DBTX, orgID int64) (Site, bool, error) {
	row := q.QueryRow(ctx, `
		select id, org_id, public_id, slug, name, allowed_hosts, timezone, retention_class,
		       coalesce(settings->'exclude_ips', '[]'::jsonb),
		       coalesce(settings->'exclude_paths', '[]'::jsonb),
		       coalesce(settings->'exclude_countries', '[]'::jsonb),
		       coalesce(settings->'tracker', '{}'::jsonb),
		       coalesce(settings->'profiles_enabled' = 'true'::jsonb, false),
		       coalesce(settings->'heatmaps_enabled' = 'true'::jsonb, false),
		       coalesce(settings->'respect_privacy_signals' = 'true'::jsonb, true),
		       coalesce(settings->'strict_origin' = 'true'::jsonb, false),
		       coalesce(settings->'blocked_referrers', '[]'::jsonb),
		       coalesce(settings->>'icon_url', ''), coalesce(settings->>'icon_checked_at', ''),
		       coalesce(revenue_currency::text, ''), revenue_currency_state, created_at, deleted_at,
		       is_demo, demo_seeded_at, demo_started_at, kind, detail_retention, detail_removal_since
		from sites
		where org_id=$1 and is_demo and deleted_at is null`, orgID)
	site, err := scanSite(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Site{}, false, nil
	}
	if err != nil {
		return Site{}, false, fmt.Errorf("load organization demo site: %w", err)
	}
	return site, true, nil
}

func SetDemoSeeded(ctx context.Context, q DBTX, siteID int32, at time.Time) error {
	return updateDemoTimestamp(ctx, q, siteID, "demo_seeded_at", at)
}

func SetDemoLiveThrough(ctx context.Context, q DBTX, siteID int32, at time.Time) error {
	return updateDemoTimestamp(ctx, q, siteID, "demo_live_through", at)
}

func TouchDemoViewed(ctx context.Context, q DBTX, siteID int32, at time.Time) error {
	return updateDemoTimestamp(ctx, q, siteID, "demo_viewed_at", at)
}

func updateDemoTimestamp(ctx context.Context, q DBTX, siteID int32, column string, at time.Time) error {
	query := "update sites set " + column + "=$2 where id=$1 and is_demo and deleted_at is null"
	tag, err := q.Exec(ctx, query, siteID, at)
	if err != nil {
		return fmt.Errorf("update demo site state: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return nil
}

type demoQuerier interface {
	DBTX
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

type ExpiredDemo struct {
	SiteID int32
	OrgID  int64
}

func ExpiredDemoSites(ctx context.Context, q demoQuerier, startedBefore time.Time) ([]ExpiredDemo, error) {
	rows, err := q.Query(ctx, `
		select s.id, s.org_id
		from sites s
		join orgs o on o.id=s.org_id
		where s.is_demo and coalesce(s.demo_started_at, s.created_at) < $1 and s.deleted_at is null and o.deleted_at is null
		order by s.id`, startedBefore)
	if err != nil {
		return nil, fmt.Errorf("query expired demo sites: %w", err)
	}
	defer rows.Close()
	result := make([]ExpiredDemo, 0)
	for rows.Next() {
		var expired ExpiredDemo
		if err := rows.Scan(&expired.SiteID, &expired.OrgID); err != nil {
			return nil, fmt.Errorf("scan expired demo site: %w", err)
		}
		result = append(result, expired)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate expired demo sites: %w", err)
	}
	return result, nil
}

func UnseededDemoSites(ctx context.Context, q demoQuerier) ([]int32, error) {
	rows, err := q.Query(ctx, `
		select s.id
		from sites s
		join orgs o on o.id=s.org_id
		where s.is_demo and s.demo_seeded_at is null and s.deleted_at is null and o.deleted_at is null
		order by s.id`)
	if err != nil {
		return nil, fmt.Errorf("query unseeded demo sites: %w", err)
	}
	defer rows.Close()
	result := make([]int32, 0)
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan unseeded demo site: %w", err)
		}
		result = append(result, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate unseeded demo sites: %w", err)
	}
	return result, nil
}

func ActiveDemoSites(ctx context.Context, q demoQuerier, viewedSince time.Time) ([]DemoState, error) {
	rows, err := q.Query(ctx, `
		select s.id, s.demo_seeded_at, s.demo_live_through
		from sites s
		join orgs o on o.id=s.org_id
		where s.is_demo and s.deleted_at is null and o.deleted_at is null
		  and s.demo_viewed_at >= $1
		order by s.id`, viewedSince)
	if err != nil {
		return nil, fmt.Errorf("query active demo sites: %w", err)
	}
	defer rows.Close()
	result := make([]DemoState, 0)
	for rows.Next() {
		var state DemoState
		if err := rows.Scan(&state.SiteID, &state.SeededAt, &state.LiveThrough); err != nil {
			return nil, fmt.Errorf("scan active demo site: %w", err)
		}
		result = append(result, state)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate active demo sites: %w", err)
	}
	return result, nil
}

func DismissDemoPrompt(ctx context.Context, q DBTX, userID int64, at time.Time) error {
	tag, err := q.Exec(ctx, `
		update users set demo_prompt_dismissed_at=$2
		where id=$1 and deleted_at is null`, userID, at)
	if err != nil {
		return fmt.Errorf("dismiss demo prompt: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return nil
}

func DemoPromptDismissed(ctx context.Context, q DBTX, userID int64) (bool, error) {
	var dismissed bool
	if err := q.QueryRow(ctx, `
		select demo_prompt_dismissed_at is not null
		from users where id=$1 and deleted_at is null`, userID).Scan(&dismissed); err != nil {
		return false, fmt.Errorf("load demo prompt state: %w", err)
	}
	return dismissed, nil
}

func newDemoPublicID() (string, error) {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("generate demo site public ID: %w", err)
	}
	return strings.ToLower(demoPublicIDEncoding.EncodeToString(random[:])[:12]), nil
}
