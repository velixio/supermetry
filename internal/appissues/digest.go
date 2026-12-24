package appissues

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/platform/mail"
	"supermetry/internal/scheduler"
)

const (
	digestTopIssues  = 5
	digestTitleSize  = 80
	digestLocalHour  = 9 // on Monday
	digestSubjectMax = 60
	// digestWindow is how long after that a digest can still go out.
	digestWindow = 24 * time.Hour
	// digestRetry is the pause after the first failure. It doubles each time, up
	// to digestRetryMax: the pause is for all projects of a user, and the window of
	// one in another time zone can begin meanwhile.
	digestRetry    = 5 * time.Minute
	digestRetryMax = 2 * time.Hour
	// digestOverdue is the pause when a run did not get to a retry that is due.
	digestOverdue = time.Minute
)

// emailPattern finds addresses an error title may have picked up from user
// input; the digest replaces them so it never repeats an end user's address.
var emailPattern = regexp.MustCompile(`[[:alnum:]._%+-]+@[[:alnum:].-]+`)

// DigestIssue is one of the week's busiest issues.
type DigestIssue struct {
	ID     int64
	Title  string
	Events int64
}

// Digest is one project's week in numbers. It holds counts, issue titles and
// a crash-free figure, and no user identifier of any kind.
type Digest struct {
	SiteID              int32
	SiteName            string
	OrgSlug, SiteSlug   string
	WeekStart, WeekEnd  time.Time
	NewIssues           int64
	RegressedIssues     int64
	Top                 []DigestIssue
	CrashFreeUsers      float64 // 0..1, crashed installs against all installs of the week
	PriorCrashFreeUsers float64
	HasCrashFree        bool
	HasPriorCrashFree   bool
}

// Digester mails the weekly digest. From Monday 09:00 in a project's time zone,
// each member who switched the digest on for that project and can still read it
// gets one mail covering the week that just closed (Monday to Sunday, in the
// project's time zone) with the week before for comparison. A mail that fails is
// tried again with growing pauses for 24 hours.
//
// The ISO week is claimed on the preference row just before sending, so a second
// run, a second instance or a retry never mails the same week twice; a failed
// send releases the claim. If nobody can tell whether the mail went out, because
// the process was killed or the mail server did not answer at the end, the claim
// stays: no digest is better than two.
type Digester struct {
	pool    *pgxpool.Pool
	sender  mail.Sender
	baseURL string
	now     func() time.Time
	// failed is by user. A restart forgets it and tries again earlier. Only one
	// run at a time uses it.
	failed map[int64]digestFailure
	// unreleased are the claims of failed digests that are certainly still there.
	// Only one run at a time uses it.
	unreleased []digestClaim
}

type digestFailure struct {
	week  string
	next  time.Time
	pause time.Duration
}

type digestClaim struct {
	user  int64
	week  string
	sites []int32
	at    time.Time
}

// NewDigester returns the digest job; baseURL is the public base URL used for
// the project links.
func NewDigester(pool *pgxpool.Pool, sender mail.Sender, baseURL string, now func() time.Time) *Digester {
	return &Digester{pool: pool, sender: sender, baseURL: strings.TrimRight(baseURL, "/"), now: now, failed: map[int64]digestFailure{}}
}

// Job returns the scheduler entry. It runs hourly, or earlier for a retry.
func (d *Digester) Job() scheduler.Job {
	return scheduler.Job{Name: "app-weekly-digest", Every: time.Hour, Run: func(ctx context.Context) error {
		_, err := d.Run(ctx)
		pause, retry := time.Hour, false
		for _, f := range d.failed {
			wait := f.next.Sub(d.now())
			if wait <= 0 { // for example because the recipients could not be read
				wait = digestOverdue
			}
			pause, retry = min(pause, wait), true
		}
		if len(d.unreleased) > 0 {
			pause, retry = min(pause, digestRetry), true
		}
		if !retry {
			return err
		}
		return scheduler.Again(pause, err)
	}}
}

type digestTarget struct {
	userID   int64
	email    string
	siteID   int32
	site     string
	orgSlug  string
	siteSlug string
	week     string // ISO week being mailed, such as 2026-W47
	start    time.Time
}

// isoWeek renders the ISO week of t as 2026-W47.
func isoWeek(t time.Time) string {
	year, week := t.ISOWeek()
	return fmt.Sprintf("%d-W%02d", year, week)
}

// Run sends the digests that are due and returns how many mails went out.
func (d *Digester) Run(ctx context.Context) (int, error) {
	if d.sender == nil || !d.sender.Enabled() {
		clear(d.failed)
		return 0, nil
	}
	now := d.now()
	unreleased := d.unreleased
	d.unreleased = nil
	for _, claim := range unreleased {
		if now.Sub(claim.at) < digestWindow {
			d.release(ctx, claim)
		}
	}
	rows, err := d.pool.Query(ctx, `
select p.user_id, u.email, s.id, s.name, o.slug, s.slug, s.timezone, p.last_digest_week
from user_notification_prefs p
join users u on u.id = p.user_id
join sites s on s.id = p.site_id and s.kind = 'app' and s.deleted_at is null
join orgs o on o.id = s.org_id and o.deleted_at is null
where p.weekly_digest
  and exists (select 1 from memberships m where m.org_id = s.org_id and m.user_id = p.user_id
              and (m.site_ids is null or s.id = any(m.site_ids)))
order by p.user_id, s.id`)
	if err != nil {
		return 0, fmt.Errorf("find digest recipients: %w", err)
	}
	var due []digestTarget
	for rows.Next() {
		var t digestTarget
		var tz string
		var last *string
		if err := rows.Scan(&t.userID, &t.email, &t.siteID, &t.site, &t.orgSlug, &t.siteSlug, &tz, &last); err != nil {
			rows.Close()
			return 0, err
		}
		loc, err := time.LoadLocation(tz)
		if err != nil {
			loc = time.UTC
		}
		local := now.In(loc)
		monday := local.Day() - (int(local.Weekday())+6)%7
		from := time.Date(local.Year(), local.Month(), monday, digestLocalHour, 0, 0, 0, loc)
		if now.Before(from) || !now.Before(from.Add(digestWindow)) {
			continue
		}
		t.week = isoWeek(local)
		if last != nil && *last == t.week {
			continue
		}
		if f, ok := d.failed[t.userID]; ok && f.week == t.week && now.Before(f.next) {
			continue
		}
		t.start = time.Date(local.Year(), local.Month(), monday-7, 0, 0, 0, 0, loc)
		due = append(due, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for user, f := range d.failed {
		// Not due any more, for example switched off or after the window.
		if !now.Before(f.next) && !slices.ContainsFunc(due, func(t digestTarget) bool { return t.userID == user }) {
			delete(d.failed, user)
		}
	}

	sent := 0
	var result error
	for i := 0; i < len(due); {
		j := i
		for j < len(due) && due[j].userID == due[i].userID {
			j++
		}
		delivered, err := d.mailUser(ctx, due[i:j])
		if err != nil {
			slog.Error("weekly digest failed", "user", due[i].userID, "step", mail.ErrorStep(err))
			result = errors.Join(result, err)
		}
		if delivered {
			sent++
		}
		if ctx.Err() != nil {
			return sent, errors.Join(result, ctx.Err())
		}
		i = j
	}
	return sent, result
}

// mailUser builds, claims and sends one user's digest for the given projects. They
// all have the same week: in no two time zones do the windows of two weeks overlap.
func (d *Digester) mailUser(ctx context.Context, targets []digestTarget) (sent bool, err error) {
	user, week := targets[0].userID, targets[0].week
	var claimed []int32
	defer func() {
		if err == nil {
			delete(d.failed, user)
			return
		}
		f := d.failed[user]
		if f.week != week {
			f = digestFailure{week: week, pause: digestRetry}
		} else {
			f.pause = min(2*f.pause, digestRetryMax)
		}
		f.next = d.now().Add(f.pause)
		d.failed[user] = f
		if len(claimed) > 0 {
			d.release(ctx, digestClaim{user: user, week: week, sites: claimed, at: d.now()})
		}
	}()

	digests := make(map[int32]Digest, len(targets))
	ids := make([]int32, 0, len(targets))
	for _, t := range targets {
		digest, err := d.BuildDigest(ctx, t.siteID, t.start)
		if err != nil {
			return false, err
		}
		digests[t.siteID], ids = digest, append(ids, t.siteID)
	}
	rows, err := d.pool.Query(ctx, `update user_notification_prefs set last_digest_week = $3
where user_id = $1 and site_id = any($2) and weekly_digest and last_digest_week is distinct from $3
returning site_id`, user, ids, week)
	if err != nil {
		return false, fmt.Errorf("claim digest: %w", err)
	}
	if claimed, err = pgx.CollectRows(rows, pgx.RowTo[int32]); err != nil {
		claimed = nil
		return false, fmt.Errorf("claim digest: %w", err)
	}
	if len(claimed) == 0 {
		return false, nil
	}
	var parts []Digest
	for _, id := range ids {
		if slices.Contains(claimed, id) {
			parts = append(parts, digests[id])
		}
	}
	err = d.sender.Send(ctx, d.notice(parts).Message(targets[0].email))
	if mail.MaybeSent(err) {
		slog.Warn("weekly digest may not have been sent; it is not repeated", "user", user)
		return false, nil
	}
	return err == nil, err
}

// release lets a later run send the week, also while the server stops. A claim that
// is certainly still there is released by a later run. If nobody can tell, because
// the answer of the database is lost, it is left alone: another server may have
// claimed the week again and sent the digest.
func (d *Digester) release(ctx context.Context, claim digestClaim) {
	ctx, cancel := mail.SaveContext(ctx)
	defer cancel()
	conn, err := d.pool.Acquire(ctx)
	if err == nil {
		defer conn.Release()
		if _, err = conn.Exec(ctx, `update user_notification_prefs set last_digest_week = null
where user_id = $1 and site_id = any($2) and last_digest_week = $3`, claim.user, claim.sites, claim.week); err == nil {
			return
		}
		// After "FATAL", the server ended the connection, perhaps after the commit.
		var refused *pgconn.PgError
		if !pgconn.SafeToRetry(err) && !(errors.As(err, &refused) && refused.SeverityUnlocalized == "ERROR") {
			slog.Error("weekly digest may stay unsent: the answer of the database is lost", "user", claim.user, "err", err)
			return
		}
	}
	d.unreleased = append(d.unreleased, claim)
}

// BuildDigest collects the project's week starting at weekStart (a local
// midnight in the project's time zone) and the seven days before it.
func (d *Digester) BuildDigest(ctx context.Context, siteID int32, weekStart time.Time) (Digest, error) {
	dg := Digest{SiteID: siteID, WeekStart: weekStart, WeekEnd: weekStart.AddDate(0, 0, 7)}
	prior := weekStart.AddDate(0, 0, -7)
	err := d.pool.QueryRow(ctx, `
select s.name, o.slug, s.slug,
  (select count(*) from app_issues where site_id = s.id and merged_into is null and first_seen >= $2 and first_seen < $3),
  (select count(*) from app_issues where site_id = s.id and merged_into is null and regressed_at >= $2 and regressed_at < $3)
from sites s join orgs o on o.id = s.org_id where s.id = $1`, siteID, weekStart, dg.WeekEnd).
		Scan(&dg.SiteName, &dg.OrgSlug, &dg.SiteSlug, &dg.NewIssues, &dg.RegressedIssues)
	if err != nil {
		return Digest{}, fmt.Errorf("digest counts: %w", err)
	}
	top, err := d.pool.Query(ctx, `
select i.id, i.title, e.events from (
  select issue_id, sum(occurrences)::bigint as events from app_events
  where site_id = $1 and ts >= $2 and ts < $3 and issue_id is not null and kind <> 'session'
  group by issue_id order by 2 desc, issue_id limit $4) e
join app_issues i on i.id = e.issue_id
order by e.events desc, i.id`, siteID, weekStart, dg.WeekEnd, digestTopIssues)
	if err != nil {
		return Digest{}, fmt.Errorf("digest top issues: %w", err)
	}
	for top.Next() {
		var issue DigestIssue
		if err := top.Scan(&issue.ID, &issue.Title, &issue.Events); err != nil {
			top.Close()
			return Digest{}, err
		}
		issue.Title = digestTitle(issue.Title)
		dg.Top = append(dg.Top, issue)
	}
	top.Close()
	if err := top.Err(); err != nil {
		return Digest{}, err
	}
	if dg.CrashFreeUsers, dg.HasCrashFree, err = d.crashFreeUsers(ctx, siteID, weekStart, dg.WeekEnd); err != nil {
		return Digest{}, err
	}
	if dg.PriorCrashFreeUsers, dg.HasPriorCrashFree, err = d.crashFreeUsers(ctx, siteID, prior, weekStart); err != nil {
		return Digest{}, err
	}
	return dg, nil
}

// crashFreeUsers is 1 - installs with a crashed session / installs with any
// session in [from, to), the same definition the release health pages use
// (abnormal sessions are not crashes). Sessions without an install do not
// count. The bool is false when no install reported a session.
func (d *Digester) crashFreeUsers(ctx context.Context, siteID int32, from, to time.Time) (float64, bool, error) {
	var total, crashed int64
	if err := d.pool.QueryRow(ctx, `
select count(distinct install_hash), count(distinct install_hash) filter (where status = 'crashed')
from app_sessions where site_id = $1 and started >= $2 and started < $3 and install_hash is not null`, siteID, from, to).Scan(&total, &crashed); err != nil {
		return 0, false, fmt.Errorf("digest crash-free users: %w", err)
	}
	if total == 0 {
		return 0, false, nil
	}
	return 1 - float64(crashed)/float64(total), true, nil
}

// digestTitle makes an issue title safe for a mail line: one line, bounded,
// and without any email address the error text may have carried.
func digestTitle(title string) string {
	return cleanLine(emailPattern.ReplaceAllString(title, "[email]"), digestTitleSize)
}

func (d *Digester) notice(digests []Digest) mail.Notice {
	sections := make([]mail.Section, 0, len(digests))
	links := make([]mail.Link, 0, len(digests))
	for _, dg := range digests {
		last := dg.WeekEnd.AddDate(0, 0, -1)
		rows := []mail.Row{
			{Label: "New issues", Value: fmt.Sprintf("%d", dg.NewIssues)},
			{Label: "Regressed issues", Value: fmt.Sprintf("%d", dg.RegressedIssues)},
		}
		for i, issue := range dg.Top {
			rows = append(rows, mail.Row{Label: fmt.Sprintf("Top issue %d", i+1), Value: fmt.Sprintf("%s (%d events)", issue.Title, issue.Events)})
		}
		switch {
		case dg.HasCrashFree && dg.HasPriorCrashFree:
			rows = append(rows, mail.Row{Label: "Crash-free users", Value: fmt.Sprintf("%.1f%% (%.1f%% the week before)", dg.CrashFreeUsers*100, dg.PriorCrashFreeUsers*100)})
		case dg.HasCrashFree:
			rows = append(rows, mail.Row{Label: "Crash-free users", Value: fmt.Sprintf("%.1f%%", dg.CrashFreeUsers*100)})
		}
		name := cleanLine(dg.SiteName, digestSubjectMax)
		sections = append(sections, mail.Section{
			Heading: fmt.Sprintf("%s, %s to %s", name, dg.WeekStart.Format("2 Jan"), last.Format("2 Jan")),
			Rows:    rows,
		})
		links = append(links, mail.Link{Label: "Open " + name, URL: fmt.Sprintf("%s/app/%s/%s", d.baseURL, url.PathEscape(dg.OrgSlug), url.PathEscape(dg.SiteSlug))})
	}
	subject := "Your weekly digest"
	if len(digests) == 1 {
		subject = fmt.Sprintf("[%s] Your weekly digest", cleanLine(digests[0].SiteName, digestSubjectMax))
	}
	return mail.Notice{
		Subject:    subject,
		Preheader:  "Last week's issues and crash-free users",
		Eyebrow:    "Weekly digest",
		Heading:    "Your week in app monitoring",
		Paragraphs: []string{"New and regressed issues, the busiest issues and crash-free users for the week that just ended."},
		Sections:   sections,
		Links:      links,
		Reason:     "You are receiving this because you turned on the weekly digest on Supermetry. Change this under Account, Notifications.",
		BaseURL:    d.baseURL,
	}
}
