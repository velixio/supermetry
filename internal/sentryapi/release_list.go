package sentryapi

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/apprelease"
)

const (
	defaultReleasePage = 100
	maxReleasePage     = 100
)

// listOrgReleases serves GET /organizations/{org}/releases/. sentry-cli 4.x
// lists one project's releases with ?project=<id>.
func (h *Handler) listOrgReleases(w http.ResponseWriter, r *http.Request, c *call) {
	var siteID int32
	if ids := r.URL.Query()["project"]; len(ids) == 1 {
		if n, err := strconv.ParseInt(ids[0], 10, 32); err == nil && n > 0 {
			siteID = int32(n)
		}
	}
	h.listReleases(w, r, c, siteID)
}

// listProjectReleases serves GET /projects/{org}/{project}/releases/: the
// project's releases plus the org-wide ones, one for each version.
func (h *Handler) listProjectReleases(w http.ResponseWriter, r *http.Request, c *call) {
	site, ok := h.findSite(c.orgID, r.PathValue("project"))
	if !ok || !c.canUseSites([]int32{site.ID}) {
		notFound(w)
		return
	}
	h.listReleases(w, r, c, site.ID)
}

// listReleases pages releases newest-created first. The cursor is the id of
// the last row of the previous page. siteID filters to one project (0: none).
func (h *Handler) listReleases(w http.ResponseWriter, r *http.Request, c *call, siteID int32) {
	q := r.URL.Query()
	perPage := defaultReleasePage
	if v := q.Get("per_page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			writeDetail(w, http.StatusBadRequest, "invalid per_page")
			return
		}
		perPage = min(max(n, 1), maxReleasePage)
	}
	var cursor int64 // 0: first page
	if v := q.Get("cursor"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			writeDetail(w, http.StatusBadRequest, "invalid cursor")
			return
		}
		cursor = n
	}
	var restrict any // nil: no key restriction
	if c.principal.SiteIDs != nil {
		restrict = c.principal.SiteIDs
	}
	var project any
	if siteID != 0 {
		project = siteID
	}
	var rels []releaseRow
	err := pgx.BeginFunc(r.Context(), h.deps.Pool, func(tx pgx.Tx) error {
		// PostgreSQL overestimates the subquery and would compile this query, which takes
		// several times as long as running it.
		if _, err := tx.Exec(r.Context(), `set local jit = off`); err != nil {
			return err
		}
		rows, err := tx.Query(r.Context(), `
		select `+releaseColumns+` from app_releases rel
		where org_id = $1
		  and ($2::bigint = 0 or id < $2::bigint)
		  and ($3::text = '' or position(lower($3) in lower(version)) > 0)
		  and ($4::int is null or site_ids = '{}' or $4 = any(site_ids))
		  and ($4::int is null or id = `+apprelease.SiteRow("rel.org_id", "rel.version", "$4::int")+`)
		  and ($5::int[] is null or (site_ids <> '{}' and site_ids <@ $5))
		order by id desc limit $6`,
			c.orgID, cursor, q.Get("query"), project, restrict, perPage+1)
		if err != nil {
			return err
		}
		rels, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (rel releaseRow, err error) {
			err = rel.scan(row)
			return rel, err
		})
		return err
	})
	if err != nil {
		serverError(w, r, err)
		return
	}
	more := len(rels) > perPage
	if more {
		rels = rels[:perPage]
	}
	out := make([]map[string]any, 0, len(rels))
	for _, rel := range rels {
		out = append(out, h.releaseJSON(r.Context(), c, rel))
	}
	next := ""
	if len(rels) > 0 {
		next = strconv.FormatInt(rels[len(rels)-1].id, 10)
	}
	w.Header().Set("Link", releaseLink(r, "previous", false, "")+", "+releaseLink(r, "next", more, next))
	writeJSON(w, r, http.StatusOK, out)
}

// releaseLink formats one Sentry-style pagination Link entry.
func releaseLink(r *http.Request, rel string, results bool, cursor string) string {
	u := *r.URL
	q := u.Query()
	if cursor != "" {
		q.Set("cursor", cursor)
	} else {
		q.Del("cursor")
	}
	u.RawQuery = q.Encode()
	var b strings.Builder
	b.WriteString("<" + (&url.URL{Path: u.Path, RawQuery: u.RawQuery}).String() + ">; rel=\"" + rel + "\"; results=\"" + strconv.FormatBool(results) + "\"")
	b.WriteString("; cursor=\"" + cursor + "\"")
	return b.String()
}

// deleteRelease removes a release and, by cascade, its deploys. Events keep
// their release text (decision 2b-D3).
func (h *Handler) deleteRelease(w http.ResponseWriter, r *http.Request, c *call) {
	err := pgx.BeginFunc(r.Context(), h.deps.Pool, func(tx pgx.Tx) error {
		rel, err := h.selectRelease(r.Context(), tx, c, r.PathValue("version"), nil, ownRelease, "for update")
		if err != nil {
			return err
		}
		_, err = tx.Exec(r.Context(), `delete from app_releases where id=$1`, rel.id)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		notFound(w)
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
