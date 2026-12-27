package updatebinary

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"supermetry/internal/updatehelper"
	"supermetry/internal/updater/release"
)

// The database has numbers with a gap, and the new version, which does not start,
// may have applied one below the highest.
func TestAMigrationBelowTheHighestBlocksTheWayBack(t *testing.T) {
	t.Parallel()
	const old, activated = "/opt/supermetry/versions/v1.1.0", "/opt/supermetry/versions/v1.2.0"
	migrations := func(versions ...int64) updatehelper.Schema {
		return updatehelper.Schema{Version: slices.Max(versions), Migrations: versions}
	}
	before := migrations(1, 2, 149)
	for _, tt := range []struct {
		name  string
		after updatehelper.Schema
		older bool   // the job was begun by a helper that kept only the highest number
		list  string // damages the preserved list
		link  string
	}{
		{name: "nothing applied", after: before, link: old},
		{name: "a lower one applied", after: migrations(1, 2, 3, 149), link: activated},
		{name: "a higher one applied", after: migrations(1, 2, 149, 150), link: activated},
		{name: "older helper, nothing applied", after: before, older: true, link: old},
		{name: "older helper, a higher one applied", after: migrations(1, 2, 149, 150), older: true, link: activated},
		{name: "damaged list", after: before, list: "[1,", link: activated},
	} {
		backend, fixture := newFixture(t, release.Schema{Version: 150})
		backend.currentSchema = before
		fixture.probe.applied = func() updatehelper.Schema { return before }
		job := updatehelper.Job{ID: "12345690", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
		for _, step := range []updatehelper.State{updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified, updatehelper.StateStopping, updatehelper.StateBackup, updatehelper.StateActivating} {
			if err := backend.RunStep(context.Background(), step, job); err != nil {
				t.Fatalf("%s: %s: %v", tt.name, step, err)
			}
			job.State = step
		}
		path := backend.migrationsPath(job)
		if _, err := fixture.fs.ReadFile(path); err != nil {
			t.Errorf("%s: no list of migrations: %v", tt.name, err)
		}
		if tt.older {
			_ = fixture.fs.Remove(path)
		} else if tt.list != "" {
			_ = fixture.fs.WriteFile(path, []byte(tt.list), 0o600)
		}
		fixture.runner.active = false
		fixture.probe.applied = func() updatehelper.Schema { return tt.after }
		fixture.probe.statuses = []HealthStatus{{Version: "v1.1.0", SchemaVersion: 149}}
		if err := backend.CheckResume(context.Background(), job); (err != nil) != (tt.list != "") {
			t.Errorf("%s: resume: %v", tt.name, err)
		}
		err := backend.Recover(context.Background(), updatehelper.RecoveryFailSafely, job)
		link, _ := fixture.fs.Readlink("/opt/supermetry/current")
		if link != tt.link || errors.Is(err, ErrRecoveryRequired) != (tt.link == activated) {
			t.Errorf("%s: link %s (%v)", tt.name, link, err)
		}
	}
}

// The previous version does not know that days can have only their totals. Without such a day it
// starts again, otherwise a person has to choose.
func TestDaysWithoutVisitsBlockTheWayBack(t *testing.T) {
	t.Parallel()
	const old = "/opt/supermetry/versions/v1.1.0"
	schema := func(versions ...int64) updatehelper.Schema {
		return updatehelper.Schema{Version: slices.Max(versions), Migrations: versions}
	}
	older, knows := schema(1, 2, 149), schema(1, 2, 149, 358)
	for _, tt := range []struct {
		name          string
		before, after updatehelper.Schema
		marked        updatehelper.MarkedDays
		err           error
		back, person  bool
	}{
		{"no day", older, schema(1, 2, 149, 358), updatehelper.MarkedDays{}, nil, true, false},
		{"a day that waits", older, schema(1, 2, 149, 358), updatehelper.MarkedDays{Waiting: 1}, nil, false, true},
		{"a day without visits", older, schema(1, 2, 149, 358), updatehelper.MarkedDays{Emptied: 1}, nil, false, true},
		{"not known now", older, schema(1, 2, 149, 358), updatehelper.MarkedDays{}, errors.New("away"), false, false},
		{"a version that knows them", knows, schema(1, 2, 149, 358, 359), updatehelper.MarkedDays{Emptied: 1}, nil, true, false},
	} {
		backend, fixture := newFixture(t, release.Schema{Version: tt.after.Version, RollbackCompatible: true})
		backend.currentSchema = tt.before
		fixture.probe.schema = tt.before.Version
		fixture.probe.applied = func() updatehelper.Schema { return tt.before }
		fixture.backup.schema = tt.before.Version
		job := updatehelper.Job{ID: "12345692", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
		for _, step := range []updatehelper.State{updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified, updatehelper.StateStopping, updatehelper.StateBackup, updatehelper.StateActivating} {
			if err := backend.RunStep(context.Background(), step, job); err != nil {
				t.Fatalf("%s: %s: %v", tt.name, step, err)
			}
			job.State = step
		}
		fixture.runner.active = false
		fixture.probe.applied = func() updatehelper.Schema { return tt.after }
		fixture.probe.marked, fixture.probe.markedErr = tt.marked, tt.err
		fixture.probe.statuses = []HealthStatus{{Version: "v1.1.0", SchemaVersion: tt.before.Version}}
		err := backend.Recover(context.Background(), updatehelper.RecoveryFailSafely, job)
		link, _ := fixture.fs.Readlink("/opt/supermetry/current")
		if (link == old) != tt.back || (err == nil) != tt.back || errors.Is(err, ErrRecoveryRequired) != tt.person || fixture.runner.active != tt.back {
			t.Errorf("%s: link %s, running %t (%v)", tt.name, link, fixture.runner.active, err)
		}
	}
}

// The helper stopped during the activation. It goes on only if the database can have
// become like this by the update: the new version keeps every migration, and as long as
// the link names the old version, nothing has applied one.
func TestAnActivationResumesOnlyWithItsOwnMigrations(t *testing.T) {
	t.Parallel()
	const old, activated = "/opt/supermetry/versions/v1.1.0", "/opt/supermetry/versions/v1.2.0"
	schema := func(versions ...int64) updatehelper.Schema {
		return updatehelper.Schema{Version: slices.Max(versions), Migrations: versions}
	}
	before := schema(1, 2, 149)
	for _, tt := range []struct {
		name     string
		now      updatehelper.Schema
		old, new bool // may go on with the link to this version
	}{
		{"nothing applied", before, true, true},
		{"a lower one applied", schema(1, 2, 3, 149), false, true},
		{"a higher one applied", schema(1, 2, 149, 150), false, true},
		{"one is missing", schema(1, 149), false, false},
		{"one is missing, a higher one applied", schema(1, 149, 150), false, false},
		{"a migration of a later version", schema(1, 2, 149, 150, 151), false, false},
	} {
		for target, want := range map[string]bool{old: tt.old, activated: tt.new} {
			backend, fixture := newFixture(t, release.Schema{Version: 150})
			backend.currentSchema = before
			fixture.probe.applied = func() updatehelper.Schema { return before }
			job := updatehelper.Job{ID: "12345691", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
			steps := []updatehelper.State{updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified, updatehelper.StateStopping, updatehelper.StateBackup}
			if target == activated {
				steps = append(steps, updatehelper.StateActivating)
			}
			for _, step := range steps {
				if err := backend.RunStep(context.Background(), step, job); err != nil {
					t.Fatalf("%s: %s: %v", tt.name, step, err)
				}
				job.State = step
			}
			job.State = updatehelper.StateActivating // saved before the step
			if link, err := fixture.fs.Readlink("/opt/supermetry/current"); err != nil || link != target {
				t.Fatalf("link %q, %v; want %q", link, err, target)
			}
			fixture.runner.active = false
			fixture.probe.applied = func() updatehelper.Schema { return tt.now }
			err := backend.CheckResume(context.Background(), job)
			if want != (err == nil) || !want && !errors.Is(err, ErrRecoveryRequired) {
				t.Errorf("%s, link to %s: %v, want it to go on: %t", tt.name, target, err, want)
			}
		}
	}
}

// An older helper refuses a field that it does not know.
func TestAnOlderHelperCanReadTheStateOfAJob(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(persistedState{})
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	for _, known := range []string{"current_version", "current_schema", "old_target", "manifest", "artifact", "binary_sha256", "backup_path"} {
		delete(state, known)
	}
	if len(state) != 0 {
		t.Errorf("new fields: %v", state)
	}
}
