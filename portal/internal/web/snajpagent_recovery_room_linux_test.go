package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

func TestSnajpagentRecoveryRoomRevokesExactStoppedGrantAndKeepsSeats(t *testing.T) {
	state, workspace := t.TempDir(), t.TempDir()
	receipt := snajpagentNewFixture()
	receipt.Workspace = workspace
	preset, err := freezeSnajpagentNewTeam(managedFullTeamFixture(6), nil)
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
	closing := *roster.RoomIRC
	closing.State = "closing"
	save := func() {
		raw, err := json.Marshal(roster)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(locator, append(raw, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	save()
	check := func(ctx context.Context) error { return ctx.Err() }
	if _, err := revokeSnajpagentRecoveryRoom(ctx, store, roster, closing, check); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("enabled predecessor could be revoked: %v", err)
	}
	roster.RoomIRC = &closing
	save()
	deny := func(context.Context) error { return sessionlaunch.ErrHeld }
	if _, err := revokeSnajpagentRecoveryRoom(ctx, store, roster, closing, deny); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("missing stopped admission passed: %v", err)
	}
	roster, err = revokeSnajpagentRecoveryRoom(ctx, store, roster, closing, check)
	if err != nil || roster.RoomIRC.State != "revoked" {
		t.Fatalf("exact retirement CAS: %v", err)
	}
	revoked := *roster.RoomIRC
	if _, err := revokeSnajpagentRecoveryRoom(ctx, store, roster, closing, check); err != nil {
		t.Fatalf("passive readback of the same retirement: %v", err)
	}
	next := revoked
	next.State, next.Generation = "enabled", planDigest("recovery generation")[:32]
	next.SupervisorSHA256 = planDigest("held owner supervisor")
	next.Owners = slices.Clone(revoked.Owners)
	for i := range next.Owners {
		next.Owners[i].Instance = fmt.Sprintf("%032x", i+180)
		next.Owners[i].WorkerSHA256 = planDigest("held owner " + next.Owners[i].Address)
	}
	crossed := next
	crossed.Owners = slices.Clone(next.Owners)
	crossed.Owners[8].Session = revoked.Owners[7].Session
	writes := 0
	writeInitial := func(ctx context.Context, authority teamruntime.SnajpagentRoster, grant teamruntime.SnajpagentIRCRoom,
		admit func(context.Context) error,
	) (teamruntime.SnajpagentRoster, error) {
		writes++
		if err := admit(ctx); err != nil {
			return teamruntime.SnajpagentRoster{}, err
		}
		authority.RoomIRC = &grant
		return authority, nil
	}
	if _, err := publishSnajpagentRecoveryRoom(ctx, roster, revoked, crossed, check, writeInitial); !errors.Is(err, sessionlaunch.ErrHeld) || writes != 0 {
		t.Fatalf("crossed ninth seat passed: %v", err)
	}
	roster, err = publishSnajpagentRecoveryRoom(ctx, roster, revoked, next, check, writeInitial)
	if err != nil || roster.RoomIRC.Generation != next.Generation || writes != 1 {
		t.Fatalf("fresh held grant: %v", err)
	}
	if _, err := publishSnajpagentRecoveryRoom(ctx, roster, revoked, next, check, writeInitial); !errors.Is(err, sessionlaunch.ErrHeld) || writes != 1 {
		t.Fatalf("published the same successor twice: %v", err)
	}
}

func TestSnajpagentRecoveryRoomAdmissionTracksCommittedCAS(t *testing.T) {
	state, workspace := t.TempDir(), t.TempDir()
	receipt := snajpagentNewFixture()
	receipt.Workspace = workspace
	preset, err := freezeSnajpagentNewTeam(managedFullTeamFixture(6), nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Request.Team = preset
	roster := fullRoomRetryRoster(receipt, "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture")
	closing := *roster.RoomIRC
	closing.State = "closing"
	roster.RoomIRC = &closing
	store, err := teamruntime.NewStore(state, workspace)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	locator := filepath.Join(userstate.WorkspaceDirectory(state, "codex-teams", workspace), roster.Slug+".json")
	if err := os.MkdirAll(filepath.Dir(locator), 0o700); err != nil {
		t.Fatal(err)
	}
	save := func(room teamruntime.SnajpagentIRCRoom) {
		t.Helper()
		value := roster
		value.RoomIRC = &room
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(locator, append(raw, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	save(closing)

	holder, err := os.OpenFile(filepath.Join(state, "runtime.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := unix.Flock(int(holder.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	observer, err := os.Open(holder.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	var admission snajpagentRecoveryRoomAdmission
	check := func(ctx context.Context) error {
		if err := unix.Flock(int(observer.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
			return sessionlaunch.ErrHeld
		}
		current, err := store.LoadSnajpagent(roster.Slug)
		if err != nil || !admission.admits(roster.RoomIRC, current.RoomIRC) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	retire := func() teamruntime.SnajpagentRoster {
		t.Helper()
		unlock, err := store.LockOperation(ctx, roster.Slug)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		retired, err := admission.retire(ctx, store, roster, closing, check)
		if err != nil {
			t.Fatal(err)
		}
		return retired
	}
	retired := retire()
	revoked := *retired.RoomIRC
	next := revoked
	next.State, next.Generation = "enabled", planDigest("new creator generation")[:32]
	next.SupervisorSHA256 = planDigest("new held creator")
	next.Owners = slices.Clone(revoked.Owners)
	for i := range next.Owners {
		next.Owners[i].Instance = fmt.Sprintf("%032x", i+180)
		next.Owners[i].WorkerSHA256 = planDigest("new held owner " + next.Owners[i].Address)
	}
	planned := next
	planned.Generation = teamruntime.SnajpagentIRCRoomEpochGeneration(roster.RootCreationID, next.SupervisorSHA256, 1)
	for _, rejected := range []teamruntime.SnajpagentIRCRoom{closing, planned} {
		if admission.admits(roster.RoomIRC, &rejected) {
			t.Fatal("admitted a different phase before CAS", rejected.State)
		}
	}

	var intervals []string
	var missingInterval string
	checkInterval := func(ctx context.Context, address string) error {
		intervals = append(intervals, address)
		if address == missingInterval {
			return sessionlaunch.ErrHeld
		}
		return check(ctx)
	}
	publish := func(grant teamruntime.SnajpagentIRCRoom) (teamruntime.SnajpagentRoster, error) {
		t.Helper()
		unlock, err := store.LockOperation(ctx, roster.Slug)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		return admission.publish(ctx, store, retired, revoked, grant, checkInterval, check)
	}
	crossed := next
	crossed.Owners = slices.Clone(next.Owners)
	crossed.Owners[len(next.Owners)-1].Session = revoked.Owners[1].Session
	if _, err := publish(crossed); !errors.Is(err, sessionlaunch.ErrHeld) || check(ctx) != nil {
		t.Fatalf("crossed successor changed admission: %v", err)
	}
	intervals = nil
	missingInterval = next.Owners[len(next.Owners)-1].Address
	if _, err := publish(next); !errors.Is(err, sessionlaunch.ErrHeld) || check(ctx) != nil {
		t.Fatalf("missing final interval could commit or retire the revoked predecessor: %v", err)
	}
	wantIntervals := make([]string, 0, len(next.Owners))
	for _, owner := range next.Owners {
		wantIntervals = append(wantIntervals, owner.Address)
	}
	if !slices.Equal(intervals, wantIntervals) {
		t.Fatalf("missing interval check reached %v, want %v", intervals, wantIntervals)
	}
	intervals, missingInterval = nil, ""
	installed, err := publish(next)
	if err != nil {
		t.Fatalf("same holder could not cross revoked → epoch one: %v", err)
	}
	if !slices.Equal(intervals, wantIntervals) {
		t.Fatalf("CAS checked %v, want %v", intervals, wantIntervals)
	}
	if installed.RoomIRC.Generation != planned.Generation || installed.RoomIRC.Recovery == nil ||
		*installed.RoomIRC.Recovery != (teamruntime.SnajpagentIRCRoomRecovery{Epoch: 1, Desired: teamruntime.SnajpagentRoomDesired}) ||
		admission.admits(roster.RoomIRC, &revoked) || admission.admits(roster.RoomIRC, &closing) {
		t.Fatal("post-CAS authority admitted a predecessor or crossed epoch")
	}
	recheck := func(ctx context.Context) error {
		return recheckSnajpagentHeldRoom(ctx, store, installed, check)
	}
	if err := reconcileSnajpagentColdRoom(ctx, recheck, func(statusOnly bool) error {
		if !statusOnly {
			t.Fatal("issued RUN after a successful exact Status")
		}
		return recheck(ctx)
	}); err != nil {
		t.Fatalf("same holder cannot recheck the committed Room for handback: %v", err)
	}
	crossed = planned
	crossed.State = "closing"
	save(crossed)
	if !errors.Is(recheck(ctx), sessionlaunch.ErrHeld) {
		t.Fatal("crossed post-CAS phase reached handback")
	}
	save(planned)
	if err := recheck(ctx); err != nil {
		t.Fatalf("exact committed epoch failed readback: %v", err)
	}
	if err := unix.Flock(int(holder.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(recheck(ctx), sessionlaunch.ErrHeld) {
		t.Fatal("lost holder reached handback")
	}
}
