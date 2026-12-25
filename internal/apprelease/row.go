package apprelease

import "fmt"

// Several rows of app_releases can have one version: a token limited to some
// projects gets a release of its own if it may not use the one that exists. The
// functions here are the only place that decides which row counts.

// SiteOrder puts the row of a project first: one that names the project before one
// for the whole organization, then the one with the fewest projects, then the oldest.
const SiteOrder = `site_ids = '{}', cardinality(site_ids), id`

// SiteRow is an SQL expression with the id of the release row that a project uses
// for a version, or null. The arguments are SQL expressions, not values; columns
// among them need the name of their table.
func SiteRow(org, version, site string) string {
	return fmt.Sprintf(`(select id from app_releases
where org_id = %s and version = %s and (site_ids = '{}' or %s = any(site_ids))
order by `+SiteOrder+` limit 1)`, org, version, site)
}

// DeployApplies is the SQL condition that a deploy d of the release row r applies
// to a project: the deploy names the project, or it names none and the project uses
// that row.
func DeployApplies(site string) string {
	return `(case when cardinality(d.site_ids) > 0 then ` + site + ` = any(d.site_ids) else r.id = ` + SiteRow("r.org_id", "r.version", site) + ` end)`
}

// KeyRow is the SQL condition and order that pick the row an API key works with.
// keySites and projects are SQL expressions of type int[]: what the key is limited
// to (null: nothing) and the projects that the request names (null: none).
//
// The key uses a row only if it may use all projects of it; with shared, one of
// them is enough, but a row of its own comes first. If the request names projects,
// it gets the row that has all of them, else one that has some, in the order of
// SiteRow. If it names none, it gets the row of the whole organization, else the one
// with the most projects, then the oldest. So the same request always gets the same
// row.
func KeyRow(keySites, projects string, shared bool) (where, order string) {
	covers, own := "<@", ""
	if shared {
		covers, own = "&&", fmt.Sprintf("case when %[1]s is not null then not site_ids <@ %[1]s end, ", keySites)
	}
	where = fmt.Sprintf(`(%[1]s is null or (site_ids <> '{}' and site_ids %[3]s %[1]s))
and (%[2]s is null or site_ids = '{}' or site_ids && %[2]s)`, keySites, projects, covers)
	order = own + fmt.Sprintf(`case when %[1]s is null then site_ids <> '{}' else not site_ids @> %[1]s end,
case when %[1]s is null then -cardinality(site_ids) end, `, projects) + SiteOrder
	return where, order
}
