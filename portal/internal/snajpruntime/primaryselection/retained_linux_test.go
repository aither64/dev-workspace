package primaryselection

import (
	"os"
	"path/filepath"
	"testing"
)

func TestManagedPrimaryRetainedProjectionIsPassive(t *testing.T) {
	for _, test := range []struct {
		mode     string
		terminal bool
	}{{"pending-lost", false}, {"pending", true}} {
		t.Run(test.mode, func(t *testing.T) {
			f := newManagedFixture(t, test.mode)
			model, effort := "second", "high"
			intent := f.intent(t, browserID, &model, &effort)
			_, _ = f.ChangeWorkerProvider(t.Context(), f.id, intent)
			path, err := f.Store.path(f.scope.Session.Workspace, browserID)
			if err != nil {
				t.Fatal(err)
			}
			before, events := fixtureFile(t, path), fixtureFile(t, f.events)
			f.lost, f.denied = true, true

			if f.Store.RetainedDirectory(f.scope.Session.Workspace) != filepath.Dir(path) {
				t.Fatal("retained inventory selected a different namespace")
			}
			scope, origin, terminal, err := f.Store.InspectRetained(t.Context(), f.scope.Session.Workspace, filepath.Base(path))
			if err != nil || scope != f.scope || terminal != test.terminal || !origin.MatchesRetained(scope, f.live.Custody) {
				t.Fatalf("retained provider result differs from original issuance: %v, terminal=%t", err, terminal)
			}
			foreign := f.live.Custody
			foreign.Owner.InstanceID = nativeRoot
			if origin.MatchesRetained(scope, foreign) {
				t.Fatal("retained operation matched a replacement owner")
			}
			if _, _, _, err := f.Store.InspectRetained(t.Context(), f.scope.Session.Workspace, "../"+filepath.Base(path)); err == nil {
				t.Fatal("retained reader accepted a compound path")
			}
			if _, _, _, err := f.Store.InspectRetained(t.Context(), t.TempDir(), filepath.Base(path)); !os.IsNotExist(err) {
				t.Fatalf("retained reader accepted foreign scope: %v", err)
			}
			if fixtureFile(t, path) != before || fixtureFile(t, f.events) != events {
				t.Fatal("retained inspection changed evidence or contacted the owner")
			}
		})
	}
}
