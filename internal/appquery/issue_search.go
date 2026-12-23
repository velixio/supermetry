package appquery

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/appproduct"
	"supermetry/internal/appquery/search"
)

// customPlan makes PostgreSQL plan a query for its actual arguments every time.
// A cached statement switches to one generic plan after five runs; for these
// queries that plan does not know how rare a tag is or how long the range is,
// runs without parallel workers and took up to three times as long.
const customPlan = pgx.QueryExecModeExec

// searchSQL is a compiled search as fragments of the issue queries.
type searchSQL struct {
	where   string // condition on the issue (i) and its counts (a)
	issues  string // " and ..." condition on app_events: the issues that can match
	nothing bool   // no issue can match, so the query need not run
}

// checkSearch reports what is wrong with the search of in, before the read waits
// for a place. It reads nothing.
func (q *Querier) checkSearch(in IssueQuery) error {
	if in.Search == nil {
		return nil
	}
	terms, _ := in.Search.Split()
	if _, _, err := search.Compile(terms, q.now(), in.Me, nil, nil, 0); err != nil {
		return invalid("%s", err.Error())
	}
	return nil
}

// compileSearch compiles the search of in and appends its arguments to args.
//
// Tag and user terms have no index. They are answered by one scan of the
// range's events, whatever their number, that yields the matching issue ids;
// the caller's aggregation, which scans the same range, keeps only those.
func (q *Querier) compileSearch(ctx context.Context, w window, in IssueQuery, args []any) (searchSQL, []any, error) {
	out := searchSQL{where: "true"}
	if in.Search == nil {
		return out, args, nil
	}
	issueTerms, eventTerms := in.Search.Split()
	live, err := q.liveIssues(ctx, w.scope.SiteID, issueTerms.RolledUp())
	if err != nil {
		return out, nil, err
	}
	var member func(string) (int64, bool)
	if in.LookupMember != nil {
		member = func(email string) (int64, bool) { return in.LookupMember(ctx, q.db, email) }
	}
	where, whereArgs, err := search.Compile(issueTerms, q.now(), in.Me, member, live, len(args))
	if err != nil {
		return out, nil, invalid("%s", err.Error())
	}
	out.where, args = where, append(args, whereArgs...)
	if len(eventTerms) == 0 {
		return out, args, nil
	}
	ids, exclude, err := q.issuesWithEvents(ctx, w, eventTerms)
	if err != nil {
		return out, nil, err
	}
	if !exclude && len(ids) == 0 {
		out.nothing = true
		return out, args, nil
	}
	args = append(args, ids)
	// "+ 0" keeps the planner off the issue index: with many ids it would read
	// every one of their events through it, several times slower than filtering
	// the range scan the list does anyway.
	if exclude {
		out.issues = fmt.Sprintf(" and issue_id + 0 <> all($%d)", len(args))
		return out, args, nil
	}
	out.issues = fmt.Sprintf(" and issue_id + 0 = any($%d)", len(args))
	return out, args, nil
}

// liveIssues returns, for each term the tag rollup answers, the issues with a
// matching event too young for the rollup. One scan of those events answers all
// terms, whatever their number.
func (q *Querier) liveIssues(ctx context.Context, siteID int32, terms []search.Term) ([][]int64, error) {
	if len(terms) == 0 {
		return nil, nil
	}
	args := []any{siteID, search.LiveSince(q.now())}
	conds, more := search.CompileLive(terms, len(args))
	hits := make([]string, len(conds))
	for i, c := range conds {
		hits[i] = "coalesce(bool_or(" + c + "), false)"
	}
	rows, err := q.db.Query(ctx, `select issue_id, array[`+strings.Join(hits, ", ")+`] from app_events
where site_id = $1 and ts >= $2 and issue_id is not null and kind <> 'session' and (`+strings.Join(conds, " or ")+`)
group by issue_id`, append([]any{customPlan}, append(args, more...)...)...)
	if err != nil {
		return nil, fmt.Errorf("match recent events: %w", err)
	}
	defer rows.Close()
	out := make([][]int64, len(terms))
	for rows.Next() {
		var id int64
		var hit []bool
		if err := rows.Scan(&id, &hit); err != nil {
			return nil, fmt.Errorf("match recent events: %w", err)
		}
		for i, ok := range hit {
			if ok {
				out[i] = append(out[i], id)
			}
		}
	}
	return out, rows.Err()
}

// carriedBy is the condition that one event carries every tag and user the
// search asks for, with its arguments appended to args.
func (q *Querier) carriedBy(ctx context.Context, siteID int32, s *search.Query, args []any) (string, []any, error) {
	if s == nil {
		return "", args, nil
	}
	_, terms := s.Split()
	var wanted []search.Term
	for _, t := range terms {
		if !t.Negate {
			wanted = append(wanted, t)
		}
	}
	conds, more, err := search.CompileEvents(wanted, q.userHasher(ctx, siteID), len(args))
	if err != nil {
		return "", nil, err
	}
	sql := ""
	for _, c := range conds {
		sql += " and " + c
	}
	return sql, append(args, more...), nil
}

// issuesWithEvents returns the issues whose events in the range satisfy the
// terms: some event for each plain term, no event for a negated one. When every
// term is negated it returns the issues to leave out instead (exclude).
func (q *Querier) issuesWithEvents(ctx context.Context, w window, terms []search.Term) (ids []int64, exclude bool, err error) {
	args := w.evArgs()
	conds, more, err := search.CompileEvents(terms, q.userHasher(ctx, w.scope.SiteID), len(args))
	if err != nil {
		return nil, false, err
	}
	args = append(args, more...)
	exclude = true
	var having []string
	for i, t := range terms {
		c := "coalesce(bool_or(" + conds[i] + "), false)"
		if t.Negate {
			c = "not " + c
		} else {
			exclude = false
		}
		having = append(having, c)
	}
	sql := `select issue_id from app_events
where ` + eventWhere + ` and issue_id is not null and kind <> 'session' and (` + strings.Join(conds, " or ") + `)
group by issue_id`
	if !exclude {
		sql += " having " + strings.Join(having, " and ")
	}
	rows, err := q.db.Query(ctx, sql, append([]any{customPlan}, args...)...)
	if err != nil {
		return nil, false, fmt.Errorf("match events: %w", err)
	}
	if ids, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
		return nil, false, fmt.Errorf("match events: %w", err)
	}
	return ids, exclude, nil
}

// userHasher computes the keyed hash the intake stores for a user id, so a
// search compares hashes and the id itself goes no further than this process.
// It returns nil when the project has no secret and so never hashed a user.
func (q *Querier) userHasher(ctx context.Context, siteID int32) func(string) ([]byte, error) {
	var secret []byte
	loaded := false
	return func(id string) ([]byte, error) {
		if !loaded {
			err := q.db.QueryRow(ctx, `select secret from app_hash_secrets where site_id = $1`, siteID).Scan(&secret)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return nil, fmt.Errorf("read app hash secret: %w", err)
			}
			loaded = true
		}
		if len(secret) == 0 {
			return nil, nil
		}
		h := hmac.New(sha256.New, secret)
		h.Write([]byte(appproduct.UserID(id)))
		return h.Sum(nil), nil
	}
}
