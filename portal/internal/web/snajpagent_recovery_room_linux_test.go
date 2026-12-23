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
