package updatedocker_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"supermetry/internal/updatedocker"
	"supermetry/internal/updatehelper"
	"supermetry/internal/updater/release"
)

func migrations(versions ...int64) updatehelper.Schema {
	return updatehelper.Schema{Version: slices.Max(versions), Migrations: versions}
}

// The database has numbers with a gap, and the new version, which does not start,
// may have applied one below the highest.
func TestAMigrationBelowTheHighestBlocksTheWayBack(t *testing.T) {
	t.Parallel()
	before := migrations(1, 2, 41)
	for _, tt := range []struct {
		name  string
		after updatehelper.Schema
		older bool   // the job was begun by a helper that kept only the highest number
		list  string // damages the preserved list
		state updatehelper.State
		runs  string
	}{
		{name: "nothing applied", after: before, state: updatehelper.StateFailed, runs: oldImage},
		{name: "a lower one applied", after: migrations(1, 2, 3, 41), state: updatehelper.StateRecoveryRequired},
		{name: "a higher one applied", after: migrations(1, 2, 41, 42), state: updatehelper.StateRecoveryRequired},
		{name: "older helper, nothing applied", after: before, older: true, state: updatehelper.StateFailed, runs: oldImage},
		{name: "older helper, a higher one applied", after: migrations(1, 2, 41, 42), older: true, state: updatehelper.StateRecoveryRequired},
		{name: "damaged list", after: before, list: "[1,", state: updatehelper.StateRecoveryRequired},
	} {
		for _, restarted := range []bool{false, true} { // the helper, before the check of the new version
			h := newHost()
			h.crashes = true
			h.probe.applied = func() updatehelper.Schema {
				if h.container == newImage {
					return tt.after
				}
				return before
			}
			docker, path := h.runner.on, updatedocker.MigrationsPath("42")
			h.runner.on = func(args []string) error {
				if args[0] == "compose" && args[5] == "up" && h.container == oldImage {
					if h.fs.files[path] == nil {
						t.Errorf("%s: no list of migrations", tt.name)
					}
					if tt.older {
						delete(h.fs.files, path)
					} else if tt.list != "" {
						h.fs.files[path] = []byte(tt.list)
					}
				}
				return docker(args)
			}
			if restarted {
				h.failFrom = updatehelper.StateHealthCheck
				_ = h.update(t)
				h.saveErr, h.failFrom = nil, ""
				h.job, _ = h.engine.Recover(context.Background(), "42")
			} else {
				_ = h.update(t)
			}
			if h.job.State != tt.state || tt.runs != "" && h.running != tt.runs || tt.runs == "" && h.running == oldImage {
				t.Errorf("%s (restarted %t): job %s, running %q", tt.name, restarted, h.job.State, h.running)
			}
		}
	}
}

// The previous version does not know that days can have only their totals. Without such a day it
// starts again, otherwise a person has to choose.
func TestDaysWithoutVisitsBlockTheWayBack(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name          string
		before, after updatehelper.Schema
		older         bool // the job was begun by a helper that kept only the highest number
		marked        updatehelper.MarkedDays
		err           error
		state         updatehelper.State
	}{
		{name: "no day", before: migrations(1, 2, 41), after: migrations(1, 2, 41, 358), state: updatehelper.StateFailed},
		{name: "a day that waits", before: migrations(1, 2, 41), after: migrations(1, 2, 41, 358), marked: updatehelper.MarkedDays{Waiting: 1}, state: updatehelper.StateRecoveryRequired},
		{name: "a day without visits", before: migrations(1, 2, 41), after: migrations(1, 2, 41, 358), marked: updatehelper.MarkedDays{Emptied: 1}, state: updatehelper.StateRecoveryRequired},
		{name: "older helper", before: migrations(1, 2, 41), after: migrations(1, 2, 41, 358), older: true, marked: updatehelper.MarkedDays{Waiting: 1}, state: updatehelper.StateRecoveryRequired},
		{name: "not known", before: migrations(1, 2, 41), after: migrations(1, 2, 41, 358), err: errors.New("away"), state: updatehelper.StateRecoveryRequired},
		{name: "a version that knows them", before: migrations(1, 2, 358), after: migrations(1, 2, 358, 359), marked: updatehelper.MarkedDays{Waiting: 1, Emptied: 4}, state: updatehelper.StateFailed},
		{name: "a gap", before: migrations(1, 2, 359), after: migrations(1, 2, 358, 359), marked: updatehelper.MarkedDays{Emptied: 1}, state: updatehelper.StateRecoveryRequired},
	} {
		h := newHost()
		h.crashes = true
		h.manifest.Schema = release.Schema{Version: tt.after.Version, RollbackCompatible: true}
		h.backup.result.SchemaVersion = tt.before.Version
		h.probe.marked, h.probe.markedErr = tt.marked, tt.err
		h.probe.applied = func() updatehelper.Schema {
			if h.container == newImage {
				return tt.after
			}
			return tt.before
		}
		docker, path := h.runner.on, updatedocker.MigrationsPath("42")
		h.runner.on = func(args []string) error {
			if tt.older && args[0] == "compose" && args[5] == "up" && h.container == oldImage {
				delete(h.fs.files, path)
			}
			return docker(args)
		}
		_ = h.update(t)
		if h.job.State != tt.state || (h.running == oldImage) != (tt.state == updatehelper.StateFailed) {
			t.Errorf("%s: job %s, running %q", tt.name, h.job.State, h.running)
		}
	}
}

// The helper stopped during the activation. It goes on only if the database can have
// become like this by the update: the new version keeps every migration, and as long as
// the old image is in place, nothing has applied one.
func TestAnActivationResumesOnlyWithItsOwnMigrations(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		now      updatehelper.Schema
		old, new bool // may go on with this image in the Compose file
	}{
		{"nothing applied", migrations(1, 2, 41), true, true},
		{"a lower one applied", migrations(1, 2, 3, 41), false, true},
		{"a higher one applied", migrations(1, 2, 41, 42), false, true},
		{"one is missing", migrations(1, 41), false, false},
		{"one is missing, a higher one applied", migrations(1, 41, 42), false, false},
		{"a migration of a later version", migrations(1, 2, 41, 42, 43), false, false},
	} {
		for image, want := range map[string]bool{oldImage: tt.old, newImage: tt.new} {
			h := newHost()
			h.probe.applied = func() updatehelper.Schema { return migrations(1, 2, 41) }
			h.failFrom = updatehelper.StateActivating
			_ = h.update(t)
			if image == newImage {
				install(newImage, 42)(h) // as the activation and the start do
			}
			h.running = ""
			if got := h.imageOf(updatedocker.ComposeFilePath); got != image || h.container != image {
				t.Fatalf("Compose file %q, container %q; want %q", got, h.container, image)
			}
			h.probe.applied = func() updatehelper.Schema { return tt.now }
			err := h.engine.Backend.(updatehelper.ActivationResumer).CheckResume(context.Background(), h.job)
			if want != (err == nil) || !want && !errors.Is(err, updatehelper.ErrRecoveryRequired) {
				t.Errorf("%s, image %s: %v, want it to go on: %t", tt.name, image, err, want)
			}
		}
	}
}

// An older helper refuses a field that it does not know, and takes other files that
// end in .json for jobs.
func TestAnOlderHelperCanReadTheFilesOfAJob(t *testing.T) {
	t.Parallel()
	h := newHost()
	if err := h.update(t); err != nil || h.job.State != updatehelper.StateComplete {
		t.Fatalf("job %s, %v", h.job.State, err)
	}
	if strings.HasSuffix(updatedocker.MigrationsPath("42"), ".json") {
		t.Error("the list of migrations looks like a job")
	}
	for path, data := range h.fs.files {
		if !strings.HasSuffix(path, "/42.backup.json") {
			continue
		}
		var metadata map[string]any
		if err := json.Unmarshal(data, &metadata); err != nil {
			t.Fatal(err)
		}
		for _, known := range []string{"path", "sha256", "size", "schema_version"} {
			if _, ok := metadata[known]; !ok {
				t.Errorf("no field %s", known)
			}
			delete(metadata, known)
		}
		if len(metadata) != 0 {
			t.Errorf("new fields: %v", metadata)
		}
		return
	}
	t.Error("no backup metadata")
}
