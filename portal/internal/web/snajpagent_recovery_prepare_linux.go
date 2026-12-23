package web

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/recoveryfinish"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type snajpagentOriginalRecoverySeat struct {
	launch       supervisor.WorkerLaunchProjection
	ready        supervisor.WorkerReceipt
	readySHA256  string
	initial      sessionview.Receipt
	startup      *sessionview.StartupAnchor
	cut          sessionlaunch.SealedResumeWriter
	pin          *ownerlaunch.StoppedJournalPin
	authRevision string
}

// readSnajpagentOriginalRecoveryCohort takes the order from the admitted
// original Full receipt and roster, independently of the stopped capsule.
func readSnajpagentOriginalRecoveryCohort(ctx context.Context, a *snajpagentColdAdmission, auth string,
	readRetained func(string, int64) ([]byte, error),
) (_ []snajpagentOriginalRecoverySeat, _ teamruntime.SnajpagentIRCRoom, result error) {
	var zero teamruntime.SnajpagentIRCRoom
	prior, roster := a.original, a.roster
	if roster == nil || roster.RoomIRC == nil || a.receipt.Request.WholeFork != nil ||
		!sessionlaunch.ValidRecoveryMemberCount(len(roster.Members)) ||
		prior.Spec.Worker.Action != supervisor.WorkerStart || !snajpagentFixedIRCWorker(prior.Spec.Worker) || auth == "" ||
		!matchesSnajpagentFullLifecycleRoster(a.receipt, *roster) || a.check(ctx) != nil {
		return nil, zero, sessionlaunch.ErrHeld
	}
	executable := filepath.Join(prior.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	readLaunch := supervisor.ReadWorkerLaunch
	if readRetained != nil {
		readLaunch = func(instance string, host supervisor.Observation, ref supervisor.WorkerRequestRef,
			owner ownerlaunch.Owner, exe, auth string,
		) (supervisor.WorkerLaunchProjection, error) {
			return supervisor.ReadRetainedWorkerLaunch(instance, host, ref, owner, exe, auth, readRetained)
		}
	}
	lead, err := readLaunch(prior.Spec.InstanceDirectory, prior.Supervisor, prior.Worker, prior.Owner, executable, auth)
	if err != nil || lead.Request != prior.Spec.Worker {
		return nil, zero, sessionlaunch.ErrHeld
	}
	seats := []snajpagentOriginalRecoverySeat{{
		launch: lead, ready: supervisor.WorkerReceipt{RequestID: prior.Worker.RequestID, State: supervisor.WorkerReady, Owner: prior.Owner},
		readySHA256: inputdelivery.Digest(prior), initial: prior.Input,
	}}
	grant := supervisor.IRCRoomGrant{Endpoint: snajpagentTeamIRCEndpoint(*roster),
		Owners: []supervisor.IRCRoomOwner{{Ref: prior.Worker, Owner: prior.Owner}}}
	store, err := openSnajpagentArchiveDelivery(ctx, a.scope, 2, a.check)
	if err != nil {
		return nil, zero, err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	for _, member := range roster.Members {
		ready, err := teamruntime.ReadSnajpagentReadyMember(ctx, store, roster.Scope(), member)
		if err != nil || ready.Startup == nil || !ready.Startup.Valid() ||
			member.PackageRoot != prior.Spec.Descriptor.AppStorePath || ready.WorkerRef.Member != member.Selection.Address ||
			ready.Worker.PreviousOwner != (ownerlaunch.Owner{}) || ready.Worker.State != supervisor.WorkerReady {
			return nil, zero, sessionlaunch.ErrHeld
		}
		launch, err := readLaunch(prior.Spec.InstanceDirectory, prior.Supervisor, ready.WorkerRef, ready.Worker.Owner, executable, auth)
		if err != nil || launch.Request.Action != supervisor.WorkerStart || !launch.Request.IRCStartupPeer ||
			launch.Request.ConfigDigest != member.ConfigDigest || launch.Request.MemberIncarnation != member.Incarnation ||
			launch.Request.AddID != member.AddID || launch.Request.HostContextSHA256 != ready.Startup.ContextSHA256 {
			return nil, zero, sessionlaunch.ErrHeld
		}
		seats = append(seats, snajpagentOriginalRecoverySeat{
			launch: launch, ready: ready.Worker, readySHA256: inputdelivery.Digest(ready), startup: ready.Startup, initial: ready.FirstInput,
		})
		grant.Owners = append(grant.Owners, supervisor.IRCRoomOwner{Ref: ready.WorkerRef, Owner: ready.Worker.Owner})
	}
	room, err := newSnajpagentIRCRoom(*roster, prior.Supervisor, grant)
	room.State = "closing"
	if err != nil {
		return nil, zero, err
	}
	return seats, room, a.check(ctx)
}

func (seat *snajpagentOriginalRecoverySeat) close() {
	if seat.pin != nil {
		seat.pin.Close()
		seat.pin = nil
	}
}

func (seat *snajpagentOriginalRecoverySeat) release(ctx context.Context, check func(context.Context) error) error {
	if seat.pin == nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if err := seat.pin.FenceLegacyWriters(ctx); err != nil {
		return err
	}
	seat.close()
	return check(ctx)
}

func (seat *snajpagentOriginalRecoverySeat) openStopped(ctx context.Context, stopped snajpagentRecoverySeat,
	check func(context.Context) error,
) error {
	launch := seat.launch
	pin, journal, err := ownerlaunch.DiscoverStoppedJournal(ctx, launch.Owner, launch.Native.Dotdir, launch.Native.Executable, check,
		func(ctx context.Context, journal ownerlaunch.StoppedJournalSnapshot) (sessionview.DirectWatermark, error) {
			bound, auth, err := stop.ReadSettledEOF(ctx, journal)
			seat.authRevision = auth
			return bound, err
		})
	if err != nil {
		return err
	}
	seat.pin = pin
	worker := launch.Request
	if stopped.Cut != (sessionview.DirectWatermark{Sequence: journal.Sequence, End: journal.End, SHA256: journal.SHA256}) ||
		(worker.NativeDirect || worker.NativeTeamFallback || worker.AllowPrimarySelection) != (seat.authRevision != "") ||
		seat.startup != nil && !seat.startup.Matches(stopped.Cut) {
		seat.close()
		return sessionlaunch.ErrHeld
	}
	seat.cut = sessionlaunch.SealedResumeWriter{Worker: launch.Predecessor, Journal: journal, ReadySHA256: seat.readySHA256}
	return check(ctx)
}

func snajpagentRecoveryRequest(prior sessionlaunch.LeadCustody, source snajpagentRecoverySource,
	link sessionlaunch.ManagedRecoveryResumeLink, seats []snajpagentOriginalRecoverySeat,
) (sessionlaunch.ManagedResumeSpec, error) {
	var zero sessionlaunch.ManagedResumeSpec
	cut := source.Source.Cut
	cohort := &sessionlaunch.ManagedResumeCohort{BindingSHA256: cut.BindingSHA256, RosterSHA256: source.RosterSHA256}
	next := prior.Spec
	next.Descriptor.AppStorePath = source.Source.TargetApp
	next.Descriptor.RequestID = coldRequestID(link.OperationID, "host")
	next.Descriptor.ReplacesRequestID = prior.Spec.Descriptor.RequestID
	next.PackageRoot = filepath.Join(next.InstanceDirectory, "requests", next.Descriptor.RequestID, "package-root")
	for i, seat := range seats {
		address := seat.launch.Request.Member
		sequence, initial, startup := cut.OriginSequence, cut.OriginOperation, sessionview.StartupAnchor{}
		if i > 0 {
			if seat.startup == nil || !seat.startup.Valid() {
				return zero, sessionlaunch.ErrHeld
			}
			sequence, initial, startup = 0, "", *seat.startup
		}
		wireCut, err := encodeSnajpagentResumeCut(seat.cut.Journal, sequence, initial, startup, seat.authRevision)
		if err != nil {
			return zero, err
		}
		worker := coldWorkerRequest(seat.launch.Request, snajpagentColdWriter{seal: seat.cut, cut: wireCut}, coldRequestID(link.OperationID, address))
		worker.ManagedResume.RecoveryOperation = source.Source.Operation
		if i == 0 {
			next.Worker = worker
			continue
		}
		cohort.Members = append(cohort.Members, sessionlaunch.ManagedResumeMemberSpec{Request: worker, FirstInput: seat.initial, Startup: seat.startup})
	}
	return sessionlaunch.ManagedResumeSpec{OperationID: link.OperationID, Spec: next, Recovery: &link, Cohort: cohort}, nil
}

func bindSnajpagentRecoveryTeam(driverCtx context.Context, run *SnajpagentRecoveryContinueRun, a *snajpagentColdAdmission, source snajpagentRecoverySource,
	seats []snajpagentOriginalRecoverySeat,
) {
	var host supervisor.Observation
	bind := run.BindObservation
	run.BindObservation = func(ctx context.Context, observed supervisor.Observation) error {
		if err := bind(ctx, observed); err != nil {
			return err
		}
		host = observed
		return nil
	}
	run.ReleaseStopped = func() error { return seats[0].release(driverCtx, run.Check) }
	verifyMember := func(ctx context.Context, member sessionlaunch.ManagedResumeMemberCustody, seat snajpagentOriginalRecoverySeat) error {
		prior := seat.cut.Journal
		exe := filepath.Join(source.Source.TargetApp, "bin", "snajpagent")
		pin, err := ownerlaunch.PinJournal(ctx, prior.Dotdir, exe, member.Ready.Owner, host.ControlGroup)
		if err != nil {
			return err
		}
		defer pin.Close()
		state, err := pin.RecheckRecoveryState(ctx, prior)
		recovery := state.ContextRecovery
		if err != nil || state.Active || recovery.Operation != source.Source.Operation ||
			recovery.Predecessor != prior.Owner.InstanceID || recovery.Role != "startup" ||
			recovery.ConfigSHA256 != member.Spec.Request.ConfigDigest ||
			recovery.Cut != (sessionview.DirectWatermark{Sequence: prior.Sequence, End: prior.End, SHA256: prior.SHA256}) {
			return sessionlaunch.ErrHeld
		}
		return run.Check(ctx)
	}
	run.Controller.ResumeTeam = &sessionlaunch.ManagedResumeTeamAdmission{
		Binding: a.verifyTeam,
		Check: func(ctx context.Context, request sessionlaunch.ManagedResumeSpec) error {
			if !reflect.DeepEqual(request, run.Request) {
				return sessionlaunch.ErrHeld
			}
			return run.Check(ctx)
		},
		ReleaseStopped: func(ctx context.Context, member sessionlaunch.ManagedResumeMemberSpec) error {
			for i, wanted := range run.Request.Cohort.Members {
				if reflect.DeepEqual(wanted, member) {
					return seats[i+1].release(ctx, run.Check)
				}
			}
			return sessionlaunch.ErrHeld
		},
		VerifyReady: func(ctx context.Context, member sessionlaunch.ManagedResumeMemberCustody) error {
			for i, wanted := range run.Request.Cohort.Members {
				if reflect.DeepEqual(wanted, member.Spec) {
					return verifyMember(ctx, member, seats[i+1])
				}
			}
			return sessionlaunch.ErrHeld
		},
	}
}

func recoveryOriginalSeats(seats []snajpagentOriginalRecoverySeat) []recoveryfinish.OriginalSeat {
	frozen := make([]recoveryfinish.OriginalSeat, 0, len(seats))
	for _, seat := range seats {
		frozen = append(frozen, recoveryfinish.OriginalSeat{Address: seat.launch.Request.Member, Owner: seat.ready.Owner})
	}
	return frozen
}

func recoveryRecordSelection(stopped hostcontroller.InvocationRef, operation, target, sourceApp, targetApp string,
	seats []snajpagentOriginalRecoverySeat,
) snajpagentRecoverySelection {
	want := snajpagentRecoverySelection{Operation: operation, TargetSHA256: target, Boot: stopped.BootID,
		Source: sourceApp, Target: targetApp, Predecessor: stopped}
	for _, seat := range seats {
		want.Seats = append(want.Seats, snajpagentRecoverySeatID{Address: seat.launch.Request.Member,
			Session: seat.ready.Owner.SessionID, Predecessor: seat.ready.Owner.InstanceID})
	}
	return want
}
