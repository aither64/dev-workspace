package web

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/recoveryfinish"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// SnajpagentRecoveryContinueInputs carries installed facts from the same
// synchronous command that owns the four borrowed descriptions.
type SnajpagentRecoveryContinueInputs struct {
	Config                                         SnajpagentTeamConfig
	Attempt                                        *os.File
	Borrowed                                       [4]*os.File
	Host                                           *hostcontroller.Controller
	Operation, OperationID, TargetSHA256           string
	StoppedSHA256, ReservationSHA256, HolderSHA256 string
	BorrowGeneration                               uint64
	SourceApp, TargetApp                           string
	HeldIntervalReader                             string
	InspectIssued                                  bool
	Predecessor                                    hostcontroller.InvocationRef
	Check                                          func(context.Context) error
	BindObservation                                func(context.Context, supervisor.Observation) error
}

// OpenSnajpagentRecoveryContinue confirms the managed receipt, original
// roster, stopped invocation and each ordered writer before linking a cut.
func OpenSnajpagentRecoveryContinue(ctx context.Context, inputs SnajpagentRecoveryContinueInputs) (_ SnajpagentRecoveryContinueRun, result error) {
	var zero SnajpagentRecoveryContinueRun
	scope := inputs.Config.Scope
	if !scope.valid() || inputs.Host == nil || inputs.Attempt == nil || inputs.Check == nil ||
		inputs.BindObservation == nil || !messageDigestPattern.MatchString(inputs.StoppedSHA256) ||
		!filepath.IsAbs(inputs.HeldIntervalReader) || filepath.Clean(inputs.HeldIntervalReader) != inputs.HeldIntervalReader ||
		inputs.SourceApp == inputs.TargetApp || inputs.TargetApp != inputs.Config.PackageRoot ||
		sessionlaunch.RecoveryOperationID(inputs.Operation, inputs.TargetSHA256) != inputs.OperationID ||
		inputs.Check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	var roomAdmission snajpagentRecoveryRoomAdmission
	a, err := openSnajpagentRetainedFullAdmission(ctx, scope, inputs.Check, roomAdmission.admits, nil)
	if err != nil {
		return zero, err
	}
	prior := a.original
	if prior.Running.InvocationRef != inputs.Predecessor || prior.Spec.Descriptor.AppStorePath != inputs.SourceApp {
		return zero, sessionlaunch.ErrHeld
	}
	stopped := func(ctx context.Context) error {
		if err := a.check(ctx); err != nil {
			return err
		}
		state, err := inputs.Host.InspectCurrent(ctx, inputs.Predecessor)
		if err != nil || state.Outcome != hostcontroller.Stopped || state.InvocationRef != inputs.Predecessor {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	link, phase, saved, err := a.controller.CurrentRecoveryLink(ctx, prior)
	if err != nil {
		return zero, err
	}
	if inputs.InspectIssued && (!saved || phase != sessionlaunch.HostIssued) {
		return zero, sessionlaunch.ErrHeld
	}
	plan, err := ReadSnajpagentRecoveryInstalledPlan(inputs.Attempt, scope, inputs.StoppedSHA256)
	if err != nil {
		return zero, err
	}
	raw, err := readRecoveryProof(inputs.Attempt, "stopped.json", inputs.StoppedSHA256)
	var capsule snajpagentStoppedRecovery
	if err != nil || decodeCreationJSON(raw, &capsule) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	var (
		source       snajpagentRecoverySource
		progress     sessionlaunch.ManagedResumeProgress
		readRetained func(string, int64) ([]byte, error)
	)
	if saved {
		if link.OperationID != inputs.OperationID || link.StoppedSHA256 != inputs.StoppedSHA256 {
			return zero, sessionlaunch.ErrHeld
		}
		source, err = readSnajpagentLinkedRecoverySource(ctx, scope, link)
		if err != nil || !source.matchesStopped(capsule) || source.Source.Predecessor != inputs.Predecessor || source.Source.SourceApp != inputs.SourceApp ||
			source.Source.TargetApp != inputs.TargetApp || source.ReceiptSHA256 != a.proof.ExpectedReceiptSHA256 {
			return zero, sessionlaunch.ErrHeld
		}
		a.controller.ResumeRecovery = func(ctx context.Context, selected sessionlaunch.ManagedRecoveryResumeLink) (sessionlaunch.ManagedRecoveryResumeSource, error) {
			if selected != link {
				return sessionlaunch.ManagedRecoveryResumeSource{}, sessionlaunch.ErrHeld
			}
			return source.Source, a.check(ctx)
		}
		var found bool
		progress, found, err = a.controller.InspectManagedRecoveryResume(ctx, prior, link)
		if err != nil || !found {
			return zero, sessionlaunch.ErrHeld
		}
	} else if err := stopped(ctx); err != nil {
		return zero, err
	}
	if inputs.InspectIssued && (progress.Phase != sessionlaunch.HostIssued || progress.Host == (hostcontroller.RequestRef{})) {
		return zero, sessionlaunch.ErrHeld
	}
	if plan.NewAuthoritySHA256 != "" {
		readRetained, err = readSnajpagentOriginalRecoveryLaunches(ctx, inputs.Attempt, capsule, plan.BackupParts, prior.Spec.InstanceDirectory, a.check)
	} else if saved {
		readRetained, err = readSnajpagentRetainedRecoveryLaunches(ctx, inputs.Attempt, capsule, plan.BackupParts, prior, source.Source.Cut, a.check)
	}
	if err != nil {
		return zero, err
	}
	seats, closing, err := readSnajpagentOriginalRecoveryCohort(ctx, a, inputs.Config.RoomRecoveryAuthDirectory, readRetained)
	if err != nil {
		return zero, err
	}
	revoked := closing
	revoked.State = "revoked"
	if !reflect.DeepEqual(a.roster.RoomIRC, &closing) && !reflect.DeepEqual(a.roster.RoomIRC, &revoked) &&
		(!saved || progress.Phase != sessionlaunch.Ready || a.roster.RoomIRC.State != "enabled") {
		return zero, sessionlaunch.ErrHeld
	}
	defer func() {
		if result != nil {
			for i := range seats {
				seats[i].close()
			}
		}
	}()
	want := recoveryRecordSelection(inputs.Predecessor, inputs.Operation, inputs.TargetSHA256, inputs.SourceApp, inputs.TargetApp, seats)
	record, proofs, err := readSnajpagentStoppedRecovery(ctx, inputs.Attempt, inputs.StoppedSHA256, want)
	if err != nil {
		return zero, err
	}
	sequence, origin, err := prior.Origin()
	if err != nil {
		return zero, err
	}
	cut := sessionlaunch.ManagedResumeCutProof{BindingRevision: prior.Binding.Revision,
		BindingSHA256: inputdelivery.Digest(prior.Binding), OriginSequence: sequence, OriginOperation: origin}
	frozenRoster := *a.roster
	frozenRoster.RoomIRC = &closing
	if saved {
		if source.RosterSHA256 != inputdelivery.Digest(frozenRoster) || !source.matchesStopped(record) ||
			progress.Request.Cohort == nil || len(progress.Request.Cohort.Members) != len(seats)-1 {
			return zero, sessionlaunch.ErrHeld
		}
		cut = source.Source.Cut
		for i := range seats {
			writer, staged := cut.Lead, progress.Request.Spec.Worker
			issued := progress.Worker.RequestID != ""
			if i > 0 {
				writer, staged = cut.Members[i-1], progress.Request.Cohort.Members[i-1].Request
				issued = i <= len(progress.Members)
			}
			if err := seats[i].reopen(ctx, writer, staged, issued, a.check); err != nil {
				return zero, err
			}
		}
		if _, err := proveSnajpagentRecoveryOutgoing(ctx, inputs, record, proofs, a, cut, seats, a.check, false); err != nil {
			return zero, err
		}
	} else {
		for i := range seats {
			if err := seats[i].openStopped(ctx, record.Seats[i], a.check); err != nil {
				return zero, err
			}
			if i == 0 {
				cut.Lead = seats[i].cut
			} else {
				cut.Members = append(cut.Members, seats[i].cut)
			}
		}
		source = snajpagentRecoverySource{Schema: 1, Session: frozenRoster.Scope(), ReceiptSHA256: a.proof.ExpectedReceiptSHA256,
			RosterSHA256: inputdelivery.Digest(frozenRoster), Source: sessionlaunch.ManagedRecoveryResumeSource{
				Operation: inputs.Operation, TargetSHA256: inputs.TargetSHA256, StoppedSHA256: inputs.StoppedSHA256,
				Predecessor: inputs.Predecessor, Cut: cut, SourceApp: inputs.SourceApp, TargetApp: inputs.TargetApp,
			}}
		prove := func(ctx context.Context, record snajpagentStoppedRecovery, proofs snajpagentRecoveryProofs) (sessionlaunch.ManagedResumeCutProof, error) {
			if err := stopped(ctx); err != nil {
				return sessionlaunch.ManagedResumeCutProof{}, err
			}
			for i := range seats {
				if err := seats[i].pin.Recheck(ctx); err != nil {
					return sessionlaunch.ManagedResumeCutProof{}, err
				}
			}
			return proveSnajpagentRecoveryOutgoing(ctx, inputs, record, proofs, a, cut, seats, stopped, true)
		}
		link, err = publishSnajpagentRecoverySource(ctx, scope, inputs.Attempt, want, source, prove)
		if err != nil {
			return zero, err
		}
	}

	request, err := snajpagentRecoveryRequest(prior, source, link, seats)
	if err != nil {
		return zero, err
	}
	if saved && !reflect.DeepEqual(request, progress.Request) {
		return zero, sessionlaunch.ErrHeld
	}
	controller := &a.controller
	controller.Host, controller.Worker = inputs.Host, inputs.Host
	controller.ResumeRecovery = func(ctx context.Context, linkRequest sessionlaunch.ManagedRecoveryResumeLink) (sessionlaunch.ManagedRecoveryResumeSource, error) {
		if linkRequest != link || a.check(ctx) != nil {
			return sessionlaunch.ManagedRecoveryResumeSource{}, sessionlaunch.ErrHeld
		}
		current, err := readSnajpagentLinkedRecoverySource(ctx, scope, link)
		if err != nil || !reflect.DeepEqual(current, source) {
			return sessionlaunch.ManagedRecoveryResumeSource{}, sessionlaunch.ErrHeld
		}
		return source.Source, a.check(ctx)
	}
	run := SnajpagentRecoveryContinueRun{Scope: scope, Borrowed: inputs.Borrowed, Controller: controller, Original: prior,
		Request: request, OriginalSeats: recoveryOriginalSeats(seats), Check: a.check, BindObservation: inputs.BindObservation,
		Finish: recoveryfinish.Binding{Link: link, ReceiptSHA256: source.ReceiptSHA256, ReservationSHA256: inputs.ReservationSHA256,
			HolderSHA256: inputs.HolderSHA256, BorrowGeneration: inputs.BorrowGeneration}}
	if inputs.InspectIssued {
		run.inspectIssuedHost = &progress.Host
	}
	bindSnajpagentRecoveryTeam(ctx, &run, a, source, seats)
	predecessor := *a.roster
	predecessor.RoomIRC = &revoked
	if !saved {
		if err := controller.CheckManagedRecoveryCapacity(ctx, prior, request); err != nil {
			return zero, err
		}
		unlock, err := a.teams.LockOperation(ctx, scope.Slug)
		if err != nil {
			return zero, err
		}
		predecessor, err = roomAdmission.retire(ctx, a.teams, *a.roster, closing, stopped)
		unlock()
		if err != nil {
			return zero, err
		}
	} else if a.roster.RoomIRC.State != "revoked" && a.roster.RoomIRC.State != "enabled" {
		return zero, sessionlaunch.ErrHeld
	}

	bindSnajpagentHeldRoom(&run, inputs.Config, a.teams, predecessor, inputs.Host, inputs.HeldIntervalReader, &roomAdmission)
	return run, run.Check(ctx)
}

func proveSnajpagentRecoveryOutgoing(ctx context.Context, inputs SnajpagentRecoveryContinueInputs,
	record snajpagentStoppedRecovery, proofs snajpagentRecoveryProofs, a *snajpagentColdAdmission,
	cut sessionlaunch.ManagedResumeCutProof, seats []snajpagentOriginalRecoverySeat, stopped func(context.Context) error,
	verifyLeadAnchor bool,
) (sessionlaunch.ManagedResumeCutProof, error) {
	var zero sessionlaunch.ManagedResumeCutProof
	plan, err := readSnajpagentRecoveryInstalledPlan(inputs.Attempt, a.scope, record, proofs.Retirement)
	if err != nil {
		return zero, err
	}
	evidence := snajpagentOutgoingRecoveryEvidence{
		Attempt: inputs.Attempt, Slug: a.scope.Slug, RosterRevision: a.roster.Revision,
		DeliverySHA256: plan.DeliverySHA256, Cut: cut, Recheck: stopped,
		StockPlanSHA256: plan.PlanSHA256, StockAdapterSHA256: plan.AdapterSHA256,
	}
	for i, seat := range seats {
		original := snajpagentOutgoingSeatEvidence{Ready: seat.ready}
		if i == 0 {
			if decodeCreationJSON(proofs.Seats[0].Anchor, &original.LeadAnchor) != nil ||
				original.LeadAnchor.Input != seat.initial || original.LeadAnchor.Input.Sequence != cut.OriginSequence ||
				original.LeadAnchor.Input.RequestID != cut.OriginOperation {
				return zero, sessionlaunch.ErrHeld
			}
			if verifyLeadAnchor {
				ref := agentbackend.ConversationRef{Session: a.roster.Scope(), Backend: snajpagentNewBackend,
					Member: "lead", Incarnation: a.original.Spec.LeadIncarnation, NativeID: seat.ready.Owner.SessionID}
				target := archiveStopTarget(ref, seat.ready.Owner)
				if err := proveSnajpagentStoppedLeadAnchor(ctx, target, original.LeadAnchor.Through, seat, record.SourceApp); err != nil {
					return zero, err
				}
			}
		} else {
			original.Startup = *seat.startup
		}
		evidence.Seats = append(evidence.Seats, original)
	}
	return evidence.prove(ctx, record, proofs)
}

// A saved issue selects only the previous verified source and the actual
// preserved request. Already issued seats never acquire or release a
// stopped pin again. The controller handles their passive reconciliation.
func (seat *snajpagentOriginalRecoverySeat) reopen(ctx context.Context, writer sessionlaunch.SealedResumeWriter,
	staged supervisor.WorkerRequest, issued bool, check func(context.Context) error,
) error {
	if writer.Worker != seat.launch.Predecessor || writer.Journal.Owner != seat.launch.Owner ||
		writer.ReadySHA256 != seat.readySHA256 || writer.Journal.Dotdir != seat.launch.Native.Dotdir ||
		writer.Journal.Executable != seat.launch.Native.Executable || staged.ManagedResume.Predecessor != writer.Worker ||
		staged.ManagedResume.Owner != writer.Journal.Owner {
		return sessionlaunch.ErrHeld
	}
	seat.cut = writer
	cut := staged.ManagedResume.Cut
	if ownerlaunch.ResumeCutHasAuthRevision(cut) {
		seat.authRevision = cut[strings.LastIndexByte(cut, ':')+1:]
	}
	if issued {
		return check(ctx)
	}
	pin, err := ownerlaunch.OpenStoppedJournal(ctx, writer.Journal,
		func(ctx context.Context, _ ownerlaunch.StoppedJournalSnapshot) error { return check(ctx) })
	if err != nil {
		return err
	}
	seat.pin = pin
	return check(ctx)
}

// The producer supplies the coordinate of the original committed receipt.
// Check it against the pinned native journal using the existing Stop reader.
func proveSnajpagentStoppedLeadAnchor(ctx context.Context, target stop.Target, anchor sessionview.DirectWatermark,
	seat snajpagentOriginalRecoverySeat, app string,
) error {
	original := seat.cut.Journal
	reader := stop.EvidenceReader{
		Admit: func(ctx context.Context, selected stop.Target) (stop.EvidenceSource, error) {
			if selected != target || seat.pin.Recheck(ctx) != nil {
				return stop.EvidenceSource{}, sessionlaunch.ErrHeld
			}
			dir, journal, err := seat.pin.EvidenceFiles()
			return stop.EvidenceSource{Target: selected, Directory: dir, Journal: journal, Dotdir: original.Dotdir,
				Executable: original.Executable, Recheck: seat.pin.Recheck,
				StoppedThrough: stop.Bound{Sequence: original.Sequence, End: original.End, SHA256: original.SHA256}}, err
		},
		VerifyHelper: func(ctx context.Context, executable string) error {
			if executable != filepath.Join(app, "bin", "snajpagent") {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		},
	}
	bound := stop.Bound(anchor)
	return reader.VerifyChain(ctx, target, bound, bound)
}
