// Package dict stores and caches integer encodings for analytics dimensions.
package dict

import (
	"context"
	"fmt"
	"hash/maphash"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/health"
)

// Kind identifies a separate dictionary namespace.
type Kind int16

const (
	Path Kind = iota
	Referrer
	Source
	Medium
	Campaign
	UTMContent
	UTMTerm
	EventName
	PropKey
	Browser
	OS
	Region
	City
	BrowserVersion
	OSVersion
	Language
	Hostname
)

const (
	maxValueBytes = 2000

	// OtherValue is the stable label used when a dictionary kind reaches its
	// configured bound. It matches the daily ingest cardinality bucket.
	OtherValue = "Other"

	// DefaultMaxEntriesPerKind bounds each in-memory and persisted dictionary
	// namespace. One entry is reserved for OtherValue.
	DefaultMaxEntriesPerKind = 100_000

	dictionaryAdvisoryLockNamespace int32 = 1_397_566_537
	minimumSiteShare                      = 2_000
	garbageCollectBatchSize               = 1_000
	maxRefusedNames                       = 10_000
)

// Option configures a Dict.
type Option func(*Dict)

// WithMaxEntriesPerKind sets the total cache and database admission bound for
// every Kind. The bound includes the reserved OtherValue entry.
func WithMaxEntriesPerKind(limit int) Option {
	return func(d *Dict) {
		if limit > 0 {
			d.maxEntriesPerKind = limit
		}
	}
}

// WithLogger replaces the logger used for capacity warnings.
func WithLogger(logger *slog.Logger) Option {
	return func(d *Dict) {
		if logger != nil {
			d.logger = logger
		}
	}
}

// Dict persists dictionary values in PostgreSQL and caches both directions.
type Dict struct {
	pool *pgxpool.Pool

	mu            sync.RWMutex
	byValue       map[Kind]map[string]int32
	byID          map[Kind]map[int32]string
	firstSiteByID map[Kind]map[int32]int32
	siteEntries   map[Kind]map[int32]int
	refusals      [Hostname + 1]refusal // changed only with the kindMu of the kind too

	nameSeed          maphash.Seed
	maxEntriesPerKind int
	kindMu            [Hostname + 1]sync.Mutex
	logger            *slog.Logger
	warnMu            sync.Mutex
	warnings          [Hostname + 1]capacityWarning

	// stored counts the names in the database without OtherValue, also those that wait
	// for their deletion: they take up room until then. Used only with the kindMu.
	stored [Hostname + 1]int
}

// refusal is what one kind did not admit since the last Load. These names are answered from
// memory until the next one.
type refusal struct {
	full  bool                     // no room for anybody
	sites map[int32]struct{}       // that have used up their share; at most 20 can
	names map[refusedName]struct{} // at most maxRefusedNames
}

// refusedName has a hash, so that the memory does not depend on the length of the names.
type refusedName struct {
	site int32
	hash uint64
}

type capacityWarning struct {
	day  string
	mask uint8
}

// New returns an empty dictionary cache backed by pool.
func New(pool *pgxpool.Pool, options ...Option) *Dict {
	d := &Dict{
		pool:              pool,
		byValue:           make(map[Kind]map[string]int32),
		byID:              make(map[Kind]map[int32]string),
		firstSiteByID:     make(map[Kind]map[int32]int32),
		siteEntries:       make(map[Kind]map[int32]int),
		nameSeed:          maphash.MakeSeed(),
		maxEntriesPerKind: DefaultMaxEntriesPerKind,
		logger:            slog.Default(),
	}
	for _, option := range options {
		option(d)
	}
	return d
}

// IDs returns stable IDs for values, inserting cache misses in one batch.
func (d *Dict) IDs(ctx context.Context, kind Kind, values []string) ([]int32, error) {
	return d.IDsForSite(ctx, 0, kind, values)
}

// IDsForSite returns stable IDs and attributes newly admitted values to siteID.
// Once a kind is at least half full, a site is limited to the larger of 5% of
// capacity or 2,000 entries; the early headroom keeps small installations useful.
func (d *Dict) IDsForSite(ctx context.Context, siteID int32, kind Kind, values []string) ([]int32, error) {
	if kind < Path || kind > Hostname {
		return nil, fmt.Errorf("dict: invalid kind %d", kind)
	}
	if ids, ok := d.cachedIDs(siteID, kind, values); ok {
		return ids, nil
	}
	d.kindMu[kind].Lock()
	defer d.kindMu[kind].Unlock()
	if ids, ok := d.cachedIDs(siteID, kind, values); ok {
		return ids, nil
	}

	normalized := make([]string, len(values))
	uncached := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	d.mu.RLock()
	cache := d.byValue[kind]
	for i, value := range values {
		value = normalize(value)
		normalized[i] = value
		if _, ok := cache[value]; ok {
			continue
		}
		if _, ok := seen[value]; !ok {
			seen[value] = struct{}{}
			uncached = append(uncached, value)
		}
	}
	d.mu.RUnlock()

	if d.refuses(siteID, kind) {
		// Nothing new is admitted, so it is enough to look whether another server knows the
		// names, or whether they wait for their deletion. This needs no lock and no count.
		var known bool
		if err := d.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM dict WHERE kind=$1 AND value=ANY($2::text[]))`, kind, uncached).Scan(&known); err != nil {
			return nil, err
		}
		if !known {
			d.refuse(siteID, kind, uncached, false)
			resolved := make(map[string]string, len(uncached))
			for _, value := range uncached {
				resolved[value] = OtherValue
			}
			return d.resolvedIDs(kind, normalized, resolved)
		}
	}

	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, dictionaryAdvisoryLockNamespace, int32(kind)); err != nil {
		return nil, err
	}

	existing := make(map[string]struct{}, len(uncached)+1)
	rows, err := tx.Query(ctx, `SELECT value FROM dict WHERE kind=$1 AND (value=ANY($2::text[]) OR value=$3)`, kind, uncached, OtherValue)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			rows.Close()
			return nil, err
		}
		existing[value] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	var regularEntries, siteEntries int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE value<>$3),
		       count(*) FILTER (WHERE value<>$3 AND first_site_id=NULLIF($2, 0))
		FROM dict WHERE kind=$1`, kind, siteID, OtherValue).Scan(&regularEntries, &siteEntries); err != nil {
		return nil, err
	}
	regularRemaining := max(d.maxEntriesPerKind-1-regularEntries, 0)
	siteShare := max((d.maxEntriesPerKind+19)/20, minimumSiteShare)
	resolved := make(map[string]string, len(uncached))
	var refused []string
	for _, value := range uncached {
		if _, ok := existing[value]; ok {
			resolved[value] = value
			continue
		}
		admitted := value
		if value != OtherValue {
			atSiteShare := siteID > 0 && regularEntries*2 >= d.maxEntriesPerKind && siteEntries >= siteShare
			if regularRemaining == 0 || atSiteShare {
				admitted = OtherValue
				refused = append(refused, value)
			} else {
				regularEntries++
				regularRemaining--
				if siteID > 0 {
					siteEntries++
				}
			}
		}
		resolved[value] = admitted
	}

	toInsert := make([]string, 0, len(resolved))
	toRevive := make([]string, 0, len(resolved))
	seen = make(map[string]struct{}, len(resolved))
	for _, value := range resolved {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		if _, ok := existing[value]; ok {
			toRevive = append(toRevive, value)
		} else {
			toInsert = append(toInsert, value)
		}
	}
	entries := make([]deletedEntry, 0, len(toInsert)+len(toRevive))
	if len(toRevive) > 0 {
		rows, err = tx.Query(ctx, `
			UPDATE dict SET gc_marked_at=NULL
			WHERE kind=$1 AND value=ANY($2::text[])
			RETURNING id, value, first_site_id`, kind, toRevive)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var entry deletedEntry
			entry.kind = kind
			if err := rows.Scan(&entry.id, &entry.value, &entry.firstSite); err != nil {
				rows.Close()
				return nil, err
			}
			entries = append(entries, entry)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	if len(toInsert) > 0 {
		rows, err = tx.Query(ctx, `
			INSERT INTO dict (kind, value, first_site_id)
			SELECT $1, value, CASE WHEN value=$4 THEN NULL ELSE NULLIF($3, 0) END
			FROM unnest($2::text[]) AS input(value)
			RETURNING id, value, first_site_id`, kind, toInsert, siteID, OtherValue)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var entry deletedEntry
			entry.kind = kind
			if err := rows.Scan(&entry.id, &entry.value, &entry.firstSite); err != nil {
				rows.Close()
				return nil, err
			}
			entries = append(entries, entry)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	d.stored[kind] = regularEntries
	for _, entry := range entries {
		d.store(entry.kind, entry.id, entry.value, entry.firstSite)
	}
	d.updateFill(kind)
	if len(refused) > 0 {
		d.refuse(siteID, kind, refused, regularRemaining == 0)
	}
	return d.resolvedIDs(kind, normalized, resolved)
}

// resolvedIDs returns the cached IDs of normalized values, with what stands for those that
// were not cached before.
func (d *Dict) resolvedIDs(kind Kind, normalized []string, resolved map[string]string) ([]int32, error) {
	ids := make([]int32, len(normalized))
	d.mu.RLock()
	defer d.mu.RUnlock()
	cache := d.byValue[kind]
	for i, value := range normalized {
		if admitted, ok := resolved[value]; ok {
			value = admitted
		}
		id, ok := cache[value]
		if !ok {
			id, ok = cache[OtherValue]
		}
		if !ok {
			return nil, fmt.Errorf("dict: value %q was not resolved", value)
		}
		ids[i] = id
	}
	return ids, nil
}

// refuses reports whether the kind admitted nothing new of the site since the last Load.
func (d *Dict) refuses(siteID int32, kind Kind) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	_, share := d.refusals[kind].sites[siteID]
	_, hasOther := d.byValue[kind][OtherValue]
	return hasOther && (share || d.refusals[kind].full)
}

// refuse remembers values that were not admitted: because the kind is full, or because the
// site has used up its share.
func (d *Dict) refuse(siteID int32, kind Kind, values []string, full bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := &d.refusals[kind]
	if r.names == nil {
		r.sites, r.names = make(map[int32]struct{}), make(map[refusedName]struct{})
	}
	if full {
		r.full = true
	} else if !r.full {
		r.sites[siteID] = struct{}{}
	}
	for _, value := range values {
		if len(r.names) >= maxRefusedNames {
			return
		}
		r.names[refusedName{siteID, maphash.String(d.nameSeed, value)}] = struct{}{}
	}
}

// admitAgain forgets what a kind did not admit: there can be room now.
func (d *Dict) admitAgain(kind Kind) {
	d.mu.Lock()
	d.refusals[kind] = refusal{}
	d.mu.Unlock()
}

// cachedIDs resolves values without taking the per-kind admission lock when
// every value is already cached or refused, keeping steady-state ingest lookups parallel.
func (d *Dict) cachedIDs(siteID int32, kind Kind, values []string) ([]int32, bool) {
	ids := make([]int32, len(values))
	d.mu.RLock()
	defer d.mu.RUnlock()
	cache := d.byValue[kind]
	refused := d.refusals[kind].names
	other, hasOther := cache[OtherValue]
	for i, value := range values {
		value = normalize(value)
		id, ok := cache[value]
		if !ok && hasOther {
			id = other
			// With as many names as possible here, there are no others in the database.
			if ok = d.kindAtLimitLocked(kind); !ok && len(refused) > 0 {
				_, ok = refused[refusedName{siteID, maphash.String(d.nameSeed, value)}]
			}
		}
		if !ok {
			return nil, false
		}
		ids[i] = id
	}
	return ids, true
}

// Value returns a cached value without accessing PostgreSQL.
func (d *Dict) Value(kind Kind, id int32) (string, bool) {
	d.mu.RLock()
	value, ok := d.byID[kind][id]
	if !ok && id != 0 && d.kindAtLimitLocked(kind) {
		value, ok = OtherValue, true
	}
	d.mu.RUnlock()
	return value, ok
}

// persisted queries the bounded set of entries that Load keeps.
func (d *Dict) persisted(ctx context.Context) (pgx.Rows, error) {
	return d.pool.Query(ctx, `
		SELECT kind, id, value, first_site_id FROM dict WHERE value = $1 AND gc_marked_at IS NULL
		UNION ALL
		SELECT entries.kind, entries.id, entries.value, entries.first_site_id
		FROM generate_series($2::integer, $3::integer) AS kinds(kind)
		CROSS JOIN LATERAL (
			SELECT dict.kind, dict.id, dict.value, dict.first_site_id
			FROM dict
			WHERE dict.kind = kinds.kind AND dict.value <> $1 AND dict.gc_marked_at IS NULL
			ORDER BY dict.id
			LIMIT $4
		) AS entries`, OtherValue, Path, Hostname, max(d.maxEntriesPerKind-1, 0))
}

// matches consumes rows and reports whether the cache holds exactly those
// entries. It does not keep or copy any value. The caller holds every kindMu, which
// all changes to the cache need, so reading it here takes no lock that a slow
// database could make the intake wait for.
func (d *Dict) matches(rows pgx.Rows) (bool, error) {
	defer rows.Close()
	var number int16
	var id int32
	var value pgtype.DriverBytes // valid until the next row
	var firstSite pgtype.Int4
	seen := 0
	for rows.Next() {
		if err := rows.Scan(&number, &id, &value, &firstSite); err != nil {
			return false, err
		}
		kind := Kind(number)
		cachedID, ok := d.byValue[kind][string(value)]
		if !ok || cachedID != id || d.byID[kind][id] != string(value) {
			return false, nil
		}
		cachedSite, attributed := d.firstSiteByID[kind][id]
		if attributed != (firstSite.Valid && string(value) != OtherValue) || attributed && cachedSite != firstSite.Int32 {
			return false, nil
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	cached := 0
	for _, entries := range d.byID {
		cached += len(entries)
	}
	return seen == cached, nil
}

// Load adds a bounded set of persisted dictionary entries to the cache. Older
// values outside the bound resolve to OtherValue, preserving dashboard labels
// without reloading an attacker-sized table into memory.
func (d *Dict) Load(ctx context.Context) error {
	for kind := Path; kind <= Hostname; kind++ {
		d.kindMu[kind].Lock()
	}
	defer func() {
		for kind := Hostname; kind >= Path; kind-- {
			d.kindMu[kind].Unlock()
		}
	}()

	if err := d.countStored(ctx); err != nil {
		return err
	}

	// The server reloads every 30 seconds, and nearly always nothing has changed.
	// Compare first, so that a large dictionary is not rebuilt each time.
	if len(d.byID) != 0 {
		rows, err := d.persisted(ctx)
		if err != nil {
			return err
		}
		if same, err := d.matches(rows); err != nil {
			return err
		} else if same {
			for kind := Path; kind <= Hostname; kind++ {
				d.admitAgain(kind)
				d.updateFill(kind)
			}
			return nil
		}
	}

	rows, err := d.persisted(ctx)
	if err != nil {
		return err
	}
	defer rows.Close()
	byValue := make(map[Kind]map[string]int32)
	byID := make(map[Kind]map[int32]string)
	firstSiteByID := make(map[Kind]map[int32]int32)
	siteEntries := make(map[Kind]map[int32]int)

	for rows.Next() {
		var kind Kind
		var id int32
		var value string
		var firstSite *int32
		if err := rows.Scan(&kind, &id, &value, &firstSite); err != nil {
			return err
		}
		if byValue[kind] == nil {
			byValue[kind] = make(map[string]int32)
			byID[kind] = make(map[int32]string)
			firstSiteByID[kind] = make(map[int32]int32)
			siteEntries[kind] = make(map[int32]int)
		}
		byValue[kind][value] = id
		byID[kind][id] = value
		if firstSite != nil && value != OtherValue {
			firstSiteByID[kind][id] = *firstSite
			siteEntries[kind][*firstSite]++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	d.mu.Lock()
	d.byValue, d.byID = byValue, byID
	d.firstSiteByID, d.siteEntries = firstSiteByID, siteEntries
	d.refusals = [Hostname + 1]refusal{}
	d.mu.Unlock()
	for kind := Path; kind <= Hostname; kind++ {
		d.updateFill(kind)
	}
	return nil
}

// countStored counts the names of every kind as the admission does. The caller holds
// every kindMu.
func (d *Dict) countStored(ctx context.Context) error {
	rows, err := d.pool.Query(ctx, `SELECT kind, count(*) FROM dict WHERE value<>$1 GROUP BY kind`, OtherValue)
	if err != nil {
		return err
	}
	defer rows.Close()
	var stored [Hostname + 1]int
	for rows.Next() {
		var kind Kind
		var names int
		if err := rows.Scan(&kind, &names); err != nil {
			return err
		}
		if kind >= Path && kind <= Hostname {
			stored[kind] = names
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	d.stored = stored
	return nil
}

// Len returns the number of cached entries for kind.
func (d *Dict) Len(kind Kind) int {
	d.mu.RLock()
	n := len(d.byID[kind])
	d.mu.RUnlock()
	return n
}

func (d *Dict) store(kind Kind, id int32, value string, firstSite *int32) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.byValue[kind] == nil {
		d.byValue[kind] = make(map[string]int32)
	}
	if d.byID[kind] == nil {
		d.byID[kind] = make(map[int32]string)
		d.firstSiteByID[kind] = make(map[int32]int32)
		d.siteEntries[kind] = make(map[int32]int)
	}
	if _, exists := d.byValue[kind][value]; exists {
		return
	}
	if value != OtherValue && d.regularEntriesLocked(kind) >= max(d.maxEntriesPerKind-1, 0) {
		return
	}
	if value == OtherValue && len(d.byID[kind]) >= d.maxEntriesPerKind {
		return
	}
	value = strings.Clone(value) // it can be a part of a longer text
	d.byValue[kind][value] = id
	d.byID[kind][id] = value
	if firstSite != nil && value != OtherValue {
		d.firstSiteByID[kind][id] = *firstSite
		d.siteEntries[kind][*firstSite]++
	}
}

func (d *Dict) kindAtLimitLocked(kind Kind) bool {
	return d.regularEntriesLocked(kind) >= max(d.maxEntriesPerKind-1, 0)
}

func (d *Dict) regularEntriesLocked(kind Kind) int {
	entries := len(d.byValue[kind])
	if _, ok := d.byValue[kind][OtherValue]; ok {
		entries--
	}
	return entries
}

// updateFill reports how full a kind is: 1 means that no new name is admitted. The caller
// holds the kindMu.
func (d *Dict) updateFill(kind Kind) {
	ratio := 1.0
	if room := d.maxEntriesPerKind - 1; d.stored[kind] < room { // one place is for OtherValue
		ratio = float64(d.stored[kind]) / float64(room)
	}
	health.SetDimensionDictionaryFill(int(kind), ratio)

	day := time.Now().Format(time.DateOnly)
	d.warnMu.Lock()
	state := &d.warnings[kind]
	if state.day != day {
		state.day, state.mask = day, 0
	}
	warn := make([]int, 0, 2)
	for _, threshold := range []struct {
		percent int
		ratio   float64
		bit     uint8
	}{{80, 0.80, 1}, {95, 0.95, 2}} {
		if ratio >= threshold.ratio && state.mask&threshold.bit == 0 {
			state.mask |= threshold.bit
			warn = append(warn, threshold.percent)
		}
	}
	d.warnMu.Unlock()
	for _, threshold := range warn {
		d.logger.Warn("dictionary capacity warning", "kind", kind.Label(), "fill_percent", ratio*100, "threshold", threshold)
	}
}

// Label returns the stable health label for a dictionary kind. It is not a
// String method on purpose: SQL builders and drivers format kinds as integers.
func (k Kind) Label() string {
	names := [...]string{
		"path", "referrer", "source", "medium", "campaign", "utm_content",
		"utm_term", "event_name", "prop_key", "browser", "os", "region", "city",
		"browser_version", "os_version", "language", "hostname",
	}
	if k < Path || k > Hostname {
		return fmt.Sprintf("kind_%d", k)
	}
	return names[k]
}

var garbageCollectedKinds = [...]Kind{Path, Referrer, Campaign, UTMContent, UTMTerm, EventName}

// GarbageCollect quarantines unreferenced rows, then deletes them only after a
// full day. The grace period lets every process refresh its cache and lets
// already queued writes land before deletion. It covers only kinds whose
// references can be exhaustively enumerated.
//
// The references are read in one statement, without a lock: a day close that
// moves a reference to another table is seen either before or after it. Only a
// value that was marked a day ago and is still without a reference is deleted. A
// marked value that is admitted again loses its mark, and one that came into use
// while the references were read loses it at the end. So only the short changes
// need the locks that the intake needs too.
func (d *Dict) GarbageCollect(ctx context.Context, batchSize int) (int64, error) {
	if batchSize <= 0 {
		batchSize = garbageCollectBatchSize
	}
	changes, err := d.garbage(ctx, garbageSQL)
	if err != nil {
		return 0, err
	}
	var total int64
	marked := 0
	for _, step := range []struct{ action, sql string }{
		{"revive", reviveSQL}, {"delete", deleteSQL}, {"mark", markSQL},
	} {
		for _, kind := range garbageCollectedKinds {
			for ids := range slices.Chunk(changes[garbageKey{step.action, kind}], batchSize) {
				n, err := d.changeEntries(ctx, kind, step.sql, ids, step.action == "revive")
				if err != nil {
					return total, err
				}
				switch step.action {
				case "delete":
					total += int64(n)
				case "mark":
					marked += n
				}
			}
		}
	}
	if marked == 0 {
		return total, nil
	}
	if changes, err = d.garbage(ctx, usedAgainSQL); err != nil {
		return total, err
	}
	for key, ids := range changes {
		for ids := range slices.Chunk(ids, batchSize) {
			if _, err := d.changeEntries(ctx, key.kind, reviveSQL, ids, true); err != nil {
				return total, err
			}
		}
	}
	return total, nil
}

type garbageKey struct {
	action string
	kind   Kind
}

// garbage lists the entries whose state has to change.
func (d *Dict) garbage(ctx context.Context, sql string) (map[garbageKey][]int32, error) {
	rows, err := d.pool.Query(ctx, sql)
	if err != nil {
		return nil, fmt.Errorf("dict: find unreferenced entries: %w", err)
	}
	defer rows.Close()
	changes := map[garbageKey][]int32{}
	for rows.Next() {
		var key garbageKey
		var id int32
		if err := rows.Scan(&key.action, &key.kind, &id); err != nil {
			return nil, err
		}
		changes[key] = append(changes[key], id)
	}
	return changes, rows.Err()
}

type deletedEntry struct {
	kind      Kind
	id        int32
	value     string
	firstSite *int32
}

// changeEntries runs a statement on some entries of a kind and brings the
// cache in line with it.
func (d *Dict) changeEntries(ctx context.Context, kind Kind, sql string, ids []int32, revived bool) (int, error) {
	d.kindMu[kind].Lock()
	defer d.kindMu[kind].Unlock()
	entries := make([]deletedEntry, 0, len(ids))
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, dictionaryAdvisoryLockNamespace, int32(kind)); err != nil {
			return fmt.Errorf("dict: lock kind %d: %w", kind, err)
		}
		rows, err := tx.Query(ctx, sql, kind, ids)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			entry := deletedEntry{kind: kind}
			if err := rows.Scan(&entry.id, &entry.value, &entry.firstSite); err != nil {
				return err
			}
			entries = append(entries, entry)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	if revived {
		for _, entry := range entries {
			d.store(kind, entry.id, entry.value, entry.firstSite)
		}
	} else {
		d.mu.Lock()
		for _, entry := range entries {
			delete(d.byValue[kind], entry.value)
			delete(d.byID[kind], entry.id)
			if firstSite, ok := d.firstSiteByID[kind][entry.id]; ok {
				delete(d.firstSiteByID[kind], entry.id)
				if d.siteEntries[kind][firstSite] > 0 {
					d.siteEntries[kind][firstSite]--
				}
			}
		}
		d.mu.Unlock()
		d.admitAgain(kind)
	}
	if sql == deleteSQL {
		d.stored[kind] = max(d.stored[kind]-len(entries), 0)
	}
	d.updateFill(kind)
	return len(entries), nil
}

const (
	reviveSQL = `UPDATE dict SET gc_marked_at=NULL WHERE kind=$1 AND id=ANY($2::integer[]) AND gc_marked_at IS NOT NULL RETURNING id, value, first_site_id`
	deleteSQL = `DELETE FROM dict WHERE kind=$1 AND id=ANY($2::integer[]) AND gc_marked_at < now() - interval '1 day' RETURNING id, value, first_site_id`
	markSQL   = `UPDATE dict SET gc_marked_at=now() WHERE kind=$1 AND id=ANY($2::integer[]) AND gc_marked_at IS NULL RETURNING id, value, first_site_id`
)

// usedAgainSQL lists marked entries of new events. Like garbageSQL it joins the
// distinct references only: a parallel hash of all events needs more shared
// memory than Docker gives a container.
const usedAgainSQL = `
WITH used AS MATERIALIZED (
    SELECT DISTINCT x.kind, x.id FROM events e CROSS JOIN LATERAL (VALUES
        (0, e.path_id), (1, e.referrer_id), (4, e.campaign_id), (5, e.utm_content_id), (6, e.utm_term_id), (7, e.name_id)) x(kind, id)
)
SELECT 'revive', d.kind, d.id
FROM dict d JOIN used u ON u.kind=d.kind AND u.id=d.id
WHERE d.gc_marked_at IS NOT NULL
ORDER BY d.kind, d.id`

// garbageSQL reads each table once, whatever the number of entries is.
const garbageSQL = `
WITH used AS MATERIALIZED (
    SELECT DISTINCT x.kind, x.id FROM events e CROSS JOIN LATERAL (VALUES
        (0, e.path_id), (1, e.referrer_id), (4, e.campaign_id), (5, e.utm_content_id), (6, e.utm_term_id), (7, e.name_id)) x(kind, id)
    UNION
    SELECT DISTINCT x.kind, x.id FROM sessions s CROSS JOIN LATERAL (VALUES
        (0, s.entry_path), (0, s.exit_path), (4, s.campaign_id), (5, s.utm_content_id), (6, s.utm_term_id)) x(kind, id)
    UNION
    SELECT DISTINCT x.kind, x.id FROM sessions_closed s CROSS JOIN LATERAL (VALUES
        (0, s.entry_path), (0, s.exit_path), (4, s.campaign_id), (5, s.utm_content_id), (6, s.utm_term_id)) x(kind, id)
    UNION
    SELECT DISTINCT CASE WHEN code > 0 THEN 0 ELSE 7 END, CASE WHEN code > 0 THEN code >> 2 ELSE -code END
    FROM sessions_closed s CROSS JOIN LATERAL unnest(s.seq) code
    UNION
    SELECT DISTINCT x.kind, x.id FROM custom_closed c CROSS JOIN LATERAL (VALUES
        (0, c.path_id), (0, c.entry_path), (0, c.exit_path), (4, c.campaign_id), (4, c.event_utm_campaign_id),
        (5, c.utm_content_id), (5, c.event_utm_content_id), (6, c.utm_term_id), (6, c.event_utm_term_id), (7, c.name_id)) x(kind, id)
    UNION
    SELECT DISTINCT CASE WHEN dim=18 THEN 4 ELSE 0 END, value_id FROM rollup_day_dim WHERE dim IN (1,7,8,18)
    UNION
    SELECT DISTINCT CASE WHEN dim=18 THEN 4 ELSE 0 END, value_id FROM rollup_month_dim WHERE dim IN (1,7,8,18)
    UNION
    SELECT DISTINCT CASE WHEN dim=18 THEN 4 ELSE 0 END, value_id FROM rollup_block_dim WHERE dim IN (1,7,8,18)
    UNION
    SELECT DISTINCT 0, path_id FROM heatmap_cells
    UNION
    SELECT DISTINCT 0, path_id FROM verified_page_sessions
    UNION
    SELECT DISTINCT 0, path_id FROM verified_page_day
)
SELECT CASE WHEN u.id IS NOT NULL THEN 'revive' WHEN d.gc_marked_at IS NULL THEN 'mark' ELSE 'delete' END, d.kind, d.id
FROM dict d LEFT JOIN used u ON u.kind=d.kind AND u.id=d.id
WHERE d.value <> 'Other'
  -- Leave enough time for admitted IDs queued in the ingest writer to land.
  AND d.created_at < now() - interval '1 day'
  AND d.kind IN (0, 1, 4, 5, 6, 7)
  AND CASE WHEN u.id IS NOT NULL THEN d.gc_marked_at IS NOT NULL
      ELSE d.gc_marked_at IS NULL OR d.gc_marked_at < now() - interval '1 day' END
ORDER BY d.kind, d.id`

func normalize(value string) string {
	value = strings.ToValidUTF8(value, "\uFFFD")
	if len(value) <= maxValueBytes {
		return value
	}
	value = value[:maxValueBytes]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}
