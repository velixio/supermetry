package updatedocker_test

import (
	"context"
	"strings"
	"testing"

	"supermetry/internal/installer"
	"supermetry/internal/updatedocker"
	"supermetry/internal/updatehelper"
)

// The updater must accept what the installer writes, or no Docker install can
// be updated from the dashboard.
func TestBackendUpdatesTheComposeFileOfTheInstaller(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t)
	compose := installer.RenderCompose(installer.ComposeValues{Version: "1.1.0", Image: "download", Ref: oldImage, ListenHost: "127.0.0.1", Port: "8787", Updater: true, UpdaterGID: "995"})
	fixture.fs.files[updatedocker.ComposeFilePath] = compose
	job := updatehelper.Job{ID: "42", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
	for _, step := range []updatehelper.State{
		updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified, updatehelper.StateBackup,
		updatehelper.StateStopping, updatehelper.StateActivating, updatehelper.StateRestarting, updatehelper.StateHealthCheck,
	} {
		if err := fixture.backend.RunStep(context.Background(), step, job); err != nil {
			t.Fatalf("RunStep(%s): %v; %d commands ran", step, err, len(fixture.runner.calls))
		}
	}
	want := strings.Replace(string(compose), oldImage, newImage, 1)
	if got := string(fixture.fs.files[updatedocker.ComposeFilePath]); got != want {
		t.Fatalf("updated Compose file =\n%s\nwant\n%s", got, want)
	}
}
