//go:build linux

package web

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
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
	const (
		noisyRelease    = "release with sibling traffic"
		additiveInstall = "additive update helper"
	)
	for _, name := range []string{noisyRelease, additiveInstall, "prolonged", "delayed recheck", "lifecycle", "control", "maintenance", "restored", "canceled", "startup", "authority"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mode := name
			if name == noisyRelease || name == additiveInstall {
				mode = "prolonged"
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
			authorityPath := filepath.Join(state, "authority.json")
			if err := os.WriteFile(authorityPath, []byte("current authority"), 0600); err != nil {
				t.Fatal(err)
			}
			armed, locked, busy := make(chan struct{}), make(chan struct{}, 1), make(chan struct{}, 1)
			recheckStarted, recheckContinue := make(chan struct{}), make(chan struct{})
			var controlLost, maintenanceHeld atomic.Bool
			checks := 0
			config := SnajpagentTeamConfig{PackageRoot: app, HostStateRoot: state, AuthorityDir: filepath.Join(state, "authority"),
				Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"},
				Scope:   SnajpagentReceiptScope{WorkspaceName: "fixture", UserStateRoot: state, Workspace: workspace},
				IRCWatchPaths: []IRCAuthorityPath{
					{Path: path, Component: supervisor.IRCRoomComponentTransition},
					{Path: authorityPath, Component: supervisor.IRCRoomComponentAuthority},
				},
				Check: func(checkCtx context.Context, _ *os.File, _ bool) error {
					checks++
					if mode == "authority" && checks > 1 {
						return unix.EWOULDBLOCK // Only the transition syscall may defer.
					}
					if mode == "delayed recheck" && checks == 2 {
						close(recheckStarted)
						select {
						case <-recheckContinue:
						case <-checkCtx.Done():
							return checkCtx.Err()
						}
					}
					select {
					case locked <- struct{}{}:
					default:
					}
					return checkCtx.Err()
				},
				CheckIRCRoomWatch: func(checkCtx context.Context, _ *os.File) error {
					if maintenanceHeld.Load() {
						return teamruntime.ErrSnajpagentTeamHeld
					}
					select {
					case busy <- struct{}{}:
					default:
					}
					return checkCtx.Err()
				},
			}
			authority := snajpagentRoomAuthority(config, "")
			done := make(chan error, 1)
			observed := make(chan error, 1)
			go func() {
				done <- authority.Watch(ctx, host, request, func() bool {
					return !controlLost.Load()
				}, func(func() error) { close(armed) }, func(err error) {
					observed <- err
				})
			}()
			if mode == "startup" {
				if err := awaitPairedNewSplit(t, done); !errors.Is(err, unix.EWOULDBLOCK) {
					t.Fatalf("busy startup watch returned %v", err)
				}
				return
			}
			awaitPairedNewSplit(t, armed)
			awaitPairedNewSplit(t, locked) // Initial check.
			if mode != "authority" {
				takeTransition()
			}
			if name == additiveInstall {
				// Add the new policy beside the old authority. The incumbent
				// process continues to watch the original files and paths.
				sibling := filepath.Join(state, "snajpagent-update-policy.json")
				if err := os.WriteFile(sibling, []byte(`{"schema":1}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if name == noisyRelease || mode == "lifecycle" {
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
			want := error(teamruntime.ErrSnajpagentTeamHeld)
			if mode != "authority" {
				awaitPairedNewSplit(t, busy)
			}
			switch mode {
			case "prolonged", "delayed recheck":
				streams, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer unix.Close(streams[0])
				defer unix.Close(streams[1])
				// In the running Room, traffic uses these direct streams
				// independently of the transition check.
				exchange := func() {
					t.Helper()
					for side, fd := range streams {
						want := [1]byte{byte(side + 1)}
						if n, err := unix.Write(fd, want[:]); err != nil || n != 1 {
							t.Fatalf("write on original stream: %d %v", n, err)
						}
						var got [1]byte
						if n, err := unix.Read(streams[1-side], got[:]); err != nil || n != 1 || got != want {
							t.Fatalf("read on original stream: %d %v %v", n, got, err)
						}
					}
				}
				if mode == "prolonged" {
					for range 3 {
						select {
						case err := <-done:
							t.Fatalf("ordinary contention stopped the Room: %v", err)
						case <-busy:
							exchange()
						case <-time.After(5 * time.Second):
							t.Fatal("no renewed observation during transition contention")
						}
					}
				}
				for _, operation := range []string{supervisor.IRCRoomAttach, supervisor.IRCRoomRun,
					supervisor.IRCRoomStatus, supervisor.IRCRoomOperator} {
					blocked := request
					blocked.Operation = operation
					err := authority.Admit(ctx, host, blocked, func(supervisor.IRCRoomGrant) error {
						t.Error("transition contention admitted an IRC effect")
						return nil
					})
					if !errors.Is(err, unix.EWOULDBLOCK) {
						t.Fatalf("%s under transition EX returned %v", operation, err)
					}
				}
				if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
					t.Fatal(err)
				}
				exchange()
				if mode == "delayed recheck" {
					awaitPairedNewSplit(t, recheckStarted)
					select {
					case err := <-done:
						t.Fatalf("locked recheck was cut: %v", err)
					case <-time.After(ircAuthorityInterval + 25*time.Millisecond):
					}
					exchange()
					close(recheckContinue)
				}
				awaitPairedNewSplit(t, locked)
				exchange()
				current, err := store.LoadSnajpagent(slug)
				if err != nil || !reflect.DeepEqual(current.RoomIRC, roster.RoomIRC) {
					t.Fatalf("recheck changed the original Room: %v", err)
				}
				cancel()
				want = context.Canceled
			case "lifecycle":
				if err := os.WriteFile(filepath.Join(lifecycle, slug+".archive.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			case "control":
				controlLost.Store(true)
			case "maintenance":
				maintenanceHeld.Store(true)
			case "restored":
				replacement := authorityPath + ".tmp"
				if err := os.WriteFile(replacement, []byte("current authority"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(replacement, authorityPath); err != nil {
					t.Fatal(err)
				}
			case "canceled":
				cancel()
				want = context.Canceled
			case "authority":
				want = unix.EWOULDBLOCK
			}
			held := awaitPairedNewSplit(t, done)
			if !errors.Is(held, want) {
				t.Fatalf("watch returned %v, want %v", held, want)
			}
			if want != context.Canceled {
				if published := awaitPairedNewSplit(t, observed); !errors.Is(held, published) {
					t.Fatalf("published watch cause %v differs from returned cause %v", published, held)
				}
			}
			var loss *supervisor.IRCRoomLoss
			switch mode {
			case "control":
				requireIRCRoomWatchLoss(t, held, supervisor.IRCRoomWatchWriterControl, 0, 0)
			case "maintenance", "authority":
				requireIRCRoomWatchLoss(t, held, supervisor.IRCRoomWatchAuthority, 0, 0)
			case "lifecycle":
				requireIRCRoomWatchLoss(t, held, supervisor.IRCRoomWatchComponentChanged, supervisor.IRCRoomComponentLifecycle, supervisor.IRCRoomEventCreate)
			case "restored":
				requireIRCRoomWatchLoss(t, held, supervisor.IRCRoomWatchComponentChanged, supervisor.IRCRoomComponentAuthority, supervisor.IRCRoomEventMove)
			default:
				if errors.As(held, &loss) {
					t.Fatalf("ordinary cancellation returned a loss: %+v", loss)
				}
			}
			if want != context.Canceled {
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
	watch, err := watchIRCAuthorityPaths([]IRCAuthorityPath{
		{Path: watched, Component: supervisor.IRCRoomComponentProfile},
		{Path: lock, Component: supervisor.IRCRoomComponentTransition},
	})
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
		requireIRCRoomWatchLoss(t, watch.drain(), supervisor.IRCRoomWatchComponentChanged,
			supervisor.IRCRoomComponentProfile, supervisor.IRCRoomEventMove)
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

func requireIRCRoomWatchLoss(t *testing.T, err error, kind supervisor.IRCRoomLossKind, component supervisor.IRCRoomWatchComponent, event supervisor.IRCRoomWatchEvent) {
	t.Helper()
	var loss *supervisor.IRCRoomLoss
	want := supervisor.IRCRoomLoss{Kind: kind, Component: component, Event: event}
	if !errors.Is(err, teamruntime.ErrSnajpagentTeamHeld) || !errors.As(err, &loss) || *loss != want {
		t.Fatalf("watch loss = %+v (%v), want %+v", loss, err, want)
	}
}

func TestIRCAuthorityWatchSharedAndLocalLoss(t *testing.T) {
	root := t.TempDir()
	shared := filepath.Join(root, "shared")
	local := filepath.Join(root, "local")
	for _, path := range []string{shared, local} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	paths := []IRCAuthorityPath{{Path: shared, Component: supervisor.IRCRoomComponentRegistry}}
	a, err := watchIRCAuthorityPaths(append(paths, IRCAuthorityPath{Path: local, Component: supervisor.IRCRoomComponentRoster}))
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	b, err := watchIRCAuthorityPaths(paths)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	for _, path := range []string{shared, local} {
		if _, err := os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	}
	if a.drain() != nil || b.drain() != nil {
		t.Fatal("inspection cut a Room")
	}
	if err := os.Chmod(local, 0400); err != nil {
		t.Fatal(err)
	}
	requireIRCRoomWatchLoss(t, a.drain(), supervisor.IRCRoomWatchComponentChanged, supervisor.IRCRoomComponentRoster, supervisor.IRCRoomEventAttribute)
	if err := b.drain(); err != nil {
		t.Fatalf("unrelated Room cut: %v", err)
	}
	renewed, err := watchIRCAuthorityPaths(append(paths, IRCAuthorityPath{Path: local, Component: supervisor.IRCRoomComponentRoster}))
	if err != nil {
		t.Fatal(err)
	}
	defer renewed.close()
	if err := renewed.drain(); err != nil {
		t.Fatalf("new fixture watch did not arm: %v", err)
	}
	if err := os.Chmod(shared, 0400); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 4)
	for range 2 {
		go func() { results <- a.drain() }()
		go func() { results <- b.drain() }()
	}
	for i := 0; i < cap(results); i++ {
		err := <-results
		var loss *supervisor.IRCRoomLoss
		if !errors.As(err, &loss) || loss.Event != supervisor.IRCRoomEventAttribute ||
			(loss.Component != supervisor.IRCRoomComponentRoster && loss.Component != supervisor.IRCRoomComponentRegistry) {
			t.Fatalf("concurrent drain lost first cause: %+v (%v)", loss, err)
		}
	}
	requireIRCRoomWatchLoss(t, a.drain(), supervisor.IRCRoomWatchComponentChanged, supervisor.IRCRoomComponentRoster, supervisor.IRCRoomEventAttribute)
	requireIRCRoomWatchLoss(t, b.drain(), supervisor.IRCRoomWatchComponentChanged, supervisor.IRCRoomComponentRegistry, supervisor.IRCRoomEventAttribute)
	requireIRCRoomWatchLoss(t, renewed.drain(), supervisor.IRCRoomWatchComponentChanged, supervisor.IRCRoomComponentRegistry, supervisor.IRCRoomEventAttribute)
}

func TestIRCAuthorityWatchMalformedOverflowAndParentEvent(t *testing.T) {
	w := &ircAuthorityWatch{names: map[int32]map[string]supervisor.IRCRoomWatchComponent{1: nil}}
	record := make([]byte, unix.SizeofInotifyEvent)
	binary.NativeEndian.PutUint32(record, 1)
	binary.NativeEndian.PutUint32(record[4:], unix.IN_ATTRIB)
	requireIRCRoomWatchLoss(t, w.changed(record), supervisor.IRCRoomWatchLost, supervisor.IRCRoomComponentAncestor, supervisor.IRCRoomEventAttribute)
	binary.NativeEndian.PutUint32(record[4:], unix.IN_Q_OVERFLOW)
	binary.NativeEndian.PutUint32(record, ^uint32(0))
	requireIRCRoomWatchLoss(t, w.changed(record), supervisor.IRCRoomWatchOverflow, 0, 0)
	binary.NativeEndian.PutUint32(record[12:], 4)
	requireIRCRoomWatchLoss(t, w.changed(record), supervisor.IRCRoomWatchMalformed, 0, 0)
}

func TestIRCWatchHostActivation(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(home, "state")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	roster := filepath.Join(state, "team.json")
	if err := os.WriteFile(roster, []byte("team"), 0600); err != nil {
		t.Fatal(err)
	}
	w, err := watchIRCAuthorityPaths([]IRCAuthorityPath{{Path: roster, Component: supervisor.IRCRoomComponentRoster},
		{Path: filepath.Join(state, "registry.json"), Component: supervisor.IRCRoomComponentRegistry}})
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := w.drain(); err != nil {
		t.Fatalf("home refresh closed Room: %v", err)
	}
	if err := os.Chmod(roster, 0400); err != nil {
		t.Fatal(err)
	}
	requireIRCRoomWatchLoss(t, w.drain(), supervisor.IRCRoomWatchComponentChanged, supervisor.IRCRoomComponentRoster, supervisor.IRCRoomEventAttribute)
}

func TestRoomWatchAtomicMemberPublication(t *testing.T) {
	for _, component := range []supervisor.IRCRoomWatchComponent{supervisor.IRCRoomComponentRoster, supervisor.IRCRoomComponentBinding} {
		dir := t.TempDir()
		leaf := filepath.Join(dir, "session.json")
		write := func() {
			t.Helper()
			if err := os.WriteFile(leaf+".new", []byte("new"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(leaf+".new", leaf); err != nil {
				t.Fatal(err)
			}
		}
		write()
		watch, err := watchIRCAuthorityPaths([]IRCAuthorityPath{{Path: leaf, Component: component}})
		if err != nil {
			t.Fatal(err)
		}
		defer watch.close()
		checks := 0
		watch.publication = func(name string, got supervisor.IRCRoomWatchComponent) bool {
			checks++
			return name == "session.json" && got == component && checks == 1
		}
		for range 4 {
			if watch.drain() != nil || checks != 0 {
				t.Fatal("idle room checked publication")
			}
		}
		write()
		if err := watch.drain(); err != nil || checks != 1 {
			t.Fatalf("accepted append cut the room: %v", err)
		}
		write()
		requireIRCRoomWatchLoss(t, watch.drain(), supervisor.IRCRoomWatchComponentChanged, component, supervisor.IRCRoomEventMove)
	}
}
