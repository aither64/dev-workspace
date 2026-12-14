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
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// ProveSnajpagentCohortDrain joins the exact original stopped host to all
// stopped writer locks. When issue is true the caller has just rechecked the
// complete prepared cut. A stopped observation always skips the host effect.
func ProveSnajpagentCohortDrain(ctx context.Context, options SnajpagentArchivePreflightOptions,
	record SnajpagentArchiveRecord, issue bool,
) error {
	return proveSnajpagentCohortDrain(ctx, options, record, issue, false)
}

func proveSnajpagentCohortDrain(ctx context.Context, options SnajpagentArchivePreflightOptions,
	record SnajpagentArchiveRecord, issue, coldRead bool,
) error {
	config, installed := options.Config, options.Config.SnajpagentNew
	scope := SnajpagentReceiptScope{WorkspaceName: config.WorkspaceName, Workspace: config.Workspace,
		UserStateRoot: config.UserStateRoot, Slug: options.Slug}
	if !scope.valid() || ctx.Done() == nil || options.Check == nil || installed == nil || installed.CheckAuthority == nil ||
		installed.CheckTeam == nil || record.Cohort == nil ||
		!record.Valid(record.OperationID, scope.Workspace, scope.Slug) || record.Phase != "draining" && record.Phase != "drained" ||
		issue && (record.Phase != "draining" || options.ArchivedFrom != "" || coldRead) ||
		coldRead && (options.ArchivedFrom == "" || record.Phase != "drained") {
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
	team, release, err := openSnajpagentArchiveTeamRead(ctx, scope, binding)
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
	if err != nil || readErr != nil || planDigest(string(raw)) != sample.ReceiptSHA256 {
		return sessionlaunch.ErrHeld
	}
	if tracking.Archived {
		_, finalized, err := readSnajpagentArchivedRecord(scope, record.OperationID)
		if err != nil || !matchesSnajpagentArchivedTracking(tracking, receipt, record.OperationID) || tracking.FinalizedAt != finalized ||
			!matchesRetainedSnajpagentArchivedPrivacy(scope, facts.Sensitive) || issue {
			return sessionlaunch.ErrHeld
		}
	} else {
		projected := *tracking
		projected.Lifecycle = "active"
		if !matchesSnajpagentTracking(&projected, receipt, "ready") || !matchesRetainedSnajpagentPrivacy(scope, facts.Sensitive) ||
			tracking.ArchiveOperationID != "" && (tracking.ArchiveOperationID != record.OperationID ||
				tracking.FinalizedAt != options.InProgressFinalizedAt || issue) {
			return sessionlaunch.ErrHeld
		}
	}
	controller := sessionlaunch.Controller{Bindings: bindings}
	lead, err := controller.OpenOriginalTeamLead(ctx, facts.Creation, binding,
		func(ctx context.Context, _ sessionlaunch.CreationRef) error { _, err := admit(ctx, scope); return err },
		func(ctx context.Context, original, current session.BackendBinding) error {
			team.original = original
			return team.verify(ctx, original, current)
		})
	if err == nil {
		lead, err = openSnajpagentArchivedPredecessor(ctx, scope, lead, record)
	}
	if err != nil || lead.Phase != sessionlaunch.InputProved || lead.Owner != sample.Owner || lead.Worker != sample.Worker.Worker ||
		lead.Supervisor != sample.Worker.Host || inputdelivery.Digest(lead) != sample.ReadySHA256 ||
		lead.Input.RequestID != sample.InitialRequestID || lead.Input.Sequence != sample.InitialSequence ||
		lead.Spec.Descriptor.AppStorePath != config.PackageRoot {
		return sessionlaunch.ErrHeld
	}
	if !snajpagentArchiveOriginSupported(receipt, installed.ManagedSessionV1) ||
		verifySnajpagentLifecycleOrigin(scope, receipt, lead, team.original) != nil {
		return sessionlaunch.ErrHeld
	}
	retained := sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor, Invocation: lead.Running.InvocationRef}
	target, err := retained.Target()
	if err != nil || target != sample.Target || team.verify(ctx, team.original, binding) != nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if err := checkSnajpagentArchiveCohortAttempts(ctx, scope, lead, team, record, check); err != nil {
		return err
	}
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil || host.ValidateRequest(retained.Descriptor, target.Invocation.RequestRef) != nil || check(ctx) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	observe := func(ctx context.Context) (hostcontroller.HostObservation, error) {
		got, err := host.InspectCurrent(ctx, target.Invocation)
		if err != nil || got.InvocationRef != target.Invocation || got.ErrorCode != "" || check(ctx) != nil {
			return got, errors.Join(err, sessionlaunch.ErrHeld)
		}
		return got, nil
	}
	observed, err := observe(ctx)
	if err != nil {
		return err
	}
	if observed.Outcome == hostcontroller.Running && issue {
		if observed != lead.Running || check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		proof, err := (sessionlifecycle.Controller{Host: host}).Stop(ctx, retained, target)
		if err != nil || proof.Target() != target {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
		observed, err = observe(ctx)
	}
	if err != nil || observed.Outcome != hostcontroller.Stopped || observed.MainPID != 0 {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	if err := proveSnajpagentArchiveCohortFiles(ctx, record, check); err != nil {
		return err
	}

	continuity, err := loadSnajpagentLeadWriterContinuity(ctx, scope, lead, &record)
	if err != nil {
		return err
	}
	if !coldRead && installed.ManagedSessionV1 {
		pageCheck := func(ctx context.Context) error {
			current, err := observe(ctx)
			if err != nil || current != observed || team.verify(ctx, team.original, binding) != nil {
				return sessionlaunch.ErrHeld
			}
			return check(ctx)
		}
		if err := proveSnajpagentStoppedProtectedPage(ctx, archiveCommunicationRef(sample), sample.Journal, continuity,
			sample.InitialSequence, sample.InitialRequestID, nil, pageCheck); err != nil {
			return err
		}
		store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, pageCheck)
		if err != nil {
			return err
		}
		readErr := func() error {
			for i, m := range record.Cohort.Members {
				address := m.Worker.Worker.Member
				writers, err := readSnajpagentMemberContinuity(ctx, scope, lead, roster, store, address, &record)
				if err != nil {
					return err
				}
				ref := archiveCommunicationRef(sample)
				cut := record.Cohort.memberCut(i)
				ref.Member, ref.Incarnation, ref.NativeID = address, m.Worker.Worker.MemberIncarnation, cut.Owner.SessionID
				if err := proveSnajpagentStoppedProtectedPage(ctx, ref, cut, writers, m.FirstInput.Sequence, m.FirstInput.RequestID, nil, pageCheck); err != nil {
					return err
				}
			}
			return nil
		}()
		if err := errors.Join(readErr, store.Close(context.WithoutCancel(ctx))); err != nil {
			return err
		}
	}
	if _, err := readArchivedSnajpagentStop(ctx, scope.UserStateRoot, archiveCommunicationRef(sample), sample.Journal, continuity,
		func(ctx context.Context) error {
			current, err := observe(ctx)
			if err != nil || current != observed {
				return sessionlaunch.ErrHeld
			}
			return check(ctx)
		}); err != nil {
		return err
	}

	current, err := observe(ctx)
	if err != nil || current != observed || team.verify(ctx, team.original, binding) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return check(ctx)
}

func proveSnajpagentArchiveCohortFiles(ctx context.Context, record SnajpagentArchiveRecord,
	check func(context.Context) error,
) error {
	if record.Cohort == nil || check == nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	sample, c := record.LeadCut(), record.Cohort
	cuts := []ownerlaunch.StoppedJournalSnapshot{sample.Journal}
	for i := range c.Members {
		cuts = append(cuts, c.memberCut(i))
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
	for _, pin := range pins {
		if err := pin.Recheck(ctx); err != nil {
			return err
		}
	}
	return check(ctx)
}

func checkSnajpagentArchiveCohortAttempts(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody,
	team *snajpagentArchiveTeamRead, record SnajpagentArchiveRecord, check func(context.Context) error,
) (result error) {
	sample := record.LeadCut()
	controller := snajpagentContinuityReadController(scope)
	archive := record.resumeArchive()
	continuity, err := controller.ReadWriterContinuity(ctx, lead, &archive)
	if err != nil {
		return err
	}
	if err := checkSnajpagentArchiveDeliveries(ctx, scope, sample, check, continuity); err != nil {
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
	return checkArchiveTeamAttemptCut(ctx, store, team.roster, caller, record, &archiveTeamContinuity{controller: &controller, lead: lead, proof: continuity})
}

type archiveTeamContinuity struct {
	controller *sessionlaunch.Controller
	lead       sessionlaunch.LeadCustody
	proof      sessionlaunch.WriterContinuity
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
	if len(sources) == 1 && sources[0] != nil {
		source = sources[0]
		chain = append(chain, source.proof)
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
			ready, err = teamruntime.CurrentSnajpagentReadyMember(ctx, store, roster.Scope(), m, source.lead)
			if err != nil {
				return err
			}
			proof, err = resolveSnajpagentMemberContinuity(ctx, source.controller, source.lead, m, original, ready, &record)
			if err != nil {
				return err
			}
		}
		seal := record.Cohort.Members[i]
		if err != nil || ready.WorkerRef != seal.Worker.Worker || ready.Worker.Owner != seal.Sampled.Owner ||
			ready.FirstInput != seal.FirstInput || inputdelivery.Digest(ready) != seal.ReadySHA256 {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
		roles[m.Selection.Address] = teamruntime.SnajpagentLifecycleMember{
			Member: m, Original: original, Ready: ready, Continuity: proof, Cut: record.Cohort.memberCut(i).Sequence,
		}
	}
	plan, err := readArchiveTeamAttempts(ctx, store, roster, caller, sample.Journal, sample.InitialRequestID, sample.ControlGroup, roles, nil, chain...)
	if err != nil || plan.Digest != record.Cohort.AttemptsSHA256 || len(plan.retire) > 0 {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return ctx.Err()
}
