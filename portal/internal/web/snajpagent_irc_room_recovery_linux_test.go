//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestSnajpagentRoomRecoverySelectsOnlyMatchedApp(t *testing.T) {
	ctx := t.Context()
	const capable = "/nix/store/capable-room"
	const legacy = "/nix/store/legacy-room"
	refused := errors.New("retained selection changed")
	config := SnajpagentTeamConfig{PackageRoot: capable}
	if err := config.SelectSnajpagentRoomRecovery(ctx); err != nil || snajpagentRoomRecoveryAuthority(config) != nil {
		t.Fatal("unconfigured legacy installation acquired authority")
	}
	config.CheckRoomRecoveryPackage = func(_ context.Context, app string) (bool, error) {
		switch app {
		case capable:
			return true, nil
		case legacy:
			return false, nil
		default:
			return false, refused
		}
	}
	if err := config.SelectSnajpagentRoomRecovery(ctx); err != nil || snajpagentRoomRecoveryAuthority(config) == nil {
		t.Fatal("exact capable app did not bind authority")
	}
	config.PackageRoot = legacy
	if err := config.SelectSnajpagentRoomRecovery(ctx); err != nil || snajpagentRoomRecoveryAuthority(config) != nil {
		t.Fatal("qualified app leaked authority to a legacy app")
	}
	config.PackageRoot = "/nix/store/crossed-room"
	if err := config.SelectSnajpagentRoomRecovery(ctx); !errors.Is(err, refused) || snajpagentRoomRecoveryAuthority(config) != nil {
		t.Fatalf("crossed app did not hold: %v", err)
	}
}

func TestSnajpagentInitialRoomRecoveryChecksLaunchBeforePackage(t *testing.T) {
	const app = "/nix/store/fresh-room"
	preset := managedFullTeamFixture(1)
	receipt := snajpagentCreationReceipt{Workspace: t.TempDir(), ReceiptID: planDigest("receipt"),
		Request: snajpagentNewRequest{Slug: "fresh-room", Kind: "new", Profile: providerconfig.Gateway,
			Team: &snajpagentNewTeam{Preset: preset,
				AddIDs: []string{"12345678-1234-4234-8234-123456789012", "12345678-1234-4234-8234-123456789013", "12345678-1234-4234-8234-123456789014"}}},
		Snajpagent: snajpagentCreationIdentity{IRCControlVersion: 2, FixedPrimarySelection: true, NativeTeamFallback: true,
			ConfigDigest: planDigest("config"), SessionIncarnation: planDigest("session"), LeadIncarnation: planDigest("lead")},
	}
	worker := supervisor.WorkerRequest{Member: "lead", Action: supervisor.WorkerStart, IRCControl: true,
		FixedPrimarySelection: true, NativeTeamFallback: true, ConfigDigest: receipt.Snajpagent.ConfigDigest}
	roster := fullRoomRetryRoster(receipt, app)
	roster.RoomIRC = nil
	if err := roster.Validate(); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	store, err := teamruntime.NewStore(state, receipt.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	dir := userstate.WorkspaceDirectory(state, "codex-teams", receipt.Workspace)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(roster)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, roster.Slug+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	scope := SnajpagentReceiptScope{Slug: roster.Slug, Workspace: receipt.Workspace, UserStateRoot: state}
	refused := errors.New("expected launching package did not qualify")
	for _, tc := range []struct {
		name        string
		change      func(*supervisor.WorkerRequest, *snajpagentCreationReceipt)
		selected    bool
		packageErr  error
		wantLookup  bool
		wantRecover bool
	}{
		{name: "capable fallback New", selected: true, wantLookup: true, wantRecover: true},
		{name: "retained writer", wantLookup: true},
		{name: "missing successor qualification", packageErr: refused, wantLookup: true},
		{name: "Direct", selected: true, change: func(w *supervisor.WorkerRequest, r *snajpagentCreationReceipt) {
			w.NativeDirect, w.NativeTeamFallback = true, false
			r.Snajpagent.NativeDirect, r.Snajpagent.NativeTeamFallback = true, false
			r.Request.Profile = providerconfig.Subscription
		}},
		{name: "Resume", selected: true, change: func(w *supervisor.WorkerRequest, _ *snajpagentCreationReceipt) {
			w.Action = supervisor.WorkerResume
		}},
		{name: "whole Fork", selected: true, change: func(w *supervisor.WorkerRequest, r *snajpagentCreationReceipt) {
			w.ForkRole = ownerlaunch.ForkRoleRef{Address: "lead"}
			r.Request.WholeFork = &snajpagentWholeForkRequest{}
		}},
		{name: "Plan", selected: true, change: func(_ *supervisor.WorkerRequest, r *snajpagentCreationReceipt) {
			r.Request.Plan = &snajpagentPlanRequest{}
		}},
		{name: "v1", selected: true, change: func(_ *supervisor.WorkerRequest, r *snajpagentCreationReceipt) {
			r.Snajpagent.IRCControlVersion = 1
		}},
		{name: "non-fixed fallback", selected: true, change: func(w *supervisor.WorkerRequest, r *snajpagentCreationReceipt) {
			w.FixedPrimarySelection, r.Snajpagent.FixedPrimarySelection = false, false
		}},
		{name: "no team fallback", selected: true, change: func(w *supervisor.WorkerRequest, r *snajpagentCreationReceipt) {
			w.NativeTeamFallback, r.Snajpagent.NativeTeamFallback = false, false
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker, receipt := worker, receipt
			if tc.change != nil {
				tc.change(&worker, &receipt)
			}
			lookedUp := false
			op := SnajpagentTeamScope{Roster: &roster, teams: store,
				Custody: sessionlaunch.LeadCustody{Phase: sessionlaunch.InputProved, Spec: sessionlaunch.Spec{Worker: worker}},
				config: SnajpagentTeamConfig{Scope: scope, PackageRoot: app, CheckRoomRecoveryPackage: func(_ context.Context, got string) (bool, error) {
					if got != app {
						t.Fatalf("qualified another app: %s", got)
					}
					lookedUp = true
					return tc.selected, tc.packageErr
				}},
			}
			err := op.selectInitialRoomRecovery(t.Context(), receipt)
			if !errors.Is(err, tc.packageErr) || lookedUp != tc.wantLookup ||
				(op.config.checkRoomRecovery != nil) != tc.wantRecover || op.Roster.RoomIRC != nil {
				t.Fatalf("wrong initial protocol selection, package lookup=%v: %v", lookedUp, err)
			}
		})
	}
	if got, err := os.ReadFile(filepath.Join(dir, roster.Slug+".json")); err != nil || string(got) != string(data) {
		t.Fatal("protocol selection mutated the roster")
	}
}

func TestSnajpagentInitialRoomRecoveryRequiresEveryStartup(t *testing.T) {
	const app = "/nix/store/fresh-room"
	receipt := snajpagentCreationReceipt{Request: snajpagentNewRequest{
		Team: &snajpagentNewTeam{Preset: managedFullTeamFixture(1), AddIDs: []string{"first", "middle", "last"}},
	}}
	roster := fullRoomRetryRoster(receipt, app)
	if !snajpagentInitialRoomRecoveryStartup(roster, app) {
		t.Fatal("exact Startup seats refused")
	}
	last := &roster.Members[len(roster.Members)-1]
	saved := *last
	last.PackageRoot = "/nix/store/crossed-room"
	if snajpagentInitialRoomRecoveryStartup(roster, app) {
		t.Fatal("crossed last Startup app qualified the Room")
	}
	*last = saved
	last.Ready.Startup = nil
	if snajpagentInitialRoomRecoveryStartup(roster, app) {
		t.Fatal("missing last Startup qualified the Room")
	}
}
