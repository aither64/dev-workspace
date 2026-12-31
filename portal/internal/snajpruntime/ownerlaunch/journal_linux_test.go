package ownerlaunch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

func TestJournalPinJoinsOriginalWriterDescriptors(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	group, err := workerCgroup(int32(os.Getpid()))
	if err != nil || group == "/" {
		t.Skipf("requires an existing non-root cgroup v2: %q, %v", group, err)
	}
	boot, err := currentBootID()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{
		"exact", "exact descriptor aliases", "changed bound", "journal replaced", "directory replaced",
		"old writer inode", "read-only journal", "missing directory descriptor", "descriptor limit",
		"active", "authenticated active", "wrong cgroup", "wrong birth", "wrong owner instance",
	} {
		t.Run(mode, func(t *testing.T) {
			dotdir := t.TempDir()
			dir := filepath.Join(dotdir, "sessions", observeSession)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			journal := filepath.Join(dir, "journal.bin")
			if err := os.WriteFile(journal, make([]byte, 256), 0o600); err != nil {
				t.Fatal(err)
			}
			owner, _ := startJournalFixture(t, executable, dir, mode, boot, -1)
			ownerGroup := group
			switch mode {
			case "wrong cgroup":
				ownerGroup += "/other"
			case "wrong birth":
				owner.StartTicks++
			case "wrong owner instance":
				owner.InstanceID = "09090909090909090909090909090909"
			}

			pin, initial, err := PinJournalWithState(t.Context(), dotdir, executable, owner, ownerGroup)
			switch mode {
			case "exact", "exact descriptor aliases", "changed bound", "journal replaced", "directory replaced":
				if err != nil {
					t.Fatal(err)
				}
			default:
				if pin != nil || !errors.Is(err, errJournalCustody) {
					t.Fatalf("invalid source admitted: %v, %v", pin != nil, err)
				}
				if errors.Is(err, ErrJournalBoundaryChanged) != (mode == "authenticated active") {
					t.Fatalf("classified custody failure as live frontier movement: %v", err)
				}
				return
			}
			defer pin.Close()
			snapshot, err := pin.Snapshot()
			if err != nil || snapshot.Owner != owner || snapshot.Dotdir != dotdir || snapshot.Executable != executable ||
				snapshot.Directory.Inode == 0 || snapshot.Journal.Inode == 0 ||
				snapshot.Sequence != 4 || snapshot.End != 128 || snapshot.SHA256 != observeDigest {
				t.Fatalf("unexpected journal snapshot: %+v, %v", snapshot, err)
			}
			if initial.Sequence != snapshot.Sequence || initial.End != snapshot.End || initial.SHA256 != snapshot.SHA256 || initial.Active {
				t.Fatalf("initial observation differs from its pin: %+v", initial)
			}
			for _, file := range []*os.File{pin.directory, pin.journal} {
				flags, err := unix.FcntlInt(file.Fd(), unix.F_GETFL, 0)
				if err != nil || flags&unix.O_ACCMODE != unix.O_RDONLY || flags&unix.O_PATH != 0 {
					t.Fatalf("descriptor is not read-only: %o, %v", flags, err)
				}
			}
			switch mode {
			case "exact", "exact descriptor aliases":
				state, err := pin.RecheckState(t.Context())
				if err != nil || state != initial {
					t.Fatalf("recheck observation = %+v, %v", state, err)
				}
				if err := pin.Recheck(t.Context()); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				if err := pin.Recheck(ctx); !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled recheck: %v", err)
				}
			case "changed bound":
				if err := pin.Recheck(t.Context()); !errors.Is(err, ErrJournalBoundaryChanged) {
					t.Fatalf("advanced bound was not classified: %v", err)
				}
			case "journal replaced", "directory replaced":
				path := journal
				if mode == "directory replaced" {
					path = dir
				}
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				if mode == "directory replaced" {
					if err := os.Mkdir(dir, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(journal, make([]byte, 256), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := pin.Recheck(t.Context()); !errors.Is(err, errJournalCustody) {
					t.Fatalf("replaced source survived: %v", err)
				}
			}
			pin.Close()
			if _, err := pin.Snapshot(); !errors.Is(err, errJournalCustody) {
				t.Fatalf("closed pin still has a usable snapshot: %v", err)
			}
		})
	}
	t.Run("Stop", func(t *testing.T) { testOpenStopJournal(t, executable, group, boot) })
}

func TestPinHistoryJournal(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	group, err := workerCgroup(int32(os.Getpid()))
	if err != nil || group == "/" {
		t.Skipf("requires an existing non-root cgroup v2: %q, %v", group, err)
	}
	boot, err := currentBootID()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode         string
		observations int
	}{
		{"idle", 2}, {"idle activity append", 2}, {"timeline", 4}, {"missing turn", 1},
		{"changed digest", 2}, {"changed turn", 2}, {"unchanged end", 2},
		{"beyond EOF", 2}, {"rollback", 3}, {"lost writer", 1}, {"journal replaced", 1},
		{"direct tail", 2}, {"direct tail moved", 2}, {"direct tail closed", 2},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx := t.Context()
			dotdir := t.TempDir()
			dir := filepath.Join(dotdir, "sessions", observeSession)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "journal.bin")
			if err := os.WriteFile(path, make([]byte, 256), 0o600); err != nil {
				t.Fatal(err)
			}
			owner, stopWriter := startJournalFixture(t, executable, dir, "history "+tc.mode, boot, tc.observations)
			if tc.mode == "idle activity append" {
				pin, initial, err := PinActivityJournal(ctx, dotdir, executable, owner, group)
				if err != nil || initial.Active {
					t.Fatalf("pin idle activity: %v", err)
				}
				defer pin.Close()
				latest, err := pin.RecheckState(ctx)
				if err != nil || latest.Active || latest.Sequence <= initial.Sequence {
					t.Fatalf("idle append: %v", err)
				}
				frozen, err := pin.Snapshot()
				if err != nil || frozen.Sequence != initial.Sequence || frozen.End != initial.End || frozen.SHA256 != initial.SHA256 {
					t.Fatal("append replaced frozen sample")
				}
				return
			}
			idle, active, initial, err := PinHistoryJournal(ctx, dotdir, executable, owner, group)
			if tc.mode == "missing turn" {
				if idle != nil || active != nil || initial != (sessionview.State{}) ||
					!errors.Is(err, errJournalCustody) {
					t.Fatalf("History admitted an unidentified turn: %v", err)
				}
				assertNoJournalFiles(t, dir, path)
				return
			}
			if tc.mode == "idle" {
				if err != nil || idle == nil || active != nil || initial.Active {
					t.Fatalf("History did not return the ordinary idle pin: %v", err)
				}
				defer idle.Close()
				if err := idle.Recheck(ctx); !errors.Is(err, errJournalCustody) {
					t.Fatalf("idle History recheck admitted a working owner: %v", err)
				}
				return
			}
			if err != nil || idle != nil || active == nil || !initial.Active || initial.ActiveTurnID == "" {
				t.Fatalf("History did not pin the working source: %v", err)
			}
			defer active.Close()
			snapshot, err := active.Snapshot()
			if err != nil || snapshot.Owner != owner ||
				snapshot.Sequence != initial.Sequence || snapshot.End != initial.End || snapshot.SHA256 != initial.SHA256 {
				t.Fatalf("History snapshot differs from its first observation: %v", err)
			}
			switch tc.mode {
			case "direct tail", "direct tail moved", "direct tail closed":
				tail, present, err := active.ReadDirectTail(ctx)
				if err != nil || present != (tc.mode == "direct tail") {
					t.Fatalf("unexpected active tail at the frozen cut: %v, %v", present, err)
				}
				if present && (tail.User == nil || tail.User.ID != "event/3/input_received" ||
					tail.User.Text != "Masked fixture" || tail.Preview != nil || tail.TurnID != initial.ActiveTurnID) {
					t.Fatalf("unexpected passive tail: %+v", tail)
				}
				return
			case "timeline":
				for i, working := range []bool{true, false, true} {
					state, err := active.RecheckState(ctx)
					if err != nil || state.Sequence != initial.Sequence+uint64(i+1) || state.Active != working {
						t.Fatalf("History recheck %d did not follow the original writer: %v", i, err)
					}
				}
				if got, err := active.Snapshot(); err != nil || got != snapshot {
					t.Fatalf("History moved its frozen watermark: %v", err)
				}
				active.Close()
				if err := active.Recheck(ctx); !errors.Is(err, errJournalCustody) {
					t.Fatalf("closed History source rechecked: %v", err)
				}
				assertNoJournalFiles(t, dir, path)
				return
			case "rollback":
				if err := active.Recheck(ctx); err != nil {
					t.Fatal(err)
				}
			case "lost writer":
				stopWriter()
			case "journal replaced":
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, make([]byte, 256), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := active.Recheck(ctx); !errors.Is(err, errJournalCustody) {
				t.Fatalf("History rechecked an inconsistent source: %v", err)
			}
		})
	}
}

func TestPinExactRoomHistoryAfterPassiveStatus(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	group, err := workerCgroup(int32(os.Getpid()))
	if err != nil || group == "/" {
		t.Skipf("requires an existing non-root cgroup v2: %q, %v", group, err)
	}
	boot, err := currentBootID()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, mode                          string
		active, moved, wrongOwner, leftRoom bool
	}{
		{name: "stable idle", mode: "stable idle"},
		{name: "stable active", mode: "stable", active: true},
		{name: "moves before pin", mode: "timeline", active: true, moved: true},
		{name: "moves after pin", mode: "changes after pin", active: true, moved: true},
		{name: "wrong owner", mode: "stable", active: true, wrongOwner: true},
		{name: "route left at same cut", mode: "left after pin", active: true, leftRoom: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			dotdir := t.TempDir()
			dir := filepath.Join(dotdir, "sessions", observeSession)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "journal.bin"), make([]byte, 256), 0600); err != nil {
				t.Fatal(err)
			}
			owner, _ := startJournalFixture(t, executable, dir, "history "+test.mode, boot, -1)

			client, peer, err := ConnectView(ctx, dotdir, executable, owner, group)
			if err != nil {
				t.Fatal(err)
			}
			state, err := client.NextState(ctx)
			if err != nil || state.Active != test.active || peer(ctx) != nil {
				t.Fatalf("passive status: active %v, %v", state.Active, err)
			}
			routes, err := client.IRCRoutes(ctx, observeRoomEndpoint)
			if err != nil || len(routes) != 1 || !routes[0].Joined {
				t.Fatalf("initial joined room: %d routes, %v", len(routes), err)
			}
			client.Close()
			cut := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
			if test.wrongOwner {
				owner.InstanceID = strings.Repeat("e", 32)
			}
			pin, err := PinExactHistoryJournal(ctx, dotdir, executable, owner, group, cut)
			if pin != nil {
				defer pin.Close()
			}
			if test.mode == "timeline" || test.wrongOwner {
				if !errors.Is(err, errJournalCustody) {
					t.Fatalf("room pin admitted a different cut or owner: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("room pin after successful status: %v", err)
			}
			if err := pin.Recheck(ctx); test.moved != errors.Is(err, errJournalCustody) || !test.moved && err != nil {
				t.Fatalf("room publication at fixed cut: %v", err)
			}
			held := test.moved || test.leftRoom
			if err := pin.RecheckRoom(ctx, routes[0]); held != errors.Is(err, errJournalCustody) || !held && err != nil {
				t.Fatalf("fallback room publication at fixed cut: %v", err)
			}
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			if err := pin.RecheckRoom(canceled, routes[0]); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled room publication: %v", err)
			}
		})
	}
}

func TestConnectRoomHistoryFreezesNativeReadAcrossActiveAppend(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	group, err := workerCgroup(int32(os.Getpid()))
	if err != nil || group == "/" {
		t.Skipf("requires an existing non-root cgroup v2: %q, %v", group, err)
	}
	boot, err := currentBootID()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"append", "rollback", "fresh pin rollback", "changed digest", "changed turn", "idle", "closed turn", "left", "slow state", "lost writer"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			dotdir := t.TempDir()
			dir := filepath.Join(dotdir, "sessions", observeSession)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "journal.bin"), make([]byte, 256), 0600); err != nil {
				t.Fatal(err)
			}
			owner, stopWriter := startJournalFixture(t, executable, dir, "history room read "+mode, boot, -1)
			pin, client, check, err := ConnectRoomHistory(ctx, dotdir, executable, owner, group)
			if err != nil {
				t.Fatal(err)
			}
			defer pin.Close()
			defer client.Close()
			if pin.State.Sequence != 4 || pin.State.End != 128 || pin.State.Active != (mode != "idle") {
				t.Fatal("room read was not pinned using the initial native view")
			}
			routes, err := client.IRCRoutes(ctx, observeRoomEndpoint)
			if err != nil || len(routes) != 1 || !routes[0].Joined {
				t.Fatalf("initial joined room: %d routes, %v", len(routes), err)
			}
			cut := sessionview.DirectWatermark{Sequence: pin.State.Sequence, End: pin.State.End, SHA256: pin.State.SHA256}
			page, err := client.ReadIRC(ctx, routes[0], cut, 0)
			if err != nil || len(page.Rows) != 1 || page.Rows[0].Seq != 3 || check(ctx) != nil {
				t.Fatalf("native Room page did not prove the original cut: %v", err)
			}
			client.Close()
			if mode == "lost writer" {
				stopWriter()
			}
			if mode == "slow state" {
				wait, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
				defer cancel()
				if err := pin.RecheckRoomPrefix(wait, routes[0]); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("delayed Room state did not return the caller deadline: %v", err)
				}
				return
			}
			switch mode {
			case "fresh pin rollback":
				if err := pin.RecheckRoomPrefix(ctx, routes[0]); err != nil {
					t.Fatal(err)
				}
				live, schema, err := pin.RoomPrefixObservation(routes[0])
				if err != nil || live.Sequence != 6 || live.End != 224 || schema != 4 {
					t.Fatalf("publication observation: %+v schema %d, %v", live, schema, err)
				}
				crossed := routes[0]
				crossed.Route.Generation++
				if _, _, err := pin.RoomPrefixObservation(crossed); !errors.Is(err, errJournalCustody) {
					t.Fatalf("crossed route recovered a prior observation: %v", err)
				}
				fresh, view, _, err := ConnectRoomHistory(ctx, dotdir, executable, owner, group)
				if err != nil {
					t.Fatal(err)
				}
				defer view.Close()
				defer fresh.Close()
				original, err := pin.Active.Snapshot()
				current, freshErr := fresh.Active.Snapshot()
				if err != nil || freshErr != nil || original.Directory != current.Directory ||
					original.Journal != current.Journal || original.Sequence != 4 || current.Sequence != 5 || current.End != 192 {
					t.Fatalf("expected 4 to 6 to 5 on unchanged files: %+v, %+v, %v, %v", original, current, err, freshErr)
				}
				return
			case "append", "rollback":
				if err := pin.RecheckRoomPrefix(ctx, routes[0]); err != nil {
					t.Fatalf("same open turn did not retain its proved Room prefix: %v", err)
				}
				if mode == "append" {
					if err := pin.RecheckRoomPrefix(ctx, routes[0]); err != nil {
						t.Fatalf("second Room publication proof failed: %v", err)
					}
					if err := pin.Recheck(ctx); !errors.Is(err, errJournalCustody) {
						t.Fatalf("ordinary exact pin admitted the advanced cut: %v", err)
					}
					return
				}
			}
			err = pin.RecheckRoomPrefix(ctx, routes[0])
			if !errors.Is(err, errJournalCustody) {
				t.Fatalf("unproved Room publication was admitted: %v", err)
			}
			wantAdvance := mode == "idle" || mode == "changed turn" || mode == "closed turn"
			if errors.Is(err, ErrRoomBoundaryAdvanced) != wantAdvance {
				t.Fatalf("later authenticated Room cut = %v, want %t", err, wantAdvance)
			}
		})
	}
}

func testOpenStopJournal(t *testing.T, executable, group, boot string) {
	for _, tt := range []struct {
		mode         string
		observations int
	}{
		{"idle", 2}, {"active", 4}, {"changed bound", 2}, {"changed digest", 2},
		{"changed turn", 2}, {"became idle", 2}, {"became active", 2},
		{"changed count", 2}, {"changed goal revision", 2}, {"lost writer", 1},
		{"journal replaced", 1}, {"directory replaced", 1}, {"read-only journal", 1},
		{"descriptor limit", 1}, {"wrong cgroup", 1}, {"wrong birth", 1}, {"wrong instance", 1},
		{"old owner", 1}, {"missing turn", 1}, {"canceled", 0},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			dotdir := t.TempDir()
			dir := filepath.Join(dotdir, "sessions", observeSession)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "journal.bin")
			if err := os.WriteFile(path, make([]byte, 256), 0o600); err != nil {
				t.Fatal(err)
			}
			owner, stopWriter := startJournalFixture(t, executable, dir, "stop "+tt.mode, boot, tt.observations)
			ctx, ownerGroup := t.Context(), group
			switch tt.mode {
			case "wrong cgroup":
				ownerGroup += "/other"
			case "wrong birth":
				owner.StartTicks++
			case "wrong instance":
				owner.InstanceID = "09090909090909090909090909090909"
			case "canceled":
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			case "active":
				if pin, err := PinJournal(ctx, dotdir, executable, owner, group); pin != nil || !errors.Is(err, errJournalCustody) {
					t.Fatalf("idle pin admitted an active owner: %v, %v", pin != nil, err)
				}
				if pin, state, err := PinJournalWithState(ctx, dotdir, executable, owner, group); pin != nil ||
					state != (sessionview.State{}) || !errors.Is(err, errJournalCustody) {
					t.Fatalf("idle pin with state admitted an active owner: %v, %+v, %v", pin != nil, state, err)
				}
			}
			directory, journal, state, recheck, err := OpenStopJournal(ctx, dotdir, executable, owner, ownerGroup)
			if directory != nil {
				defer directory.Close()
			}
			if journal != nil {
				defer journal.Close()
			}
			switch tt.mode {
			case "read-only journal", "descriptor limit", "wrong cgroup", "wrong birth", "wrong instance", "old owner", "missing turn", "canceled":
				want := errJournalCustody
				if tt.mode == "canceled" {
					want = context.Canceled
				}
				if directory != nil || journal != nil || state != (sessionview.State{}) || recheck != nil || !errors.Is(err, want) {
					t.Fatalf("invalid source transferred files or state: %+v, %v", state, err)
				}
				assertNoJournalFiles(t, dir, path)
				return
			}
			if err != nil || directory == nil || journal == nil || recheck == nil {
				t.Fatalf("open Stop source: %v", err)
			}
			wantOwner := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
			active := tt.mode != "idle" && tt.mode != "became active"
			if state.Sequence != 4 || state.End != 128 || state.SHA256 != observeDigest ||
				state.Active != active || (state.ActiveTurnID != "") != active ||
				state.ActiveGoals.Owner != wantOwner || state.ActiveGoals.TurnID != state.ActiveTurnID ||
				state.ActiveGoals.GoalSetRevision != 3 || state.ActiveGoals.ActiveGoalCount != 1 {
				t.Fatalf("incorrect Stop state: %+v", state)
			}
			for _, file := range []*os.File{directory, journal} {
				flags, err := unix.FcntlInt(file.Fd(), unix.F_GETFL, 0)
				if err != nil || flags&(unix.O_ACCMODE|unix.O_PATH) != unix.O_RDONLY {
					t.Fatalf("Stop file is not read-only: %o, %v", flags, err)
				}
			}
			switch tt.mode {
			case "idle", "active":
				// Changing the returned value cannot replace the captured proof.
				state.Active = !state.Active
				state.ActiveGoals.GoalSetRevision++
				if err := recheck(ctx); err != nil {
					t.Fatal(err)
				}
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				if err := recheck(canceled); !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled Stop recheck: %v", err)
				}
				if err := errors.Join(directory.Close(), journal.Close()); err != nil {
					t.Fatal(err)
				}
				if err := recheck(ctx); !errors.Is(err, errJournalCustody) {
					t.Fatalf("closed Stop source rechecked: %v", err)
				}
				assertNoJournalFiles(t, dir, path)
				return
			case "lost writer":
				stopWriter()
			case "journal replaced", "directory replaced":
				replaced := path
				if tt.mode == "directory replaced" {
					replaced = dir
				}
				if err := os.Rename(replaced, replaced+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, make([]byte, 256), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := recheck(ctx); !errors.Is(err, errJournalCustody) {
				t.Fatalf("changed Stop source rechecked: %v", err)
			}
		})
	}
}

func assertNoJournalFiles(t *testing.T, dir, journal string) {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		path, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name()))
		if err == nil && (path == dir || path == journal) {
			t.Fatalf("retained Stop descriptor for %s", filepath.Base(path))
		}
	}
}

func startJournalFixture(t *testing.T, executable, directory, mode, boot string, observations int) (Owner, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	t.Cleanup(cancel)
	child := exec.CommandContext(ctx, executable, "-test.run=^TestJournalPinOwnerProcess$")
	child.Env = []string{"SNAJP_TEST_JOURNAL_DIR=" + directory, "SNAJP_TEST_JOURNAL_MODE=" + mode}
	child.Stderr = os.Stderr
	release, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	status, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		_ = release.Close()
		diagnostic, readErr := io.ReadAll(status)
		if err := child.Wait(); err != nil || readErr != nil {
			t.Errorf("journal fixture exited: %v, %v, %s", err, readErr, diagnostic)
		} else if observations >= 0 && string(diagnostic) != fmt.Sprintf("%d\nPASS\n", observations) {
			t.Errorf("expected %d passive observations, got %q", observations, diagnostic)
		}
	})
	t.Cleanup(stop)
	fixtureSignal(t, status)
	pid := int32(child.Process.Pid)
	_, start, err := identifyProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	return Owner{SessionID: observeSession, InstanceID: observeInstance, BootID: boot, PID: pid, StartTicks: start}, stop
}

func stoppedJournalFixture(t *testing.T) (StoppedJournalSnapshot, func()) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	boot, err := currentBootID()
	if err != nil {
		t.Fatal(err)
	}
	dotdir := filepath.Join(t.TempDir(), "dotdir")
	dir := filepath.Join(dotdir, "sessions", observeSession)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "journal.bin"), make([]byte, 128), 0600); err != nil {
		t.Fatal(err)
	}
	owner, stop := startJournalFixture(t, executable, dir, "stop idle", boot, -1)
	state, err := ObserveState(t.Context(), dotdir, executable, owner)
	if err != nil || state.Active || state.End != 128 {
		t.Fatalf("freeze original idle owner: %+v, %v", state, err)
	}
	identity := func(path string) JournalFileID {
		var stat unix.Stat_t
		if err := unix.Lstat(path, &stat); err != nil {
			t.Fatal(err)
		}
		return journalFileID(&stat)
	}
	return StoppedJournalSnapshot{JournalSnapshot: JournalSnapshot{
		Dotdir: dotdir, Executable: executable, Owner: owner, Directory: identity(dir),
		Journal: identity(filepath.Join(dir, "journal.bin")), Sequence: state.Sequence, End: state.End, SHA256: state.SHA256,
	}, Lock: identity(filepath.Join(dir, "lock"))}, stop
}

func TestStoppedJournalPinExcludesPOSIXWriter(t *testing.T) {
	want, stop := stoppedJournalFixture(t)
	ctx := t.Context()
	group, err := workerCgroup(want.Owner.PID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := SnapshotStoppedJournal(ctx, want.JournalSnapshot, group); err != nil || got != want {
		t.Fatalf("snapshot live stopped source = %+v, %v", got, err)
	}
	if got, err := SnapshotStoppedJournal(ctx, want.JournalSnapshot, group+"/other"); err == nil || got != (StoppedJournalSnapshot{}) {
		t.Fatalf("wrong group captured stopped source = %+v, %v", got, err)
	}
	stopped, allowed, checks := false, true, 0
	check := func(ctx context.Context, supplied StoppedJournalSnapshot) error {
		checks++
		if !stopped || !allowed || supplied != want {
			return errJournalCustody
		}
		return ctx.Err()
	}
	for _, proof := range []func(context.Context, StoppedJournalSnapshot) error{
		nil, check, func(context.Context, StoppedJournalSnapshot) error { return nil },
	} {
		if pin, err := OpenStoppedJournal(ctx, want, proof); pin != nil || !errors.Is(err, errJournalCustody) {
			t.Fatalf("stopped admission admitted a live writer: %v", err)
		}
	}
	dir := filepath.Join(want.Dotdir, "sessions", want.Owner.SessionID)
	if pid, err := writerPID(dir); err != nil || pid != want.Owner.PID {
		t.Fatalf("refusal disturbed the actual writer: %d, %v", pid, err)
	}
	assertStoppedJournalFDs(t, want.Dotdir, 0)
	stop()
	stopped = true
	checks = 0
	pin, err := OpenStoppedJournal(ctx, want, check)
	if err != nil || checks != 2 {
		t.Fatalf("pin after original exit: %v, checks %d", err, checks)
	}
	defer pin.Close()
	assertStoppedJournalFDs(t, want.Dotdir, 3)
	// A conflict beyond byte zero requires the pin to cover the whole file.
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	tryWrite := func() error {
		return unix.FcntlFlock(lock.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart, Start: 128, Len: 1})
	}
	if err := tryWrite(); !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EACCES) {
		lock.Close()
		t.Fatalf("pin did not exclude a POSIX writer: %v", err)
	}
	// Closing that separate description must not release the OFD lock.
	lock.Close()
	lock, err = os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := tryWrite(); !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EACCES) {
		t.Fatalf("a metadata close released the OFD lock: %v", err)
	}
	if err := pin.Recheck(ctx); err != nil || checks != 3 {
		t.Fatalf("exact stopped recheck: %v, checks %d", err, checks)
	}
	allowed = false
	if err := pin.Recheck(ctx); !errors.Is(err, errJournalCustody) {
		t.Fatalf("recheck after access loss: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := pin.Recheck(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled pin recheck: %v", err)
	}
	pin.Close()
	pin.Close()
	assertStoppedJournalFDs(t, want.Dotdir, 1) // Only the test's contender.
	if err := tryWrite(); err != nil {
		t.Fatalf("released pin still excludes the writer: %v", err)
	}
}

func TestStoppedJournalPinRejectsChangedNamesAndEOF(t *testing.T) {
	want, stop := stoppedJournalFixture(t)
	stop()
	ctx := t.Context()
	check := func(ctx context.Context, supplied StoppedJournalSnapshot) error {
		if supplied.Owner != want.Owner {
			return errJournalCustody
		}
		return ctx.Err()
	}
	for _, change := range []func(*StoppedJournalSnapshot){
		func(s *StoppedJournalSnapshot) { s.Owner.StartTicks++ },
		func(s *StoppedJournalSnapshot) { s.Directory.Inode++ },
		func(s *StoppedJournalSnapshot) { s.Lock.Inode++ },
		func(s *StoppedJournalSnapshot) { s.Journal.Inode++ },
	} {
		stale := want
		change(&stale)
		if pin, err := OpenStoppedJournal(ctx, stale, check); pin != nil || !errors.Is(err, errJournalCustody) {
			t.Fatalf("stale frozen identities were accepted: %v", err)
		}
		assertStoppedJournalFDs(t, want.Dotdir, 0)
	}
	dir := filepath.Join(want.Dotdir, "sessions", want.Owner.SessionID)
	for _, fault := range []string{"directory", "lock", "journal.bin", "missing lock", "symlink journal", "suffix", "truncation", "cancel during admission"} {
		t.Run(fault, func(t *testing.T) {
			admission := check
			pin, err := OpenStoppedJournal(ctx, want, func(ctx context.Context, s StoppedJournalSnapshot) error {
				return admission(ctx, s)
			})
			if err != nil {
				t.Fatal(err)
			}
			defer pin.Close()
			journal := filepath.Join(dir, "journal.bin")
			switch fault {
			case "suffix", "truncation":
				offset := int64(1)
				if fault == "truncation" {
					offset = -1
				}
				if err := os.Truncate(journal, int64(want.End)+offset); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Truncate(journal, int64(want.End)); err != nil {
						t.Error(err)
					}
				})
			case "cancel during admission":
				call, cancel := context.WithCancel(ctx)
				defer cancel()
				admission = func(context.Context, StoppedJournalSnapshot) error { cancel(); return nil }
				if err := pin.Recheck(call); !errors.Is(err, context.Canceled) {
					t.Fatalf("recheck canceled during admission: %v", err)
				}
				return
			default:
				path := filepath.Join(dir, fault)
				switch fault {
				case "directory":
					path = dir
				case "missing lock":
					path = filepath.Join(dir, "lock")
				case "symlink journal":
					path = journal
				}
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Error(err)
					}
					if err := os.Rename(path+".old", path); err != nil {
						t.Error(err)
					}
				})
				switch fault {
				case "directory":
					err = os.Mkdir(path, 0700)
				case "lock":
					err = os.WriteFile(path, nil, 0600)
				case "journal.bin":
					err = os.WriteFile(path, make([]byte, want.End), 0600)
				case "symlink journal":
					err = os.Symlink(path+".old", path)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := pin.Recheck(ctx); !errors.Is(err, errJournalCustody) {
				t.Fatalf("changed source retained custody: %v", err)
			}
			if other, err := OpenStoppedJournal(ctx, want, check); other != nil || !errors.Is(err, errJournalCustody) {
				t.Fatalf("changed source reopened: %v", err)
			}
			pin.Close()
			assertStoppedJournalFDs(t, want.Dotdir, 0)
			if fault == "missing lock" {
				if _, err := os.Lstat(filepath.Join(dir, "lock")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("refused read created a lock: %v", err)
				}
			}
		})
	}
}

func assertStoppedJournalFDs(t *testing.T, dotdir string, count int) {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	var actual int
	for _, entry := range entries {
		name, _ := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if strings.HasPrefix(name, dotdir+"/") {
			actual++
		}
	}
	if actual != count {
		t.Fatalf("retained journal descriptors = %d, want %d", actual, count)
	}
}

// The fixture owns real Linux directory and journal descriptors and a POSIX
// writer lock. Its socket supports passive hello and state only.
func TestJournalPinOwnerProcess(t *testing.T) {
	directory := os.Getenv("SNAJP_TEST_JOURNAL_DIR")
	if directory == "" {
		t.Skip("subprocess fixture")
	}
	mode := os.Getenv("SNAJP_TEST_JOURNAL_MODE")
	mode, stop := strings.CutPrefix(mode, "stop ")
	mode, history := strings.CutPrefix(mode, "history ")
	dir, err := os.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	lock, err := os.OpenFile(filepath.Join(directory, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	writer := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
	if err := unix.FcntlFlock(lock.Fd(), unix.F_SETLK, &writer); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(directory, "journal.bin")
	flags := os.O_RDWR | os.O_APPEND
	if mode == "read-only journal" {
		flags = os.O_RDONLY
	}
	journal, err := os.OpenFile(path, flags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	switch mode {
	case "old writer inode":
		if err := os.Rename(path, path+".stale"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, make([]byte, 256), 0o600); err != nil {
			t.Fatal(err)
		}
	case "exact descriptor aliases":
		// Native terminal and view listeners each retain a duplicate session
		// directory. Its history reader also duplicates the writer's journal.
		for _, file := range []*os.File{dir, dir, journal} {
			duplicate, err := unix.FcntlInt(file.Fd(), unix.F_DUPFD_CLOEXEC, 3)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(duplicate)
		}
	case "descriptor limit":
		for range maxWriterDescriptors {
			other, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
		}
	}
	address := fmt.Sprintf("/proc/self/fd/%d/view.sock", dir.Fd())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(address, 0o600); err != nil {
		t.Fatal(err)
	}
	if mode == "missing directory descriptor" {
		dir.Close()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = listener.Close()
	}()
	_, _ = os.Stdout.WriteString("R")
	for observation := 0; ; observation++ {
		conn, err := listener.AcceptUnix()
		if errors.Is(err, net.ErrClosed) {
			<-done
			if stop || history {
				fmt.Fprintln(os.Stdout, observation)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		serveJournalFixture(t, conn, mode, observation, stop, history)
	}
}

const observeRoomEndpoint = "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func serveJournalFixture(t *testing.T, conn *net.UnixConn, mode string, observation int, stop, history bool) {
	t.Helper()
	roomMode, roomRead := strings.CutPrefix(mode, "room read ")
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	hello := fixtureStateFrame(`{"type":"hello","version":1}`)
	request := make([]byte, len(hello))
	if _, err := io.ReadFull(conn, request); err != nil || string(request) != string(hello) {
		t.Fatalf("unexpected passive request: %v", err)
	}
	features := `"observe","control"`
	if stop && mode != "old owner" {
		features += `,"pause_active_goals"`
	}
	if strings.HasPrefix(mode, "direct tail") {
		features += `,"direct_tail"`
	}
	if roomRead {
		features += `,"irc_read","irc_private_v1"`
	}
	capabilities := fmt.Sprintf(`{"type":"capabilities","version":1,"session":%q,"instance":%q,"features":[%s]}`,
		observeSession, observeInstance, features)
	if _, err := conn.Write(fixtureStateFrame(capabilities)); err != nil {
		t.Fatal(err)
	}
	sequence, end := 4, 128
	if mode == "changed bound" && observation > 0 {
		sequence, end = 5, 192
	}
	digest := observeDigest
	if mode == "changed digest" && observation > 0 {
		digest = strings.Repeat("c", 64)
	}
	active := mode == "active" || mode == "authenticated active"
	fields := ""
	if mode == "authenticated active" {
		fields = `,"active_turn_id":"dddddddddddddddddddddddddddddddd"`
	}
	if stop {
		active = mode != "idle" && mode != "became active"
		if observation > 0 {
			active = (active && mode != "became idle") || mode == "became active"
		}
		turn, count, revision := "null", 1, 3
		if active {
			turn = `"dddddddddddddddddddddddddddddddd"`
		}
		if observation > 0 {
			switch mode {
			case "changed turn":
				turn = `"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"`
			case "changed count":
				count++
			case "changed goal revision":
				revision++
			}
		}
		fields = fmt.Sprintf(`,"active_goal_count":%d,"goal_set_revision":%d`, count, revision)
		if mode != "missing turn" {
			fields += `,"active_turn_id":` + turn
		}
	}
	if history {
		active = mode != "stable idle" && (mode != "idle" || observation > 0)
		turn := "dddddddddddddddddddddddddddddddd"
		switch {
		case mode == "idle activity append":
			active = false
			sequence, end = 4+observation, 128+32*observation
		case mode == "timeline":
			sequence, end = 4+observation, 128+32*observation
			active = observation != 2
			if observation == 3 {
				turn = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
			}
		case mode == "changes after pin" && observation > 1:
			sequence, end = 5, 192
		case observation > 0 && mode == "direct tail moved":
			sequence, end = 5, 192
		case observation > 0 && mode == "direct tail closed":
			active = false
		case mode == "changed turn" && observation > 0:
			turn = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		case mode == "unchanged end" && observation > 0:
			sequence++
		case mode == "beyond EOF" && observation > 0:
			sequence, end = 5, 257
		case mode == "rollback" && observation == 1:
			sequence, end = 5, 192
		}
		if roomRead {
			active = roomMode != "idle"
			if observation > 0 {
				switch roomMode {
				case "append", "idle":
					sequence, end = 5, 192
				case "rollback":
					if observation == 1 {
						sequence, end = 5, 192
					}
				case "fresh pin rollback":
					sequence, end = 5, 192
					if observation == 1 {
						sequence, end = 6, 224
					}
				case "changed digest":
					digest = strings.Repeat("c", 64)
				case "changed turn":
					sequence, end, turn = 5, 192, strings.Repeat("e", 32)
				case "closed turn":
					sequence, end, active = 5, 192, false
				}
			}
		}
		if active && mode != "missing turn" {
			fields = fmt.Sprintf(`,"active_turn_id":%q`, turn)
		}
		fields += fmt.Sprintf(`,"channels":[{"endpoint":%[1]q,"connected":{"agent":false,"operator":true},
			"joined":%[2]t,"route":{"connection":"11111111111111111111111111111111",
			"conversation":"22222222222222222222222222222222","generation":1,
			"identity":"operator","room":"#team","membership":"33333333333333333333333333333333",
			"endpoint":%[1]q,"casemapping":0}}]`, observeRoomEndpoint, (mode != "left after pin" || observation <= 1) &&
			(roomMode != "left" || !roomRead || observation == 0))
	}
	state := fmt.Sprintf(`{"type":"state","state":{"seq":%d,"end":%d,"schema":4,"sha256":%q,"active":%t,"provider":"fixture","model":"none","effort":"low","service_tier":""%s}}`,
		sequence, end, digest, active, fields)
	if roomRead && roomMode == "slow state" && observation > 0 {
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := conn.Write(fixtureStateFrame(state)); err != nil && !errors.Is(err, unix.EPIPE) {
		t.Fatal(err)
	}
	if roomRead && observation == 0 {
		route := sessionview.IRCRoute{Endpoint: observeRoomEndpoint, Identity: "operator", Room: "#team", Generation: 1,
			Connection: strings.Repeat("1", 32), Conversation: strings.Repeat("2", 32), Membership: strings.Repeat("3", 32)}
		cut := sessionview.DirectWatermark{Sequence: 4, End: 128, SHA256: observeDigest}
		fields := map[string]any{"type": "irc_read", "session": observeSession, "instance": observeInstance,
			"watermark": cut, "route": route.WireFields(), "before": 0}
		wire, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		want := fixtureStateFrame(string(wire))
		request := make([]byte, len(want))
		if _, err := io.ReadFull(conn, request); err != nil || string(request) != string(want) {
			t.Fatalf("unexpected passive Room read: %s, %v", request, err)
		}
		delete(fields, "before")
		fields["status"], fields["next_before"], fields["more"] = "ok", 0, false
		fields["rows"] = []sessionview.IRCRow{{Seq: 3, Kind: "message", Stream: strings.Repeat("f", 32),
			Sequence: 1, Nick: "peer", Text: "Masked Room row", State: "none", Direction: "incoming"}}
		wire, err = json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(fixtureStateFrame(string(wire))); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "direct tail" && observation == 1 {
		cut := fmt.Sprintf(`{"seq":4,"end":128,"sha256":%q}`, observeDigest)
		want := fixtureStateFrame(fmt.Sprintf(`{"instance":%q,"session":%q,"type":"direct_tail","watermark":%s}`,
			observeInstance, observeSession, cut))
		request := make([]byte, len(want))
		if _, err := io.ReadFull(conn, request); err != nil || string(request) != string(want) {
			t.Fatalf("unexpected passive tail request: %s, %v", request, err)
		}
		response := fmt.Sprintf(`{"type":"direct_tail","status":"ok","session":%q,"instance":%q,"watermark":%s,"tail":{
			"origin":"submit","phase":"active","policy":1,"request":"11111111111111111111111111111111",
			"preceding":{"seq":2,"end":64,"sha256":%q},"input_seq":3,"turn_id":"dddddddddddddddddddddddddddddddd",
			"response_id":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","end_seq":null,
			"user":{"role":"user","id":"event/3/input_received","text":"Masked fixture"},"preview":null}}`,
			observeSession, observeInstance, cut, strings.Repeat("f", 64))
		if _, err := conn.Write(fixtureStateFrame(response)); err != nil {
			t.Fatal(err)
		}
	}
	var extra [1]byte
	n, err := conn.Read(extra[:])
	// Refusal may close the socket while its initial state is unread.
	if n != 0 || (!errors.Is(err, io.EOF) && !errors.Is(err, unix.ECONNRESET)) {
		t.Fatalf("observer did not close the passive connection: %d bytes, %v", n, err)
	}
}
