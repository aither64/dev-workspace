//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// snajpagentColdAdmission reopens the exact active creation receipt.
// A partial successor cannot replace the original custody used to locate it.
type snajpagentColdAdmission struct {
	boundaries     sessionlaunch.ReadRecoveryWriterBoundaries
	recovery       SnajpagentReleasedRecoveryCheck
	scope          SnajpagentReceiptScope
	receipt        snajpagentCreationReceipt
	proof          SnajpagentReceiptAdmission
	original       sessionlaunch.LeadCustody
	controller     sessionlaunch.Controller
	teams          *teamruntime.Store
	roster         *teamruntime.SnajpagentRoster
	check          func(context.Context) error
	admit          SnajpagentReceiptAdmit
	verifyTeam     sessionlaunch.TeamBindingRead
	initialBinding session.BackendBinding
}

func snajpagentColdReceiptSupported(receipt snajpagentCreationReceipt) bool {
	if fork := receipt.Request.WholeFork; fork != nil {
		return snajpagentArchiveOriginSupported(receipt, true) &&
			qualifiedSnajpagentWholeForkMode(fork.DestinationApp, receipt.Snajpagent)
	}
	return receipt.hasInitialInput()
}

func (a *snajpagentColdAdmission) openLead(ctx context.Context, binding session.BackendBinding, original bool) (sessionlaunch.LeadCustody, error) {
	lead, _, err := openSnajpagentLeadCustodyWithResume(ctx, a.scope, binding, a.admit, original, a.verifyTeam,
		snajpagentColdReceiptSupported, snajpagentForkPeerStartup{}, a.recovery)
	return lead, err
}

func openSnajpagentColdAdmission(ctx context.Context, scope SnajpagentReceiptScope,
	check func(context.Context) error,
) (*snajpagentColdAdmission, error) {
	return openSnajpagentColdCommandAdmission(ctx, scope, check, nil)
}

func openSnajpagentColdCommandAdmission(ctx context.Context, scope SnajpagentReceiptScope,
	check func(context.Context) error, recovery SnajpagentReleasedRecoveryCheck,
) (*snajpagentColdAdmission, error) {
	return openSnajpagentRetainedFullAdmission(ctx, scope, check, nil, recovery)
}

func openSnajpagentRetainedFullAdmission(ctx context.Context, scope SnajpagentReceiptScope,
	check func(context.Context) error, admitRoom func(saved, current *teamruntime.SnajpagentIRCRoom) bool,
	recovery SnajpagentReleasedRecoveryCheck,
) (*snajpagentColdAdmission, error) {
	return openSnajpagentTransferAdmissionWithRecovery(ctx, scope, "", check, admitRoom, recovery)
}

func openSnajpagentTransferAdmission(ctx context.Context, scope SnajpagentReceiptScope, updateID string,
	check func(context.Context) error,
) (*snajpagentColdAdmission, error) {
	return openSnajpagentTransferAdmissionWithRecovery(ctx, scope, updateID, check, nil, nil)
}

func openSnajpagentTransferAdmissionWithRecovery(ctx context.Context, scope SnajpagentReceiptScope, updateID string,
	check func(context.Context) error, admitRoom func(saved, current *teamruntime.SnajpagentIRCRoom) bool,
	recovery SnajpagentReleasedRecoveryCheck,
) (*snajpagentColdAdmission, error) {
	if check == nil || check(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil || !snajpagentColdReceiptSupported(receipt) {
		return nil, sessionlaunch.ErrHeld
	}
	a := &snajpagentColdAdmission{scope: scope, receipt: receipt, recovery: recovery, controller: snajpagentContinuityController(scope),
		proof: SnajpagentReceiptAdmission{DeletionHistorySHA256: receipt.DeletionHistorySHA256,
			ExpectedReceiptID: receipt.ReceiptID, ExpectedReceiptSHA256: planDigest(string(raw))}}
	operations, err := newLifecycleOperationStore(scope.Workspace, scope.UserStateRoot)
	if err != nil {
		return nil, err
	}
	binding, err := a.controller.Bindings.LoadRetained(scope.Slug)
	if err != nil {
		return nil, err
	}
	if !matchesWholeForkBinding(receipt.Request.WholeFork, binding, true) {
		return nil, sessionlaunch.ErrHeld
	}
	a.teams, err = teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return nil, err
	}
	roster, err := a.teams.LoadSnajpagent(scope.Slug)
	if receipt.Request.Team != nil {
		if err != nil || roster.RoomIRC == nil || len(roster.Members) < 5 || len(roster.Members) > sessionlaunch.MaxRoomPeers ||
			!receipt.Snajpagent.FixedPrimarySelection || !matchesSnajpagentFullLifecycleRoster(receipt, roster) {
			return nil, sessionlaunch.ErrHeld
		}
		a.roster = &roster
		a.verifyTeam = func(ctx context.Context, original, current session.BackendBinding) error {
			if !reflect.DeepEqual(binding, current) || roster.VerifyBinding(original, current) != nil ||
				a.initialBinding.Revision != 0 && !reflect.DeepEqual(a.initialBinding, original) {
				return sessionlaunch.ErrHeld
			}
			a.initialBinding = original
			return a.check(ctx)
		}
		a.controller.ResumeTeam = &sessionlaunch.ManagedResumeTeamAdmission{Binding: a.verifyTeam}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, sessionlaunch.ErrHeld
	}
	a.check = func(ctx context.Context) error {
		if ctx.Err() != nil || check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		// Browser acceptance can reserve this session before the CLI has
		// written a lifecycle journal. Reread the durable receipt at issue.
		accepted, err := operations.loadReadOnly()
		operation := accepted[scope.Slug]
		if err != nil || operation.State != "complete" && (operation.Kind == "archive" || operation.Kind == "delete") {
			return sessionlaunch.ErrHeld
		}
		if updateID == "" {
			if err := requireNoSnajpagentUpdate(scope); err != nil {
				return err
			}
		} else if pending, _, err := readSnajpagentUpdatePending(scope); err != nil || pending != updateID {
			return sessionlaunch.ErrHeld
		}
		if progress, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug); err != nil || progress != nil {
			return sessionlaunch.ErrHeld
		}
		if err := session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot); err != nil {
			return err
		}
		retained, raw, err := readSnajpagentLifecycleReceipt(scope)
		if err != nil || retained.ReceiptID != receipt.ReceiptID || planDigest(string(raw)) != a.proof.ExpectedReceiptSHA256 {
			return sessionlaunch.ErrHeld
		}
		tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
		if err != nil || tracking.Archived || tracking.Terminal || tracking.Lifecycle != "active" ||
			!matchesSnajpagentTracking(tracking, receipt, "ready") ||
			tracking.ArchiveOperationID != "" || !matchesRetainedSnajpagentPrivacy(scope, receipt.Request.Sensitive) {
			return sessionlaunch.ErrHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil || epoch != a.proof.DeletionHistorySHA256 {
			return sessionlaunch.ErrHeld
		}
		current, err := a.controller.Bindings.LoadRetained(scope.Slug)
		if err != nil || !reflect.DeepEqual(binding, current) {
			return sessionlaunch.ErrHeld
		}
		currentRoster, err := a.teams.LoadSnajpagent(scope.Slug)
		if a.roster != nil {
			if err != nil {
				return sessionlaunch.ErrHeld
			}
			if admitRoom != nil {
				if !admitRoom(a.roster.RoomIRC, currentRoster.RoomIRC) {
					return sessionlaunch.ErrHeld
				}
				currentRoster.RoomIRC = a.roster.RoomIRC
			}
			if !reflect.DeepEqual(*a.roster, currentRoster) {
				return sessionlaunch.ErrHeld
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	bindSnajpagentReleasedRecovery(&a.controller, scope, a.proof.ExpectedReceiptSHA256, a.check, recovery)
	a.admit = func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || a.check(ctx) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return a.proof, nil
	}
	a.controller.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
		if ref != (agentbackend.SessionRef{Workspace: scope.Workspace, Slug: scope.Slug, Incarnation: receipt.Snajpagent.SessionIncarnation}) || id != receipt.ReceiptID {
			return sessionlaunch.ErrHeld
		}
		return a.check(ctx)
	}
	a.original, err = a.openLead(ctx, binding, true)
	if err != nil || !matchesSnajpagentLeadCommitment(a.original, receipt) {
		return nil, sessionlaunch.ErrHeld
	}
	return a, nil
}

func (a *snajpagentColdAdmission) openSource(ctx context.Context, link sessionlaunch.ManagedColdResumeLink) (snajpagentColdSource, sessionlaunch.LeadCustody, error) {
	var zero sessionlaunch.LeadCustody
	record, err := readSnajpagentColdSource(ctx, a.scope, link)
	if err != nil || record.ReceiptID != a.receipt.ReceiptID || record.ReceiptSHA256 != a.proof.ExpectedReceiptSHA256 ||
		record.Source.Cut.BindingSHA256 != inputdelivery.Digest(a.original.Binding) || !record.matchesRoster(a.roster) {
		return snajpagentColdSource{}, zero, sessionlaunch.ErrHeld
	}
	predecessor, err := a.controller.ColdLead(ctx, a.original, link)
	if err != nil || predecessor.Running.InvocationRef != record.Source.Host.Predecessor {
		return snajpagentColdSource{}, zero, sessionlaunch.ErrHeld
	}
	return record, predecessor, a.check(ctx)
}

// Room is the only mutable field of the frozen roster during cold re-entry.
// Successor room authority additionally compares the independently derived grant.
func (r snajpagentColdSource) matchesRoster(roster *teamruntime.SnajpagentRoster) bool {
	if roster == nil || roster.RoomIRC == nil || r.Room == nil {
		return roster == nil && r.Room == nil
	}
	previous := *roster
	previous.RoomIRC = r.Room
	return roster.Scope() == r.Session && roster.RoomIRC.Endpoint == r.Room.Endpoint &&
		inputdelivery.Digest(previous) == r.RosterSHA256
}
