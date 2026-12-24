package sentryapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxReleaseBody    = 8 << 20 // release PUT only; patch sets are large
	maxCommitsPerPut  = 5000
	maxPathsPerCommit = 1000   // further ones are left out; suspect commits read no more
	maxPathsPerPut    = 100000 // the same for all commits together, which start with the newest
	maxCommitMessage  = 2000
	maxPathLen        = 1024
	maxPathBytes      = 2600 // an index entry of app_commit_files holds at most 2,704 bytes
	maxRepoNameLen    = 200
	maxAuthorNameLen  = 200
	maxAuthorEmailLen = 320
	maxRefsPerPut     = 100
	maxCommitsListed  = 1000
	defaultRepoName   = "unknown"
	defaultChangeType = "M"
)

var shaRE = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

type patchEntry struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

// patchSet is the list of files a commit changed. A list that is too long must not make
// the whole request fail, so it keeps the first files that can be stored, each path once:
// up to maxPathsPerCommit and one more, which tells normalizeCommits that there are too
// many. A path that is too long is left out, not cut: a cut one names another file.
type patchSet []patchEntry

func (s *patchSet) UnmarshalJSON(b []byte) error {
	*s = nil
	dec := json.NewDecoder(bytes.NewReader(b))
	if start, err := dec.Token(); err != nil || start == nil {
		return err
	} else if start != json.Delim('[') {
		return errors.New("patch_set is not a list")
	}
	seen := map[string]bool{}
	for dec.More() && len(*s) <= maxPathsPerCommit {
		var p patchEntry
		if err := dec.Decode(&p); err != nil {
			return err
		}
		p.Path = cleanText(p.Path)
		if p.Path == "" || len(p.Path) > maxPathBytes || utf8.RuneCountInString(p.Path) > maxPathLen || seen[p.Path] {
			continue
		}
		seen[p.Path] = true
		if p.Type != "A" && p.Type != "D" {
			p.Type = defaultChangeType
		}
		*s = append(*s, p)
	}
	return nil
}

// commitBody is one entry of the release PUT `commits` list, shaped like the
// commits sentry-cli collects from local git.
type commitBody struct {
	ID          string     `json:"id"`
	Repository  string     `json:"repository"`
	Message     string     `json:"message"`
	AuthorName  string     `json:"author_name"`
	AuthorEmail string     `json:"author_email"`
	Timestamp   *time.Time `json:"timestamp"`
	PatchSet    patchSet   `json:"patch_set"`
}

type refBody struct {
	Repository     string `json:"repository"`
	Commit         string `json:"commit"`
	PreviousCommit string `json:"previousCommit"`
}

// clip shortens s to at most n runes.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// cleanText drops NUL bytes, which text columns cannot hold.
func cleanText(s string) string { return strings.ReplaceAll(s, "\x00", "") }

// normalizeCommits validates a commit list and returns it deduplicated by
// (repository, sha) in payload order, with over-long text clipped. The string
// result is a 400 detail, empty when the list is acceptable.
func normalizeCommits(in []commitBody) ([]commitBody, string) {
	if len(in) > maxCommitsPerPut {
		return nil, "too many commits"
	}
	type key struct{ repo, sha string }
	seen := make(map[key]bool, len(in))
	out := make([]commitBody, 0, len(in))
	room := maxPathsPerPut
	for i, c := range in {
		c.ID = strings.ToLower(strings.TrimSpace(c.ID))
		if !shaRE.MatchString(c.ID) {
			return nil, "invalid commit id"
		}
		c.Repository = cleanText(strings.TrimSpace(c.Repository))
		if c.Repository == "" {
			c.Repository = defaultRepoName
		}
		if utf8.RuneCountInString(c.Repository) > maxRepoNameLen {
			return nil, "repository name is too long"
		}
		c.Message = clip(cleanText(c.Message), maxCommitMessage)
		c.AuthorName = clip(cleanText(c.AuthorName), maxAuthorNameLen)
		c.AuthorEmail = clip(cleanText(c.AuthorEmail), maxAuthorEmailLen)
		k := key{c.Repository, c.ID}
		if seen[k] {
			continue
		}
		seen[k] = true
		// Without a commit before it, the oldest one of a list can come with every file of the
		// repository. It did not change them, so it must not become a suspect for them.
		if len(c.PatchSet) > maxPathsPerCommit && i == len(in)-1 {
			c.PatchSet = nil
		}
		c.PatchSet = c.PatchSet[:min(len(c.PatchSet), maxPathsPerCommit, room)]
		room -= len(c.PatchSet)
		out = append(out, c)
	}
	return out, ""
}

func normalizeRefs(in []refBody) ([]refBody, string) {
	if len(in) > maxRefsPerPut {
		return nil, "too many refs"
	}
	seen := map[string]bool{}
	out := make([]refBody, 0, len(in))
	for _, r := range in {
		r.Repository = cleanText(strings.TrimSpace(r.Repository))
		r.Commit = strings.ToLower(strings.TrimSpace(r.Commit))
		r.PreviousCommit = strings.ToLower(strings.TrimSpace(r.PreviousCommit))
		if r.Repository == "" || utf8.RuneCountInString(r.Repository) > maxRepoNameLen {
			return nil, "invalid ref repository"
		}
		if !shaRE.MatchString(r.Commit) || (r.PreviousCommit != "" && !shaRE.MatchString(r.PreviousCommit)) {
			return nil, "invalid ref commit"
		}
		if !seen[r.Repository] {
			seen[r.Repository] = true
			out = append(out, r)
		}
	}
	return out, ""
}

// replaceReleaseCommits makes commits the release's commit list in one
// transaction. Commits are upserted by (repository, sha) so releases share
// them; links, not commit rows, are replaced. A nil commits slice leaves the
// links alone, as does a nil refs slice for the refs.
func replaceReleaseCommits(ctx context.Context, pool *pgxpool.Pool, orgID, releaseID int64, commits []commitBody, setCommits bool, refs []refBody, setRefs bool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if setCommits {
		if err := writeCommits(ctx, tx, orgID, releaseID, commits); err != nil {
			return err
		}
	}
	if setRefs {
		if _, err := tx.Exec(ctx, `delete from app_release_refs where release_id=$1`, releaseID); err != nil {
			return err
		}
		for _, r := range refs {
			if _, err := tx.Exec(ctx, `insert into app_release_refs(release_id, repository, commit_sha, previous_sha) values ($1,$2,$3,nullif($4,''))`,
				releaseID, r.Repository, r.Commit, r.PreviousCommit); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

func writeCommits(ctx context.Context, tx pgx.Tx, orgID, releaseID int64, commits []commitBody) error {
	if _, err := tx.Exec(ctx, `delete from app_release_commits where release_id=$1`, releaseID); err != nil {
		return err
	}
	if len(commits) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		create temporary table tmp_release_commits (repo text, sha text, message text, author_name text, author_email text, committed_at timestamptz, position int) on commit drop;
		create temporary table tmp_release_files (repo text, sha text, path text, change text) on commit drop`); err != nil {
		return err
	}
	var commitRows, fileRows [][]any
	for i, c := range commits {
		var at any
		if c.Timestamp != nil {
			at = *c.Timestamp
		}
		commitRows = append(commitRows, []any{c.Repository, c.ID, c.Message, c.AuthorName, c.AuthorEmail, at, i})
		for _, p := range c.PatchSet {
			fileRows = append(fileRows, []any{c.Repository, c.ID, p.Path, p.Type})
		}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"tmp_release_commits"}, []string{"repo", "sha", "message", "author_name", "author_email", "committed_at", "position"}, pgx.CopyFromRows(commitRows)); err != nil {
		return err
	}
	if len(fileRows) > 0 {
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"tmp_release_files"}, []string{"repo", "sha", "path", "change"}, pgx.CopyFromRows(fileRows)); err != nil {
			return err
		}
	}
	steps := []string{
		`insert into app_repositories(org_id, name) select distinct $1::bigint, repo from tmp_release_commits on conflict (org_id, name) do nothing`,
		`insert into app_commits(org_id, repository_id, sha, message, author_name, author_email, committed_at)
		 select $1, r.id, t.sha, t.message, t.author_name, t.author_email, t.committed_at
		 from tmp_release_commits t join app_repositories r on r.org_id=$1 and r.name=t.repo
		 on conflict (repository_id, sha) do update set committed_at=excluded.committed_at
		   where app_commits.committed_at is null`,
		`insert into app_commit_files(commit_id, path, change)
		 select c.id, f.path, f.change
		 from tmp_release_files f join app_repositories r on r.org_id=$1 and r.name=f.repo
		 join app_commits c on c.repository_id=r.id and c.sha=f.sha
		 on conflict (commit_id, path) do nothing`,
		`insert into app_release_commits(release_id, commit_id, position)
		 select $2, c.id, t.position
		 from tmp_release_commits t join app_repositories r on r.org_id=$1 and r.name=t.repo
		 join app_commits c on c.repository_id=r.id and c.sha=t.sha`,
	}
	for i, q := range steps {
		args := []any{orgID}
		if i == 3 {
			args = append(args, releaseID)
		}
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			return fmt.Errorf("write commits step %d: %w", i, err)
		}
	}
	return nil
}

// commitJSON is one commit in a release summary.
type commitJSON struct {
	ID          string         `json:"id"`
	Message     string         `json:"message"`
	DateCreated any            `json:"dateCreated"`
	Repository  map[string]any `json:"repository"`
}

// releaseCommitSummary returns the commit count and newest commit (position 0).
func (h *Handler) releaseCommitSummary(ctx context.Context, releaseID int64) (count int, last *commitJSON, err error) {
	var sha, message, repo string
	var at *time.Time
	err = h.deps.Pool.QueryRow(ctx, `
		select (select count(*) from app_release_commits where release_id=$1),
		       c.sha, c.message, c.committed_at, r.name
		from app_release_commits rc
		join app_commits c on c.id=rc.commit_id
		join app_repositories r on r.id=c.repository_id
		where rc.release_id=$1
		order by rc.position limit 1`, releaseID).Scan(&count, &sha, &message, &at, &repo)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	return count, &commitJSON{ID: sha, Message: message, DateCreated: formatTime(at), Repository: map[string]any{"name": repo}}, nil
}

// listCommits serves GET /releases/{version}/commits/.
func (h *Handler) listCommits(w http.ResponseWriter, r *http.Request, c *call) {
	rel, ok := h.release(w, r, c, nil, ownRelease)
	if !ok {
		return
	}
	rows, err := h.deps.Pool.Query(r.Context(), `
		select c.sha, c.message, c.committed_at, c.author_name, c.author_email, r.name
		from app_release_commits rc
		join app_commits c on c.id=rc.commit_id
		join app_repositories r on r.id=c.repository_id
		where rc.release_id=$1
		order by rc.position limit $2`, rel.id, maxCommitsListed)
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var sha, message, name, email, repo string
		var at *time.Time
		if err := rows.Scan(&sha, &message, &at, &name, &email, &repo); err != nil {
			serverError(w, r, err)
			return
		}
		out = append(out, map[string]any{
			"id": sha, "message": message, "dateCreated": formatTime(at),
			"author": map[string]any{"name": name, "email": email}, "repository": map[string]any{"name": repo},
		})
	}
	if rows.Err() != nil {
		serverError(w, r, rows.Err())
		return
	}
	writeJSON(w, r, http.StatusOK, out)
}

// previousWithCommits serves GET /releases/{version}/previous-with-commits/:
// the newest older release of the org that shares a site with this one (or is
// org-wide) and has commits. sentry-cli reads 404 as "no previous release".
func (h *Handler) previousWithCommits(w http.ResponseWriter, r *http.Request, c *call) {
	rel, ok := h.release(w, r, c, nil, ownRelease)
	if !ok {
		return
	}
	var restrict any // nil: no key restriction
	if c.principal.SiteIDs != nil {
		restrict = c.principal.SiteIDs
	}
	var version string
	var created time.Time
	var id int64
	err := h.deps.Pool.QueryRow(r.Context(), `
		select p.id, p.version, p.date_created
		from app_releases p
		where p.org_id=$1 and (p.date_created, p.id) < ($2, $3) and p.version <> $6
		  and (cardinality(p.site_ids)=0 or coalesce(cardinality($4::int[]),0)=0 or p.site_ids && $4::int[])
		  and ($5::int[] is null or (cardinality(p.site_ids)>0 and p.site_ids <@ $5::int[]))
		  and exists (select 1 from app_release_commits rc where rc.release_id=p.id)
		order by p.date_created desc, p.id desc limit 1`,
		c.orgID, rel.dateCreated, rel.id, rel.siteIDs, restrict, rel.version).Scan(&id, &version, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		notFound(w)
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	_, last, err := h.releaseCommitSummary(r.Context(), id)
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"version": version, "dateCreated": created.UTC().Format(time.RFC3339Nano), "lastCommit": last})
}
