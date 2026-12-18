//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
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

func TestFullIRCRoomWatchTransitionContention(t *testing.T) {
	const noisyRelease = "release with sibling traffic"
	for _, name := range []string{"release", noisyRelease, "sustained", "lifecycle", "canceled", "startup", "authority"} {
		t.Run(name, func(t *testing.T) {
			mode := name
			if name == noisyRelease {
				mode = "release"
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			state, workspace := t.TempDir(), t.TempDir()
			receipt := snajpagentNewFixture()
			receipt.Workspace = workspace
			team, err := freezeSnajpagentNewTeam(managedFullTeamFixture(2), nil)
			if err != nil {
				t.Fatal(err)
			}
			receipt.Request.Team = team
			slug := receipt.Request.Slug
			const app = "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture"
			roster := fullRoomRetryRoster(receipt, app)
			host := supervisor.Observation{}
			host.Descriptor.Workspace, host.Descriptor.AppStorePath = workspace, app
			host.Descriptor.Slug, host.Descriptor.Incarnation = slug, roster.SessionIncarnation
			roster.RoomIRC.SupervisorSHA256 = inputdelivery.Digest(host.WorkerHost())
			request := supervisor.IRCWireRequest{Version: 2, Operation: supervisor.IRCRoomAttach,
				Host: host.WorkerHost(), Generation: roster.RoomIRC.Generation}
			store, err := teamruntime.NewStore(state, workspace)
			if err != nil {
				t.Fatal(err)
			}
			unlock, err := store.LockOperation(ctx, slug)
			if err != nil {
				t.Fatal(err)
			}
			unlock()
			data, err := json.Marshal(roster)
			if err != nil {
				t.Fatal(err)
			}
			rosterDir := userstate.WorkspaceDirectory(state, "codex-teams", workspace)
			if err := os.WriteFile(filepath.Join(rosterDir, slug+".json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			lifecycle := filepath.Join(workspace, "worktrees", ".locks")
			if err := os.MkdirAll(lifecycle, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(state, "transition.lock")
			lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			takeTransition := func() {
				t.Helper()
				if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "startup" {
				takeTransition()
			}
			armed, ticks, recovered := make(chan struct{}), make(chan struct{}, 4), make(chan struct{}, 1)
			checks := 0
			config := SnajpagentTeamConfig{PackageRoot: app, HostStateRoot: state, AuthorityDir: filepath.Join(state, "authority"),
				Catalog:       &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"},
				Scope:         SnajpagentReceiptScope{WorkspaceName: "fixture", UserStateRoot: state, Workspace: workspace},
				IRCWatchPaths: []string{path},
				Check: func(checkCtx context.Context, _ *os.File, _ bool) error {
					checks++
					if mode == "authority" && checks > 1 {
						return unix.EWOULDBLOCK // Only the transition syscall may wait.
					}
					if _, retry := checkCtx.Deadline(); retry {
						recovered <- struct{}{}
					}
					return checkCtx.Err()
				}}
			authority := snajpagentRoomAuthority(config, "")
			done := make(chan error, 1)
			go func() {
				done <- authority.Watch(ctx, host, request, func() bool {
					select {
					case ticks <- struct{}{}:
					default:
					}
					return true
				}, func(func() error) { close(armed) })
			}()
			if mode == "startup" {
				if err := awaitPairedNewSplit(t, done); !errors.Is(err, unix.EWOULDBLOCK) {
					t.Fatalf("busy startup watch returned %v", err)
				}
				return
			}
			awaitPairedNewSplit(t, armed)
			awaitPairedNewSplit(t, ticks) // Initial check.
			if mode != "authority" {
				takeTransition()
			}
			if name == noisyRelease || mode == "sustained" || mode == "lifecycle" {
				// Wake the watch before the first recheck is due and keep
				// waking it through contention or real invalidation.
				sibling := filepath.Join(lifecycle, "sibling.json")
				if err := os.WriteFile(sibling, []byte("unrelated"), 0600); err != nil {
					t.Fatal(err)
				}
				traffic, stop := context.WithCancel(ctx)
				stopped := make(chan struct{})
				defer func() { stop(); <-stopped }()
				go func() {
					defer close(stopped)
					ticker := time.NewTicker(10 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-traffic.Done():
							return
						case <-ticker.C:
							_ = os.WriteFile(sibling, []byte("unrelated"), 0600)
						}
					}
				}()
			}
			awaitPairedNewSplit(t, ticks) // First armed check while the lock is held.
			if mode == "release" {
				err := authority.Admit(ctx, host, request, func(supervisor.IRCRoomGrant) error {
					t.Error("transition contention admitted an IRC effect")
					return nil
				})
				if !errors.Is(err, unix.EWOULDBLOCK) {
					t.Fatalf("effect admission under transition EX returned %v", err)
				}
			}
			want := error(unix.EWOULDBLOCK)
			switch mode {
			case "release", "lifecycle", "canceled":
				timer := time.NewTimer(75 * time.Millisecond)
				select {
				case err := <-done:
					timer.Stop()
					t.Fatalf("transient contention stopped the room watch: %v", err)
				case <-timer.C:
				}
				switch mode {
				case "release":
					if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
						t.Fatal(err)
					}
					awaitPairedNewSplit(t, recovered)
					current, err := store.LoadSnajpagent(slug)
					if err != nil || !reflect.DeepEqual(current.RoomIRC, roster.RoomIRC) {
						t.Fatalf("recheck changed the original room: %v", err)
					}
					cancel()
					want = context.Canceled
				case "lifecycle":
					if err := os.WriteFile(filepath.Join(lifecycle, slug+".archive.json"), []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
					want = teamruntime.ErrSnajpagentTeamHeld
				case "canceled":
					cancel()
					want = context.Canceled
				}
			}
			held := awaitPairedNewSplit(t, done)
			if !errors.Is(held, want) {
				t.Fatalf("watch returned %v, want %v", held, want)
			}
			if mode == "sustained" || mode == "lifecycle" || mode == "authority" {
				if err := authority.Fence(ctx, host, request); err != nil {
					t.Fatal(err)
				}
				current, err := store.LoadSnajpagent(slug)
				if err != nil || current.RoomIRC.State != "closing" {
					t.Fatalf("refused watch did not retain its close fence: %v", err)
				}
			}
		})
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
