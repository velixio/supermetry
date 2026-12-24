// Package rawclass finds the retention classes that hold raw rows of a site.
//
// The tables events and sessions are partitioned by retention class first. A
// query that names the classes opens the partitions of these classes only,
// instead of those of all five. Rows keep the class they were written with, so
// after the retention of a site changes, older rows stay under the old class.
package rawclass

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/querylimit"
)

// A set may name a class without rows, which costs a little time. It must never
// miss one with rows. What this process writes is noted before it is written
// (see Note), so only rows of another process, for example of a server that is
// just being replaced, can go unseen, and for less than twice ttl: the set of a
// site can be made just before the classes with any data are looked up again.
const (
	ttl = 10 * time.Minute
	// A lookup that finds no answer within lookLimit gives all classes, and
	// another one follows after retry.
	lookLimit = 2 * time.Second
	retry     = time.Minute
	// eventsLimit bounds the search in events. That table has no index on the
	// site: without a row of the site, all rows of a class are read.
	eventsLimit = time.Second
)

const allClasses = set(1<<31 - 1)

// set is a set of retention classes, one bit for each.
type set uint32

func bit(class db.RetentionClass) set {
	for i, known := range db.RetentionClasses() {
		if known == class {
			return 1 << i
		}
	}
	return 0
}

func (s set) classes() []int16 {
	var classes []int16
	for i, class := range db.RetentionClasses() {
		if s&(1<<i) != 0 {
			classes = append(classes, int16(class))
		}
	}
	return classes
}

// noted holds, for each site, the classes of the rows that this process wrote
// or is about to write: int32 -> *atomic.Uint32. It serves all databases of the
// process, because a class too many does no harm.
var noted sync.Map

// Note says that a raw row of the site is about to be written with class. Call
// it before a report can see the row.
func Note(siteID int32, class db.RetentionClass) {
	b := uint32(bit(class))
	value, ok := noted.Load(siteID)
	if !ok {
		value, _ = noted.LoadOrStore(siteID, new(atomic.Uint32))
	}
	if classes := value.(*atomic.Uint32); classes.Load()&b != b {
		classes.Or(b)
	}
}

func notedOf(siteID int32) set {
	if value, ok := noted.Load(siteID); ok {
		return set(value.(*atomic.Uint32).Load())
	}
	return 0
}

// Finder remembers the classes of the sites of one database.
type Finder struct {
	pool    *pgxpool.Pool
	flights querylimit.Flights
	places  chan struct{} // lookups at a time, of all sites

	lookLimit, eventsLimit time.Duration

	mu        sync.Mutex
	entries   map[string]entry
	forgotten map[string]uint64 // how often the entry was cleared
}

const storedKey = "stored"

type entry struct {
	classes set
	until   time.Time
}

var finders sync.Map // *pgxpool.Pool -> *Finder

// For returns the Finder that all readers of pool share.
func For(pool *pgxpool.Pool) *Finder {
	if found, ok := finders.Load(pool); ok {
		return found.(*Finder)
	}
	places := 1
	if pool != nil && pool.Config().MaxConns >= 8 {
		places = 2 // most connections stay free for the writer
	}
	found, _ := finders.LoadOrStore(pool, &Finder{
		pool: pool, places: make(chan struct{}, places), lookLimit: lookLimit, eventsLimit: eventsLimit,
		entries: make(map[string]entry), forgotten: make(map[string]uint64),
	})
	return found.(*Finder)
}

// ForgetSite makes the next call for the site look again.
func (f *Finder) ForgetSite(siteID int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, key := range []string{storedKey, siteKey(siteID)} {
		f.forgotten[key]++
		delete(f.entries, key)
	}
}

func siteKey(siteID int32) string { return strconv.Itoa(int(siteID)) }

// Classes lists the classes to read for a site whose setting is current. It is
// never empty. When no site has rows of another class, which is the normal
// case, it does not look for rows of the site. A lookup that is slow or fails
// gives classes too many, so the only error is the end of ctx. It may need a
// connection, so do not call it inside another read.
func (f *Finder) Classes(ctx context.Context, siteID int32, current db.RetentionClass) ([]int16, error) {
	stored, err := f.remembered(ctx, storedKey, f.storedClasses)
	if err != nil {
		return nil, fmt.Errorf("find retention classes with data: %w", err)
	}
	known := bit(current) | notedOf(siteID)
	if stored&^known == 0 {
		return known.classes(), nil
	}
	used, err := f.remembered(ctx, siteKey(siteID), func(ctx context.Context) (set, error) {
		// What is known needs no lookup, but it is remembered: current can change.
		used, err := f.siteClasses(ctx, siteID, stored&^known)
		return known | used, err
	})
	if err != nil {
		return nil, fmt.Errorf("find retention classes of the site: %w", err)
	}
	// Rows may have been written during the lookup.
	return ((known | used | notedOf(siteID)) & (stored | known | notedOf(siteID))).classes(), nil
}

// peek returns the remembered answer, if it is valid, and how often it was
// cleared.
func (f *Finder) peek(key string) (set, uint64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	found := f.entries[key]
	return found.classes, f.forgotten[key], time.Now().Before(found.until)
}

// remembered returns the answer for key while it is valid, or looks it up once
// for all callers. A failed lookup counts as all classes.
func (f *Finder) remembered(ctx context.Context, key string, look func(context.Context) (set, error)) (set, error) {
	classes, forgotten, ok := f.peek(key)
	if ok {
		return classes, nil
	}
	// A lookup takes no place among the reports: it is short, and all of them
	// share it. With the count in the key, nobody joins one from before a change.
	var none *querylimit.Limiter
	loaded, err := f.flights.Do(ctx, none, fmt.Sprintf("%s/%d", key, forgotten), 2*f.lookLimit, func(ctx context.Context) (any, error) {
		if classes, _, ok := f.peek(key); ok {
			return classes, nil
		}
		classes, err := look(ctx)
		valid := ttl
		if err != nil {
			if ctx.Err() != nil { // nobody waits any more
				return set(0), err
			}
			if !querylimit.IsTimeout(err) {
				slog.WarnContext(ctx, "find retention classes failed, reports read all", "error", err)
			}
			classes, valid = allClasses, retry
		}
		f.mu.Lock()
		if f.forgotten[key] == forgotten {
			f.entries[key] = entry{classes: classes, until: time.Now().Add(valid)}
		}
		f.mu.Unlock()
		return classes, nil
	})
	if err != nil {
		return 0, err
	}
	return loaded.(set), nil
}

// storedClasses lists the classes with rows of any site. It asks only for the
// size of each partition's file, which needs no plan over all of them. A file can
// keep its size when its rows are deleted, so a class too many is possible, but
// never one too few. A table that is not found counts as filled.
func (f *Finder) storedClasses(ctx context.Context) (set, error) {
	var parents []string
	var classes []int16
	for _, class := range db.RetentionClasses() {
		for _, table := range []string{"events", "sessions"} {
			parents = append(parents, db.RawParentName(table, class))
			classes = append(classes, int16(class))
		}
	}
	var found set
	err := f.apart(ctx, func(ctx context.Context, conn *pgx.Conn) error {
		rows, err := conn.Query(ctx, `
select distinct parent.class
from unnest($1::text[], $2::int2[]) parent(name, class)
left join pg_inherits i on i.inhparent=to_regclass(parent.name)
where pg_relation_size(i.inhrelid)>0 or to_regclass(parent.name) is null`, parents, classes)
		if err != nil {
			return err
		}
		var class int16
		_, err = pgx.ForEachRow(rows, []any{&class}, func() error {
			found |= bit(db.RetentionClass(class))
			return nil
		})
		return err
	})
	return found, err
}

// siteClasses lists those of the classes that hold rows of the site.
func (f *Finder) siteClasses(ctx context.Context, siteID int32, among set) (set, error) {
	var found set
	err := f.apart(ctx, func(ctx context.Context, conn *pgx.Conn) error {
		// One statement for each class, so that only its partitions are locked at
		// a time. Nearly every event has a visit of its class, and sessions has an
		// index on the site.
		for _, class := range among.classes() {
			var used bool
			if err := conn.QueryRow(ctx, `select exists (select 1 from sessions where site_id=$1 and retention_class=$2)`, siteID, class).Scan(&used); err != nil {
				return err
			}
			if used {
				found |= bit(db.RetentionClass(class))
			}
		}
		end := time.Now().Add(f.eventsLimit)
		for _, class := range (among &^ found).classes() {
			var used bool
			_, err := conn.Exec(ctx, `select set_config('statement_timeout',$1,false)`, strconv.FormatInt(max(1, time.Until(end).Milliseconds()), 10))
			if err == nil {
				err = conn.QueryRow(ctx, `select exists (select 1 from events where site_id=$1 and retention_class=$2)`, siteID, class).Scan(&used)
			}
			if querylimit.IsTimeout(err) && ctx.Err() == nil {
				found |= among // it stays unknown, which is as good as an answer
				return nil
			}
			if err != nil {
				return err
			}
			if used {
				found |= bit(db.RetentionClass(class))
			}
		}
		return nil
	})
	return found, err
}

// apart runs a lookup on a connection that is closed afterwards. A lookup opens
// every partition of a class, and a connection keeps what it learned about each
// of them in memory. The pool opens another one when it needs it.
func (f *Finder) apart(ctx context.Context, fn func(context.Context, *pgx.Conn) error) error {
	ctx, cancel := context.WithTimeout(ctx, f.lookLimit)
	defer cancel()
	select {
	case f.places <- struct{}{}:
		defer func() { <-f.places }()
	case <-ctx.Done():
		return ctx.Err()
	}
	conn, err := f.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer func() {
		// After the limit the connection is closed already.
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		_ = conn.Conn().Close(closing)
		cancel()
		conn.Release()
	}()
	// The server stops by itself, also when nobody listens any more.
	if _, err := conn.Exec(ctx, `select set_config('statement_timeout',$1,false)`, strconv.FormatInt(f.lookLimit.Milliseconds(), 10)); err != nil {
		return err
	}
	return fn(ctx, conn.Conn())
}
