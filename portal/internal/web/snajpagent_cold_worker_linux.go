//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

// admitSnajpagentColdWorker borrows the startup recovery's existing locks.
// A cold host successor alone cannot launch either the lead or a peer.
func admitSnajpagentColdWorker(ctx context.Context, config SnajpagentTeamConfig, transition *os.File,
	host supervisor.Observation, request supervisor.WorkerRequest, wire *supervisor.WorkerWireRequest,
) (proof supervisor.MemberLaunchAdmission, result error) {
	scope := config.Scope
	scope.Slug = host.Descriptor.Slug
	if !scope.valid() || transition == nil || config.Check == nil || request.ManagedResume.IsZero() ||
		request.Action != supervisor.WorkerResume || request.ManagedResume.Owner.BootID == host.BootID ||
		host.Descriptor.Workspace != scope.Workspace || host.Descriptor.AppStorePath != config.PackageRoot ||
		!request.IRCControl || host.Descriptor.ReplacesRequestID == "" {
		return proof, sessionlaunch.ErrHeld
	}
	base := filepath.Join(config.AuthorityDir, scope.Slug)
	runtime, err := os.OpenFile(base+".lock", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return proof, err
	}
	creation, err := os.OpenFile(base+".creation.lock", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		runtime.Close()
		return proof, err
	}
	release := func() { creation.Close(); runtime.Close() }
	retained := wire != nil
	defer func() {
		if result != nil || !retained {
			release()
		}
	}()
	// Inspect reconciles a previous issue and does not have authority to
	// perform it. The direct provider menu remains required for Resume.
	directEffect := request.NativeDirect && (wire == nil || wire.Operation == supervisor.WorkerWireResume)
	check := func(ctx context.Context) error {
		if ctx.Err() != nil || !sameSnajpagentHistoryLock(transition, filepath.Join(scope.UserStateRoot, "transition.lock")) ||
			!sameSnajpagentHistoryLock(runtime, base+".lock") || !sameSnajpagentHistoryLock(creation, base+".creation.lock") ||
			!errors.Is(unix.Flock(int(runtime.Fd()), unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK) ||
			!errors.Is(unix.Flock(int(creation.Fd()), unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK) ||
			config.Check(ctx, transition, true) != nil || directEffect &&
			(config.CheckDirectProviderMenu == nil || config.CheckDirectProviderMenu(ctx) != nil) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	a, err := openSnajpagentColdCommandAdmission(ctx, scope, check, config.CheckReleasedRecovery)
	if err != nil {
		return proof, err
	}
	if a.roster != nil {
		if config.Catalog == nil || !config.Catalog.FullExecutionAccess() {
			return proof, sessionlaunch.ErrHeld
		}
		unlock, err := a.teams.LockOperationShared(ctx, scope.Slug)
		if err != nil {
			return proof, err
		}
		closeLocks := release
		release = func() { unlock(); closeLocks() }
	}
	link, _, found, err := a.controller.CurrentColdLink(ctx, a.original)
	if err != nil || !found {
		return proof, sessionlaunch.ErrHeld
	}
	source, prior, err := a.openSource(ctx, link)
	if err != nil || source.Source.Host.CurrentBootID != host.BootID || a.roster != nil &&
		!reflect.DeepEqual(a.roster.RoomIRC, source.Room) ||
		(source.Released != nil) != config.ReleasedColdSupervisor {
		return proof, sessionlaunch.ErrHeld
	}
	a.boundaries = snajpagentCommandBoundaries(config.RecoveryWriterBoundaries, scope, a.proof.ExpectedReceiptSHA256, a.check)
	checkSource := func(ctx context.Context) error {
		if err := a.check(ctx); err != nil {
			return err
		}
		if source.Released == nil {
			return ctx.Err()
		}
		current, err := readSnajpagentColdSource(ctx, scope, link)
		if err != nil || !reflect.DeepEqual(current, source) || config.CheckRecoveryCommandPackage == nil ||
			config.CheckRecoveryCommandPackage(ctx, prior.Spec.Descriptor.AppStorePath) != nil {
			return sessionlaunch.ErrHeld
		}
		aware, err := a.teams.LoadSnajpagentRoomRecovery(scope.Slug)
		if err != nil || aware.RoomIRC == nil || !reflect.DeepEqual(*aware.RoomIRC, source.frozenRoom()) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	inspect := func(ctx context.Context) (sessionlaunch.ManagedResumeProgress, error) {
		current, found, err := a.controller.InspectManagedColdResume(ctx, prior, link)
		if err != nil || !found || current.Supervisor != host || current.Request.Spec.Descriptor != host.Descriptor ||
			current.Request.Cohort != nil && current.Request.Cohort.RosterSHA256 != source.RosterSHA256 {
			return sessionlaunch.ManagedResumeProgress{}, sessionlaunch.ErrHeld
		}
		return current, checkSource(ctx)
	}
	current, err := inspect(ctx)
	if err != nil {
		return proof, err
	}
	authorize := func(ctx context.Context, seal sessionlaunch.SealedResumeWriter) (string, error) {
		selected, err := releasedColdSeat(ctx, a, source, prior, request.Member, checkSource)
		if err != nil {
			return "", err
		}
		return snajpagentReleasedResumePredecessor(ctx, selected, current, host, request, seal,
			releasedColdAuthRevision(request.ManagedResume.Cut), checkSource)
	}
	sameIssue := func(ctx context.Context) error {
		again, err := inspect(ctx)
		if err != nil || !reflect.DeepEqual(again, current) {
			return sessionlaunch.ErrHeld
		}
		return checkSource(ctx)
	}
	if request.Member == "lead" {
		ref, err := supervisor.LeadStageRef(host, request)
		if err != nil || wire != nil || current.Phase != sessionlaunch.WorkerIssued || current.Worker != ref ||
			current.Request.Spec.Worker != request || request.ManagedResume.Owner != source.Source.Cut.Lead.Journal.Owner ||
			request.ManagedResume.Predecessor != source.Source.Cut.Lead.Worker {
			return proof, sessionlaunch.ErrHeld
		}
		if source.Released == nil {
			return proof, a.check(ctx)
		}
		predecessor, err := authorize(ctx, source.Source.Cut.Lead)
		if err != nil {
			return proof, err
		}
		retained = true
		return supervisor.MemberLaunchAdmission{ReleasedRecoveryPredecessor: predecessor, Check: sameIssue, Release: release}, sameIssue(ctx)
	}
	if wire == nil || a.roster == nil || current.Request.Cohort == nil ||
		wire.Host != host.WorkerHost() || wire.Operation != supervisor.WorkerWireResume && wire.Operation != supervisor.WorkerWireInspect ||
		current.Phase != sessionlaunch.LeadProved && (wire.Operation != supervisor.WorkerWireInspect || current.Phase != sessionlaunch.Ready) ||
		len(current.Members) > len(a.roster.Members) || len(source.Source.Cut.Members) != len(a.roster.Members) {
		return proof, sessionlaunch.ErrHeld
	}
	for i, m := range a.roster.Members[:len(current.Members)] {
		if m.Selection.Address != request.Member {
			continue
		}
		seal, staged := source.Source.Cut.Members[i], current.Request.Cohort.Members[i]
		ref, err := supervisor.MemberStageRef(host, request)
		if err != nil || ref != current.Members[i] || ref != wire.Worker || request != staged.Request ||
			request.ManagedResume.Owner != seal.Journal.Owner || request.ManagedResume.Predecessor != seal.Worker ||
			request.ManagedResume.ReadySHA256 != seal.ReadySHA256 || !archivePeerLaunchMatches(m, request) ||
			m.CatalogDigest != config.Catalog.CatalogDigest || m.ExecutionAccess != "full_access" {
			return proof, sessionlaunch.ErrHeld
		}
		store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, a.check)
		if err != nil {
			return proof, err
		}
		var ready teamruntime.SnajpagentReadyMember
		if source.Released != nil {
			archive := sessionlaunch.ManagedResumeArchive(source.Source.Cut)
			_, ready, _, err = readSnajpagentCommandMember(ctx, &a.controller, store, *a.roster, prior,
				m, &archive, a.receipt.Request.WholeFork, a.boundaries)
		} else {
			ready, err = teamruntime.CurrentSnajpagentReadyMember(ctx, store, a.roster.Scope(), m, prior)
		}
		closeErr := store.Close(context.WithoutCancel(ctx))
		if err != nil || closeErr != nil || seal.ReadySHA256 != inputdelivery.Digest(ready) ||
			ready.WorkerRef != seal.Worker.Worker || ready.Worker.Owner != seal.Journal.Owner ||
			ready.FirstInput != staged.FirstInput || !reflect.DeepEqual(ready.Startup, staged.Startup) || current.Owner.BootID != host.BootID {
			return proof, sessionlaunch.ErrHeld
		}
		var predecessor string
		if source.Released != nil && wire.Operation == supervisor.WorkerWireResume {
			predecessor, err = authorize(ctx, seal)
			if err != nil {
				return proof, err
			}
		}
		proof = supervisor.MemberLaunchAdmission{LeadRef: current.Worker, Lead: supervisor.WorkerReceipt{RequestID: current.Worker.RequestID,
			State: supervisor.WorkerReady, Owner: current.Owner, PreviousOwner: prior.Owner}, Instructions: m.Selection.Instructions,
			ContextSHA256: m.HostContextSHA256, ReleasedRecoveryPredecessor: predecessor, Release: release, Check: sameIssue}
		return proof, proof.Check(ctx)
	}
	return proof, sessionlaunch.ErrHeld
}
