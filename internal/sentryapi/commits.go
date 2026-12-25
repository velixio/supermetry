package sentryapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	// Release PUT only. sentry-cli sends every file of a commit, and the oldest commit of a
	// repository has all its files: at about 80 bytes each this is enough for 400,000.
	maxReleaseBody    = 32 << 20
	maxCommitsPerPut  = 5000
	maxPathsPerCommit = 1000   // further ones are left out; suspect commits read no more
	maxPathsRead      = 20000  // of one commit, with the ones that cannot be stored
	maxPathsPerPut    = 100000 // the same for all commits together, which start with the newest
	maxCommitMessage  = 2000
	maxPathLen        = 1024
	maxPathBytes      = 2600 // an index entry of app_commit_files holds at most 2,704 bytes
	maxSHALen         = 64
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
	seen := map[string]bool{}
	read := 0
	return eachElement(b, func(entry []byte) (bool, error) {
		var p patchEntry
		if err := json.Unmarshal(entry, &p); err != nil {
			return false, err
		}
		read++
		p.Path = cleanText(p.Path)
		if p.Path != "" && len(p.Path) <= maxPathBytes && utf8.RuneCountInString(p.Path) <= maxPathLen && !seen[p.Path] {
			seen[p.Path] = true
			if p.Type != "A" && p.Type != "D" {
				p.Type = defaultChangeType
			}
			*s = append(*s, p)
		}
		return len(*s) <= maxPathsPerCommit && read < maxPathsRead, nil
	})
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

// commitList is the `commits` list. Of one that is too long, it keeps one commit more than
// allowed, so that normalizeCommits can refuse it. Once there are enough files, the older
// commits keep none.
type commitList []commitBody

func (l *commitList) UnmarshalJSON(b []byte) error {
	*l = commitList{}
	files := 0
	return eachElement(b, func(entry []byte) (bool, error) {
		var c commitBody
		if err := json.Unmarshal(entry, &c); err != nil {
			return false, err
		}
		if files >= maxPathsPerPut {
			c.PatchSet = nil
		}
		files += len(c.PatchSet)
		c.shorten()
		*l = append(*l, c)
		return len(*l) <= maxCommitsPerPut, nil
	})
}

// refList is the `refs` list; as commitList, it keeps at most one too many.
type refList []refBody

func (l *refList) UnmarshalJSON(b []byte) error {
	*l = refList{}
	return eachElement(b, func(entry []byte) (bool, error) {
		var r refBody
		if err := json.Unmarshal(entry, &r); err != nil {
			return false, err
		}
		r.shorten()
		*l = append(*l, r)
		return len(*l) <= maxRefsPerPut, nil
	})
}

type refBody struct {
	Repository     string `json:"repository"`
	Commit         string `json:"commit"`
	PreviousCommit string `json:"previousCommit"`
}

// shorten cleans and clips the texts. An ID and a repository that are too long stay so by
// one character, and are refused later. A second call could cut that one off, if it is a
// space.
func (c *commitBody) shorten() {
	c.ID = shortSHA(c.ID)
	c.Repository = shortRepo(c.Repository)
	c.Message = short(cleanText(c.Message), maxCommitMessage)
	c.AuthorName = short(cleanText(c.AuthorName), maxAuthorNameLen)
	c.AuthorEmail = short(cleanText(c.AuthorEmail), maxAuthorEmailLen)
}

func (r *refBody) shorten() {
	r.Repository = shortRepo(r.Repository)
	r.Commit = shortSHA(r.Commit)
	r.PreviousCommit = shortSHA(r.PreviousCommit)
}

func shortSHA(s string) string {
	return strings.ToLower(short(strings.TrimSpace(s), maxSHALen+1))
}

func shortRepo(s string) string {
	return short(strings.TrimSpace(cleanText(s)), maxRepoNameLen+1)
}

// short is clip with a copy, so that the rest of the text does not stay in memory.
func short(s string, n int) string { return strings.Clone(clip(s, n)) }

// clip shortens s to at most n runes.
func clip(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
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
	for i, c := range in { // with the texts of shorten
		if !shaRE.MatchString(c.ID) {
			return nil, "invalid commit id"
		}
		if c.Repository == "" {
			c.Repository = defaultRepoName
		}
		if utf8.RuneCountInString(c.Repository) > maxRepoNameLen {
			return nil, "repository name is too long"
		}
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
	for _, r := range in { // with the texts of shorten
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

// replaceReleaseCommits makes commits the release's commit list. The caller holds a lock
// on the release. Releases share commit rows; links, not rows, are replaced. A nil
// commits slice leaves the links alone, as does a nil refs slice for the refs.
func replaceReleaseCommits(ctx context.Context, tx pgx.Tx, orgID, releaseID int64, commits []commitBody, setCommits bool, refs []refBody, setRefs bool) error {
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
	return nil
}

// projectSet names the set of projects of a release, for app_commits.projects.
func projectSet(siteIDs []int32) string {
	if len(siteIDs) == 0 {
		return "all"
	}
	ids := slices.Clone(siteIDs)
	slices.Sort(ids)
	name := strings.Trim(strings.ReplaceAll(fmt.Sprint(slices.Compact(ids)), " ", ","), "[]")
	if len(name) > 64 { // an index holds the name
		return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(name)))
	}
	return name
}

// writeCommits stores the commits and links them to the release.
//
// A commit row belongs to one set of projects, those of the release at the time of the
// upload, and only uploads to releases with exactly that set use or change it. Another
// set gets a row of its own. So no upload can bring details of a commit to a project that
// did not get them from there, or change what another project reads.
//
// A release whose projects change keeps its rows until its next upload. As long as it does,
// a row that it shares with releases of the old set stays as it is: an upload for the old
// set still links the row, but a date or files that the row does not have are lost. There
// is only one row for a set, so they have no other place.
//
// A commit that is sent with nothing but its ID keeps the row that the release already
// shows for it. Rows from before the column have no set: they stay as they are, and other
// uploads do not use them.
func writeCommits(ctx context.Context, tx pgx.Tx, orgID, releaseID int64, commits []commitBody) error {
	if len(commits) == 0 {
		_, err := tx.Exec(ctx, `delete from app_release_commits where release_id=$1`, releaseID)
		return err
	}
	var siteIDs []int32
	if err := tx.QueryRow(ctx, `select site_ids from app_releases where id=$1`, releaseID).Scan(&siteIDs); err != nil {
		return err
	}
	if siteIDs == nil {
		siteIDs = []int32{}
	}
	projects := projectSet(siteIDs)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared(hashtextextended($1, 0))`, fmt.Sprint(commitLockKey, orgID)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		create temporary table tmp_release_commits (repo text, sha text, message text, author_name text, author_email text, committed_at timestamptz, position int, only_id boolean, kept bigint) on commit drop;
		create temporary table tmp_release_files (repo text, sha text, path text, change text) on commit drop`); err != nil {
		return err
	}
	var commitRows, fileRows [][]any
	for i, c := range commits {
		var at any
		if c.Timestamp != nil {
			at = *c.Timestamp
		}
		onlyID := c.Message == "" && c.AuthorName == "" && c.AuthorEmail == "" && c.Timestamp == nil && len(c.PatchSet) == 0
		commitRows = append(commitRows, []any{c.Repository, c.ID, c.Message, c.AuthorName, c.AuthorEmail, at, i, onlyID})
		for _, p := range c.PatchSet {
			fileRows = append(fileRows, []any{c.Repository, c.ID, p.Path, p.Type})
		}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"tmp_release_commits"}, []string{"repo", "sha", "message", "author_name", "author_email", "committed_at", "position", "only_id"}, pgx.CopyFromRows(commitRows)); err != nil {
		return err
	}
	if len(fileRows) > 0 {
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"tmp_release_files"}, []string{"repo", "sha", "path", "change"}, pgx.CopyFromRows(fileRows)); err != nil {
			return err
		}
	}
	// A release with other projects shows the commit too.
	elsewhere := func(commit string) string {
		return `exists (select 1 from app_release_commits l join app_releases rel on rel.id=l.release_id
			where l.commit_id=` + commit + ` and not (rel.site_ids <@ $3::int[] and rel.site_ids @> $3::int[]))`
	}
	// All uploads write in the same order, so parallel ones wait and do not deadlock.
	for i, step := range []struct {
		query string
		args  []any
	}{
		{`update tmp_release_commits t set kept=c.id
		 from app_release_commits l join app_commits c on c.id=l.commit_id join app_repositories r on r.id=c.repository_id
		 where l.release_id=$1 and t.only_id and r.name=t.repo and c.sha=t.sha`, []any{releaseID}},
		{`delete from app_release_commits where release_id=$1`, []any{releaseID}},
		{`insert into app_repositories(org_id, name) select distinct $1::bigint, repo from tmp_release_commits order by repo on conflict (org_id, name) do nothing`, []any{orgID}},
		{`insert into app_commits(org_id, repository_id, sha, projects, message, author_name, author_email, committed_at)
		 select $1, r.id, t.sha, $2, t.message, t.author_name, t.author_email, t.committed_at
		 from tmp_release_commits t join app_repositories r on r.org_id=$1 and r.name=t.repo
		 where t.kept is null
		 order by r.id, t.sha
		 on conflict (repository_id, sha, projects) do update set committed_at=excluded.committed_at
		   where app_commits.committed_at is null and not ` + elsewhere("app_commits.id"), []any{orgID, projects, siteIDs}},
		{`insert into app_commit_files(commit_id, path, change)
		 select c.id, f.path, f.change
		 from tmp_release_files f join app_repositories r on r.org_id=$1 and r.name=f.repo
		 join app_commits c on c.repository_id=r.id and c.sha=f.sha and c.projects=$2
		 where not ` + elsewhere("c.id") + `
		 order by c.id, f.path
		 on conflict (commit_id, path) do nothing`, []any{orgID, projects, siteIDs}},
		{`insert into app_release_commits(release_id, commit_id, position)
		 select $3, c.id, t.position
		 from tmp_release_commits t join app_repositories r on r.org_id=$1 and r.name=t.repo
		 join app_commits c on c.repository_id=r.id and c.sha=t.sha and (c.id=t.kept or t.kept is null and c.projects=$2)`, []any{orgID, projects, releaseID}},
	} {
		if _, err := tx.Exec(ctx, step.query, step.args...); err != nil {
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
