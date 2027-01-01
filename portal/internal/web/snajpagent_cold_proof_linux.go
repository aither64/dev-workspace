//go:build linux

package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/google/uuid"
)

var errSnajpagentColdReadDeadline = errors.Join(sessionlaunch.ErrHeld, context.DeadlineExceeded)

type snajpagentColdWriter struct {
	launch     supervisor.WorkerLaunchProjection
	seal       sessionlaunch.SealedResumeWriter
	continuity sessionlaunch.WriterContinuity
	cut        string
	pin        *ownerlaunch.StoppedJournalPin
}

func discoverSnajpagentColdWriter(ctx context.Context, launch supervisor.WorkerLaunchProjection,
	ref agentbackend.ConversationRef, writers sessionlaunch.WriterContinuity, readySHA string,
	sequence uint64, operation string, startup sessionview.StartupAnchor, fork *history.ForkPageOrigin, check func(context.Context) error,
	released *snajpagentColdReleasedEvidence,
	memberInputs ...func(context.Context, uint64) (*history.MemberDirectInputs, error),
) (snajpagentColdWriter, string, error) {
	return discoverSnajpagentTransferWriter(ctx, launch, ref, writers, readySHA, sequence, operation, startup, fork, check, "", "", released,
		ref.Member == "lead" && released == nil, memberInputs...)
}

func discoverSnajpagentTransferWriter(ctx context.Context, launch supervisor.WorkerLaunchProjection,
	ref agentbackend.ConversationRef, writers sessionlaunch.WriterContinuity, readySHA string,
	sequence uint64, operation string, startup sessionview.StartupAnchor, fork *history.ForkPageOrigin, check func(context.Context) error,
	updateVerifier, teamVerifier string, released *snajpagentColdReleasedEvidence, retryPassiveDeadline bool,
	memberInputs ...func(context.Context, uint64) (*history.MemberDirectInputs, error),
) (snajpagentColdWriter, string, error) {
	var zero snajpagentColdWriter
	var revision string
	var eofDeadline bool
	teamUpdate := teamVerifier != "" && launch.Native.HostContextSHA256 != "" && released == nil && fork == nil
	discover := ownerlaunch.DiscoverStoppedJournal
	if released != nil {
		discover = ownerlaunch.DiscoverReleasedStoppedJournal
	}
	pin, journal, err := discover(ctx, launch.Owner, launch.Native.Dotdir, launch.Native.Executable, check,
		func(ctx context.Context, snapshot ownerlaunch.StoppedJournalSnapshot) (sessionview.DirectWatermark, error) {
			bound, auth, err := readSnajpagentTransferEOF(ctx, snapshot, updateVerifier)
			revision = auth
			// Journal custody intentionally masks read failures. Retain the
			// actual child deadline only during the initial ordinary Cold proof.
			eofDeadline = retryPassiveDeadline && errors.Is(err, context.DeadlineExceeded)
			return bound, err
		})
	if err != nil {
		if eofDeadline && ctx.Err() == nil {
			return zero, "", errSnajpagentColdReadDeadline
		}
		return zero, "", err
	}
	w := launch.Request
	authRequired := w.NativeDirect || w.NativeTeamFallback || w.AllowPrimarySelection
	cut, err := encodeSnajpagentResumeCut(journal, sequence, operation, startup, revision)
	sealed, sealErr := writers.Seal(journal)
	var inputs *history.MemberDirectInputs
	if err == nil && len(memberInputs) == 1 {
		inputs, err = memberInputs[0](ctx, journal.Sequence)
	}
	if err != nil || sealErr != nil || authRequired != (revision != "") {
		pin.Close()
		return zero, "", sessionlaunch.ErrHeld
	}
	if released != nil {
		selected := released.selected
		selected.Writers = sealed
		err = proveSnajpagentReleasedStoppedPage(ctx, selected, released.receipt, ref, w.ConfigDigest, journal, pin,
			inputs, released.reader, check)
	} else if teamUpdate {
		// Preserve the original settled/update EOF check above. Use the resulting
		// sequence to join peer receipts, then prove replay under the same pin.
		admission, admitErr := snajpagentTeamReplayAdmission(writers, journal, inputs)
		if admitErr != nil {
			pin.Close()
			return zero, "", admitErr
		}
		through, auth, readErr := stop.ReadTeamUpdateEOF(ctx, journal, teamVerifier, launch.Native, sequence, operation, startup, false, admission)
		if readErr != nil || auth == "" || through != archiveShutdownWatermark(journal) {
			err = sessionlaunch.ErrHeld
		} else if auth != revision {
			// A renewed login can supersede the startup revision only for
			// an explicit Update whose verifier replayed this exact journal.
			if updateVerifier == "" || teamVerifier == updateVerifier {
				err = sessionlaunch.ErrHeld
			} else {
				revision = auth
				cut, err = encodeSnajpagentResumeCut(journal, sequence, operation, startup, revision)
			}
		}
	} else {
		err = proveSnajpagentStoppedProtectedPage(ctx, ref, journal, sealed, sequence, operation, fork, check, inputs)
		if retryPassiveDeadline && ref.Member != "lead" && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			pin.Close()
			return zero, "", errSnajpagentColdReadDeadline
		}
	}
	if err != nil || pin.Recheck(ctx) != nil {
		pin.Close()
		return zero, "", sessionlaunch.ErrHeld
	}
	return snajpagentColdWriter{launch: launch, cut: cut, pin: pin, continuity: sealed,
		seal: sessionlaunch.SealedResumeWriter{Worker: launch.Predecessor, Journal: journal, ReadySHA256: readySHA}}, revision, nil
}

func snajpagentTeamReplayAdmission(writers sessionlaunch.WriterContinuity, journal ownerlaunch.StoppedJournalSnapshot, inputs *history.MemberDirectInputs) (stop.TeamAdmission, error) {
	var zero stop.TeamAdmission
	if _, err := snajpagentProtectedWriterSeals(writers, journal.Owner, nil); err != nil || !writers.Through(journal.JournalSnapshot) {
		return zero, sessionlaunch.ErrHeld
	}
	result := stop.TeamAdmission{Prior: []stop.TeamIssuer{}, Direct: map[uint64]stop.TeamDirect{}}
	for _, interval := range writers.Intervals[:len(writers.Intervals)-1] {
		result.Prior = append(result.Prior, stop.TeamIssuer{Instance: interval.Owner.InstanceID, Through: archiveShutdownWatermark(*interval.Outgoing)})
	}
	if inputs != nil {
		for seq, receipt := range *inputs {
			result.Direct[seq] = stop.TeamDirect{Instance: receipt.Instance, Request: receipt.Request}
		}
	}
	return result, nil
}

func readSnajpagentTransferEOF(ctx context.Context, journal ownerlaunch.StoppedJournalSnapshot, updateVerifier string) (
	sessionview.DirectWatermark, string, error,
) {
	if updateVerifier != "" {
		return stop.ReadUpdateEOF(ctx, journal, updateVerifier)
	}
	return stop.ReadSettledEOF(ctx, journal)
}

func (r snajpagentColdSource) updateVerifier() string {
	if r.Update == nil {
		return ""
	}
	return filepath.Join(r.Update.TargetApp, "bin", "snajpagent")
}

type snajpagentColdPlan struct {
	source       snajpagentColdSource
	teamVerifier string
	lead         snajpagentColdWriter
	members      []snajpagentColdWriter
	cohort       *sessionlaunch.ManagedResumeCohort
	files        snajpagentArchiveFiles
	released     *snajpagentColdReleasedEvidence
}

type snajpagentColdReleasedEvidence struct {
	selected sessionlaunch.ReleasedRecovery
	receipt  string
	room     teamruntime.SnajpagentIRCRoom
	reader   func(context.Context, string, string) (string, error)
}

func (p *snajpagentColdPlan) close() {
	if p.lead.pin != nil {
		p.lead.pin.Close()
	}
	for _, member := range p.members {
		if member.pin != nil {
			member.pin.Close()
		}
	}
}

// Release just the writer being issued. The controller checks the exact new
// boot and host, and has already persisted the corresponding WorkerIssued.
func releaseSnajpagentColdPin(ctx context.Context, pin *ownerlaunch.StoppedJournalPin) error {
	if pin == nil {
		return sessionlaunch.ErrHeld
	}
	if err := pin.Recheck(ctx); err != nil {
		return err
	}
	pin.Close()
	return nil
}

func (s *Server) proveSnajpagentColdPlan(ctx context.Context, a *snajpagentColdAdmission, prior sessionlaunch.LeadCustody,
	host hostcontroller.ColdObservation, check func(context.Context) error, trace *snajpagentColdSourceTrace,
) (*snajpagentColdPlan, error) {
	return s.proveSnajpagentStoppedPlan(ctx, a, prior, snajpagentColdSource{
		Schema: 1, Source: sessionlaunch.ManagedColdResumeSource{Host: host},
	}, check, trace, a.roster)
}

func (s *Server) proveSnajpagentStoppedPlan(ctx context.Context, a *snajpagentColdAdmission, prior sessionlaunch.LeadCustody,
	source snajpagentColdSource, check func(context.Context) error, trace *snajpagentColdSourceTrace,
	roster *teamruntime.SnajpagentRoster,
) (_ *snajpagentColdPlan, result error) {
	installed := s.config.SnajpagentNew
	p := &snajpagentColdPlan{}
	defer func() {
		if result != nil {
			p.close()
		}
	}()
	trace.stage = "lead_origin"
	seq, op, err := prior.Origin()
	if err != nil || !matchesSnajpagentLeadCommitment(prior, a.receipt) || check(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	fork, err := retainedForkPageOrigin(a.receipt, "lead")
	if err != nil {
		return nil, err
	}
	app := prior.Spec.Descriptor.AppStorePath
	update, adopted := prior.AdoptedUpdate()
	// A later Cold launch has no Update ID. Require authenticated adoption
	// of this exact installed successor before reusing team replay.
	released := app != a.original.Spec.Descriptor.AppStorePath && !adopted
	retryPassiveDeadline := source.Update == nil && !released
	executable := filepath.Join(app, "bin", "snajpagent")
	if roster != nil && len(installed.UpdateSources) != 0 {
		if source.Update != nil {
			p.teamVerifier, err = s.teamUpdateVerifier(ctx, source.Update.SourceApp, source.Update.TargetApp)
			if err != nil {
				return nil, err
			}
		} else if adopted && installed.adoptedTeamReplay(update) {
			p.teamVerifier = executable
		}
	}
	conversation := (&SnajpagentTeamScope{Custody: prior}).leadCaller().Session
	ref := agentbackend.ConversationRef{Session: conversation, Backend: snajpagentNewBackend,
		Member: "lead", Incarnation: prior.Spec.LeadIncarnation, NativeID: prior.Owner.SessionID}
	p.files = snajpagentArchiveFiles{epoch: a.proof.DeletionHistorySHA256, storeVersion: installed.deliveryStoreVersion()}
	trace.stage = "initial_files"
	if err := s.proveSnajpagentColdInitialFiles(ctx, a.receipt, ref, &p.files); err != nil {
		return nil, err
	}
	trace.stage = "lead_launch"
	launch, err := supervisor.ReadWorkerLaunch(prior.Spec.InstanceDirectory, prior.Supervisor, prior.Worker, prior.Owner, executable, installed.AuthDirectory)
	if err != nil || launch.Request != prior.Spec.Worker || launch.Owner != prior.Owner {
		trace.cause = err
		return nil, sessionlaunch.ErrHeld
	}
	trace.stage = "lead_launch_admission"
	if err := s.checkSnajpagentRetainedLaunch(ctx, a.scope, SnajpagentArchiveSample{ReceiptID: a.receipt.ReceiptID,
		ReceiptSHA256: a.proof.ExpectedReceiptSHA256, InitialRequestID: op, InitialSequence: seq}, launch, prior.OriginalApp(), len(p.files.proofs) != 0, true, trace); err != nil {
		if retryPassiveDeadline && errors.Is(err, errSnajpagentColdReadDeadline) && ctx.Err() == nil {
			return nil, err
		}
		return nil, sessionlaunch.ErrHeld
	}
	trace.stage = "lead_continuity"
	completed, err := a.controller.CompletedResume(ctx, prior)
	if err != nil {
		return nil, err
	}
	var writers sessionlaunch.WriterContinuity
	if released {
		p.released, err = s.openSnajpagentColdReleasedEvidence(ctx, a, prior, check)
		if err != nil {
			return nil, err
		}
		writers = p.released.selected.Writers
		priorCheck := check
		check = func(ctx context.Context) error {
			return p.released.checkRoom(ctx, a, priorCheck)
		}
	} else {
		writers, err = readSnajpagentCommandWriterIssuers(ctx, &a.controller, prior, nil, a.boundaries)
		if err != nil {
			return nil, err
		}
	}
	trace.stage = "lead_cut"
	var leadRevision string
	p.lead, leadRevision, err = discoverSnajpagentTransferWriter(ctx, launch, ref, writers, inputdelivery.Digest(prior), seq, op,
		sessionview.StartupAnchor{}, fork, check, source.updateVerifier(), p.teamVerifier, p.released, retryPassiveDeadline)
	if err != nil {
		return nil, err
	}
	source.Session, source.ReceiptID, source.ReceiptSHA256 = conversation, a.receipt.ReceiptID, a.proof.ExpectedReceiptSHA256
	*source.cut() = sessionlaunch.ManagedResumeCutProof{BindingRevision: prior.Binding.Revision, BindingSHA256: inputdelivery.Digest(prior.Binding),
		OriginSequence: seq, OriginOperation: op, Lead: p.lead.seal, Completed: completed}
	p.source = source
	trace.stage = "open_deliveries"
	store, err := openSnajpagentArchiveDelivery(ctx, a.scope, installed.deliveryStoreVersion(), check)
	if err != nil {
		return nil, err
	}
	defer func() {
		if trace.cause == nil {
			trace.cause = result
		}
		result = errors.Join(result, store.Close(context.WithoutCancel(ctx)))
	}()
	issuer := prior
	if a.roster != nil {
		issuer.Binding = a.initialBinding
	}
	trace.stage = "lead_deliveries"
	p.source.DeliveriesSHA256, err = s.proveSnajpagentColdDeliveries(ctx, a, store, issuer, ref, p.lead.seal.Journal, p.lead.continuity, &p.files, check)
	if err != nil {
		return nil, err
	}
	if roster != nil {
		if err := s.proveSnajpagentColdMembers(ctx, a, store, prior, p.lead.continuity, leadRevision, p, check, trace, *roster, retryPassiveDeadline); err != nil {
			return nil, err
		}
	}
	trace.stage = "plan_recheck"
	return p, check(ctx)
}

func (s *Server) proveSnajpagentColdMembers(ctx context.Context, a *snajpagentColdAdmission, store *inputdelivery.ManagedStore,
	prior sessionlaunch.LeadCustody, leadWriters sessionlaunch.WriterContinuity, leadRevision string,
	p *snajpagentColdPlan, check func(context.Context) error, trace *snajpagentColdSourceTrace,
	roster teamruntime.SnajpagentRoster, retryPassiveDeadline bool,
) error {
	trace.stage = "peer_roster"
	if roster.RoomIRC == nil || p.released == nil && roster.RoomIRC.State != "enabled" ||
		roster.RoomIRC.SupervisorSHA256 != inputdelivery.Digest(prior.Supervisor.WorkerHost()) ||
		!snajpagentFixedIRCWorker(prior.Spec.Worker) || s.installedTeams == nil || s.installedTeams.Catalog == nil {
		return sessionlaunch.ErrHeld
	}
	catalog, installed := s.installedTeams.Catalog, s.config.SnajpagentNew
	if !installed.matchesRetainedPreset(catalog, a.receipt) {
		return sessionlaunch.ErrHeld
	}
	p.source.Room, p.source.RosterSHA256 = roster.RoomIRC, inputdelivery.Digest(roster)
	if p.released != nil {
		p.source.RoomRecovery, p.source.Released = p.released.room.Recovery, p.released.selected.Arm.Request.Recovery
	}
	p.cohort = &sessionlaunch.ManagedResumeCohort{BindingSHA256: p.source.cut().BindingSHA256, RosterSHA256: p.source.RosterSHA256}
	roles := make(map[string]teamruntime.SnajpagentLifecycleMember, len(roster.Members))
	grant := supervisor.IRCRoomGrant{Endpoint: snajpagentTeamIRCEndpoint(roster), Owners: []supervisor.IRCRoomOwner{{Ref: prior.Worker, Owner: prior.Owner}}}
	names := []string{"lead"}
	for _, member := range roster.Members {
		names = append(names, member.Selection.Address)
	}
	if err := verifySnajpagentCohortDirectories(prior.Spec.InstanceDirectory, names); err != nil {
		return err
	}
	for _, member := range roster.Members {
		trace.stage = "peer_ready"
		first, ready, writers, err := readSnajpagentCommandMember(ctx, &a.controller, store, roster, prior, member, nil, a.receipt.Request.WholeFork, a.boundaries)
		if err != nil || ready.Startup == nil || !ready.Startup.Valid() || check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		trace.stage = "peer_launch"
		launch, err := supervisor.ReadWorkerLaunch(prior.Spec.InstanceDirectory, prior.Supervisor, ready.WorkerRef, ready.Worker.Owner,
			p.lead.launch.Native.Executable, installed.AuthDirectory)
		currentMember := member
		memberApp := prior.OriginalApp()
		if p.released != nil {
			if member.PackageRoot != p.released.selected.Source.SourceApp || !snajpagentHasRecoveryIssuerBoundary(writers) {
				return sessionlaunch.ErrHeld
			}
			currentMember.PackageRoot = p.released.selected.Source.TargetApp
			memberApp = currentMember.PackageRoot
		}
		if err != nil || launch.Owner != ready.Worker.Owner || launch.Predecessor.Worker != ready.WorkerRef ||
			launch.Request.NativeTeamFallback != prior.Spec.Worker.NativeTeamFallback || launch.Request.NativeDirect != prior.Spec.Worker.NativeDirect ||
			s.checkSnajpagentResumeMemberLaunch(ctx, a.scope, catalog, memberApp, currentMember, launch, a.receipt) != nil {
			return sessionlaunch.ErrHeld
		}
		fork, err := retainedForkPageOrigin(a.receipt, member.Selection.Address)
		if err != nil {
			return err
		}
		ref := agentbackend.ConversationRef{Session: roster.Scope(), Backend: snajpagentNewBackend, Member: member.Selection.Address,
			Incarnation: member.Incarnation, NativeID: ready.Worker.Owner.SessionID}
		trace.stage = "peer_cut"
		writer, revision, err := discoverSnajpagentTransferWriter(ctx, launch, ref, writers, inputdelivery.Digest(ready), 0, "", *ready.Startup, fork, check,
			p.source.updateVerifier(), p.teamVerifier, p.released, retryPassiveDeadline,
			func(ctx context.Context, through uint64) (*history.MemberDirectInputs, error) {
				return readSnajpagentMemberDirectInputs(ctx, store, ref, writers, through, a.proof)
			})
		if err != nil {
			return err
		}
		p.members = append(p.members, writer)
		trace.stage = "peer_enrollment_revision"
		if revision != leadRevision {
			return sessionlaunch.ErrHeld
		}
		p.source.cut().Members = append(p.source.cut().Members, writer.seal)
		id := coldRequestID(p.source.operationID(), member.Selection.Address)
		p.cohort.Members = append(p.cohort.Members, sessionlaunch.ManagedResumeMemberSpec{
			Request: coldWorkerRequest(launch.Request, writer, id), FirstInput: ready.FirstInput, Startup: ready.Startup})
		roles[member.Selection.Address] = teamruntime.SnajpagentLifecycleMember{Member: member, Original: first, Ready: ready,
			Continuity: writer.continuity, Cut: writer.seal.Journal.Sequence}
		grant.Owners = append(grant.Owners, supervisor.IRCRoomOwner{Ref: ready.WorkerRef, Owner: ready.Worker.Owner})
	}
	trace.stage = "room_roster"
	room, err := newSnajpagentIRCRoom(roster, prior.Supervisor, grant)
	if p.released != nil && err == nil {
		room.State, room.Generation = p.released.room.State, p.released.room.Generation
	} else if p.source.Update != nil && err == nil {
		// The receipt freezes the enabled projection even if the outgoing
		// supervisor reached closing during Stop.
		current, err := snajpagentUpdateRoomBinding(a.teams, *a.roster)
		if err != nil || current.RoomIRC.State == "revoked" || current.RoomIRC.Generation != roster.RoomIRC.Generation {
			return sessionlaunch.ErrHeld
		}
		room.Generation = current.RoomIRC.Generation
	}
	if err != nil || inputdelivery.Digest(room) != inputdelivery.Digest(roster.RoomIRC) {
		return sessionlaunch.ErrHeld
	}
	lead := (&SnajpagentTeamScope{Custody: prior}).leadCaller()
	trace.stage = "team_attempts"
	attempts, err := readArchiveTeamAttempts(ctx, store, roster, lead, p.lead.seal.Journal, p.source.cut().OriginOperation,
		prior.Supervisor.ControlGroup, roles, a.proof.ExpectedReceiptSHA256, nil, leadWriters)
	if err != nil || len(attempts.retire) != 0 || len(attempts.settle) != 0 {
		return sessionlaunch.ErrHeld
	}
	p.source.TeamAttemptsSHA256 = attempts.Digest
	trace.stage = "team_recheck"
	return check(ctx)
}

func coldRequestID(operation, role string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("snajpagent-cold-resume-v1/"+operation+"/"+role)).String()
}

func coldWorkerRequest(previous supervisor.WorkerRequest, writer snajpagentColdWriter, id string) supervisor.WorkerRequest {
	next := previous
	next.ID, next.Action, next.Name = id, supervisor.WorkerResume, ""
	next.SessionID, next.PreviousRequestID = writer.seal.Journal.Owner.SessionID, previous.ID
	next.Fork, next.ForkRole = ownerlaunch.ForkSeed{}, ownerlaunch.ForkRoleRef{}
	next.ManagedResume = supervisor.ManagedResumeProjection{Predecessor: writer.seal.Worker,
		Owner: writer.seal.Journal.Owner, ReadySHA256: writer.seal.ReadySHA256, Cut: writer.cut}
	return next
}

func (p *snajpagentColdPlan) request(prior sessionlaunch.LeadCustody, link sessionlaunch.ManagedColdResumeLink) sessionlaunch.ManagedResumeSpec {
	next := prior.Spec
	next.Descriptor.RequestID = coldRequestID(link.OperationID, "host")
	next.Descriptor.ReplacesRequestID = prior.Spec.Descriptor.RequestID
	next.PackageRoot = filepath.Join(next.InstanceDirectory, "requests", next.Descriptor.RequestID, "package-root")
	next.Worker = coldWorkerRequest(prior.Spec.Worker, p.lead, coldRequestID(link.OperationID, "lead"))
	request := sessionlaunch.ManagedResumeSpec{OperationID: link.OperationID, Spec: next, Cohort: p.cohort}
	if update := p.source.Update; update != nil {
		request.Update = &sessionlaunch.ManagedUpdateResumeLink{OperationID: link.OperationID, SourceSHA256: link.SourceSHA256}
		request.Spec.Descriptor.AppStorePath = update.TargetApp
		request.Spec.Worker.ManagedResume.UpdateOperationID = link.OperationID
		if request.Cohort != nil {
			cohort := *request.Cohort
			cohort.Members = slices.Clone(cohort.Members)
			for i := range cohort.Members {
				cohort.Members[i].Request.ManagedResume.UpdateOperationID = link.OperationID
			}
			request.Cohort = &cohort
		}
	} else {
		request.Cold = &link
	}
	return request
}

func (s *Server) proveSnajpagentColdDeliveries(ctx context.Context, a *snajpagentColdAdmission, store *inputdelivery.ManagedStore,
	issuer sessionlaunch.LeadCustody, ref agentbackend.ConversationRef, journal ownerlaunch.StoppedJournalSnapshot,
	writers sessionlaunch.WriterContinuity, files *snajpagentArchiveFiles, check func(context.Context) error,
) (string, error) {
	if pending, err := store.SelectionPending(ctx); err != nil || pending {
		return "", sessionlaunch.ErrHeld
	}
	if snajpagentHasRecoveryIssuerBoundary(writers) {
		if pending, err := store.HasIntakeWork(ctx, ref.Session); err != nil || pending {
			return "", sessionlaunch.ErrHeld
		}
	}
	settled, err := readArchivedSnajpagentStop(ctx, a.scope.UserStateRoot, ref, journal, writers, check)
	if err != nil {
		return "", err
	}
	comms, err := communication.NewStore(a.scope.UserStateRoot, a.scope.Workspace)
	if err != nil {
		return "", err
	}
	cut, err := comms.ReadSnajpagentLifecycle(ctx, ref)
	if err != nil || cut.Active || cut.DisconnectPending {
		return "", sessionlaunch.ErrHeld
	}
	plan, err := readArchiveCommunication(ctx, store, cut, ref, issuer, a.original.Binding.Revision, writers)
	if err != nil || !plan.settledAt(journal.Sequence) {
		return "", sessionlaunch.ErrHeld
	}
	last, err := readSnajpagentArchiveDirectCut(ctx, store, a.scope, ref, issuer, a.proof, settled, files, a.roster != nil, writers)
	if err != nil || last > journal.Sequence || files.recheck(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	direct := sha256.New()
	if err := store.ReadDirect(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if row.Key.Member != "lead" && a.roster != nil {
			return true
		}
		_, _ = direct.Write([]byte(inputdelivery.Digest(row)))
		return true
	}); err != nil {
		return "", err
	}
	stopID, err := archiveComposerStopID(a.scope.UserStateRoot, ref, settled)
	if err != nil {
		return "", err
	}
	worker, installed := issuer.Spec.Worker, s.config.SnajpagentNew
	composerScope := archiveComposerScope{ref: ref, owner: issuer.Owner, binding: issuer.Binding.Revision, receipt: a.proof,
		initialID: issuer.Spec.InitialOperationID, configDigest: worker.ConfigDigest, provider: installed.GatewayProvider,
		menu: installed.teamMenu(issuer.Spec.Descriptor.AppStorePath, a.receipt), stop: settled, stopID: stopID, nativeDirect: worker.NativeDirect,
		primaryDaybreak: worker.PrimaryDaybreak, fixedPrimarySelection: worker.FixedPrimarySelection,
		directModel: providerconfig.Model{ID: a.receipt.Request.Model, Effort: a.receipt.Request.Effort}, continuity: writers}
	if err := composerScope.readRetiredStops(ctx, store, a.scope.UserStateRoot); err != nil {
		return "", err
	}
	composer, err := readArchiveComposerCut(ctx, store, ref.Session, composerScope.matches)
	if err != nil || !composer.coveredBy(history.Watermark{Sequence: journal.Sequence, End: journal.End, SHA256: journal.SHA256}) {
		return "", sessionlaunch.ErrHeld
	}
	return inputdelivery.Digest([]string{cut.Digest, hex.EncodeToString(direct.Sum(nil)), composer.Digest}), check(ctx)
}

func (s *Server) proveSnajpagentColdInitialFiles(ctx context.Context, receipt snajpagentCreationReceipt,
	ref agentbackend.ConversationRef, files *snajpagentArchiveFiles,
) error {
	input := receipt.Request.InitialInput
	if len(input.AttachmentIDs) == 0 {
		return nil
	}
	record, err := s.readManagedPreparation(receipt.Request.PreparationID)
	if err != nil || !record.managedReceipt().sameRequest(receipt) || record.Snapshot == nil || s.uploadStore == nil {
		return sessionlaunch.ErrHeld
	}
	claim := managedNewFileClaim(record)
	if !slices.Equal(claim.FileIDs, input.AttachmentIDs) || planDigest(claim.Wire) != input.WireSHA256 {
		return sessionlaunch.ErrHeld
	}
	proof, err := s.uploadStore.VerifyPreparationClaim(ctx, claim, snajpagentUploadThread(ref))
	if err != nil {
		return err
	}
	_, digest, err := snajpagentAttachmentProjection(claim.Wire, proof.Projection)
	if err != nil || digest != input.PrivateInputSHA256 || proof.Recheck(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	files.proofs = append(files.proofs, proof)
	return ctx.Err()
}

// Rebuild the upload proofs on the sealed predecessor chain. A published
// successor can have its own newer attempts by the time the portal reopens.
func (s *Server) reopenSnajpagentColdFiles(ctx context.Context, a *snajpagentColdAdmission, prior sessionlaunch.LeadCustody,
	cut sessionlaunch.ManagedResumeCutProof, writers sessionlaunch.WriterContinuity, available ownerlaunch.Owner,
	files *snajpagentArchiveFiles, check func(context.Context) error,
) (result error) {
	ref := agentbackend.ConversationRef{Session: (&SnajpagentTeamScope{Custody: prior}).leadCaller().Session,
		Backend: snajpagentNewBackend, Member: "lead", Incarnation: prior.Spec.LeadIncarnation, NativeID: prior.Owner.SessionID}
	journal := cut.Lead.Journal
	if !writers.Through(journal.JournalSnapshot) || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if err := s.proveSnajpagentColdInitialFiles(ctx, a.receipt, ref, files); err != nil {
		return err
	}
	store, err := openSnajpagentArchiveDelivery(ctx, a.scope, files.storeVersion, check)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	if available == (ownerlaunch.Owner{}) && snajpagentHasRecoveryIssuerBoundary(writers) {
		if pending, err := store.HasIntakeWork(ctx, ref.Session); err != nil || pending {
			return sessionlaunch.ErrHeld
		}
	}
	members, err := readSnajpagentColdDirectMembers(ctx, a, store, prior, cut, available)
	if err != nil {
		return err
	}
	if err := readSnajpagentColdDirectFiles(ctx, store.ReadDirect, a.scope, ref, a.proof, prior, journal, writers, available, files, members); err != nil {
		return err
	}
	return check(ctx)
}

type snajpagentColdDirectMember struct {
	ref     agentbackend.ConversationRef
	writers sessionlaunch.WriterContinuity
	sealed  ownerlaunch.StoppedJournalSnapshot
}

func readSnajpagentColdDirectMembers(ctx context.Context, a *snajpagentColdAdmission, store *inputdelivery.ManagedStore,
	prior sessionlaunch.LeadCustody, cut sessionlaunch.ManagedResumeCutProof, available ownerlaunch.Owner,
) (map[string]snajpagentColdDirectMember, error) {
	if a.roster == nil {
		return nil, nil
	}
	roster := *a.roster
	if len(roster.Members) != len(cut.Members) {
		return nil, sessionlaunch.ErrHeld
	}
	// A partial successor is not part of the predecessor's writer chain.
	// The cold source has already authenticated this common sealed cut.
	sealed := sessionlaunch.ManagedResumeArchive(cut)
	lead, from := prior, &sealed
	if available != (ownerlaunch.Owner{}) {
		var err error
		lead, err = a.openLead(ctx, a.original.Binding, false)
		if err != nil || lead.Owner != available {
			return nil, sessionlaunch.ErrHeld
		}
		from = nil
	}
	grant := supervisor.IRCRoomGrant{Endpoint: snajpagentTeamIRCEndpoint(roster),
		Owners: []supervisor.IRCRoomOwner{{Ref: lead.Worker, Owner: lead.Owner}}}
	controller := a.controller
	members := make(map[string]snajpagentColdDirectMember, len(roster.Members))
	for i, member := range roster.Members {
		_, current, writers, err := readSnajpagentCommandMember(ctx, &controller, store, roster, lead, member,
			from, a.receipt.Request.WholeFork, a.boundaries)
		if err != nil {
			return nil, err
		}
		journal := cut.Members[i].Journal
		interval, ok := writers.Issuer(journal.Owner)
		if !ok || interval.Outgoing == nil || *interval.Outgoing != journal {
			return nil, sessionlaunch.ErrHeld
		}
		members[member.Selection.Address] = snajpagentColdDirectMember{
			ref: snajpagentMemberDirectRef(current), writers: writers, sealed: journal,
		}
		grant.Owners = append(grant.Owners, supervisor.IRCRoomOwner{Ref: current.WorkerRef, Owner: current.Worker.Owner})
	}
	if from == nil {
		room, err := newSnajpagentIRCRoom(roster, lead.Supervisor, grant)
		if err != nil || !reflect.DeepEqual(roster.RoomIRC, &room) {
			return nil, sessionlaunch.ErrHeld
		}
	}
	return members, ctx.Err()
}

func (m snajpagentColdDirectMember) matches(row inputdelivery.ManagedAttempt, admission SnajpagentReceiptAdmission) bool {
	if row.Claim == nil || (row.InputIssued && (row.Retired || !archiveTeamTerminal(row))) ||
		(!row.InputIssued && !row.Retired) {
		return false
	}
	issuer, ok := m.writers.ClaimedBy(row.Claim.SessionID, row.Claim.InstanceID)
	if !ok {
		return false
	}
	if issuer.Outgoing != nil {
		if _, ok := snajpagentMemberDirectInterval(row, m.writers, m.sealed.Sequence); !ok {
			return false
		}
	} else {
		// The published successor's later claims prove their own identity and
		// position after the incoming cut. They supply no predecessor evidence.
		bound := sessionview.DirectWatermark(row.Intent.Frontier)
		if issuer.Owner != m.writers.Owner || issuer.Incoming == nil || *issuer.Incoming != m.sealed ||
			m.writers.Startup == nil || !m.writers.Startup.Matches(bound) || !issuer.ContainsFrontier(bound) ||
			row.Intent.BindingRevision < issuer.FromRevision || row.Intent.BindingRevision > issuer.Binding.Revision {
			return false
		}
	}
	_, err := snajpagentMemberDirectReceipt(row, m.ref, issuer.Owner, admission)
	return err == nil
}

func readSnajpagentColdDirectFiles(ctx context.Context,
	read func(context.Context, agentbackend.SessionRef, func(inputdelivery.ManagedAttempt) bool) error, scope SnajpagentReceiptScope,
	ref agentbackend.ConversationRef, admission SnajpagentReceiptAdmission, prior sessionlaunch.LeadCustody,
	journal ownerlaunch.StoppedJournalSnapshot, writers sessionlaunch.WriterContinuity, available ownerlaunch.Owner, files *snajpagentArchiveFiles,
	members map[string]snajpagentColdDirectMember,
) error {
	type retainedUpload struct {
		row       inputdelivery.ManagedAttempt
		selection *snajpagentDirectFiles
		sequence  uint64
	}
	var retained []retainedUpload
	successor := sessionlaunch.WriterInterval{Incoming: &journal}
	if err := read(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if row.Key.Member != ref.Member {
			member, ok := members[row.Key.Member]
			return ok && member.matches(row, admission)
		}
		if row.Claim == nil || row.Key.Conversation != ref.Incarnation {
			return false
		}
		frontier := sessionview.DirectWatermark(row.Intent.Frontier)
		interval, found := writers.ClaimedBy(row.Claim.SessionID, row.Claim.InstanceID)
		if !found {
			return row.Claim.SessionID == available.SessionID && row.Claim.InstanceID == available.InstanceID &&
				successor.ContainsFrontier(frontier) && (row.InputProof.Sequence == 0 || row.InputProof.Sequence > journal.Sequence)
		}
		if !interval.ContainsFrontier(frontier) {
			return false
		}
		issuer := prior
		issuer.Owner = interval.Owner
		seq, selection, ok := snajpagentArchiveDirectSequence(ref, issuer, admission, stop.Settled{}, row)
		if !ok || seq != 0 && !interval.Contains(seq, 0) {
			return false
		}
		if seq != 0 && selection != nil {
			retained = append(retained, retainedUpload{row, selection, seq})
		}
		return true
	}); err != nil {
		return err
	}
	for _, file := range retained {
		if files.admit(ctx, scope, ref, file.row, file.selection, file.sequence) != nil {
			return inputdelivery.ErrInvalid
		}
	}
	return ctx.Err()
}
