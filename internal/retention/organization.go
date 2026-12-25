package retention

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func ofOrg(table string) siteRows { return siteRows{table: table, where: `org_id = any($1)`} }

func ofOrgParent(table, key, parent string) siteRows {
	return siteRows{table: table, where: key + ` in (select id from ` + parent + ` where org_id = any($1))`}
}

// eraseOrgFirst are the rows that give access to an organization or to other services.
// What refers to a row comes before it, so that no delete cascades to many rows.
var eraseOrgFirst = []siteRows{
	ofOrg("api_keys"),
	ofOrg("memberships"),
	ofOrg("invitations"),
	ofOrgParent("export_runs", "schedule_id", "export_schedules"),
	ofOrgParent("export_schedule_progress", "schedule_id", "export_schedules"),
	ofOrg("export_schedules"),
	ofOrg("import_ga4_states"),
	ofOrgParent("import_pulls", "ga4_connection_id", "import_ga4_connections"),
	ofOrg("import_ga4_connections"),
	ofOrg("integration_oauth_states"),
	ofOrg("integration_connections"),
	ofOrgParent("github_star_alert_channels", "repo_id", "github_star_repos"),
	ofOrg("notification_channels"),
}

// eraseOrgLast is everything else of an organization. The releases, commits and uploads
// are not here: package sentryapi erases them, with their files.
var eraseOrgLast = []siteRows{
	ofOrgParent("github_star_events", "repo_id", "github_star_repos"),
	ofOrgParent("github_star_snapshots", "repo_id", "github_star_repos"),
	ofOrgParent("github_star_erasures", "repo_id", "github_star_repos"),
	ofOrgParent("github_star_state", "repo_id", "github_star_repos"),
	ofOrgParent("github_star_alert_log", "repo_id", "github_star_repos"),
	ofOrgParent("github_star_alert_settings", "repo_id", "github_star_repos"),
	ofOrgParent("github_star_alert_state", "repo_id", "github_star_repos"),
	ofOrgParent("github_trending_sightings", "repo_id", "github_star_repos"),
	ofOrgParent("github_star_annotations", "repo_id", "github_star_repos"),
	ofOrg("github_star_repos"),
	ofOrg("notification_templates"),
	ofOrg("notification_settings"),
	ofOrg("alert_delivery_log"),
	{table: "deletion_notice_sends", where: `target_type = 'org' and target_id = any($1)`},
	blankAudit(`org_id = any($1)`),
	blankAudit(`org_id is null and target_type = 'organization' and target_id = any($1)`), // of instance admins
}

// blankAudit takes the details out of entries of the audit log that can name a person, a
// project or anything else: all text. Numbers, such as IDs, yes and no, and the date of
// the erase stay, as do the action, its target and its time.
func blankAudit(entries string) siteRows {
	const blank = `coalesce((select jsonb_object_agg(d.key, d.value) from jsonb_each(metadata) d
		where jsonb_typeof(d.value) in ('number', 'boolean') or d.key = 'erased_at'
		or jsonb_typeof(d.value) = 'array' and not jsonb_path_exists(d.value, 'strict $[*] ? (@.type() != "number")')), '{}')`
	return siteRows{table: "audit_log", where: entries + ` and metadata <> ` + blank, set: `metadata = ` + blank}
}

// EraseOrganizations removes everything of deleted organizations whose projects are
// erased, in bounded batches, access first. The users stay, and so do the entries of the
// audit log, without names: they also say which keys were deleted. A table that cannot be erased does not hold up the others.
func EraseOrganizations(ctx context.Context, pool *pgxpool.Pool, orgIDs []int64, batch int, pause time.Duration) error {
	var failed error
	for _, statement := range []string{
		`with done as (delete from api_keys where org_id = any($1) returning id, org_id)
		insert into audit_log(org_id, action, target_type, target_id, metadata) select org_id, 'api_key.erased', 'api_key', id, '{}' from done`,
		// The history of a repository can be long, so its token goes before it.
		`update github_star_repos set enabled = false, token_enc = null where org_id = any($1) and (enabled or token_enc is not null)`,
	} {
		if _, err := pool.Exec(ctx, statement, orgIDs); err != nil {
			failed = errors.Join(failed, fmt.Errorf("erase the access of organizations: %w", err))
		}
	}
	return errors.Join(failed, eraseRows(ctx, pool, slices.Concat(eraseOrgFirst, eraseOrgLast), orgIDs, batch, pause))
}

// OrganizationsWithLeftovers lists the erased organizations that still have a row or their
// name: an earlier release erased them, or something was written during the erase. A
// deleted organization that waits for its erase is never among them. It looks at those that
// were erased before a time, or at the others, because it reads each table for each of them.
func OrganizationsWithLeftovers(ctx context.Context, pool *pgxpool.Pool, before time.Time, old bool) ([]int64, error) {
	var left strings.Builder
	for _, rows := range slices.Concat(eraseOrgFirst, eraseOrgLast) {
		fmt.Fprintf(&left, " or exists (select 1 from %s where %s)", pgx.Identifier{rows.table}.Sanitize(), strings.ReplaceAll(rows.where, "any($1)", "o.id"))
	}
	rows, err := pool.Query(ctx, `select o.id from orgs o where o.deleted_at is not null and o.erased_at is not null and (o.erased_at < $1) = $2
		and (o.name <> 'Erased organization'`+left.String()+`) order by o.id`, before, old)
	if err != nil {
		return nil, fmt.Errorf("list organizations with leftovers: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("list organizations with leftovers: %w", err)
	}
	return ids, nil
}
