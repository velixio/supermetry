package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/config"
	"supermetry/internal/db"
	"supermetry/internal/detailremoval"
	"supermetry/internal/dict"
	"supermetry/internal/platform/goals"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/platform/store"
	"supermetry/internal/query"
	"supermetry/internal/replay"
	"supermetry/internal/scheduler"
	"supermetry/internal/updatehelper"
)

// freshGoals reads the goals again before the totals of a day are counted. The engine has them
// from memory, where they can be missing after an error, and the totals of a goal that is not
// known now can never be counted later.
type freshGoals struct {
	detailremoval.Reports
	goals interface{ Invalidate() error }
}

func (r freshGoals) WriteDetailTotals(ctx context.Context, siteID int32, day time.Time) (int, error) {
	if err := r.goals.Invalidate(); err != nil {
		return 0, fmt.Errorf("read the goals: %w", err)
	}
	return r.Reports.WriteDetailTotals(ctx, siteID, day)
}

func (r freshGoals) CountDetailTotals(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time) error {
	if err := r.goals.Invalidate(); err != nil {
		return fmt.Errorf("read the goals: %w", err)
	}
	return r.Reports.CountDetailTotals(ctx, tx, siteID, day)
}

// newDetailRemoval returns the removal of the single visits of old days, with the setting that
// each project has in the database. servers is nil for the commands, which never run it.
func newDetailRemoval(pool *pgxpool.Pool, blobs replay.BlobStore, engine *query.Engine, definitions *goals.Goals, servers *detailremoval.Servers) *detailremoval.Job {
	deps := detailremoval.Deps{
		Pool: pool, Blobs: blobs, Reports: freshGoals{engine, definitions}, Layout: query.CurrentRollupLayout(), Program: programVersion(),
		Projects: detailremoval.StoredProjects(pool), Setting: detailremoval.StoredSetting,
		Space: func(ctx context.Context) (uint64, uint64, bool, error) { return databaseSpace(ctx, pool, diskSpace) },
	}
	if servers != nil {
		deps.Servers = servers.Reason
	}
	return detailremoval.New(deps)
}

func detailRemovalJob(job *detailremoval.Job) scheduler.Job {
	return scheduler.Job{Name: "detail-removal", Every: detailremoval.Every, Run: job.Run}
}

// databaseSpace is the space of the disk with the files of the database, if the database is on
// this machine and says where they are. PostgreSQL tells that only to some of its users.
func databaseSpace(ctx context.Context, pool *pgxpool.Pool, disk func(string) (free, total uint64, err error)) (free, total uint64, known bool, err error) {
	var here bool
	var directory string
	if err := pool.QueryRow(ctx, `select coalesce(inet_server_addr()=inet_client_addr(),true),
		coalesce((select setting from pg_settings where name='data_directory'),'')`).Scan(&here, &directory); err != nil {
		return 0, 0, false, fmt.Errorf("ask where the database is: %w", err)
	}
	if !here || directory == "" {
		return 0, 0, false, nil
	}
	if free, total, err = disk(directory); err != nil {
		return 0, 0, false, nil // the directory of another machine, or of a container
	}
	return free, total, true, nil
}

// showAtStart shows this server to the others before it goes on. It must not hold up the start,
// for which an updater waits only 30 seconds: servers.Run repeats it at once.
func showAtStart(ctx context.Context, servers *detailremoval.Servers) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := servers.Show(ctx); err != nil {
		slog.WarnContext(ctx, "other servers do not see this one yet", "error", err)
	}
}

const detailRemovalUsage = `usage: supermetry detail-removal COMMAND

Projects that keep only totals after their retention period lose the visit details of older days
for good. These commands show and steer that. PROJECT is the ID or the public ID of a project, and
DAY is a date like 2026-10-31.

  status [PROJECT]                         what is waiting, finished or held up, and why
  dry-run [PROJECT]                        what would be deleted, whatever the setting is; changes nothing
  pause [PROJECT]                          stop it, for all projects or for one
  continue [PROJECT]                       end a pause
  unmark PROJECT [DAY [LAST DAY]]          keep the details of marked days, as long as none is deleted
  close-again PROJECT DAY [LAST DAY]       for days whose totals differ: count them again from the visits
  accept-totals PROJECT DAY [LAST DAY]     for days whose totals differ: go on with the totals as they are`

// detailRemovalCommand works through rows of the database, so no server has to start again.
func detailRemovalCommand(ctx context.Context, args []string, out io.Writer, getenv func(string) string) error {
	do, err := parseDetailRemoval(args)
	if err != nil {
		return err
	}
	if do.command == "help" {
		fmt.Fprintln(out, detailRemovalUsage)
		return nil
	}
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	return do.run(ctx, pool, out)
}

type detailRemovalAction struct {
	command, project string
	from, to         time.Time
}

func parseDetailRemoval(args []string) (do detailRemovalAction, err error) {
	wrong := func(text string) (detailRemovalAction, error) {
		return detailRemovalAction{}, fmt.Errorf("%s\n\n%s", text, detailRemovalUsage)
	}
	if len(args) == 0 {
		return wrong("a command is needed")
	}
	do.command, args = args[0], args[1:]
	fewest, most := 0, 1
	switch do.command {
	case "help", "-h", "--help":
		return detailRemovalAction{command: "help"}, nil
	case "status", "dry-run", "pause", "continue":
	case "unmark":
		fewest, most = 1, 3
	case "close-again", "accept-totals":
		fewest, most = 2, 3
	default:
		return wrong("unknown command " + strconv.Quote(do.command))
	}
	if len(args) < fewest || len(args) > most {
		return wrong("wrong number of arguments for " + do.command)
	}
	if len(args) > 0 {
		if do.project = args[0]; do.project == "" || strings.HasPrefix(do.project, "-") {
			return wrong(strconv.Quote(do.project) + " is not a project")
		}
	}
	// Without a day, unmark is about all of them.
	do.from, do.to = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	for index, arg := range args[min(1, len(args)):] {
		day, err := time.Parse(time.DateOnly, arg)
		if err != nil {
			return wrong(strconv.Quote(arg) + " is not a day")
		}
		if index == 0 {
			do.from = day
		}
		do.to = day
	}
	if do.to.Before(do.from) {
		return wrong("the last day is before the first one")
	}
	return do, nil
}

func (do detailRemovalAction) run(ctx context.Context, pool *pgxpool.Pool, out io.Writer) error {
	// A command must not update the database of a server that is still an older one.
	latest, err := db.LatestMigrationVersion()
	if err != nil {
		return err
	}
	var current bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from schema_migrations where version=$1)`, latest).Scan(&current); err != nil {
		return fmt.Errorf("read the version of the database: %w", err)
	}
	if !current {
		return errors.New("the database is from another version; start the server of this version first")
	}
	var id int32
	if do.project != "" {
		// Before a way back to an older version, the marks of a project in the trash count as well.
		trashed := slices.Contains([]string{"status", "pause", "continue", "unmark"}, do.command)
		if err := pool.QueryRow(ctx, `select id from sites where (id::text=$1 or public_id=$1) and (deleted_at is null or $2)`, do.project, trashed).Scan(&id); errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("there is no project %q", do.project)
		} else if err != nil {
			return fmt.Errorf("look for the project: %w", err)
		}
	}
	data := &store.Store{Pool: pool}
	registry := sitesvc.NewRegistry(data, 0)
	defer registry.Close()
	definitions := goals.New(data, 0)
	defer definitions.Close()
	dictionary := dict.New(pool)
	if err := dictionary.Load(ctx); err != nil {
		return fmt.Errorf("load dictionary: %w", err)
	}
	engine := query.NewEngine(pool, dictionary, registry)
	engine.SetGoalLookup(definitions)
	job := newDetailRemoval(pool, nil, engine, definitions, nil)

	by := "command line"
	if person, err := user.Current(); err == nil && person.Username != "" {
		by += " (" + person.Username + ")"
	}
	which := "all projects"
	if id != 0 {
		which = fmt.Sprintf("project %d", id)
	}
	switch do.command {
	case "status":
		status, err := job.Status(ctx, id)
		if err != nil {
			return err
		}
		return printDetailStatus(ctx, pool, out, status, id)
	case "dry-run":
		ids := []int32{id}
		if id == 0 {
			rows, err := pool.Query(ctx, `select id from sites where deleted_at is null and not is_demo order by id`)
			if err != nil {
				return fmt.Errorf("list the projects: %w", err)
			}
			if ids, err = pgx.CollectRows(rows, pgx.RowTo[int32]); err != nil {
				return fmt.Errorf("list the projects: %w", err)
			}
		}
		for _, id := range ids {
			estimate, err := job.DryRun(ctx, id)
			if err != nil {
				return err
			}
			printEstimate(out, id, estimate)
		}
		fmt.Fprintln(out, "Nothing was changed.")
		return nil
	case "pause":
		if err := job.Pause(ctx, id, by); err != nil {
			return err
		}
		fmt.Fprintf(out, "The removal is paused for %s. A day that is being deleted stops after its current step.\n", which)
	case "continue":
		if err := job.Continue(ctx, id, by); err != nil {
			return err
		}
		pending, err := job.Pending(ctx, id)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "The pause of %s has ended.\n", which)
		switch {
		case pending.Paused:
			fmt.Fprintln(out, "The removal is still paused for all projects. To end that: supermetry detail-removal continue")
		case pending.WaitsAgain:
			fmt.Fprintln(out, "The removal has not run for a day or longer, so with the next run everything waits for 7 days.")
		case pending.WaitsUntil != nil:
			fmt.Fprintf(out, "Everything waits until %s. Until then no details are deleted.\n", minuteOf(pending.WaitsUntil))
		default:
			fmt.Fprintln(out, "The removal goes on with the next run, within an hour, if nothing else holds it up; see status.")
		}
		for _, paused := range pending.Projects {
			fmt.Fprintf(out, "Project %d has a pause of its own and stays paused. To end that: supermetry detail-removal continue %d\n", paused, paused)
		}
	case "unmark":
		unmarked, closeAgain, err := job.Unmark(ctx, id, do.from, do.to, by)
		fmt.Fprintf(out, "%d day(s) keep their details: %s\n", len(unmarked), dayList(unmarked))
		if len(closeAgain) > 0 {
			fmt.Fprintf(out, "A deletion of data has changed these days meanwhile, so they are counted again: %s\n", dayList(closeAgain))
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Events that came late since these days were marked are not in their totals.\nThe removal is now paused for %s, or it would mark the days again. Change the setting of the project, or let it go on with: supermetry detail-removal continue %d\n", which, id)
	case "close-again":
		days, err := job.CloseAgain(ctx, id, do.from, do.to, by)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%d day(s) will be counted again from their visits.\n", days)
	case "accept-totals":
		days, err := job.AcceptTotals(ctx, id, do.from, do.to, by)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "The totals of %d day(s) are accepted. A day that has changed since the last look is not among them; see status after the next run.\n", days)
	}
	return nil
}

// reasonTexts says what each reason means and what to do about it.
var reasonTexts = map[detailremoval.Reason]string{
	detailremoval.Paused:            "paused; to go on: supermetry detail-removal continue",
	detailremoval.Restored:          "this database was restored or copied. Check that the details of old days are not needed any more, then: supermetry detail-removal continue",
	detailremoval.WaitsAgain:        "everything waits for 7 days, because the removal has not run before or not for a day or longer, or because the database was restored",
	detailremoval.UpdateRecent:      "the version of a server has changed in the last 24 hours",
	detailremoval.OlderServer:       "an older server, or another program whose database user may change visits, was connected in the last 24 hours. Update the server, or give the program a database user of its own without write rights; another name for its connection does not help",
	detailremoval.ServersUnknown:    "a connection pooler hides which servers use the database. Connect Supermetry directly to PostgreSQL",
	detailremoval.ClockDiffers:      "the clocks of the server and the database differ by 5 minutes or more",
	detailremoval.SpaceLow:          "the disk of the database has too little space, or a replication slot keeps its log",
	detailremoval.UpdateRunning:     "an update is still counting older days again",
	detailremoval.PurgeOpen:         "a deletion of data is not finished",
	detailremoval.ErasureOpen:       "the erasure of a person is not finished",
	detailremoval.PurgeFailed:       "a deletion of data has failed for these days; ask for it again",
	detailremoval.ErasureFailed:     "the erasure of a person has failed for these days; ask for it again",
	detailremoval.RecordingsStorage: "the storage of the recordings does not delete; see the log of the server",
	detailremoval.TotalsDiffer:      "the totals of a day differ from its visits; decide with close-again or accept-totals",
	detailremoval.ReportsDiffer:     "reports from the totals differ from those from the visits. This is a fault of this version or an earlier one: please report it. To go on with the totals: accept-totals",
	detailremoval.TotalsChanged:     "the totals of a day are not those that it was marked with; see the log of the server",
	detailremoval.MarkMissing:       "a day whose details are being deleted has lost its mark; see the log of the server",
	detailremoval.Overdue:           "marked days could not be finished for too long; see the log of the server",
	detailremoval.HeldBySetting:     "marked days wait, because the project keeps details now or has changed its setting in the last 7 days. To keep them for good: unmark",
	detailremoval.DayWaits:          "a day has changed or is counted again first",
	detailremoval.Failed:            "an error; see the log of the server",
}

func reasonText(reason detailremoval.Reason) string {
	if text := reasonTexts[reason]; text != "" {
		return text
	}
	return string(reason)
}

func dayList(days []time.Time) string {
	if len(days) == 0 {
		return "none"
	}
	texts := make([]string, len(days))
	for index, day := range days {
		texts[index] = day.Format(time.DateOnly)
	}
	return strings.Join(texts, ", ")
}

func minuteOf(at *time.Time) string {
	if at == nil {
		return "never"
	}
	return at.UTC().Format("2006-01-02 15:04 UTC")
}

func printDetailStatus(ctx context.Context, pool *pgxpool.Pool, out io.Writer, status detailremoval.Status, only int32) error {
	fmt.Fprintf(out, "Last run: %s\n", minuteOf(status.LastRun))
	if status.PausedAt != nil {
		fmt.Fprintf(out, "Paused for all projects since %s by %s\n", minuteOf(status.PausedAt), status.PausedBy)
	}
	if status.Reason != "" {
		fmt.Fprintf(out, "Nothing is marked or deleted now (%s): %s\n", status.Reason, reasonText(status.Reason))
	}
	if status.WaitsUntil != nil && status.WaitsUntil.After(time.Now()) {
		fmt.Fprintf(out, "Everything waits until %s\n", minuteOf(status.WaitsUntil))
	}
	if status.Servers.OlderAt != nil && time.Since(*status.Servers.OlderAt) < 24*time.Hour {
		fmt.Fprintf(out, "Older or unknown connections, last seen %s: %s\n", minuteOf(status.Servers.OlderAt), status.Servers.OlderList())
	}
	if status.SpaceUnknown {
		fmt.Fprintln(out, "The free space of the database is not known here. Each run writes at most about 2 GB to the log of the database.")
	}
	var marked updatehelper.MarkedDays
	if err := pool.QueryRow(ctx, updatehelper.MarkedDaysSQL).Scan(&marked.Waiting, &marked.Emptied); err != nil {
		return fmt.Errorf("count the marked days: %w", err)
	}
	fmt.Fprintf(out, "Days with only totals in the whole database, with the trash: %d can be unmarked, %d cannot\n", marked.Waiting, marked.Emptied)
	byID, trashed := map[int32]detailremoval.ProjectStatus{}, []int32{}
	for _, p := range status.Projects {
		byID[p.SiteID] = p
		if p.Deleted {
			trashed = append(trashed, p.SiteID)
		}
	}
	rows, err := pool.Query(ctx, `select id,detail_retention,retention_class,detail_removal_since from sites where (deleted_at is null and $1=0) or id=$1 or id=any($2) order by id`, only, trashed)
	if err != nil {
		return fmt.Errorf("read the settings of the projects: %w", err)
	}
	type setting struct {
		ID    int32
		Keeps string
		Days  int
		Since *time.Time
	}
	settings, err := pgx.CollectRows(rows, pgx.RowToStructByPos[setting])
	if err != nil {
		return fmt.Errorf("read the settings of the projects: %w", err)
	}
	for _, s := range settings {
		p, worked := byID[s.ID]
		if !worked && s.Keeps == store.KeepDetails && only == 0 {
			continue
		}
		keeps := fmt.Sprintf("keeps only totals after %d days", s.Days)
		switch {
		case s.Keeps == store.KeepDetails:
			keeps = "keeps all details"
		case s.Days == 0:
			keeps = "keeps everything for ever"
		}
		if p.Deleted {
			keeps = "in the trash; " + keeps
		}
		fmt.Fprintf(out, "\nProject %d: %s\n", s.ID, keeps)
		if starts := sitesvc.RemovalStarts(s.Keeps, s.Days, s.Since); starts != nil && starts.After(time.Now()) {
			fmt.Fprintf(out, "  The first day is marked after %s\n", minuteOf(starts))
		}
		if !worked {
			fmt.Fprintln(out, "  No day was looked at yet")
			continue
		}
		fmt.Fprintf(out, "  Days: %d marked and with details, %d of them due; %d being deleted; %d finished; %d kept\n", p.Marked, p.Due, p.Begun, p.Finished, len(p.Kept))
		if p.PausedAt != nil {
			fmt.Fprintf(out, "  Paused since %s by %s\n", minuteOf(p.PausedAt), p.PausedBy)
		}
		if p.Reason != "" {
			fmt.Fprintf(out, "  Held up since %s (%s): %s\n", minuteOf(p.Since), p.Reason, reasonText(p.Reason))
		}
		for _, day := range p.Kept {
			fmt.Fprintf(out, "  %s keeps its details (%s", day.Day.Format(time.DateOnly), day.Reason)
			if day.Found != "" {
				fmt.Fprintf(out, ": %s", day.Found)
			}
			fmt.Fprintf(out, "). Visits in the totals: %d, stored visits: %d, deleted on request: %d, with raw events that are in no total: %d", day.Totals, day.Visits, day.Listed, day.NotCounted)
			if day.AcceptedBy != "" {
				fmt.Fprintf(out, ". Accepted by %s, waits for the next run", day.AcceptedBy)
			}
			fmt.Fprintln(out)
		}
		for _, back := range p.CameBack {
			fmt.Fprintf(out, "  %s: rows came back and were deleted again on %s: %s\n", back.Day.Format(time.DateOnly), minuteOf(&back.At), countList(back.Rows))
		}
		for _, list := range []struct {
			text string
			days []time.Time
		}{
			{"Totals changed since the mark", p.Changed}, {"Deletion has begun, but the mark is gone", p.Lost},
			{"To be counted again before the days beside them can go on", p.ToClose},
		} {
			if len(list.days) > 0 {
				fmt.Fprintf(out, "  %s: %s\n", list.text, dayList(list.days))
			}
		}
	}
	return nil
}

func printEstimate(out io.Writer, id int32, estimate detailremoval.Estimate) {
	fmt.Fprintf(out, "Project %d: %d day(s) would keep only their totals\n", id, estimate.Days)
	if estimate.Days > 0 {
		fmt.Fprintf(out, "  Rows to delete: %s, about %.1f MB without indexes; recordings: %d; rows of totals to store: %d\n",
			countList(estimate.Rows), float64(estimate.Bytes)/1e6, estimate.Recordings, estimate.TotalsRows)
	}
	for _, day := range slices.Sorted(maps.Keys(estimate.Differ)) {
		fmt.Fprintf(out, "  %s would keep its details, because its totals differ: %s\n", day, strings.Join(estimate.Differ[day], ", "))
	}
}

func countList(counts map[string]int64) string {
	var texts []string
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		if counts[name] != 0 {
			texts = append(texts, fmt.Sprintf("%s %d", name, counts[name]))
		}
	}
	if texts == nil {
		return "none"
	}
	return strings.Join(texts, ", ")
}
