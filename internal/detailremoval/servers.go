package detailremoval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
)

const (
	// signEvery is how often a server renews its sign, and signLasts how long one counts.
	signEvery = time.Minute
	signLasts = 10 * time.Minute
	// quietTime without another version, and without a connection that can be of an older
	// server, before single visits are marked or deleted.
	quietTime = 24 * time.Hour
)

// Servers shows this server to the others that use the database, and finds out whether all of
// them know that a day can have only its totals. An older server would show nothing for it.
//
// Servers from before the signs can be seen only by the name of their connections, and only
// while they have one. So each server looks each minute, and what one has seen counts for
// quietTime.
type Servers struct {
	Pool    *pgxpool.Pool
	Version string
	ID      string // another one for each start
	Every   time.Duration
}

// Run renews the sign until ctx ends, then takes it away.
func (s *Servers) Run(ctx context.Context) error {
	every := s.Every
	if every <= 0 {
		every = signEvery
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if err := s.Show(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "the sign of this server was not renewed; until it is, no single visits are removed", "error", err)
		}
		select {
		case <-ctx.Done():
			// The next server does not have to wait for the row to expire. Without the database it does.
			end, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, _ = s.Pool.Exec(end, `delete from server_signs where id=$1`, s.ID)
			return nil
		case <-ticker.C:
		}
	}
}

// Show renews the sign, notes a change of the version, and looks for older servers.
func (s *Servers) Show(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		// The row of the state first, so that servers do this one after the other. A time in the
		// future is of a clock that was wrong.
		if _, err := tx.Exec(ctx, `update server_state set version=$1, older_at=case when older_at>clock_timestamp() then clock_timestamp() else older_at end,
			changed_at=case when version=$1 then least(changed_at,clock_timestamp()) else clock_timestamp() end`, s.Version); err != nil {
			return err
		}
		pooled, err := throughPooler(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into server_signs(id,version,knows,pooled,started_at,seen_at) values ($1,$2,$3,$4,clock_timestamp(),clock_timestamp())
			on conflict (id) do update set seen_at=excluded.seen_at, pooled=excluded.pooled`, s.ID, s.Version, db.Knows, pooled); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from server_signs where not (`+signCountsSQL+`)`, signLasts); err != nil {
			return err
		}
		names, err := olderNames(ctx, tx)
		if err != nil {
			return err
		}
		return noteOlder(ctx, tx, names)
	})
	if err != nil {
		return fmt.Errorf("renew the sign of this server: %w", err)
	}
	return nil
}

// signCountsSQL says of a row of server_signs that its server runs. $1 is signLasts. A row from
// the future is of a clock that was wrong: its server renews it, if there is one.
const signCountsSQL = `seen_at between clock_timestamp()-$1::interval and clock_timestamp()+$1::interval`

// throughPooler says whether a connection pooler is between this server and the database: it
// answers with a process of its own. In transaction mode it gives one connection to several servers,
// and that has the name of the last one that used it. An older server that does
// nothing at that moment is then not seen (tested with PgBouncer 1.25).
func throughPooler(ctx context.Context, tx pgx.Tx) (bool, error) {
	var pid uint32
	err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid)
	return pid != tx.Conn().PgConn().PID(), err
}

func noteOlder(ctx context.Context, tx pgx.Tx, names []string) error {
	if len(names) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `update server_state set older_at=clock_timestamp(), older_names=$1`, names)
	return err
}

// olderNamesSQL has the names of the connections that can be of a server that does not know what
// this one does. The name of all older versions is "supermetry". Behind a connection pooler it
// can be another one or none, so any connection counts whose role could write visits, unless its name says
// that it is a program of PostgreSQL. Any other name can be one that a pooler gave to the connection
// of an older server. A role without the right to read the statistics of others
// sees the name and the role of a connection, but not its type.
const olderNamesSQL = `
select distinct coalesce(application_name,'') from pg_stat_activity
where datname=current_database() and usesysid is not null and coalesce(backend_type,'client backend')='client backend'
  and coalesce(substring(application_name from '^supermetry/([0-9]{1,8})($|[/ ])')::int,0)<$1
  and coalesce(application_name,'') !~ '^(psql|pg_isready|pg_dump|pg_dumpall|pg_restore|pg_amcheck|pg_basebackup|pg_receivewal|pg_recvlogical|clusterdb|reindexdb|vacuumdb|createdb|dropdb|createuser|dropuser)($| - )'
  and (application_name ~ '^supermetry' or coalesce(has_table_privilege(usesysid,'sessions_closed'::regclass,'INSERT'),true))
order by 1`

func olderNames(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, olderNamesSQL, db.Knows)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ServersState is what the servers have noted.
type ServersState struct {
	Version    string // the last one that started or renewed its sign
	ChangedAt  *time.Time
	OlderAt    *time.Time // when a connection was seen that can be of an older server
	OlderNames []string
	Running    int // servers with a sign
	Pooled     int // those of them behind a connection pooler, which can hide an older server

	others, unknowing int // of them with another version, and those that do not know the marks
	recent, older     bool
	now               []string // OlderNames of this moment
}

func readServers(ctx context.Context, tx pgx.Tx, version string) (state ServersState, err error) {
	if err := tx.QueryRow(ctx, `
select coalesce(version,''), changed_at, older_at, older_names,
  coalesce(changed_at>clock_timestamp()-$2::interval,true), coalesce(older_at>clock_timestamp()-$2::interval,false),
  (select count(*) from server_signs where `+signCountsSQL+`),
  (select count(*) from server_signs where `+signCountsSQL+` and pooled),
  (select count(*) from server_signs where `+signCountsSQL+` and version<>$3),
  (select count(*) from server_signs where `+signCountsSQL+` and knows<$4)
from server_state`, signLasts, quietTime, version, db.Knows).Scan(&state.Version, &state.ChangedAt, &state.OlderAt, &state.OlderNames,
		&state.recent, &state.older, &state.Running, &state.Pooled, &state.others, &state.unknowing); err != nil {
		return ServersState{}, fmt.Errorf("read which servers are running: %w", err)
	}
	if state.now, err = olderNames(ctx, tx); err != nil {
		return ServersState{}, fmt.Errorf("read the connections of the database: %w", err)
	}
	return state, nil
}

// Reason says why single visits have to wait for the servers, for Deps.Servers. What cannot be
// known is a reason.
func (s *Servers) Reason(ctx context.Context) (reason Reason, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		state, err := readServers(ctx, tx, s.Version)
		if err != nil {
			return err
		}
		if err := noteOlder(ctx, tx, state.now); err != nil {
			return err
		}
		// Whether names get through to the database at all, also behind a pooler, shows the
		// connection of this moment. And this server has to be among those that are seen.
		var named, shown bool
		if err := tx.QueryRow(ctx, `select coalesce((select application_name like $2||'%' from pg_stat_activity where pid=pg_backend_pid()),false),
			exists (select 1 from server_signs where id=$3 and `+signCountsSQL+`)`, signLasts, db.ApplicationName, s.ID).Scan(&named, &shown); err != nil {
			return fmt.Errorf("read the sign of this server: %w", err)
		}
		pooled, err := throughPooler(ctx, tx)
		if err != nil {
			return err
		}
		switch {
		case !named || !shown || pooled || state.Pooled > 0:
			reason = ServersUnknown
		case state.unknowing > 0 || state.older || len(state.now) > 0:
			reason = OlderServer
		case state.recent || state.others > 0 || state.Version != s.Version:
			reason = UpdateRecent
		}
		return nil
	})
	if err != nil {
		return "", errors.Join(errors.New("check which servers use the database"), err)
	}
	return reason, nil
}

// OlderList names the connections for a person.
func (s ServersState) OlderList() string {
	names := make([]string, len(s.OlderNames))
	for i, name := range s.OlderNames {
		if names[i] = fmt.Sprintf("%q", name); name == "" {
			names[i] = "a program without a name"
		}
	}
	return strings.Join(names, ", ")
}
