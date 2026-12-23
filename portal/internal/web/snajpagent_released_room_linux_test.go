package web

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestReleasedRoomPublicationRequiresExactRetiredEpoch(t *testing.T) {
	for _, mode := range []string{"cold", "cold after Goal restore", "revive"} {
		t.Run(mode, func(t *testing.T) {
			ctx, state, workspace := t.Context(), t.TempDir(), t.TempDir()
			receipt := snajpagentNewFixture()
			receipt.Workspace = workspace
			preset, err := freezeSnajpagentNewTeam(managedFullTeamFixture(6), nil)
			if err != nil {
				t.Fatal(err)
			}
			receipt.Request.Team = preset
			roster := fullRoomRetryRoster(receipt, "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture")
			original := *roster.RoomIRC
			roster.RoomIRC = nil
			store, err := teamruntime.NewStore(state, workspace)
			if err != nil {
				t.Fatal(err)
			}
			unlock, err := store.LockOperation(ctx, roster.Slug)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			path := filepath.Join(userstate.WorkspaceDirectory(state, "codex-teams", workspace), roster.Slug+".json")
			raw, err := json.Marshal(roster)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
			check := func(ctx context.Context) error { return ctx.Err() }
			roster, err = store.WriteInitialSnajpagentIRCRoomRecovery(ctx, roster, original, check)
			if err != nil {
				t.Fatal(err)
			}
			frozen := *roster.RoomIRC
			closing := frozen
			closing.State = "closing"
			steps, ok := releasedColdRoomRetirement(roster.RootCreationID, frozen, frozen)
			if !ok || len(steps) != 2 || !reflect.DeepEqual(steps[0], closing) || steps[1].State != "revoked" {
				t.Fatal("joined desire did not plan just the predecessor retirement")
			}
			roster, err = store.WriteSnajpagentIRCRoomRecovery(ctx, roster, closing, check)
			if err != nil {
				t.Fatal(err)
			}
			remaining, ok := releasedColdRoomRetirement(roster.RootCreationID, frozen, *roster.RoomIRC)
			if !ok || len(remaining) != 1 || remaining[0].State != "revoked" {
				t.Fatal("partial Cold retry tried to repeat the closing CAS")
			}
			if mode == "revive" {
				recovery := *closing.Recovery
				recovery.Desired = teamruntime.SnajpagentRoomWithdrawn
				closing.Recovery = &recovery
				roster, err = store.WriteSnajpagentIRCRoomRecovery(ctx, roster, closing, check)
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "revive" {
				if _, ok := releasedColdRoomRetirement(roster.RootCreationID, frozen, *roster.RoomIRC); ok {
					t.Fatal("Cold accepted Archive's withdrawn desire")
				}
			}
			retired := closing
			retired.State = "revoked"
			next := original
			next.SupervisorSHA256 = planDigest("second creator")
			next.Owners = slices.Clone(original.Owners)
			for i, owner := range next.Owners {
				next.Owners[i].Instance = planDigest("second instance " + owner.Address)[:32]
				next.Owners[i].WorkerSHA256 = planDigest("second worker " + owner.Address)
			}
			if _, err := publishSnajpagentReleasedRoom(ctx, store, roster, frozen, retired, next, check); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("unfinished retirement was allowed to publish: %v", err)
			}
			roster, err = store.WriteSnajpagentIRCRoomRecovery(ctx, roster, retired, check)
			if err != nil {
				t.Fatal(err)
			}
			deny := func(context.Context) error { return sessionlaunch.ErrHeld }
			if _, err := publishSnajpagentReleasedRoom(ctx, store, roster, frozen, retired, next, deny); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("late denial allowed publication: %v", err)
			}
			crossed := next
			crossed.Owners = slices.Clone(next.Owners)
			crossed.Owners[len(next.Owners)-1].Session = next.Owners[0].Session
			if _, err := publishSnajpagentReleasedRoom(ctx, store, roster, frozen, retired, crossed, check); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("crossed final seat allowed publication: %v", err)
			}
			withdrawn := frozen
			withdrawn.State = "revoked"
			badDesire := *frozen.Recovery
			badDesire.Desired = teamruntime.SnajpagentRoomWithdrawn
			withdrawn.Recovery = &badDesire
			if _, err := publishSnajpagentReleasedRoom(ctx, store, roster, withdrawn, retired, next, check); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("prior intentional withdrawal was revived: %v", err)
			}
			want, err := releasedRoomSuccessor(roster, retired, next)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "cold after Goal restore" {
				// The first attempt verified the pristine successor at the same
				// held interval, restored the preference, then lost the Room CAS.
				held := sessionview.ContextRecovery{Status: "held", Role: "lead", Operation: planDigest("operation")[:32],
					Cut:      sessionview.DirectWatermark{Sequence: 10, End: 256, SHA256: planDigest("cut")},
					Boundary: sessionview.DirectWatermark{Sequence: 11, End: 512, SHA256: planDigest("boundary")}}
				view := sessionview.State{ContextRecovery: held, GoalPolicy: sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyHeld}}
				worker := supervisor.WorkerRequest{Member: "lead", GoalPolicyV1: true, FixedPrimarySelection: true}
				admission := &snajpagentColdAdmission{
					scope: SnajpagentReceiptScope{UserStateRoot: state, Workspace: workspace}, receipt: receipt,
				}
				policyStore := userstate.GoalPolicyStore{Root: state, Workspace: workspace}
				preference := snajpagentGoalPreference(receipt, original.Owners[0].Session)
				savedPolicy := userstate.GoalPolicy{Schema: 1, Scope: preference, Enabled: true}
				if err := policyStore.Save(savedPolicy); err != nil {
					t.Fatal(err)
				}
				allow := func(ctx context.Context) error { return ctx.Err() }
				if !snajpagentColdWriterState(view, nil, worker, nil, &held, nil) {
					t.Fatal("pristine first boot did not pass")
				}
				view.GoalPolicy = sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive, Enabled: savedPolicy.Enabled, Generation: 1}
				before := func(context.Context) error { return errors.New("interrupted after restoring Goal policy") }
				if _, err := publishSnajpagentReleasedRoom(ctx, store, roster, frozen, retired, next, before); err == nil {
					t.Fatal("interrupted first publication succeeded")
				}
				current, err := store.LoadSnajpagentRoomRecovery(roster.Slug)
				if err != nil || !reflect.DeepEqual(current.RoomIRC, &retired) {
					t.Fatalf("interruption changed the predecessor creator: %v", err)
				}
				pinned, recheck, err := snajpagentReleasedColdGoalPreference(ctx, admission, preference.Thread, allow)
				if err != nil || pinned != savedPolicy {
					t.Fatalf("restore preference changed: %v", err)
				}
				saved := pinned.Enabled
				for _, denied := range []struct {
					name string
					want *bool
					edit func(*sessionview.State)
				}{
					{"first boot", nil, func(*sessionview.State) {}},
					{"changed preference", new(bool), func(*sessionview.State) {}},
					{"different held interval", &saved, func(s *sessionview.State) { s.ContextRecovery.Boundary.Sequence++ }},
					{"unexpected generation", &saved, func(s *sessionview.State) { s.GoalPolicy.Generation++ }},
					{"active goal", &saved, func(s *sessionview.State) { s.ActiveGoals.ActiveGoalCount++ }},
				} {
					bad := view
					denied.edit(&bad)
					if snajpagentColdWriterState(bad, nil, worker, nil, &held, denied.want) {
						t.Fatalf("Ready retry accepted %s", denied.name)
					}
				}
				for _, phase := range []sessionview.GoalPolicyPhase{
					sessionview.GoalPolicyHeld, sessionview.GoalPolicyInstalled, sessionview.GoalPolicyActive,
				} {
					retry := view
					retry.GoalPolicy.Phase = phase
					if !snajpagentColdWriterState(retry, nil, worker, nil, &held, &saved) {
						t.Fatalf("Ready retry refused %s at the same held interval", phase)
					}
				}
				check = func(ctx context.Context) error {
					if !snajpagentColdWriterState(view, nil, worker, nil, &held, &saved) {
						return sessionlaunch.ErrHeld
					}
					return recheck(ctx)
				}
				changed := savedPolicy
				changed.Enabled = false
				if err := policyStore.Save(changed); err != nil {
					t.Fatal(err)
				}
				if _, err := publishSnajpagentReleasedRoom(ctx, store, roster, frozen, retired, next, check); !errors.Is(err, sessionlaunch.ErrHeld) {
					t.Fatalf("Ready retry published after a preference change: %v", err)
				}
				if err := policyStore.Save(savedPolicy); err != nil {
					t.Fatal(err)
				}
			}
			roster, err = publishSnajpagentReleasedRoom(ctx, store, roster, frozen, retired, next, check)
			if err != nil || !reflect.DeepEqual(roster.RoomIRC, &want) {
				t.Fatalf("fresh creator epoch-one publication: %v", err)
			}
			again, err := publishSnajpagentReleasedRoom(ctx, store, roster, frozen, retired, next, check)
			if err != nil || !reflect.DeepEqual(again, roster) {
				t.Fatalf("post-CAS retry did not reconcile the identical Room: %v", err)
			}
		})
	}
}
