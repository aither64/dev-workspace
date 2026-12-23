package web

import (
	"context"
	"errors"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// SnajpagentRecoverySupervisorProof comes from the independently held
// continuing operation. Check reopens the original holder, stopped
// authority, selected pair and current continuation under the Team guard.
// The provider retains the four original flocks while callbacks run.
type SnajpagentRecoverySupervisorProof struct {
	Link     sessionlaunch.ManagedRecoveryResumeLink
	Source   sessionlaunch.ManagedRecoveryResumeSource
	Progress sessionlaunch.ManagedResumeProgress
	Roster   teamruntime.SnajpagentRoster
	Grant    *supervisor.IRCRoomGrant
	Borrower SnajpagentRecoveryBorrower
	Check    func(context.Context) error
	Close    func()
}

func openSnajpagentRecoverySupervisor(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	required bool,
) (SnajpagentRecoverySupervisorProof, bool, error) {
	var zero SnajpagentRecoverySupervisorProof
	if config.OpenRecovery == nil {
		if required {
			return zero, true, sessionlaunch.ErrHeld
		}
		return zero, false, nil
	}
	proof, found, err := config.OpenRecovery(ctx, host)
	if !found || err != nil {
		if proof.Close != nil {
			proof.Close()
		}
		if required || err != nil {
			return zero, true, errors.Join(err, sessionlaunch.ErrHeld)
		}
		return zero, false, nil
	}
	close := proof.Close
	ok := false
	defer func() {
		if !ok && close != nil {
			close()
		}
	}()
	s, r, link := proof.Source, proof.Progress, proof.Link
	request := r.Request
	members := len(s.Cut.Members)
	if close == nil || proof.Check == nil || proof.Borrower.StoppedSHA256 != link.StoppedSHA256 ||
		request.Recovery == nil || *request.Recovery != link || !link.Valid() ||
		request.Archive != nil || request.Cold != nil || request.OperationID != link.OperationID ||
		link.OperationID != sessionlaunch.RecoveryOperationID(s.Operation, s.TargetSHA256) || s.StoppedSHA256 != link.StoppedSHA256 ||
		r.Supervisor != host || request.Spec.Descriptor != host.Descriptor || s.TargetApp != host.Descriptor.AppStorePath ||
		s.SourceApp == s.TargetApp || host.BootID != s.Predecessor.BootID ||
		host.InvocationID == s.Predecessor.InvocationID || s.Predecessor.InstanceID != host.Descriptor.InstanceID ||
		s.Predecessor.RequestID != host.Descriptor.ReplacesRequestID ||
		config.Scope.Workspace != host.Descriptor.Workspace || config.PackageRoot != s.TargetApp ||
		proof.Roster.Scope().Workspace != host.Descriptor.Workspace || proof.Roster.Scope().Slug != host.Descriptor.Slug ||
		proof.Roster.Scope().Incarnation != host.Descriptor.Incarnation || request.Cohort == nil ||
		!sessionlaunch.ValidRecoveryMemberCount(members) || len(request.Cohort.Members) != members || len(proof.Roster.Members) != members ||
		r.Worker.Member != "lead" || r.Owner.SessionID != s.Cut.Lead.Journal.Owner.SessionID ||
		r.Owner.InstanceID == s.Cut.Lead.Journal.Owner.InstanceID || r.Owner.BootID != host.BootID ||
		(r.Phase != sessionlaunch.LeadProved && r.Phase != sessionlaunch.Ready) {
		return zero, true, sessionlaunch.ErrHeld
	}
	for i, old := range s.Cut.Members {
		member := request.Cohort.Members[i].Request
		if member.Member != old.Worker.Worker.Member || member.Member != proof.Roster.Members[i].Selection.Address ||
			member.ManagedResume.Predecessor != old.Worker || member.ManagedResume.Owner != old.Journal.Owner {
			return zero, true, sessionlaunch.ErrHeld
		}
	}
	conflict, err := session.PendingLifecycleProgress(config.Scope.Workspace, host.Descriptor.Slug)
	if err != nil || conflict != nil {
		return zero, true, sessionlaunch.ErrHeld
	}
	teams, err := teamruntime.NewStore(config.Scope.UserStateRoot, config.Scope.Workspace)
	if err != nil {
		return zero, true, err
	}
	unlock, err := teams.LockOperationShared(ctx, host.Descriptor.Slug)
	if err != nil {
		return zero, true, err
	}
	closeAdmission := close
	proof.Close = func() { unlock(); closeAdmission() }
	close = proof.Close
	authoritative := proof.Check
	proof.Check = func(ctx context.Context) error {
		current, err := teams.LoadSnajpagent(host.Descriptor.Slug)
		if err != nil || !reflect.DeepEqual(current, proof.Roster) {
			return sessionlaunch.ErrHeld
		}
		if err := authoritative(ctx); err != nil {
			return err
		}
		return proof.Borrower.verify(ctx, host, s)
	}
	if err := proof.Check(ctx); err != nil {
		return zero, true, err
	}
	ok = true
	return proof, true, nil
}

func admitSnajpagentRecoveryWorker(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	wire supervisor.WorkerWireRequest, stage supervisor.WorkerRequest,
) (supervisor.MemberLaunchAdmission, error) {
	var zero supervisor.MemberLaunchAdmission
	proof, _, err := openSnajpagentRecoverySupervisor(ctx, config, host, true)
	if err != nil {
		return zero, err
	}
	progress := proof.Progress
	for i, member := range progress.Request.Cohort.Members {
		if member.Request.Member != stage.Member {
			continue
		}
		expected, err := supervisor.MemberStageRef(host, member.Request)
		if err == nil && i < len(progress.Members) && wire.Worker == expected && progress.Members[i] == expected &&
			wire.Host == host.WorkerHost() && (wire.Operation == supervisor.WorkerWireInspect ||
			wire.Operation == supervisor.WorkerWireResume && progress.Phase == sessionlaunch.LeadProved &&
				i+1 == len(progress.Members) && i == len(progress.MemberReady)) &&
			stage == member.Request && stage.ManagedResume.RecoveryOperation == proof.Source.Operation &&
			stage.ManagedResume.Owner == proof.Source.Cut.Members[i].Journal.Owner && member.Startup != nil &&
			member.Startup.ContextSHA256 == stage.HostContextSHA256 {
			return supervisor.MemberLaunchAdmission{LeadRef: progress.Worker,
				Lead: supervisor.WorkerReceipt{RequestID: progress.Worker.RequestID, State: supervisor.WorkerReady,
					Owner: progress.Owner, PreviousOwner: proof.Source.Cut.Lead.Journal.Owner},
				ContextSHA256: stage.HostContextSHA256, Check: proof.Check, Release: proof.Close}, nil
		}
		break
	}
	proof.Close()
	return zero, sessionlaunch.ErrHeld
}

func trySnajpagentRecoveryRoom(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	wire supervisor.IRCWireRequest, issue func(supervisor.IRCRoomGrant) error,
) (bool, error) {
	return admitSnajpagentRecoveryRoom(ctx, config, host, wire, nil, issue)
}

type snajpagentHeldRoomBorrower struct {
	link     sessionlaunch.ManagedRecoveryResumeLink
	borrower SnajpagentRecoveryBorrower
	driver   supervisor.RecoveryDriver
}

func admitSnajpagentRecoveryRoom(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	wire supervisor.IRCWireRequest, initial *snajpagentHeldRoomBorrower, issue func(supervisor.IRCRoomGrant) error,
) (bool, error) {
	proof, found, err := openSnajpagentRecoverySupervisor(ctx, config, host, initial != nil)
	if err != nil || !found {
		return found, err
	}
	defer proof.Close()
	if wire.Version != 2 || wire.Operation != supervisor.IRCRoomAttach && wire.Operation != supervisor.IRCRoomRun &&
		wire.Operation != supervisor.IRCRoomStatus {
		return true, sessionlaunch.ErrHeld
	}
	if initial != nil {
		driver, err := supervisor.RecoveryRequestDriver(ctx)
		if err != nil || *initial != (snajpagentHeldRoomBorrower{proof.Link, proof.Borrower, driver}) ||
			wire.Operation != supervisor.IRCRoomAttach || config.CheckRoomRecoveryPackage == nil {
			return true, sessionlaunch.ErrHeld
		}
		if selected, err := config.CheckRoomRecoveryPackage(ctx, config.PackageRoot); err != nil || !selected {
			return true, errors.Join(err, sessionlaunch.ErrHeld)
		}
	}
	members := len(proof.Source.Cut.Members)
	if proof.Grant == nil || proof.Progress.Phase != sessionlaunch.Ready || wire.Host != host.WorkerHost() ||
		issue == nil || proof.Roster.RoomIRC == nil || len(proof.Grant.Owners) != members+1 ||
		len(proof.Progress.Members) != members || len(proof.Progress.MemberReady) != members {
		return true, sessionlaunch.ErrHeld
	}
	for i, owner := range proof.Grant.Owners {
		prior := proof.Source.Cut.Lead.Journal.Owner
		expected := proof.Progress.Worker
		if i > 0 {
			prior = proof.Source.Cut.Members[i-1].Journal.Owner
			expected = proof.Progress.Members[i-1]
			ready := proof.Progress.MemberReady[i-1]
			if ready.Owner != owner.Owner || ready.PreviousOwner != prior || ready.State != supervisor.WorkerReady ||
				ready.RequestID != expected.RequestID {
				return true, sessionlaunch.ErrHeld
			}
		} else if owner.Owner != proof.Progress.Owner {
			return true, sessionlaunch.ErrHeld
		}
		if owner.Ref != expected || owner.Owner.SessionID != prior.SessionID ||
			owner.Owner.InstanceID == prior.InstanceID || owner.Owner.BootID != host.BootID {
			return true, sessionlaunch.ErrHeld
		}
	}
	store, err := teamruntime.NewStore(config.Scope.UserStateRoot, config.Scope.Workspace)
	if err != nil {
		return true, err
	}
	grant := *proof.Grant
	aware, err := store.LoadSnajpagentRoomRecovery(proof.Roster.Slug)
	if err != nil || aware.RoomIRC == nil || aware.RoomIRC.Recovery == nil ||
		!matchesSnajpagentColdRoomWire(*aware.RoomIRC, wire) || !bindSnajpagentRoomEpoch(aware, host, &grant) {
		return true, sessionlaunch.ErrHeld
	}
	if initial != nil && grant.RecoveryEpoch != 1 {
		return true, sessionlaunch.ErrHeld
	}
	// Epoch-one Attach issues the native RUNs and releases the latch. Apply
	// the RUN policy to each effect of that request under the fresh guard.
	if (wire.Operation == supervisor.IRCRoomRun || initial != nil) && proof.Progress.Request.Spec.Worker.NativeDirect &&
		(config.CheckDirectProviderMenu == nil || config.CheckDirectProviderMenu(ctx) != nil) {
		return true, sessionlaunch.ErrHeld
	}
	if wire.Operation == supervisor.IRCRoomAttach || wire.Operation == supervisor.IRCRoomRun {
		if err := checkSnajpagentRecoveryGoalBeforeRoom(ctx, config, proof); err != nil {
			return true, err
		}
	}
	if err := proof.Check(ctx); err != nil {
		return true, err
	}
	if initial == nil && wire.Operation == supervisor.IRCRoomAttach && grant.RecoveryEpoch == 1 {
		driver, err := supervisor.RecoveryRequestDriver(ctx)
		if err != nil {
			return true, err
		}
		bound := snajpagentHeldRoomBorrower{proof.Link, proof.Borrower, driver}
		grant.HeldInitialAdmit = func(ctx context.Context, issue func(supervisor.IRCRoomGrant) error) error {
			// The outer Team guard has closed. Keep only the original
			// identity and require a new checked guard through this issue.
			_, err := admitSnajpagentRecoveryRoom(ctx, config, host, wire, &bound, issue)
			return err
		}
	}
	return true, issue(grant)
}
