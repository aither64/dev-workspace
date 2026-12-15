//go:build linux

package web

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestIRCAuthorityWatchExistingTeamLockIsReadOnly(t *testing.T) {
	state, workspace := t.TempDir(), t.TempDir()
	const slug = "2026-12-15-team-watch"
	team, err := teamruntime.NewStore(state, workspace)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := team.LockOperation(t.Context(), slug)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	directory := userstate.WorkspaceDirectory(state, "codex-teams", workspace)
	roster := filepath.Join(directory, slug+".json")
	if err := os.WriteFile(roster, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	watch, err := watchIRCAuthority([]string{roster})
	if err != nil {
		t.Fatal(err)
	}
	defer watch.close()
	if err := watch.drain(); err != nil {
		t.Fatal(err)
	}

	unlock, err = team.LockOperationShared(t.Context(), slug)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := watch.drain(); err != nil {
		t.Fatalf("shared Team admission disarmed the unchanged watch: %v", err)
	}
	if _, err := team.Update(t.Context(), "sibling", "fixture-root", true, func(*teamruntime.Roster) error {
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := watch.drain(); err != nil {
		t.Fatalf("a sibling roster update disarmed the watch: %v", err)
	}

	if err := os.Chmod(directory, 0750); err != nil {
		t.Fatal(err)
	}
	unlock, err = team.LockOperationShared(t.Context(), slug)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	info, err := os.Stat(directory)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("Team admission did not restore private directory mode: %v", err)
	}
	if err := watch.drain(); err == nil {
		t.Fatal("the watch survived a real authority mode change that was restored")
	}
}

func TestIRCAuthorityWatchHoldsRestoredLinkAndIgnoresSibling(t *testing.T) {
	root := t.TempDir()
	selected := filepath.Join(root, "selected")
	if err := os.Mkdir(selected, 0700); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(root, "profile")
	if err := os.Symlink("selected", profile); err != nil {
		t.Fatal(err)
	}
	watched := filepath.Join(profile, "authority.json")
	lock := filepath.Join(selected, "authority.lock")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	watch, err := watchIRCAuthority([]string{watched, lock})
	if err != nil {
		t.Fatal(err)
	}
	defer watch.close()
	if err := os.WriteFile(filepath.Join(selected, "unrelated.json"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(lock, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := watch.drain(); err != nil {
		t.Fatal("an unrelated file or an unchanged lock invalidated the admitted pair")
	}
	temporary := filepath.Join(root, "profile.tmp")
	if err := os.Symlink("selected", temporary); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temporary, profile); err != nil {
		t.Fatal(err)
	}
	if current, err := filepath.EvalSymlinks(profile); err != nil || current != selected {
		t.Fatal("fixture did not restore the same authority target")
	}
	for range 2 {
		if err := watch.drain(); err == nil {
			t.Fatal("same-target replacement did not irreversibly disarm the pair")
		}
	}
}

func TestIRCAuthorityWatchHoldsBoundPathAndParentLoss(t *testing.T) {
	for _, parent := range []bool{false, true} {
		root := t.TempDir()
		dir := filepath.Join(root, "receipt")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "binding.json")
		watch, err := watchIRCAuthority([]string{path})
		if err != nil {
			t.Fatal(err)
		}
		defer watch.close()
		if parent {
			err = os.Rename(dir, filepath.Join(root, "moved"))
		} else {
			err = os.WriteFile(path, []byte("exact fixture path"), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := watch.drain(); err == nil {
			t.Fatal("relevant creation or parent loss did not disarm the pair")
		}
	}
}
