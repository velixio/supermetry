package query_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/privacy"
	"supermetry/internal/siteexport"
)

func exportFiles(t *testing.T, pool *pgxpool.Pool, from, to string) (map[string]string, siteexport.Manifest) {
	t.Helper()
	exporter := siteexport.New(pool)
	exporter.SetTrackingMode(privacy.Identified)
	var output bytes.Buffer
	if err := exporter.Write(context.Background(), &output, 1, day(from), day(to)); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len()))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, file := range archive.File {
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(reader)
		reader.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[file.Name] = string(content)
	}
	var manifest siteexport.Manifest
	if err := json.Unmarshal([]byte(files[siteexport.ManifestName]), &manifest); err != nil {
		t.Fatal(err)
	}
	delete(files, siteexport.ManifestName)
	return files, manifest
}

type exportedEvents struct{ events, micros int64 }

// addEvents counts the events and the revenue of a file by day, name and currency.
func addEvents(t *testing.T, counts map[[3]string]exportedEvents, content string) {
	t.Helper()
	rows, err := csv.NewReader(bytes.NewReader([]byte(content))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	column := map[string]int{}
	for i, name := range rows[0] {
		column[name] = i
	}
	for _, row := range rows[1:] {
		key := [3]string{row[column["day"]], row[column["event"]], row[column["revenue_currency"]]}
		count := counts[key]
		events, err := strconv.ParseInt(row[column["events"]], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		count.events += events
		if micros := row[column["revenue_micros"]]; micros != "" {
			amount, err := strconv.ParseInt(micros, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			count.micros += amount
		}
		counts[key] = count
	}
}

func TestExportOfRemovedDays(t *testing.T) {
	const totals = "custom_event_totals.csv"
	pool := detailFixture(t)
	before, manifest := exportFiles(t, pool, "2026-10-04", "2026-10-07")
	if _, exists := before[totals]; exists || manifest.SchemaVersion != 1 || manifest.DetailsAvailableFrom != "" {
		t.Errorf("without removed days: version %d, details from %q, totals %v", manifest.SchemaVersion, manifest.DetailsAvailableFrom, exists)
	}
	removeDetails(t, pool, detailEngine(t, pool, detailGoals), "2026-10-04", "2026-10-05")
	after, manifest := exportFiles(t, pool, "2026-10-04", "2026-10-07")
	if manifest.SchemaVersion != 2 || manifest.DetailsAvailableFrom != "2026-10-06" {
		t.Errorf("version %d, details from %q", manifest.SchemaVersion, manifest.DetailsAvailableFrom)
	}
	if len(before["utm_terms.csv"]) < 200 {
		t.Errorf("the days have too few visits with a term: %s", before["utm_terms.csv"])
	}

	all, together := map[[3]string]exportedEvents{}, map[[3]string]exportedEvents{}
	addEvents(t, all, before["custom_events.csv"])
	addEvents(t, together, after["custom_events.csv"])
	kept := len(together)
	addEvents(t, together, after[totals])
	if !maps.Equal(all, together) || kept == 0 || kept == len(together) {
		t.Errorf("the events of both files are not those of before\n before %v\n after  %v", all, together)
	}
	delete(after, totals)
	for name, content := range before {
		if name != "custom_events.csv" && content != after[name] {
			t.Errorf("%s has changed\n before %s\n after  %s", name, content, after[name])
		}
	}
	if !slices.Equal(slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after))) {
		t.Errorf("files: %v", slices.Sorted(maps.Keys(after)))
	}

	// A range without such a day is as before.
	if files, manifest := exportFiles(t, pool, "2026-10-06", "2026-10-07"); files[totals] != "" || manifest.SchemaVersion != 1 || manifest.DetailsAvailableFrom != "" {
		t.Errorf("from the first day with visits: %+v", manifest)
	}
	// The events of a day that is marked and still has them count once. It is the last closed day,
	// so nobody but its 4 visitors has used "signup" in the days that count for its names.
	all[[3]string{"2026-10-06", "Other", ""}] = all[[3]string{"2026-10-06", "signup", ""}]
	delete(all, [3]string{"2026-10-06", "signup", ""})
	markDetails(t, pool, detailEngine(t, pool, detailGoals), "2026-10-06")
	marked, _ := exportFiles(t, pool, "2026-10-04", "2026-10-07")
	together = map[[3]string]exportedEvents{}
	addEvents(t, together, marked["custom_events.csv"])
	addEvents(t, together, marked[totals])
	if !maps.Equal(all, together) {
		t.Errorf("with a marked day\n before %v\n after  %v", all, together)
	}
}
