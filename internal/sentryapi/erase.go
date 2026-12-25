package sentryapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/apprelease"
)

const (
	eraseBatch = 500
	erasePause = 10 * time.Millisecond
	// commitLockKey names the advisory lock of an organization's commits and
	// repositories: shared for a request that stores some, exclusive for EraseReleaseData.
	commitLockKey = "app-commits:"
)

// EraseReleaseData removes what erased projects and organizations left behind here:
// releases and deploys that belong only to them, API keys for nothing else, the index rows
// of their uploaded files, and the commits and repositories that no release of the
// organization uses any more. It also takes erased projects out of what they share with
// others. Organizations in which nothing was erased keep all commits and repositories.
//
// It looks at the state only and not at what was erased just now. So it can run at any
// time and as often as wanted, also finds the data of projects that were erased long
// ago, and repeats what an upload stored during an erase. It works in small steps.
func EraseReleaseData(ctx context.Context, pool *pgxpool.Pool) error {
	var sites []int32
	var orgs []int64
	if err := pool.QueryRow(ctx, `select array(select id from sites where erased_at is not null), array(select id from orgs where erased_at is not null)`).Scan(&sites, &orgs); err != nil {
		return fmt.Errorf("list erased projects: %w", err)
	}
	// $1 are the erased projects and $2 the erased organizations. An empty site_ids
	// means every project, so a list must not become empty here.
	const (
		gone   = `(org_id = any($2) or (site_ids <> '{}' and site_ids <@ $1))`
		shared = `(not org_id = any($2) and site_ids && $1 and not site_ids <@ $1)`
		others = `array(select s from unnest(site_ids) with ordinality u(s, n) where s <> all($1) order by n)`
	)
	// A step that fails does not hold up the others: the next run repeats it.
	failed := eraseReleases(ctx, pool, sites, orgs, gone, shared)
	for _, step := range []struct{ table, change, where, then string }{
		{"app_deploys", `delete from app_deploys`, gone, ""},
		{"api_keys", `delete from api_keys`, gone, keyEntry},
		{"app_deploys", `update app_deploys set site_ids = ` + others, shared, ""},
		{"api_keys", `update api_keys set site_ids = ` + others, shared, ""},
		// Sweep deletes uploads that are gone, with their files.
		{"app_artifact_bundles", `update app_artifact_bundles set site_ids = ` + others, shared, ""},
		{"app_dif_uploads", `update app_dif_uploads set site_ids = ` + others, shared, ""},
	} {
		if err := eraseStep(ctx, pool, sites, orgs, step.table, step.change, step.where, step.then); err != nil {
			failed = errors.Join(failed, err)
		}
	}
	for _, table := range []string{"app_artifact_files", "app_debug_files"} {
		for removed := int64(eraseBatch); removed == eraseBatch; {
			tag, err := pool.Exec(ctx, `delete from `+table+` where site_id = any($1)
				and ctid = any(array(select ctid from `+table+` where site_id = any($1) limit $2))`, sites, eraseBatch)
			if err != nil {
				failed = errors.Join(failed, fmt.Errorf("erase from %s: %w", table, err))
				break
			}
			if removed = tag.RowsAffected(); removed > 0 {
				if err := pause(ctx); err != nil {
					return errors.Join(failed, err)
				}
			}
		}
	}
	affected, err := listIDs(ctx, pool, `select id from orgs where id = any($1) union select org_id from sites where id = any($2) order by 1`, orgs, sites)
	if err != nil {
		return errors.Join(failed, fmt.Errorf("list organizations: %w", err))
	}
	return errors.Join(failed, eraseUnusedCommits(ctx, pool, affected))
}

// keyEntry writes an entry to the audit log for each deleted key, without its name.
const keyEntry = ` returning id, org_id) insert into audit_log(org_id, action, target_type, target_id, metadata)
	select org_id, 'api_key.erased', 'api_key', id, '{}' from done`

// eraseStep changes the rows of a table that match where, in batches. With then, the
// change is the start of a statement that goes on with its rows, named done.
func eraseStep(ctx context.Context, pool *pgxpool.Pool, sites []int32, orgs []int64, table, change, where, then string) error {
	ids, err := listIDs(ctx, pool, `select id from `+table+` where `+where, sites, orgs)
	if err != nil {
		return fmt.Errorf("list %s: %w", table, err)
	}
	// The change checks the condition again: an upload can have added a project.
	query := change + ` where ` + where + ` and id = any($3)`
	if then != "" {
		query = `with done as (` + query + then
	}
	if err := inBatches(ctx, ids, func(ids []int64) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if err := lockRows(ctx, tx, table, "id", ids); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, query, sites, orgs, ids)
			return err
		})
	}); err != nil {
		return fmt.Errorf("erase from %s: %w", table, err)
	}
	return nil
}

// lockRows locks the rows of a table whose column has one of the ids, in the order of their
// ID. Two servers can erase at the same time: so they wait for each other and do not
// deadlock.
func lockRows(ctx context.Context, tx pgx.Tx, table, column string, ids []int64) error {
	_, err := tx.Exec(ctx, `select id from `+table+` where `+column+` = any($1) order by id for update`, ids)
	return err
}

// livingDeploy is true for a deploy d that names a project that is not among the erased
// ones, $1.
const livingDeploy = `exists (select 1 from unnest(d.site_ids) s where s <> all($1))`

// eraseReleases removes the releases that match gone, and takes the erased projects out of
// those that match shared. A deploy of a living project can hang on a release that is gone:
// then it moves, or the release stays without its content.
func eraseReleases(ctx context.Context, pool *pgxpool.Pool, sites []int32, orgs []int64, gone, shared string) error {
	remove := func(ids []int64) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			// A deploy that is stored now either is there for the second statement, or it
			// waits for the end and finds no release.
			if err := lockRows(ctx, tx, "app_releases", "id", ids); err != nil {
				return err
			}
			if err := lockRows(ctx, tx, "app_deploys", "release_id", ids); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `delete from app_releases r where `+gone+` and id = any($3)
				and (org_id = any($2) or not exists (select 1 from app_deploys d where d.release_id = r.id and `+livingDeploy+`))`, sites, orgs, ids)
			return err
		})
	}
	ids, err := listIDs(ctx, pool, `select id from app_releases where `+gone, sites, orgs)
	if err != nil {
		return fmt.Errorf("list app_releases: %w", err)
	}
	failed := inBatches(ctx, ids, func(ids []int64) error {
		err := remove(ids)
		if !refused(err) {
			return err
		}
		return oneByOne(ids, func(id int64) error { return remove([]int64{id}) }) // without the one that fails
	})
	for _, step := range []struct {
		where  string
		change func(context.Context, *pgxpool.Pool, []int32, int64) error
	}{
		{gone + ` and not org_id = any($2) and exists (select 1 from app_deploys d where d.release_id = r.id and ` + livingDeploy + `)`, keepDeploys},
		{shared, leaveRelease},
	} {
		ids, err := listIDs(ctx, pool, `select id from app_releases r where `+step.where+` order by id`, sites, orgs)
		if err == nil {
			err = inBatches(ctx, ids, func(ids []int64) error {
				return oneByOne(ids, func(id int64) error { return step.change(ctx, pool, sites, id) })
			})
		}
		failed = errors.Join(failed, err)
	}
	if failed != nil {
		return fmt.Errorf("erase from app_releases: %w", failed)
	}
	return nil
}

// oneByOne calls change for each id. One that fails does not hold up the others; the error
// is the first one, with the number of them.
func oneByOne(ids []int64, change func(int64) error) error {
	var first error
	count := 0
	for _, id := range ids {
		if err := change(id); err != nil {
			if !refused(err) {
				return err
			}
			if count++; first == nil {
				first = fmt.Errorf("release %d: %w", id, err)
			}
		}
	}
	if first != nil {
		return fmt.Errorf("%d failed, first %w", count, first)
	}
	return nil
}

// lockReleases locks the version of a release and all releases of that version. So it stays
// the same which one each project uses. If the release is gone, it does nothing.
func lockReleases(ctx context.Context, tx pgx.Tx, id int64) error {
	// As for the creation of a release: first the version, then the rows.
	var org int64
	var version string
	err := tx.QueryRow(ctx, `select org_id, version from app_releases where id = $1`, id).Scan(&org, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := lockVersion(ctx, tx, org, version); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `select id from app_releases where org_id = $1 and version = $2 order by id for update`, org, version)
	return err
}

// leaveRelease takes the erased projects out of a release that has living ones too. With
// fewer projects it would come before a release that one of the living ones has of its own
// (apprelease.SiteOrder). So only those stay on it that use it now. If there are none, it
// goes like the release of an erased project.
func leaveRelease(ctx context.Context, pool *pgxpool.Pool, sites []int32, id int64) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockReleases(ctx, tx, id); err != nil {
			return err
		}
		var users []int32
		err := tx.QueryRow(ctx, `select array(select u.s from unnest(r.site_ids) with ordinality u(s, n)
				where u.s <> all($1) and `+apprelease.SiteRow("r.org_id", "r.version", "u.s")+` = r.id order by u.n)
			from app_releases r where r.id = $2 and r.site_ids && $1`, sites, id).Scan(&users)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // deleted, or changed by another run
		}
		if err != nil {
			return err
		}
		if len(users) == 0 {
			return emptyRelease(ctx, tx, sites, id)
		}
		_, err = tx.Exec(ctx, `update app_releases set site_ids = $2 where id = $1`, id, users)
		return err
	})
}

// keepDeploys takes the content of erased projects out of a release that has deploys of
// living ones.
func keepDeploys(ctx context.Context, pool *pgxpool.Pool, sites []int32, id int64) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockReleases(ctx, tx, id); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `select id from app_releases where id = $2 and site_ids <> '{}' and site_ids <@ $1`, sites, id).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // deleted, or used by another project by now
		}
		if err != nil {
			return err
		}
		return emptyRelease(ctx, tx, sites, id)
	})
}

// emptyRelease removes a release that no living project uses, except for the deploys that
// name one. Such a deploy moves to the release that one of its projects has for the version.
// The others stay on this row, which then belongs to their projects and is empty. So no
// project gets a second release, or sees the commits of another. The caller has locked the
// releases of the version.
func emptyRelease(ctx context.Context, tx pgx.Tx, sites []int32, id int64) error {
	if err := lockRows(ctx, tx, "app_deploys", "release_id", []int64{id}); err != nil {
		return err
	}
	for _, statement := range []string{
		`delete from app_deploys d where release_id = $2 and not ` + livingDeploy,
		`update app_deploys set release_id = other.id from (
			select d.id as deploy, (select id from app_releases o where o.org_id = r.org_id and o.version = r.version and o.id <> r.id
				and (o.site_ids = '{}' or exists (select 1 from unnest(d.site_ids) s where s <> all($1) and s = any(o.site_ids)))
				order by ` + apprelease.SiteOrder + ` limit 1) as id
			from app_deploys d join app_releases r on r.id = d.release_id where r.id = $2) other
			where app_deploys.id = other.deploy and other.id is not null`,
		`delete from app_release_commits where release_id = $2 and $1::int[] is not null`,
		`delete from app_release_refs where release_id = $2 and $1::int[] is not null`,
		`delete from app_releases r where id = $2 and $1::int[] is not null and not exists (select 1 from app_deploys where release_id = $2)`,
		`update app_releases set url = '', ref = '', status = 'open', date_started = null, date_released = null,
			site_ids = array(select distinct s from app_deploys d, unnest(d.site_ids) s where d.release_id = $2 and s <> all($1) order by s) where id = $2`,
	} {
		if _, err := tx.Exec(ctx, statement, sites, id); err != nil {
			return err
		}
	}
	return nil
}

// eraseUnusedCommits removes commits without a release and repositories without a commit
// from these organizations. Only uploads of commits create repositories here, so none of
// them was set up by a person. A request that stores commits holds the lock of the
// organization, so each step sees all of its links or none of its commits.
func eraseUnusedCommits(ctx context.Context, pool *pgxpool.Pool, affected []int64) error {
	var failed error
	for _, step := range []struct{ table, unused string }{
		{"app_commits", `not exists (select 1 from app_release_commits l where l.commit_id = t.id)`},
		{"app_repositories", `not exists (select 1 from app_commits c where c.repository_id = t.id)`},
	} {
		orgs, err := listIDs(ctx, pool, `select distinct org_id from `+step.table+` t where org_id = any($1) and `+step.unused, affected)
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("list unused %s: %w", step.table, err))
			continue
		}
		for _, org := range orgs {
			if err := eraseUnused(ctx, pool, org, step.table, step.unused); err != nil {
				failed = errors.Join(failed, fmt.Errorf("erase unused %s of organization %d: %w", step.table, org, err))
			}
		}
	}
	return failed
}

func eraseUnused(ctx context.Context, pool *pgxpool.Pool, org int64, table, unused string) error {
	ids, err := listIDs(ctx, pool, `select id from `+table+` t where org_id = $1 and `+unused, org)
	if err != nil {
		return err
	}
	return inBatches(ctx, ids, func(ids []int64) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, fmt.Sprint(commitLockKey, org)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `delete from `+table+` t where id = any($1) and `+unused, ids)
			return err
		})
	})
}

func listIDs(ctx context.Context, pool *pgxpool.Pool, query string, args ...any) ([]int64, error) {
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// inBatches calls change for a part of the ids at a time, with a pause in between. A part
// that PostgreSQL refuses does not hold up the others; the first error is the result.
func inBatches(ctx context.Context, ids []int64, change func([]int64) error) error {
	var first error
	for batch := range slices.Chunk(ids, eraseBatch) {
		if err := change(batch); err != nil {
			if first == nil {
				first = err
			}
			if !refused(err) {
				return first
			}
		}
		if err := pause(ctx); err != nil {
			return errors.Join(first, err)
		}
	}
	return first
}

// refused is true if PostgreSQL answered with an error, so the next statement can work. If
// not, the connection or the time is over.
func refused(err error) bool {
	var answer *pgconn.PgError
	return errors.As(err, &answer)
}

func pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(erasePause):
		return nil
	}
}
