//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// ProveSnajpagentCohortDrain passively reproves the original drained cohort.
func ProveSnajpagentCohortDrain(ctx context.Context, options SnajpagentArchivePreflightOptions,
	record SnajpagentArchiveRecord,
) error {
	return proveSnajpagentCohortDrain(ctx, options, record, false, false, false)
}

// DrainSnajpagentArchiveCohort is the active command's recovery boundary.
// Only the fresh transition to draining may stop a running host.
func DrainSnajpagentArchiveCohort(ctx context.Context, options SnajpagentArchivePreflightOptions,
	record SnajpagentArchiveRecord, fresh bool,
) error {
	return proveSnajpagentCohortDrain(ctx, options, record, true, fresh, false)
}

func proveSnajpagentCohortDrain(ctx context.Context, options SnajpagentArchivePreflightOptions,
	record SnajpagentArchiveRecord, active, fresh, coldRead bool,
) error {
	config, installed := options.Config, options.Config.SnajpagentNew
	scope := SnajpagentReceiptScope{WorkspaceName: config.WorkspaceName, Workspace: config.Workspace,
		UserStateRoot: config.UserStateRoot, Slug: options.Slug}
	if !scope.valid() || ctx.Done() == nil || options.Check == nil || installed == nil || installed.CheckAuthority == nil ||
		installed.CheckTeam == nil || record.Cohort == nil ||
		!record.Valid(record.OperationID, scope.Workspace, scope.Slug) ||
		active && (record.Phase != "draining" || options.ArchivedFrom != "" || coldRead) ||
		!active && record.Phase != "drained" || coldRead && options.ArchivedFrom == "" {
		return sessionlaunch.ErrHeld
	}
	locks := snajpagentArchiveLocks{transition: options.Transition, creation: options.Creation, runtime: options.Runtime}
	server := &Server{config: config}
	sample, c := record.LeadCut(), record.Cohort
	locksCurrent := func() bool {
		if coldRead {
			return locks.transition != nil && locks.runtime != nil && sameSnajpagentHistoryLock(locks.transition, config.TransitionLock) &&
				sameSnajpagentHistoryLock(locks.runtime, filepath.Join(config.AuthorityDir, scope.Slug+".lock"))
		}
		return server.archiveLocksCurrent(scope.Slug, locks)
	}
	check := func(ctx context.Context) error {
		if options.Check(ctx) != nil || installed.CheckAuthority(ctx) != nil || installed.CheckTeam(ctx) != nil || !locksCurrent() ||
			installed.ManagedSessionV1 && (installed.CheckHistoryPair == nil || installed.CheckHistoryPair(ctx) != nil) {
			return sessionlaunch.ErrHeld
		}
		if options.ArchivedFrom != "" {
			retained, _, err := readSnajpagentArchivedRecord(scope, options.ArchivedFrom)
			if err != nil || !reflect.DeepEqual(retained, record) {
				return sessionlaunch.ErrHeld
			}
		} else if matchingArchiveCohortOperation(options, record) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := bindings.LoadRetained(scope.Slug)
	if err != nil || check(ctx) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	team, release, err := openSnajpagentArchiveTeamRead(ctx, scope, binding, coldRead)
	if err != nil {
		return err
	}
	defer release()
	roster := team.roster
	if len(roster.Members) != len(c.Members) ||
		(c.Final == nil && inputdelivery.Digest(roster) != c.RosterSHA256) ||
		(c.Final != nil && (inputdelivery.Digest(roster) != c.Final.RosterSHA256 || !c.matchesRevokedRoster(roster))) {
		return sessionlaunch.ErrHeld
	}
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || check(ctx) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		return SnajpagentReceiptAdmission{DeletionHistorySHA256: epoch, ExpectedReceiptID: sample.ReceiptID,
			ExpectedReceiptSHA256: sample.ReceiptSHA256}, err
	}
	facts, err := ReadSnajpagentReceipt(ctx, scope, admit)
	if err != nil || facts.Creation.Session != sample.Target.Session || facts.Creation.LeadIncarnation != sample.LeadIncarnation {
		return sessionlaunch.ErrHeld
	}
	tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
	receipt, raw, readErr := readSnajpagentLifecycleReceipt(scope)
	if err != nil || readErr != nil || planDigest(string(raw)) != sample.ReceiptSHA256 ||
		(receipt.Request.Team != nil) != (c.RoomIRC != nil) || !record.matchesReceiptProvider(receipt.Snajpagent) ||
		receipt.Request.Team != nil && !matchesSnajpagentFullLifecycleRoster(receipt, roster) {
		return sessionlaunch.ErrHeld
	}
	if tracking.Archived {
		if err := verifySnajpagentArchivedCohortTracking(scope, options, record, tracking, receipt, active, facts.Sensitive); err != nil {
			return err
		}
	} else {
		projected := *tracking
		projected.Lifecycle = "active"
		if !matchesSnajpagentTracking(&projected, receipt, "ready") || !matchesRetainedSnajpagentPrivacy(scope, facts.Sensitive) ||
			tracking.ArchiveOperationID != "" && (tracking.ArchiveOperationID != record.OperationID ||
				tracking.FinalizedAt != options.InProgressFinalizedAt || active) {
			return sessionlaunch.ErrHeld
		}
	}
	controller := snajpagentCommandContinuity(scope, facts.ReceiptSHA256, check, installed.CheckReleasedRecovery)
	lead, err := controller.OpenOriginalTeamLead(ctx, facts.Creation, binding,
		func(ctx context.Context, _ sessionlaunch.CreationRef) error { _, err := admit(ctx, scope); return err },
		func(ctx context.Context, original, current session.BackendBinding) error {
			team.original = original
			return team.verify(ctx, original, current)
		})
	if err == nil {
		lead, err = controller.ArchivedLead(ctx, lead, record.resumeArchive())
	}
	sequence, operation, originErr := lead.Origin()
	phase := sessionlaunch.InputProved
	if receipt.Request.WholeFork != nil {
		phase = sessionlaunch.ForkProved
	}
	if err != nil || originErr != nil || lead.Phase != phase || lead.Owner != sample.Owner || lead.Worker != sample.Worker.Worker ||
		lead.Supervisor != sample.Worker.Host || inputdelivery.Digest(lead) != sample.ReadySHA256 ||
		operation != sample.InitialRequestID || sequence != sample.InitialSequence ||
		!matchesWholeForkBinding(receipt.Request.WholeFork, lead.Binding, true) ||
		coldRead && receipt.Request.WholeFork != nil ||
		server.checkStoppedTeamWriter(ctx, lead.Spec.Descriptor.AppStorePath, coldRead) != nil || !record.matchesProvider(lead.Spec.Worker) {
		return sessionlaunch.ErrHeld
	}
	if record.NeedsArchiveVerifier() && !coldRead && !options.useNativeRoomArchive(installed, receipt, lead) {
		return sessionlaunch.ErrHeld
	}
	if !snajpagentArchiveOriginSupported(receipt, installed.ManagedSessionV1) ||
		receipt.Request.Team != nil && lead.Spec.Worker.GoalPolicyV1 && installed.checkNativeTeamGoals(ctx) != nil ||
		verifySnajpagentLifecycleOrigin(scope, receipt, lead, team.original) != nil {
		return sessionlaunch.ErrHeld
	}
	if c.NativeTeamFallback && (installed.CheckNativeTeamFallback == nil || installed.CheckNativeTeamFallback(ctx) != nil) ||
		c.NativeDirect && (installed.CheckNativeDirect == nil || installed.CheckNativeDirect(ctx) != nil) ||
		record.authBound() && checkSnajpagentAuthBoundArchivedMembers(ctx, record, roster, installed.AuthDirectory) != nil {
		return sessionlaunch.ErrHeld
	}
	retained := sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor, Invocation: lead.Running.InvocationRef}
	target, err := retained.Target()
	if err != nil || target != sample.Target || team.verify(ctx, team.original, binding) != nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	var files *snajpagentArchiveFiles
	if options.Operation == "revive" {
		files = &snajpagentArchiveFiles{storeVersion: installed.deliveryStoreVersion()}
	}
	if err := checkSnajpagentArchiveCohortAttempts(ctx, scope, lead, team, record, check, files, installed.CheckReleasedRecovery, installed.RecoveryWriterBoundaries); err != nil {
		return err
	}
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil || host.ValidateRequest(retained.Descriptor, target.Invocation.RequestRef) != nil || check(ctx) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	pageCheck := func(ctx context.Context) error {
		if ctx.Err() != nil || check(ctx) != nil || team.verify(ctx, team.original, binding) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	finalCheck := pageCheck
	if active {
		finalCheck = func(ctx context.Context) error {
			return checkSnajpagentActiveDrain(ctx, options, record, pageCheck)
		}
	}
	archive := record.resumeArchive()
	boundaries := snajpagentCommandBoundaries(installed.RecoveryWriterBoundaries, scope, sample.ReceiptSHA256, check)
	continuity, err := readSnajpagentCommandWriterIssuers(ctx, &controller, lead, &archive, boundaries)
	if err != nil {
		return err
	}
	recovered := snajpagentHasRecoveryIssuerBoundary(continuity)
	var verifyReleasedFiles func(int, *ownerlaunch.StoppedJournalPin) error
	if recovered {
		// This verifier only admits stopped custody. A running recovered
		// cohort first needs the qualified pre-effect Archive path.
		if active || coldRead || !installed.ManagedSessionV1 || !record.nativeTeamFallback() ||
			receipt.Request.WholeFork != nil || record.Receipt == nil {
			return sessionlaunch.ErrHeld
		}
		verifyReleasedFiles, err = bindSnajpagentReleasedStoppedCohort(ctx, config, scope,
			&controller, lead, roster, record, archive, boundaries, pageCheck)
		if err != nil {
			return err
		}
	}
	cut, err := stopSnajpagentArchiveCohortHost(ctx, host, retained, target, lead.Running, active, fresh, finalCheck)
	if err != nil {
		return err
	}
	if err := proveSnajpagentArchiveCohortFilesWith(ctx, record, pageCheck, verifyReleasedFiles); err != nil {
		return err
	}

	if !recovered && !coldRead && installed.ManagedSessionV1 {
		origin, err := retainedForkPageOrigin(receipt, "lead")
		if err != nil {
			return err
		}
		var verifier string
		if c.RoomIRC != nil && options.useNativeRoomArchive(installed, receipt, lead) {
			verifier = options.ArchiveVerifier
		}
		if err := proveSnajpagentStoppedCut(ctx, verifier, archiveCommunicationRef(sample), sample.Journal, continuity,
			sample.InitialSequence, sample.InitialRequestID, origin, pageCheck); err != nil {
			return err
		}
		store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, pageCheck)
		if err != nil {
			return err
		}
		readErr := func() error {
			for i, m := range record.Cohort.Members {
				address := m.Worker.Worker.Member
				member := roster.Members[i]
				if member.Selection.Address != address || member.Incarnation != m.Worker.Worker.MemberIncarnation {
					return sessionlaunch.ErrHeld
				}
				_, _, writers, err := readSnajpagentCommandMember(ctx, &controller, store, roster, lead, member, &archive, receipt.Request.WholeFork, boundaries)
				if err != nil {
					return err
				}
				ref := archiveCommunicationRef(sample)
				cut := record.Cohort.memberCut(i)
				ref.Member, ref.Incarnation, ref.NativeID = address, m.Worker.Worker.MemberIncarnation, cut.Owner.SessionID
				admission := SnajpagentReceiptAdmission{ExpectedReceiptID: sample.ReceiptID, ExpectedReceiptSHA256: sample.ReceiptSHA256}
				inputs, err := readSnajpagentMemberDirectInputs(ctx, store, ref, writers, cut.Sequence, admission)
				if err != nil {
					return err
				}
				origin, err := retainedForkPageOrigin(receipt, address)
				if err != nil {
					return err
				}
				if err := proveSnajpagentStoppedCut(ctx, verifier, ref, cut, writers, m.FirstInput.Sequence, m.FirstInput.RequestID, origin, pageCheck, inputs); err != nil {
					return err
				}
			}
			return nil
		}()
		if err := errors.Join(readErr, store.Close(context.WithoutCancel(ctx))); err != nil {
			return err
		}
	}
	if _, err := readArchivedSnajpagentStop(ctx, scope.UserStateRoot, archiveCommunicationRef(sample), sample.Journal, continuity, pageCheck); err != nil {
		return err
	}

	current, err := observeSnajpagentArchiveStopped(ctx, host, target, finalCheck)
	if err != nil || current != cut {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return finalCheck(ctx)
}

// Lifecycle commands already selected the exact writer. The History viewer
// runs from the profile and can also read archives from its paired writers.
func (s *Server) checkStoppedTeamWriter(ctx context.Context, app string, coldRead bool) error {
	if !coldRead && app != s.config.PackageRoot {
		return sessionlaunch.ErrHeld
	}
	return s.requireSnajpagentWriter(ctx, app)
}

func verifySnajpagentArchivedCohortTracking(scope SnajpagentReceiptScope, options SnajpagentArchivePreflightOptions,
	record SnajpagentArchiveRecord, tracking *session.Summary, receipt snajpagentCreationReceipt, active, sensitive bool,
) error {
	if active || !matchesSnajpagentArchivedTracking(tracking, receipt, record.OperationID) ||
		!matchesSnajpagentMovedArchivePrivacy(scope, options, sensitive, !active) {
		return sessionlaunch.ErrHeld
	}
	var finalized string
	if options.Operation == "archive" && options.ArchivedFrom == "" {
		// The paired operation must finish this proof before publishing its
		// terminal receipt. Its reconciled journal supplies the timestamp.
		if options.OperationID != record.OperationID || options.InProgressFinalizedAt == "" {
			return sessionlaunch.ErrHeld
		}
		finalized = options.InProgressFinalizedAt
	} else {
		_, at, err := readSnajpagentArchivedRecord(scope, record.OperationID)
		if err != nil {
			return sessionlaunch.ErrHeld
		}
		finalized = at
	}
	if tracking.FinalizedAt != finalized {
		return sessionlaunch.ErrHeld
	}
	return nil
}

// Hold the same cohort exclusion across the current observation, optional
// acknowledgement, and the stopped proof. A successful Stop acknowledgement
// stays authoritative through local proof failure in this command.
func stopSnajpagentArchiveCohortHost(ctx context.Context, host snajpagentArchiveDrainHost, retained sessionlifecycle.Retained,
	target sessionlifecycle.StopTarget, running hostcontroller.HostObservation, active, fresh bool,
	check func(context.Context) error,
) (hostcontroller.HostObservation, error) {
	if !active {
		return observeSnajpagentArchiveStopped(ctx, host, target, check)
	}
	if ctx.Err() != nil || check(ctx) != nil {
		return hostcontroller.HostObservation{}, sessionlaunch.ErrHeld
	}
	observed, err := host.InspectCurrent(ctx, target.Invocation)
	if err != nil || observed.InvocationRef != target.Invocation || observed.ErrorCode != "" || check(ctx) != nil {
		return hostcontroller.HostObservation{}, errors.Join(err, sessionlaunch.ErrHeld)
	}
	if fresh && observed == running && observed.Outcome == hostcontroller.Running {
		if err := stopSnajpagentArchiveHost(ctx, host, retained, target); err == nil {
			return observeSnajpagentArchiveStopped(ctx, host, target, check)
		}
		observed, err = observeSnajpagentArchiveStopped(ctx, host, target, check)
		if err != nil {
			return hostcontroller.HostObservation{}, err
		}
	}
	if err := reconcileSnajpagentArchiveStop(ctx, host, retained, target, observed, check); err != nil {
		return hostcontroller.HostObservation{}, err
	}
	return observed, nil
}

func proveSnajpagentArchiveCohortFiles(ctx context.Context, record SnajpagentArchiveRecord,
	check func(context.Context) error,
) error {
	return proveSnajpagentArchiveCohortFilesWith(ctx, record, check, nil)
}

func proveSnajpagentArchiveCohortFilesWith(ctx context.Context, record SnajpagentArchiveRecord,
	check func(context.Context) error, verify func(int, *ownerlaunch.StoppedJournalPin) error,
) error {
	if record.Cohort == nil || check == nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	sample, c := record.LeadCut(), record.Cohort
	cuts := []ownerlaunch.StoppedJournalSnapshot{sample.Journal}
	for i := range c.Members {
		cuts = append(cuts, c.memberCut(i))
	}
	if c.RoomIRC != nil {
		members := []string{"lead"}
		for _, member := range c.Members {
			members = append(members, member.Worker.Worker.Member)
		}
		if err := verifySnajpagentCohortDirectories(filepath.Dir(sample.Socket), members); err != nil {
			return err
		}
	}
	pins := make([]*ownerlaunch.StoppedJournalPin, 0, len(cuts))
	defer func() {
		for _, pin := range pins {
			pin.Close()
		}
	}()
	for _, cut := range cuts {
		pin, err := ownerlaunch.OpenStoppedJournal(ctx, cut, func(ctx context.Context, selected ownerlaunch.StoppedJournalSnapshot) error {
			if selected != cut {
				return sessionlaunch.ErrHeld
			}
			return check(ctx)
		})
		if err != nil {
			return err
		}
		pins = append(pins, pin)
	}
	if verify != nil {
		for i, pin := range pins {
			if err := verify(i, pin); err != nil {
				return err
			}
		}
	}
	for _, pin := range pins {
		if err := pin.Recheck(ctx); err != nil {
			return err
		}
	}
	return check(ctx)
}

// The startup and Ready evidence names each worker request. Reopen its
// frozen launch to join the archive mode without consulting current enrollment.
func checkSnajpagentAuthBoundArchivedMembers(ctx context.Context, record SnajpagentArchiveRecord, roster teamruntime.SnajpagentRoster, authDirectory string) error {
	for i, member := range roster.Members {
		if err := ctx.Err(); err != nil {
			return err
		}
		seal := record.Cohort.Members[i]
		launch, err := supervisor.ReadWorkerLaunch(filepath.Dir(record.Sample.Socket), seal.Worker.Host,
			seal.Worker.Worker, seal.Sampled.Owner, seal.Sampled.Executable, authDirectory)
		if err != nil || launch.Predecessor != seal.Worker || !record.matchesProvider(launch.Request) ||
			!archivePeerLaunchMatches(member, launch.Request) || launch.Request.ConfigDigest != member.ConfigDigest ||
			launch.Request.HostContextSHA256 != seal.Startup.ContextSHA256 {
			return sessionlaunch.ErrHeld
		}
	}
	return nil
}

// The immutable Full roster accounts for every member directory. An
// unmatched directory could contain a staged or running native writer.
func verifySnajpagentCohortDirectories(instance string, members []string) error {
	root, err := openRetainedSnajpagentDirectory(instance, "members")
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	defer root.Close()
	entries, err := root.ReadDir(len(members) + 1)
	if err != nil || len(entries) != len(members) {
		return sessionlaunch.ErrHeld
	}
	want := make(map[string]bool, len(members))
	for _, name := range members {
		want[name] = true
	}
	for _, entry := range entries {
		if !entry.IsDir() || !want[entry.Name()] {
			return sessionlaunch.ErrHeld
		}
		delete(want, entry.Name())
	}
	return nil
}

func checkSnajpagentArchiveCohortAttempts(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody,
	team *snajpagentArchiveTeamRead, record SnajpagentArchiveRecord, check func(context.Context) error, files *snajpagentArchiveFiles,
	recovery SnajpagentReleasedRecoveryCheck, provider SnajpagentRecoveryWriterBoundaries,
) (result error) {
	sample := record.LeadCut()
	controller := snajpagentCommandContinuity(scope, sample.ReceiptSHA256, check, recovery)
	archive := record.resumeArchive()
	boundaries := snajpagentCommandBoundaries(provider, scope, sample.ReceiptSHA256, check)
	continuity, err := readSnajpagentCommandWriterIssuers(ctx, &controller, lead, &archive, boundaries)
	if err != nil {
		return err
	}
	if err := checkSnajpagentArchiveDeliveries(ctx, scope, sample, check, files, true, continuity); err != nil {
		return err
	}
	store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, check)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	communications, err := communication.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return err
	}
	ref := archiveCommunicationRef(sample)
	cut, err := communications.ReadSnajpagentLifecycle(ctx, ref)
	if err != nil || cut.Active || cut.Digest != sample.CommunicationSHA256 {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	issuer := lead
	issuer.Binding = team.original
	comm, err := readArchiveCommunication(ctx, store, cut, ref, issuer, lead.Binding.Revision, continuity)
	if err != nil || !comm.settledAt(sample.Journal.Sequence) {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	caller := (&SnajpagentTeamScope{Custody: lead}).leadCaller()
	fork, err := readWholeForkForCustody(scope, lead, sample.ReceiptSHA256)
	if err != nil {
		return err
	}
	return checkArchiveTeamAttemptCut(ctx, store, team.roster, caller, record, &archiveTeamContinuity{
		controller: &controller, lead: lead, proof: continuity, fork: fork, boundaries: boundaries})
}

type archiveTeamContinuity struct {
	boundaries sessionlaunch.ReadRecoveryWriterBoundaries
	controller *sessionlaunch.Controller
	lead       sessionlaunch.LeadCustody
	proof      sessionlaunch.WriterContinuity
	fork       *snajpagentWholeForkRequest
}

func checkArchiveTeamAttemptCut(ctx context.Context, store *inputdelivery.ManagedStore, roster teamruntime.SnajpagentRoster,
	caller teamruntime.SnajpagentTeamCaller, record SnajpagentArchiveRecord, sources ...*archiveTeamContinuity,
) error {
	if record.Cohort == nil || len(roster.Members) != len(record.Cohort.Members) ||
		!record.Cohort.matchesTerminalRoster(roster) {
		return sessionlaunch.ErrHeld
	}
	sample := record.LeadCut()
	var source *archiveTeamContinuity
	var chain []sessionlaunch.WriterContinuity
	var from sessionlaunch.ManagedResumeArchive
	if len(sources) == 1 && sources[0] != nil {
		source = sources[0]
		chain = append(chain, source.proof)
		from = record.resumeArchive()
	}
	if source == nil && record.CompletedResume != nil {
		return sessionlaunch.ErrHeld
	}
	roles := make(map[string]teamruntime.SnajpagentLifecycleMember, len(roster.Members))
	for i, m := range roster.Members {
		original, err := teamruntime.ReadSnajpagentReadyMember(ctx, store, roster.Scope(), m)
		if err != nil {
			return err
		}
		ready := original
		var proof sessionlaunch.WriterContinuity
		if source != nil {
			_, ready, proof, err = readSnajpagentCommandMember(ctx, source.controller, store, roster, source.lead, m, &from, source.fork, source.boundaries)
			if err != nil {
				return err
			}
		}
		seal := record.Cohort.Members[i]
		if err != nil || ready.WorkerRef != seal.Worker.Worker || ready.Worker.Owner != seal.Sampled.Owner ||
			!seal.matchesOrigin(ready.FirstInput, ready.Startup) || inputdelivery.Digest(ready) != seal.ReadySHA256 {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
		roles[m.Selection.Address] = teamruntime.SnajpagentLifecycleMember{
			Member: m, Original: original, Ready: ready, Continuity: proof, Cut: record.Cohort.memberCut(i).Sequence,
		}
	}
	plan, err := readArchiveTeamAttempts(ctx, store, roster, caller, sample.Journal, sample.InitialRequestID, sample.ControlGroup, roles, sample.ReceiptSHA256, nil, chain...)
	if err != nil || plan.Digest != record.Cohort.AttemptsSHA256 || len(plan.retire) > 0 {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return ctx.Err()
}
