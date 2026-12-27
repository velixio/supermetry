package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/db"
)

// restorePlan is what a restore takes from a backup: only the objects that belong
// to Supermetry, in the schema of the target database.
type restorePlan struct {
	schema          string
	objects         db.Objects
	versions        map[int]bool // migrations in the backup
	entries         []string     // of the table of contents, for pg_restore --use-list
	relations       []string     // names of the tables, indexes and sequences
	locks           int          // needed to create them, at most
	skipped         []string     // what else is in the backup
	extensionSchema string       // of pg_trgm, empty if the backup does not have it
	read            func(ctx context.Context, args []string, read func(io.Reader) error) error
}

// The names of entries, longest first, as pg_restore --list prints them.
var dumpEntryKinds = func() []string {
	kinds := []string{
		"ACL", "BLOB", "BLOB METADATA", "BLOBS", "CHECK CONSTRAINT", "COMMENT", "CONSTRAINT", "DEFAULT", "DEFAULT ACL", "DOMAIN",
		"EXTENSION", "FK CONSTRAINT", "FOREIGN TABLE", "FUNCTION", "INDEX", "INDEX ATTACH", "MATERIALIZED VIEW", "MATERIALIZED VIEW DATA",
		"POLICY", "PROCEDURE", "PUBLICATION", "PUBLICATION TABLE", "ROW SECURITY", "RULE", "SCHEMA", "SEQUENCE", "SEQUENCE OWNED BY",
		"SEQUENCE SET", "STATISTICS", "STATISTICS DATA", "TABLE", "TABLE ATTACH", "TABLE DATA", "TRIGGER", "TYPE", "VIEW",
	}
	slices.SortFunc(kinds, func(a, b string) int { return len(b) - len(a) })
	return kinds
}()

var (
	dumpEntryLine  = regexp.MustCompile(`^\d+; \d+ \d+ (.+)$`)
	attachLine     = regexp.MustCompile(`^ALTER TABLE ONLY (\S+) ATTACH PARTITION (\S+) `)
	indexLine      = regexp.MustCompile(`^CREATE (?:UNIQUE )?INDEX (\S+) ON (?:ONLY )?(\S+) USING `)
	alterTable     = regexp.MustCompile(`^ALTER TABLE ONLY (\S+)$`)
	keyLine        = regexp.MustCompile(`^\s+ADD CONSTRAINT (\S+) (?:PRIMARY KEY|UNIQUE|EXCLUDE) `)
	identityTable  = regexp.MustCompile(`^ALTER TABLE (\S+) ALTER COLUMN \S+ ADD GENERATED `)
	identityName   = regexp.MustCompile(`^\s+SEQUENCE NAME (\S+)$`)
	sequenceOwner  = regexp.MustCompile(`^ALTER SEQUENCE (\S+) OWNED BY (\S+)\.\S+;$`)
	triggerLine    = regexp.MustCompile(`^CREATE TRIGGER (\S+) .* ON (\S+) .*EXECUTE FUNCTION (\S+)\(`)
	extensionEntry = regexp.MustCompile(`^CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA (\S+);$`)
)

type dumpEntry struct{ line, kind, schema, rest string }

func parseDumpEntry(line string) (dumpEntry, bool) {
	match := dumpEntryLine.FindStringSubmatch(line)
	if match == nil {
		return dumpEntry{}, false
	}
	for _, kind := range dumpEntryKinds {
		if rest, ok := strings.CutPrefix(match[1], kind+" "); ok {
			schema, rest, _ := strings.Cut(rest, " ")
			return dumpEntry{line, kind, schema, rest}, true
		}
	}
	return dumpEntry{line: line, rest: match[1]}, true
}

// endedReader remembers whether the output has ended.
type endedReader struct {
	io.Reader
	ended bool
}

func (r *endedReader) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	r.ended = r.ended || err != nil
	return n, err
}

// readRestorePlan reads the backup without a connection to the target database.
func readRestorePlan(ctx context.Context, rt backupRuntime, pgRestore, dumpName, schema string, pgEnv map[string]string) (restorePlan, error) {
	objects, err := db.OwnObjects()
	if err != nil {
		return restorePlan{}, err
	}
	plan := restorePlan{schema: schema, objects: objects, versions: map[int]bool{}}
	plan.read = func(ctx context.Context, args []string, read func(io.Reader) error) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		cmd := postgresCommandWithRuntime(ctx, rt, pgRestore, append(args, dumpName), pgEnv)
		cmd.WaitDelay = 5 * time.Second
		var stderr limitedBuffer
		cmd.Stderr = &stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return postgresClientError("pg_restore", err, stderr.String(), pgEnv)
		}
		output := &endedReader{Reader: stdout}
		readErr := read(output)
		if readErr != nil {
			cancel()
		}
		waitErr := cmd.Wait()
		if exit := (*exec.ExitError)(nil); output.ended && readErr != nil && errors.As(waitErr, &exit) && !exit.Exited() {
			// Ended by a signal from outside: what has arrived may end in the
			// middle of a command. Without an end, readErr came first, and this
			// program ended pg_restore.
			return fmt.Errorf("%w (%w)", readErr, postgresClientError("pg_restore", waitErr, stderr.String(), pgEnv))
		}
		if waitErr != nil && (readErr == nil || errors.Is(readErr, io.ErrUnexpectedEOF)) {
			return postgresClientError("pg_restore", waitErr, stderr.String(), pgEnv)
		}
		return readErr
	}

	if err := plan.readVersions(ctx); err != nil {
		return restorePlan{}, err
	}
	for version := range plan.versions {
		if !objects.Versions[version] {
			return restorePlan{}, fmt.Errorf("the backup does not fit this version of Supermetry: it has migration %d, which this program does not know. Use the version of Supermetry that made the backup, or a newer one", version)
		}
	}
	for version := range objects.Versions {
		if version < slices.Max(slices.Collect(maps.Keys(plan.versions))) && !plan.versions[version] {
			return restorePlan{}, fmt.Errorf("the backup is not complete: migration %d is missing in it", version)
		}
	}
	if err := plan.chooseEntries(ctx); err != nil {
		return restorePlan{}, err
	}
	return plan, nil
}

func (p *restorePlan) readVersions(ctx context.Context) error {
	err := p.read(ctx, []string{"--data-only", "--schema", p.schema, "--table", "schema_migrations", "--file", "-"}, func(r io.Reader) error {
		column, scanner := -1, bufio.NewScanner(r)
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case column < 0:
				if _, columns, ok := strings.Cut(line, ".schema_migrations ("); ok && strings.HasPrefix(line, "COPY ") {
					columns, _, _ = strings.Cut(columns, ")")
					column = slices.Index(strings.Split(columns, ", "), "version")
				}
			case line == `\.`:
				column = -1
			default:
				fields := strings.Split(line, "\t")
				if column >= len(fields) {
					return errors.New("read the migrations in the backup: unexpected row")
				}
				version, err := strconv.Atoi(fields[column])
				if err != nil {
					return fmt.Errorf("read the migrations in the backup: %w", err)
				}
				p.versions[version] = true
			}
		}
		return scanner.Err()
	})
	if err == nil && len(p.versions) == 0 {
		err = errors.New("the backup has no list of applied migrations, so it is not a complete Supermetry database")
	}
	return err
}

// chooseEntries takes the entries of Supermetry's own tables. The table of
// contents does not say which table an index, a partition or a sequence belongs
// to; the commands do.
func (p *restorePlan) chooseEntries(ctx context.Context) error {
	name := func(qualified string) string {
		return strings.Trim(strings.TrimPrefix(qualified, p.qualifier()), `"`)
	}
	parents, owners, triggers, table, identity := map[string]string{}, map[string]string{}, map[string]string{}, "", ""
	err := p.read(ctx, []string{"--schema-only", "--no-owner", "--file", "-"}, func(r io.Reader) error {
		lines := bufio.NewReaderSize(r, 1<<20)
		for {
			line, err := lines.ReadString('\n')
			line = strings.TrimSuffix(line, "\n")
			if match := attachLine.FindStringSubmatch(line); match != nil && strings.HasPrefix(match[2], p.qualifier()) {
				parents[name(match[2])] = name(match[1])
			} else if match := indexLine.FindStringSubmatch(line); match != nil && strings.HasPrefix(match[2], p.qualifier()) {
				owners[name(match[1])] = name(match[2])
			} else if match := alterTable.FindStringSubmatch(line); match != nil {
				table = match[1]
			} else if match := keyLine.FindStringSubmatch(line); match != nil && strings.HasPrefix(table, p.qualifier()) {
				owners[name(match[1])] = name(table)
			} else if match := identityTable.FindStringSubmatch(line); match != nil {
				identity = match[1]
			} else if match := identityName.FindStringSubmatch(line); match != nil && strings.HasPrefix(match[1], p.qualifier()) {
				owners[name(match[1])] = name(identity)
			} else if match := sequenceOwner.FindStringSubmatch(line); match != nil && strings.HasPrefix(match[1], p.qualifier()) {
				owners[name(match[1])] = name(match[2])
			} else if match := triggerLine.FindStringSubmatch(line); match != nil {
				triggers[name(match[2])+" "+match[1]] = name(match[3])
			} else if match := extensionEntry.FindStringSubmatch(line); match != nil {
				p.extensionSchema = strings.Trim(match[1], `"`)
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
		}
	})
	if err != nil {
		return err
	}
	ownTable := func(table string) bool {
		for range 10 { // levels of partitions
			parent, partition := parents[table]
			if !partition {
				break
			}
			table = parent
		}
		version, known := p.objects.Tables[table]
		return known && p.versions[version]
	}
	own := func(relation string) bool {
		return ownTable(relation) || owners[relation] != "" && ownTable(owners[relation])
	}
	ownFunction := func(signature string) bool {
		function, _, _ := strings.Cut(signature, "(")
		version, known := p.objects.Functions[function]
		return known && p.versions[version]
	}

	// The table of migrations comes first and its rows last, so that a database with
	// a part of the backup is always known as one.
	versions := ""
	err = p.read(ctx, []string{"--list"}, func(r io.Reader) error {
		lines := bufio.NewScanner(r)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			entry, ok := parseDumpEntry(strings.TrimSpace(lines.Text()))
			if !ok {
				continue
			}
			first, second, _ := strings.Cut(entry.rest, " ")
			second, _, _ = strings.Cut(second, " ")
			take := false
			switch entry.kind {
			case "FUNCTION":
				take = ownFunction(first)
			case "ACL", "COMMENT":
				switch relation, _, _ := strings.Cut(second, "."); first {
				case "TABLE", "COLUMN", "SEQUENCE", "INDEX":
					take = own(relation)
				case "FUNCTION":
					take = ownFunction(second)
				case "CONSTRAINT", "TRIGGER":
					fields := strings.Fields(entry.rest)
					take = len(fields) > 3 && own(fields[3])
				case "EXTENSION":
					continue // needs the owner of the extension, and says nothing
				}
			case "DEFAULT ACL":
				take = true
			case "TABLE", "TABLE DATA", "TABLE ATTACH", "DEFAULT", "CONSTRAINT", "FK CONSTRAINT", "CHECK CONSTRAINT", "INDEX", "INDEX ATTACH",
				"SEQUENCE", "SEQUENCE SET", "SEQUENCE OWNED BY", "STATISTICS DATA":
				take = own(first)
			case "TRIGGER":
				take = own(first) && ownFunction(triggers[first+" "+second])
			case "EXTENSION":
				if first == "pg_trgm" {
					continue // created on its own
				}
			}
			if entry.schema != p.schema || !take {
				p.skip(entry, first, owners[first] != "")
				continue
			}
			if entry.kind == "TABLE DATA" && first == "schema_migrations" {
				versions = entry.line
				continue
			}
			if entry.kind == "TABLE" && first == "schema_migrations" {
				p.entries = slices.Insert(p.entries, 0, entry.line)
			} else {
				p.entries = append(p.entries, entry.line)
			}
			switch entry.kind {
			case "TABLE":
				p.relations = append(p.relations, first)
				p.locks += 4 // with its values that do not fit into a row, and their index
			case "INDEX", "SEQUENCE":
				p.relations = append(p.relations, first)
				p.locks++
			case "CONSTRAINT":
				p.relations = append(p.relations, second)
				p.locks++
			}
		}
		return lines.Err()
	})
	p.entries = append(p.entries, versions)
	return err
}

func (p *restorePlan) qualifier() string { return quoteIfNeeded(p.schema) + "." }

var plainIdentifier = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

func quoteIfNeeded(name string) string {
	if plainIdentifier.MatchString(name) {
		return name
	}
	return pgx.Identifier{name}.Sanitize()
}

// skip remembers what a restore leaves out, once for each schema or object. Parts
// of a table are not named when the table is.
func (p *restorePlan) skip(entry dumpEntry, name string, part bool) {
	what := ""
	switch {
	case entry.kind == "SCHEMA" && name == p.schema:
	case entry.kind == "SCHEMA":
		what = "schema " + name
	case entry.kind == "EXTENSION" && entry.schema == "-":
		what = "extension " + name
	case entry.schema != "-" && entry.schema != "" && entry.schema != p.schema:
		what = "schema " + entry.schema
	case entry.kind == "TABLE" || entry.kind == "VIEW" || entry.kind == "MATERIALIZED VIEW" || entry.kind == "FOREIGN TABLE" ||
		entry.kind == "SEQUENCE" || entry.kind == "FUNCTION" || entry.kind == "PROCEDURE" || entry.kind == "TYPE" || entry.kind == "DOMAIN" ||
		entry.kind == "PUBLICATION" || entry.kind == "STATISTICS":
		what = strings.ToLower(entry.kind) + " " + name
	case entry.kind == "TRIGGER":
		what = "triggers of table " + name
	case entry.kind == "POLICY" || entry.kind == "RULE" || entry.kind == "ROW SECURITY":
		what = strings.ToLower(entry.kind) + " of table " + name
	case entry.kind == "BLOB" || entry.kind == "BLOBS" || entry.kind == "BLOB METADATA":
		what = "large objects"
	case entry.kind == "":
		what = entry.rest
	case entry.schema == p.schema && !part && !slices.Contains(p.skipped, "table "+name):
		what = strings.ToLower(entry.kind) + " " + entry.rest
	}
	if what != "" && !slices.Contains(p.skipped, what) {
		p.skipped = append(p.skipped, what)
	}
}

// load writes the commands and rows for the chosen entries to read.
func (p *restorePlan) load(ctx context.Context, read func(io.Reader) error) error {
	list, err := os.CreateTemp("", "supermetry-restore-*.list")
	if err != nil {
		return fmt.Errorf("create temporary restore file: %w", err)
	}
	defer os.Remove(list.Name())
	_, err = list.WriteString(strings.Join(p.entries, "\n") + "\n")
	if err := errors.Join(err, list.Close()); err != nil {
		return fmt.Errorf("write temporary restore file: %w", err)
	}
	return p.read(ctx, []string{"--no-owner", "--use-list", list.Name(), "--file", "-"}, read)
}
