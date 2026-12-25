package sentryapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/apprelease"
	"supermetry/internal/platform/authz"
	"supermetry/internal/sites"
)

type releaseBody struct {
	Version      string      `json:"version"`
	Projects     projectList `json:"projects"`
	URL          *string     `json:"url"`
	Ref          *string     `json:"ref"`
	DateReleased *time.Time  `json:"dateReleased"`
	DateStarted  *time.Time  `json:"dateStarted"`
	Status       *string     `json:"status"`
	Commits      *commitList `json:"commits"`
	Refs         *refList    `json:"refs"`
}

// validate checks the optional fields shared by create and update.
func (b releaseBody) validate() string {
	if b.Status != nil && *b.Status != "open" && *b.Status != "archived" {
		return "status must be open or archived"
	}
	if b.Ref != nil && len(*b.Ref) > 200 {
		return "ref is too long"
	}
	if b.URL != nil && len(*b.URL) > 8<<10 {
		return "url is too long"
	}
	for _, text := range []*string{b.Ref, b.URL} {
		if text != nil && !storable(*text) {
			return "ref and url must not contain NUL characters"
		}
	}
	return ""
}

type releaseRow struct {
	id           int64
	version      string
	siteIDs      []int32
	url          string
	ref          string
	status       string
	dateCreated  time.Time
	dateReleased *time.Time
	dateStarted  *time.Time
}

const releaseColumns = `id, version, site_ids, url, ref, status, date_created, date_released, date_started`

func (r *releaseRow) scan(row pgx.Row) error {
	return row.Scan(&r.id, &r.version, &r.siteIDs, &r.url, &r.ref, &r.status, &r.dateCreated, &r.dateReleased, &r.dateStarted)
}

func formatTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// visibleSites is the release's own sites, or every app site of the org when
// it is org-wide, narrowed to the key's site restriction.
func (h *Handler) visibleSites(c *call, rel releaseRow) []int32 {
	ids := slices.Clone(rel.siteIDs)
	if len(ids) == 0 && h.deps.Sites != nil {
		for _, s := range h.deps.Sites.All() {
			if s.OrgID == c.orgID && s.Kind == sites.KindApp {
				ids = append(ids, s.ID)
			}
		}
	}
	if c.principal.SiteIDs != nil {
		ids = slices.DeleteFunc(ids, func(id int32) bool { return !slices.Contains(c.principal.SiteIDs, id) })
	}
	return ids
}

func (h *Handler) releaseJSON(ctx context.Context, c *call, rel releaseRow) map[string]any {
	var deploys int
	var lastDeploy any
	_ = h.deps.Pool.QueryRow(ctx, `select count(*) from app_deploys where release_id=$1`, rel.id).Scan(&deploys)
	if deploys > 0 {
		var id int64
		var env, name string
		var started, finished *time.Time
		err := h.deps.Pool.QueryRow(ctx, `select id, environment, name, date_started, date_finished from app_deploys where release_id=$1 order by id desc limit 1`, rel.id).Scan(&id, &env, &name, &started, &finished)
		if err == nil {
			lastDeploy = map[string]any{"id": strconv.FormatInt(id, 10), "environment": env, "name": nilIfEmpty(name), "dateStarted": formatTime(started), "dateFinished": formatTime(finished)}
		}
	}
	// One aggregate over the release's visible sites; the (site_id, first_release) index backs it.
	var newGroups int
	var firstEvent, lastEvent *time.Time
	if visible := h.visibleSites(c, rel); len(visible) > 0 {
		_ = h.deps.Pool.QueryRow(ctx, `select count(*), min(first_seen), max(last_seen) from app_issues where first_release=$1 and site_id = any($2)`, rel.version, visible).Scan(&newGroups, &firstEvent, &lastEvent)
	}
	commitCount, lastCommit, _ := h.releaseCommitSummary(ctx, rel.id)
	projects := []map[string]any{}
	for _, id := range rel.siteIDs {
		if s, ok := h.deps.Sites.Site(id); ok && s.OrgID == c.orgID {
			projects = append(projects, map[string]any{"id": id, "slug": s.PublicID, "name": s.PublicID})
		}
	}
	out := map[string]any{
		"version": rel.version, "shortVersion": rel.version, "ref": nilIfEmpty(rel.ref), "url": nilIfEmpty(rel.url),
		"dateCreated": rel.dateCreated.UTC().Format(time.RFC3339Nano), "dateReleased": formatTime(rel.dateReleased), "dateStarted": formatTime(rel.dateStarted),
		"status": rel.status, "commitCount": commitCount, "deployCount": deploys, "newGroups": newGroups,
		"firstEvent": formatTime(firstEvent), "lastEvent": formatTime(lastEvent), "lastDeploy": lastDeploy,
		"authors": []any{}, "projects": projects,
	}
	if lastCommit != nil {
		out["lastCommit"] = lastCommit
	}
	return out
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

const (
	ownRelease    = false // the key may use every project of the release
	sharedRelease = true  // one project is enough
)

// findRelease reads the release that a request means by its version: several can
// have the same one, see apprelease.KeyRow. projects are the ones that the request
// names, if any. On a project route the release belongs to that project or to the
// whole organization. pgx.ErrNoRows also stands for a release that the key may not
// use, so that callers answer 404 and do not reveal it.
func (h *Handler) findRelease(ctx context.Context, q rowQuerier, c *call, version string, projects []int32, shared bool) (releaseRow, error) {
	return h.selectRelease(ctx, q, c, version, projects, shared, "")
}

const lockForChange = "for no key update"

// selectRelease is findRelease with a locking clause. PostgreSQL checks the condition
// again if it had to wait for the lock and the release was changed in the meantime.
func (h *Handler) selectRelease(ctx context.Context, q rowQuerier, c *call, version string, projects []int32, shared bool, lock string) (releaseRow, error) {
	if projects == nil && c.site != 0 {
		projects = []int32{c.site}
	}
	where, order := apprelease.KeyRow("$3::int[]", "$4::int[]", shared)
	var rel releaseRow
	err := rel.scan(q.QueryRow(ctx, `select `+releaseColumns+` from app_releases
where org_id=$1 and version=$2 and `+where+` order by `+order+` limit 1 `+lock, c.orgID, version, c.principal.SiteIDs, projects))
	return rel, err
}

// release answers 404 or 500 itself, with ok false, when there is no release.
func (h *Handler) release(w http.ResponseWriter, r *http.Request, c *call, projects []int32, shared bool) (rel releaseRow, ok bool) {
	rel, err := h.findRelease(r.Context(), h.deps.Pool, c, r.PathValue("version"), projects, shared)
	if errors.Is(err, pgx.ErrNoRows) {
		notFound(w)
		return rel, false
	}
	if err != nil {
		serverError(w, r, err)
		return rel, false
	}
	return rel, true
}

// addSites is the SQL value of site_ids with the projects in param added. A
// release of the whole organization stays one.
func addSites(param string) string {
	return `case when site_ids = '{}' then site_ids
			else site_ids || array(select distinct id from unnest(` + param + `::int[]) id where not id = any(site_ids)) end`
}

// lockVersion lets only one transaction at a time decide which releases a version has.
func lockVersion(ctx context.Context, tx pgx.Tx, orgID int64, version string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, fmt.Sprintf("app-release:%d:%s", orgID, version))
	return err
}

// createOrReuse returns the release that the request means or creates it. If none has
// the named projects, it is the one that the request would mean without them; only
// the project of a project route is added to that one. Requests for one version run
// one after the other, so that they do not create it twice; the lock is the first one
// of the transaction. The release is locked too, because other requests change it
// without that lock.
func (h *Handler) createOrReuse(ctx context.Context, c *call, body releaseBody, siteIDs, named []int32) (rel releaseRow, created bool, err error) {
	tx, err := h.deps.Pool.Begin(ctx)
	if err != nil {
		return rel, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockVersion(ctx, tx, c.orgID, body.Version); err != nil {
		return rel, false, err
	}
	rel, err = h.selectRelease(ctx, tx, c, body.Version, named, ownRelease, lockForChange)
	if errors.Is(err, pgx.ErrNoRows) && named != nil {
		org := *c
		org.site = 0
		rel, err = h.selectRelease(ctx, tx, &org, body.Version, nil, ownRelease, lockForChange)
	}
	if err == nil {
		var add []int32
		if c.site != 0 {
			add = []int32{c.site}
		}
		// sentry-cli archive and restore POST the release again with a status.
		err = rel.scan(tx.QueryRow(ctx, `update app_releases set site_ids = `+addSites("$2")+`, status = coalesce($3, status) where id=$1 returning `+releaseColumns,
			rel.id, add, body.Status))
	} else if errors.Is(err, pgx.ErrNoRows) {
		created = true
		err = rel.scan(tx.QueryRow(ctx, `
			insert into app_releases(org_id, version, site_ids, url, ref, status, date_released, date_started)
			values ($1, $2, coalesce($3::int[], '{}'), coalesce($4, ''), coalesce($5, ''), coalesce($6, 'open'), $7, $8) returning `+releaseColumns,
			c.orgID, body.Version, siteIDs, body.URL, body.Ref, body.Status, body.DateReleased, body.DateStarted))
	}
	if err != nil {
		return rel, false, err
	}
	return rel, created, tx.Commit(ctx)
}

func (h *Handler) createRelease(w http.ResponseWriter, r *http.Request, c *call) {
	var body releaseBody
	if !readJSON(w, r, &body) {
		return
	}
	if body.Version == "" || len(body.Version) > apprelease.MaxLength || !storable(body.Version) {
		writeDetail(w, http.StatusBadRequest, "version is required")
		return
	}
	if msg := body.validate(); msg != "" {
		writeDetail(w, http.StatusBadRequest, msg)
		return
	}
	if c.site != 0 { // the path names a project
		body.Projects = append(body.Projects, strconv.Itoa(int(c.site)))
	}
	siteIDs, perr := h.resolveProjects(c, body.Projects)
	if perr != nil {
		writeDetail(w, perr.status, perr.detail)
		return
	}
	var named []int32
	if len(body.Projects) > 0 { // without a list, siteIDs are all of the key's
		named = siteIDs
	}
	rel, created, err := h.createOrReuse(r.Context(), c, body, siteIDs, named)
	if err != nil {
		serverError(w, r, err)
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusAlreadyReported // 208: the release already existed
	}
	writeJSON(w, r, status, h.releaseJSON(r.Context(), c, rel))
}

func (h *Handler) getRelease(w http.ResponseWriter, r *http.Request, c *call) {
	rel, ok := h.release(w, r, c, nil, ownRelease)
	if !ok {
		return
	}
	writeJSON(w, r, http.StatusOK, h.releaseJSON(r.Context(), c, rel))
}

func (h *Handler) updateRelease(w http.ResponseWriter, r *http.Request, c *call) {
	var body releaseBody
	if !h.readRelease(w, r, c, &body) {
		return
	}
	if msg := body.validate(); msg != "" {
		writeDetail(w, http.StatusBadRequest, msg)
		return
	}
	var commits []commitBody
	var refs []refBody
	if body.Commits != nil {
		var msg string
		if commits, msg = normalizeCommits(*body.Commits); msg != "" {
			writeDetail(w, http.StatusBadRequest, msg)
			return
		}
	}
	if body.Refs != nil {
		var msg string
		if refs, msg = normalizeRefs(*body.Refs); msg != "" {
			writeDetail(w, http.StatusBadRequest, msg)
			return
		}
	}
	var siteIDs []int32
	if len(body.Projects) > 0 { // without a list, resolveProjects answers with all of the key's
		var perr *projectError
		if siteIDs, perr = h.resolveProjects(c, body.Projects); perr != nil {
			writeDetail(w, perr.status, perr.detail)
			return
		}
	}
	var rel releaseRow
	err := pgx.BeginFunc(r.Context(), h.deps.Pool, func(tx pgx.Tx) error {
		// The release stays as it was found until the end.
		err := pgx.ErrNoRows
		if siteIDs != nil && c.site == 0 {
			rel, err = h.selectRelease(r.Context(), tx, c, r.PathValue("version"), siteIDs, ownRelease, lockForChange)
		}
		if errors.Is(err, pgx.ErrNoRows) { // no release has these projects yet
			rel, err = h.selectRelease(r.Context(), tx, c, r.PathValue("version"), nil, ownRelease, lockForChange)
		}
		if err != nil {
			return err
		}
		// A release of the whole organization stays one.
		if err := rel.scan(tx.QueryRow(r.Context(), `update app_releases set
			site_ids = `+addSites("$2")+`,
			url = coalesce($3, url), date_released = coalesce($4, date_released), date_started = coalesce($5, date_started),
			ref = coalesce($6, ref), status = coalesce($7, status)
			where id = $1 returning `+releaseColumns, rel.id, siteIDs, body.URL, body.DateReleased, body.DateStarted, body.Ref, body.Status)); err != nil {
			return err
		}
		return replaceReleaseCommits(r.Context(), tx, c.orgID, rel.id, commits, body.Commits != nil, refs, body.Refs != nil)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		notFound(w)
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, h.releaseJSON(r.Context(), c, rel))
}

type deployBody struct {
	Environment  string      `json:"environment"`
	Name         string      `json:"name"`
	URL          string      `json:"url"`
	DateStarted  *time.Time  `json:"dateStarted"`
	DateFinished *time.Time  `json:"dateFinished"`
	Projects     projectList `json:"projects"`
}

func deployJSON(id int64, environment, name, url string, started, finished, created *time.Time) map[string]any {
	format := func(t *time.Time) any {
		if t == nil {
			return nil
		}
		return t.UTC().Format(time.RFC3339Nano)
	}
	return map[string]any{
		"id": strconv.FormatInt(id, 10), "environment": environment, "name": nilIfEmpty(name), "url": nilIfEmpty(url),
		"dateStarted": format(started), "dateFinished": format(finished), "dateCreated": format(created),
	}
}

// deploySites is the project list of a deploy that names none: the release's
// projects, narrowed to the key's restriction.
func deploySites(c *call, rel releaseRow) []int32 {
	ids := slices.Clone(rel.siteIDs)
	if c.principal.SiteIDs == nil {
		return ids
	}
	return slices.DeleteFunc(ids, func(id int32) bool { return !authz.Can(c.principal, authz.ActionReleasesWrite, id) })
}

func (h *Handler) createDeploy(w http.ResponseWriter, r *http.Request, c *call) {
	var body deployBody
	if !readJSON(w, r, &body) {
		return
	}
	if body.Environment == "" || len(body.Environment) > 64 || len(body.Name) > 200 || len(body.URL) > 2000 {
		writeDetail(w, http.StatusBadRequest, "environment is required")
		return
	}
	if !storable(body.Environment, body.Name, body.URL) {
		writeDetail(w, http.StatusBadRequest, "environment, name and url must not contain NUL characters")
		return
	}
	var named []int32
	if len(body.Projects) > 0 {
		var perr *projectError
		if named, perr = h.resolveProjects(c, body.Projects); perr != nil {
			writeDetail(w, perr.status, perr.detail)
			return
		}
	}
	rel, err := h.findRelease(r.Context(), h.deps.Pool, c, r.PathValue("version"), named, sharedRelease)
	if errors.Is(err, pgx.ErrNoRows) && named != nil { // no release has these projects
		rel, err = h.findRelease(r.Context(), h.deps.Pool, c, r.PathValue("version"), nil, sharedRelease)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		notFound(w)
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	siteIDs := named
	if named == nil {
		siteIDs = deploySites(c, rel)
	}
	if siteIDs == nil {
		siteIDs = []int32{}
	}
	var id int64
	var created time.Time
	err = h.deps.Pool.QueryRow(r.Context(), `insert into app_deploys(release_id, org_id, site_ids, environment, name, url, date_started, date_finished) values ($1,$2,$3,$4,$5,$6,$7,$8) returning id, date_created`,
		rel.id, c.orgID, siteIDs, body.Environment, body.Name, body.URL, body.DateStarted, body.DateFinished).Scan(&id, &created)
	var gone *pgconn.PgError
	if errors.As(err, &gone) && gone.Code == "23503" { // the release was deleted just now
		notFound(w)
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusCreated, deployJSON(id, body.Environment, body.Name, body.URL, body.DateStarted, body.DateFinished, &created))
}

func (h *Handler) listDeploys(w http.ResponseWriter, r *http.Request, c *call) {
	rel, ok := h.release(w, r, c, nil, sharedRelease)
	if !ok {
		return
	}
	var restrict any // nil: no key restriction
	if c.principal.SiteIDs != nil {
		restrict = c.principal.SiteIDs
	}
	rows, err := h.deps.Pool.Query(r.Context(), `select d.id, d.environment, d.name, d.url, d.date_started, d.date_finished, d.date_created
from app_deploys d join app_releases r on r.id=d.release_id
where d.release_id=$1 and ($2::int[] is null or case when cardinality(d.site_ids)>0 then d.site_ids else r.site_ids end && $2::int[])
order by d.id desc limit 100`, rel.id, restrict)
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var env, name, url string
		var started, finished *time.Time
		var created time.Time
		if err := rows.Scan(&id, &env, &name, &url, &started, &finished, &created); err != nil {
			serverError(w, r, err)
			return
		}
		out = append(out, deployJSON(id, env, name, url, started, finished, &created))
	}
	if rows.Err() != nil {
		serverError(w, r, rows.Err())
		return
	}
	writeJSON(w, r, http.StatusOK, out)
}
