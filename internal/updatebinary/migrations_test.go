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
