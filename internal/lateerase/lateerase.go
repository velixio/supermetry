// Package lateerase compares rows of App Monitoring that are stored long after their
// arrival with the erasures of people. An erasure looks for its rows for two minutes, so
// it finds by itself what is stored sooner.
//
// A writer takes Lock first in its transaction, then calls Find with its late rows, and
// then writes. An erasure calls Wait before each pass. So a row is either stored before
// the pass, which finds it, or it is compared with the request of that erasure.
package lateerase

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// After is the age from which rows are compared. It is well below the two minutes
	// between an erasure's request and its last pass.
	After = time.Minute
	// ClockSkew is how much the clocks of a server and of the database may differ.
	ClockSkew = 10 * time.Second

	// waitLimit ends a pass that a writer holds up; the erasure tries again.
	waitLimit = 10 * time.Second

	lockID = 7469007
	// pairLockClass is the first key of the locks of LockEvents and LockReports; the second
	// one is the project. Locks with two keys are not in the list of holdersSQL.
	pairLockClass = 7469008
)

// TxOptions are for the transactions of writers. An administrator can set another default for
// the isolation, with which Find would not see a request that is newer than the transaction.
var TxOptions = pgx.TxOptions{IsoLevel: pgx.ReadCommitted}

// LockSQL is the expression that Lock selects, for a writer that has a statement to add it to.
var LockSQL = `pg_advisory_xact_lock_shared(` + strconv.Itoa(lockID) + `)`

// Lock makes erasures wait for the end of the transaction. It does not read anything.
func Lock(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select `+LockSQL); err != nil {
		return fmt.Errorf("lock for erasures: %w", err)
	}
	return nil
}

// LockEvents and LockReports are for late events that are stored without their details, and
// for late reports, which look for the event that they are about. A transaction of one kind
// does not see what an open one of the other kind stores, so the two take turns for each
// project: the second one sees what the first one has stored. LockEvents comes before the
// statement that deletes the reports, LockReports before those that look for requests and
// events. Each has to be a statement of its own, because a statement does not see what was
// committed while it waited (see TxOptions).
//
// Reports do not wait for each other, and nothing else takes these locks. The wait ends with
// ctx; then the write is done again.
//
// The order of the locks is: Lock, then these, once in a transaction and for all of its
// projects, by ascending ID, then tables and rows. So these locks add no deadlock: whoever
// waits here holds only Lock, which nobody asks for exclusively, and those of projects with
// lower IDs, whose waiters hold nothing that it needs. Wait holds nothing while it waits, and
// partitions are created before, in transactions of their own, which do not take these locks.
func LockEvents(ctx context.Context, tx pgx.Tx, projects []int32) error {
	return lockPairs(ctx, tx, "pg_advisory_xact_lock", projects)
}

// LockReports is described at LockEvents.
func LockReports(ctx context.Context, tx pgx.Tx, projects []int32) error {
	return lockPairs(ctx, tx, "pg_advisory_xact_lock_shared", projects)
}

func lockPairs(ctx context.Context, tx pgx.Tx, lock string, projects []int32) error {
	projects = slices.Clone(projects)
	slices.Sort(projects)
	projects = slices.Compact(projects)
	if len(projects) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `select `+lock+`($1::int,project) from unnest($2::int[]) as project`, pairLockClass, projects); err != nil {
		return fmt.Errorf("lock late events and reports: %w", err)
	}
	return nil
}

// holdersSQL selects the transactions that hold Lock in this database. A lock with a single
// key is listed with its upper half as classid, its lower half as objid and objsubid 1. Every
// role sees all rows of pg_locks, without superuser or a grant.
var holdersSQL = `select coalesce(array_agg(virtualtransaction),'{}') from pg_locks
where locktype='advisory' and classid=0 and objid=` + strconv.Itoa(lockID) + ` and objsubid=1 and granted
  and database=(select oid from pg_database where datname=current_database())`

// Wait returns when the transactions that hold Lock now have ended, or fails after a short
// time. The request of the erasure must be committed before. Then no writer misses it:
//   - One that holds Lock when the list is read is waited for, so the pass finds its rows:
//     PostgreSQL shows a commit to others before it releases the locks.
//   - One that is not in the list gets Lock later. It compares its rows in a statement after
//     that, which sees what was committed before the statement (see TxOptions), and so the
//     request, also if its transaction began long before.
//
// Wait does not ask for the lock itself, because writers that come meanwhile would queue
// behind it. The list names transactions, not connections, so the next transaction of a
// connection is not waited for. Locks in other databases do not count. A writer must not use
// PREPARE TRANSACTION: a prepared transaction keeps the lock under another name. The pool must
// be of the primary: a replica does not list the writers there.
func Wait(ctx context.Context, pool *pgxpool.Pool) error {
	var holders []string
	if err := pool.QueryRow(ctx, holdersSQL).Scan(&holders); err != nil {
		return fmt.Errorf("find rows that are being stored: %w", err)
	}
	limit := time.Now().Add(waitLimit)
	for pause := 10 * time.Millisecond; len(holders) > 0; pause = min(2*pause, 500*time.Millisecond) {
		if time.Now().After(limit) {
			return fmt.Errorf("rows are still being stored after %s, by %d transactions", waitLimit, len(holders))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
		if err := pool.QueryRow(ctx, holdersSQL+` and virtualtransaction=any($1)`, holders).Scan(&holders); err != nil {
			return fmt.Errorf("wait for rows that are being stored: %w", err)
		}
	}
	return nil
}

// Both clocks, for tests. The monotonic one can stand still while the server is suspended,
// the other one can be set back.
var (
	monotonicSince = time.Since
	wallSince      = func(at time.Time) time.Duration { return time.Now().Round(0).Sub(at.Round(0)) }
)

// Late reports whether a row that arrived at received has to be compared, which is so if
// one of the clocks says it. A row without a time is late.
func Late(received time.Time) bool {
	return max(monotonicSince(received), wallSince(received)) >= After
}

// Row is what names people in a row. The hashes are those that the row is stored with.
type Row struct {
	Site      int32
	Received  time.Time
	User      []byte
	Install   []byte
	InstallID string // instead of Install, for a writer that does not have the project's secret
	// Website and Profile are of a report that a linked website passed on: the website and
	// the ID of its profile.
	Website int32
	Profile string
}

// Erased says which erasures cover a row.
type Erased struct {
	User        bool // the erasure of the user
	Install     bool // the erasure of the install
	InstallHash bool // the erasure of a user whose hash is the one of the install
	Profile     bool // the erasure of the website's profile
}

// Content reports whether what the person wrote or did goes, and not only their name.
func (e Erased) Content() bool { return e.User || e.Install }

// Any reports whether something covers the row.
func (e Erased) Any() bool { return e != Erased{} }

// The erasure of a user is about what arrived before the request. That of an install or a
// profile takes everything until its end; a failed one is about what came before it. The
// requests are joined, not looked up for each row: after an outage there can be thousands
// of both.
const findSQL = `
with late as materialized (
  select * from unnest($1::int[],$2::timestamptz[],$3::bytea[],$4::bytea[],$5::int[],$6::bytea[])
    with ordinality as late(site_id,received,user_hash,install_hash,website,profile,n)
), users as materialized (
  select r.site_id,r.created_at+$7::bigint*interval '1 second' as until,hash.of_user,hash.of_logs
  from app_erasure_requests r cross join lateral (
    select r.user_hash as of_user,null::bytea as of_logs union all select null,unnest(r.log_hashes)) hash
  where r.site_id=any($1) and r.created_at+$7::bigint*interval '1 second'>=(select min(received) from late)
), profiles as materialized (
  select r.site_id,r.external_hash,ended.until from profile_erasure_requests r
  cross join lateral (select coalesce(r.completed_at,case when r.status='failed' then r.created_at+$7::bigint*interval '1 second' else 'infinity' end) as until) ended
  where (r.site_id=any($1) or r.site_id=any($5)) and ended.until>=(select min(received) from late)
)
select late.n,'user' from late join users r on r.site_id=late.site_id and r.of_user=late.user_hash and late.received<=r.until
union
select late.n,'user' from late join users r on r.site_id=late.site_id and r.of_logs=late.user_hash and late.received<=r.until
union
select late.n,'install hash' from late join users r on r.site_id=late.site_id and r.of_user=late.install_hash and late.received<=r.until
union
select late.n,'install' from late join profiles r on r.site_id=late.site_id
  and r.external_hash=sha256(convert_to('i:'||encode(late.install_hash,'hex'),'UTF8')) and late.received<=r.until
union
select late.n,'profile' from late join profiles r on r.site_id=late.website and r.external_hash=late.profile and late.received<=r.until`

// Find returns which erasures cover the rows, in their order. If it fails, the rows must
// not be stored.
func Find(ctx context.Context, tx pgx.Tx, rows []Row) ([]Erased, error) {
	found := make([]Erased, len(rows))
	if len(rows) == 0 {
		return found, nil
	}
	secrets, err := secretsOf(ctx, tx, rows)
	if err != nil {
		return nil, err
	}
	n := len(rows)
	projects, websites := make([]int32, n), make([]int32, n)
	received := make([]time.Time, n)
	users, installs, profiles := make([][]byte, n), make([][]byte, n), make([][]byte, n)
	for i, row := range rows {
		projects[i], websites[i], received[i] = row.Site, row.Website, row.Received
		users[i], installs[i] = orNull(row.User), orNull(row.Install)
		if secret := secrets[row.Site]; row.InstallID != "" && secret != nil {
			mac := hmac.New(sha256.New, secret)
			mac.Write([]byte(row.InstallID))
			installs[i] = mac.Sum(nil)
		}
		if row.Website != 0 && row.Profile != "" {
			sum := sha256.Sum256([]byte(row.Profile))
			profiles[i] = sum[:]
		}
	}
	hits, err := tx.Query(ctx, findSQL, projects, received, users, installs, websites, profiles, int64(ClockSkew/time.Second))
	if err != nil {
		return nil, fmt.Errorf("compare late rows with erasures: %w", err)
	}
	var row int
	var by string
	if _, err := pgx.ForEachRow(hits, []any{&row, &by}, func() error {
		switch e := &found[row-1]; by {
		case "user":
			e.User = true
		case "install":
			e.Install = true
		case "install hash":
			e.InstallHash = true
		case "profile":
			e.Profile = true
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("compare late rows with erasures: %w", err)
	}
	return found, nil
}

// Asked returns which kinds of erasure, of any user or install of the project, cover what
// arrived at the time: User and Install. It is for rows that do not say whom they are about.
func Asked(ctx context.Context, tx pgx.Tx, projects []int32, received []time.Time) ([]Erased, error) {
	return askedUntil(ctx, tx, `coalesce(r.completed_at,case when r.status='failed' then r.created_at+$3::bigint*interval '1 second' else 'infinity' end)`, projects, received)
}

// AskedAfter is Asked for what arrived before the request, also for the erasure of an install.
func AskedAfter(ctx context.Context, tx pgx.Tx, projects []int32, received []time.Time) ([]Erased, error) {
	return askedUntil(ctx, tx, `r.created_at+$3::bigint*interval '1 second'`, projects, received)
}

func askedUntil(ctx context.Context, tx pgx.Tx, installsUntil string, projects []int32, received []time.Time) ([]Erased, error) {
	asked := make([]Erased, len(projects))
	found, err := tx.Query(ctx, `
select late.n,
  exists(select from app_erasure_requests r where r.site_id=late.site_id and late.received<=r.created_at+$3::bigint*interval '1 second'),
  exists(select from profile_erasure_requests r where r.site_id=late.site_id and late.received<=`+installsUntil+`)
from unnest($1::int[],$2::timestamptz[]) with ordinality as late(site_id,received,n)`,
		projects, received, int64(ClockSkew/time.Second))
	if err != nil {
		return nil, fmt.Errorf("find erasures since late rows: %w", err)
	}
	var n int
	var user, install bool
	if _, err := pgx.ForEachRow(found, []any{&n, &user, &install}, func() error {
		asked[n-1] = Erased{User: user, Install: install}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("find erasures since late rows: %w", err)
	}
	return asked, nil
}

func orNull(hash []byte) []byte {
	if len(hash) == 0 {
		return nil
	}
	return hash
}

// secretsOf reads the hash secrets of the projects whose rows have an install ID. A
// project without one has no hash that a request could name.
func secretsOf(ctx context.Context, tx pgx.Tx, rows []Row) (map[int32][]byte, error) {
	var projects []int32
	for _, row := range rows {
		if row.InstallID != "" {
			projects = append(projects, row.Site)
		}
	}
	if len(projects) == 0 {
		return nil, nil
	}
	secrets := map[int32][]byte{}
	found, err := tx.Query(ctx, `select site_id,secret from app_hash_secrets where site_id=any($1)`, projects)
	if err != nil {
		return nil, fmt.Errorf("read hash secrets for late rows: %w", err)
	}
	var project int32
	var secret []byte
	if _, err := pgx.ForEachRow(found, []any{&project, &secret}, func() error {
		secrets[project] = append([]byte(nil), secret...)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read hash secrets for late rows: %w", err)
	}
	return secrets, nil
}
