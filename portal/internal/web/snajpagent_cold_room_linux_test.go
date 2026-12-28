package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestFullColdDeadlineIncludesSerialRoomExchanges(t *testing.T) {
	// Time spent opening the existing scope is already part of the attempt.
	started := time.Now().Add(-30 * time.Second)
	for _, tc := range []struct {
		peers int
		limit time.Duration
	}{
		{peers: 5, limit: 288 * time.Second},
		{peers: 7, limit: 324 * time.Second},
		{peers: 9, limit: 360 * time.Second},
	} {
		ctx, cancel := snajpagentFullColdContext(t.Context(), started, tc.peers)
		deadline, _ := ctx.Deadline()
		cancel()
		if want := started.Add(tc.limit); !deadline.Equal(want) {
			t.Errorf("%d peers: deadline %v, want %v", tc.peers, deadline, want)
		}
	}

	limit := started.Add(time.Minute)
	parent, stop := context.WithDeadline(t.Context(), limit)
	defer stop()
	ctx, cancel := snajpagentFullColdContext(parent, started, 7)
	defer cancel()
	if deadline, _ := ctx.Deadline(); !deadline.Equal(limit) {
		t.Fatalf("Full recovery lost the earlier parent deadline: %v", deadline)
	}
	stop()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("Full recovery lost parent cancellation: %v", ctx.Err())
	}
}

func TestColdRoomCASResumesOnlyFrozenPredecessor(t *testing.T) {
	state, workspace := t.TempDir(), t.TempDir()
	receipt := snajpagentNewFixture()
	receipt.Workspace = workspace
	preset, err := freezeSnajpagentNewTeam(managedFullTeamFixture(5), nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Request.Team = preset
	roster := fullRoomRetryRoster(receipt, "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture")
	store, err := teamruntime.NewStore(state, workspace)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	unlock, err := store.LockOperation(ctx, roster.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	locator := filepath.Join(userstate.WorkspaceDirectory(state, "codex-teams", workspace), roster.Slug+".json")
	saveFixture := func(value teamruntime.SnajpagentRoster) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(locator, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	old := *roster.RoomIRC
	next := old
	next.Generation = planDigest("replacement cold generation")[:32]
	next.SupervisorSHA256 = planDigest("replacement cold supervisor")
	next.Owners = slices.Clone(old.Owners)
	for i := range next.Owners {
		next.Owners[i].Instance = fmt.Sprintf("%032x", i+100)
		next.Owners[i].WorkerSHA256 = planDigest("replacement " + next.Owners[i].Address)
	}

	saved := roster
	saveFixture(saved)
	lost := errors.New("stop before revoked CAS")
	check := func(ctx context.Context) error {
		current, err := store.LoadSnajpagent(roster.Slug)
		if err != nil || !reflect.DeepEqual(current, roster) {
			t.Fatalf("check lost the exact pinned roster: %v", err)
		}
		return ctx.Err()
	}
	stopAfterClosing := func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			return err
		}
		if roster.RoomIRC.State == "closing" {
			return lost
		}
		return nil
	}
	if err := publishSnajpagentColdRoom(ctx, store, &roster, old, next, stopAfterClosing); !errors.Is(err, lost) ||
		roster.RoomIRC.State != "closing" || roster.RoomIRC.Generation != old.Generation {
		t.Fatalf("first CAS did not freeze the old room: %v", err)
	}
	var observed []string
	probe := func(ctx context.Context) error {
		current := roster.RoomIRC.State
		if len(observed) == 0 || observed[len(observed)-1] != current {
			observed = append(observed, current)
		}
		return check(ctx)
	}
	if err := publishSnajpagentColdRoom(ctx, store, &roster, old, next, probe); err != nil ||
		!slices.Equal(observed, []string{"closing", "revoked", "enabled"}) || !reflect.DeepEqual(*roster.RoomIRC, next) {
		t.Fatalf("cold CAS did not finish the exact prior room: %v %v", observed, err)
	}
	expected := saved
	expected.RoomIRC = &next
	if !reflect.DeepEqual(roster, expected) {
		t.Fatal("cold room changed the retained roster or member Ready evidence")
	}
	info, err := os.Stat(locator)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishSnajpagentColdRoom(ctx, store, &roster, old, next, check); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(locator)
	if err != nil || !os.SameFile(info, after) {
		t.Fatalf("reconciling the exact successor rewrote the roster: %v", err)
	}

	foreign := old
	foreign.Generation = planDigest("different old room")[:32]
	fenced := next
	fenced.State = "closing"
	for _, forbidden := range []teamruntime.SnajpagentIRCRoom{foreign, fenced} {
		roster.RoomIRC = &forbidden
		saveFixture(roster)
		if err := publishSnajpagentColdRoom(ctx, store, &roster, old, next, check); !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatalf("changed or fenced successor room was reopened: %v", err)
		}
		if err := check(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUpdateRoomRetiresExactJoinedEpochAcrossRetries(t *testing.T) {
	ctx := t.Context()
	state := t.TempDir()
	receipt := snajpagentNewFixture()
	receipt.Workspace = t.TempDir()
	preset, err := freezeSnajpagentNewTeam(managedFullTeamFixture(5), nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Request.Team = preset
	roster := fullRoomRetryRoster(receipt, "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture")
	store, err := teamruntime.NewStore(state, roster.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := store.LockOperation(ctx, roster.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	locator := filepath.Join(userstate.WorkspaceDirectory(state, "codex-teams", roster.Workspace), roster.Slug+".json")
	grant := *roster.RoomIRC
	roster.RoomIRC = nil
	raw, err := json.Marshal(roster)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(locator, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.WriteInitialSnajpagentIRCRoomRecovery(ctx, roster, grant, context.Context.Err); err != nil {
		t.Fatal(err)
	}
	roster, err = store.LoadSnajpagent(roster.Slug)
	if err != nil {
		t.Fatal(err)
	}
	old := *roster.RoomIRC
	binding := filepath.Join(userstate.WorkspaceDirectory(state, "snajpagent-room-recovery", roster.Workspace), roster.Slug+"."+roster.RootCreationID+".json")
	if err := os.Rename(binding, binding+".saved"); err != nil {
		t.Fatal(err)
	}
	if _, err := snajpagentUpdateRoomBinding(store, roster); err == nil {
		t.Fatal("accepted a missing epoch binding")
	}
	if err := os.Rename(binding+".saved", binding); err != nil {
		t.Fatal(err)
	}
	next := old
	next.SupervisorSHA256 = planDigest("replacement update supervisor")
	next.Generation = snajpagentLegacyRoomGeneration(roster.RootCreationID, next.SupervisorSHA256)
	next.Owners = slices.Clone(old.Owners)
	for i := range next.Owners {
		next.Owners[i].Instance = fmt.Sprintf("%032x", i+100)
		next.Owners[i].WorkerSHA256 = planDigest("replacement " + next.Owners[i].Address)
	}
	check := func(ctx context.Context) error {
		actual, err := store.LoadSnajpagent(roster.Slug)
		if err != nil || !reflect.DeepEqual(actual, roster) {
			t.Fatalf("canonical roster changed: %v", err)
		}
		return ctx.Err()
	}
	if err := checkSnajpagentRestartRoom(store, roster); err != nil {
		t.Fatalf("joined recovery Room: %v", err)
	}
	foreign := old
	foreign.Generation = planDigest("another generation")[:32]
	if err := publishSnajpagentUpdateRoom(ctx, store, &roster, foreign, next, check); err == nil {
		t.Fatal("accepted a crossed source")
	}
	for _, phase := range []string{"closing", "revoked"} {
		lost := errors.New("interrupted before next write")
		err := publishSnajpagentUpdateRoom(ctx, store, &roster, old, next, func(ctx context.Context) error {
			if roster.RoomIRC.State == phase {
				return lost
			}
			return check(ctx)
		})
		if !errors.Is(err, lost) || roster.RoomIRC.State != phase {
			t.Fatalf("interrupted at %s: %v", phase, err)
		}
		current, err := snajpagentUpdateRoomBinding(store, roster)
		if err != nil || current.RoomIRC.Recovery == nil {
			t.Fatalf("lost epoch after %s: %v", phase, err)
		}
		if err := checkSnajpagentRestartRoom(store, roster); err == nil {
			t.Fatalf("offered restart during automatic recovery at %s", phase)
		}
	}
	stale := next
	stale.Owners = slices.Clone(next.Owners)
	stale.Owners[1] = old.Owners[1]
	if err := publishSnajpagentUpdateRoom(ctx, store, &roster, old, stale, check); err == nil {
		t.Fatal("accepted an old peer")
	}
	for range 2 {
		if err := publishSnajpagentUpdateRoom(ctx, store, &roster, old, next, check); err != nil {
			t.Fatal(err)
		}
		current, err := snajpagentUpdateRoomBinding(store, roster)
		if err != nil || !reflect.DeepEqual(*current.RoomIRC, next) {
			t.Fatalf("successor mismatch: %v", err)
		}
	}
	closing := next
	closing.State = "closing"
	roster, err = store.WriteSnajpagentIRCRoom(ctx, roster, closing, check)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSnajpagentRestartRoom(store, roster); err != nil {
		t.Fatalf("disconnected ordinary Room: %v", err)
	}
}

func TestColdRoomOnlyIssuesOnceBeforeStatusReconciliation(t *testing.T) {
	held := errors.New("room held")
	lost := errors.New("RUN reply lost")
	for _, tc := range []struct {
		name       string
		statusOnly bool
		results    []error
		calls      []bool
		want       error
		revokeAt   int
	}{
		{name: "already joined", results: []error{nil}, calls: []bool{true}},
		{name: "one RUN", results: []error{held, nil}, calls: []bool{true, false}},
		{name: "recover RUN reply", results: []error{held, lost, nil}, calls: []bool{true, false, true}},
		{name: "uncertain RUN stays held", results: []error{held, lost, held}, calls: []bool{true, false, true}, want: lost},
		{name: "authority withdrawn before RUN", results: []error{held}, calls: []bool{true}, want: held, revokeAt: 1},
		{name: "authority withdrawn before status", results: []error{held, lost}, calls: []bool{true, false}, want: held, revokeAt: 2},
		{name: "authority withdrawn after RUN", results: []error{held, nil}, calls: []bool{true, false}, want: held, revokeAt: 2},
		{name: "authority withdrawn after recovered status", results: []error{held, lost, nil}, calls: []bool{true, false, true}, want: held, revokeAt: 3},
		{name: "partial release proves existing RUN", statusOnly: true, results: []error{nil}, calls: []bool{true}},
		{name: "partial release cannot reissue RUN", statusOnly: true, results: []error{held}, calls: []bool{true}, want: held},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []bool
			err := reconcileSnajpagentTransferRoom(t.Context(), tc.statusOnly, func(ctx context.Context) error {
				if tc.revokeAt != 0 && len(calls) >= tc.revokeAt {
					return held
				}
				return ctx.Err()
			}, func(statusOnly bool) error {
				i := len(calls)
				calls = append(calls, statusOnly)
				if i >= len(tc.results) {
					t.Fatal("unexpected supervisor request")
				}
				return tc.results[i]
			})
			if !errors.Is(err, tc.want) || !slices.Equal(calls, tc.calls) {
				t.Fatalf("status/RUN/status = %v, %v", calls, err)
			}
		})
	}
}

func TestColdRoomCallbackRequiresExactMemberAndGeneration(t *testing.T) {
	room := teamruntime.SnajpagentIRCRoom{State: "enabled", Generation: "current",
		Owners: []teamruntime.SnajpagentIRCRoomOwner{{Address: "lead"}, {Address: "implementer0"}}}
	for _, tc := range []struct {
		operation, member, generation string
		want                          bool
	}{
		{supervisor.IRCRoomAttach, "implementer0", "current", true},
		{supervisor.IRCRoomAttach, "lead", "current", false},
		{supervisor.IRCRoomAttach, "implementer1", "current", false},
		{supervisor.IRCRoomAttach, "implementer0", "previous", false},
		{supervisor.IRCRoomRun, "", "current", true},
		{supervisor.IRCRoomRun, "implementer0", "current", false},
		{supervisor.IRCRoomStatus, "", "current", true},
		{supervisor.IRCRoomStatus, "", "previous", false},
		{supervisor.IRCRoomRelease, "", "current", false},
		{supervisor.IRCRoomOperator, "", "current", false},
	} {
		req := supervisor.IRCWireRequest{Operation: tc.operation, Member: tc.member, Generation: tc.generation}
		if matchesSnajpagentColdRoomWire(room, req) != tc.want {
			t.Errorf("unexpected admission for %+v", req)
		}
	}
}

func TestColdRoomBorrowRequiresBothExactExclusions(t *testing.T) {
	state, workspace, authority := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.Chmod(authority, 0700); err != nil {
		t.Fatal(err)
	}
	const slug = "2026-12-18-room-fixture"
	config := SnajpagentTeamConfig{
		Scope:       SnajpagentReceiptScope{Workspace: workspace, UserStateRoot: state, WorkspaceName: "fixture"},
		PackageRoot: "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture", AuthorityDir: authority,
		Check: func(ctx context.Context, _ *os.File, write bool) error {
			if !write {
				t.Fatal("cold room did not require write authority")
			}
			return ctx.Err()
		},
	}
	host := supervisor.Observation{Descriptor: supervisor.Descriptor{Workspace: workspace, Slug: slug, AppStorePath: config.PackageRoot}}
	wire := supervisor.IRCWireRequest{Version: 2, Host: host.WorkerHost(), Operation: supervisor.IRCRoomRun}
	for _, path := range []string{filepath.Join(state, "transition.lock"),
		filepath.Join(authority, slug+".lock"), filepath.Join(authority, slug+".creation.lock")} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	effects := 0
	call := func(inside func() error) error {
		return withSnajpagentColdRoomFence(ctx, config, host, wire, func(scope SnajpagentReceiptScope, check func(context.Context) error) error {
			if scope.Slug != slug || scope.Workspace != workspace {
				t.Fatal("cold room borrowed a different scope")
			}
			if err := inside(); err != nil {
				return err
			}
			if err := check(ctx); err != nil {
				return err
			}
			effects++
			return nil
		})
	}
	ok := func() error { return nil }
	runtime, err := session.LockRuntimeExclusive(authority, slug)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	if err := call(ok); err == nil || effects != 0 {
		t.Fatalf("borrow admitted with only runtime EX: %v", err)
	}
	runtime.Close()
	creation, err := session.LockCreation(authority, slug)
	if err != nil {
		t.Fatal(err)
	}
	defer creation.Close()
	if err := call(ok); err == nil || effects != 0 {
		t.Fatalf("borrow admitted with only creation EX: %v", err)
	}
	runtime, err = session.LockRuntimeExclusive(authority, slug)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	if err := call(ok); err != nil || effects != 1 {
		t.Fatalf("borrow refused with exact runtime and creation EX: %d %v", effects, err)
	}
	if err := call(creation.Close); err == nil || effects != 1 {
		t.Fatalf("borrow used creation exclusion after release: %d %v", effects, err)
	}
}
