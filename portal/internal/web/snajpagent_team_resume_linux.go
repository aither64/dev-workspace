//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

// checkSnajpagentLeadResumeIRC admits the inert descriptor on the already
// issued lead replacement. Its original lifecycle caller owns runtime EX.
func checkSnajpagentLeadResumeIRC(ctx context.Context, config SnajpagentTeamConfig, transition *os.File,
	host supervisor.Observation, request supervisor.WorkerRequest,
) error {
	scope := config.Scope
	scope.Slug = host.Descriptor.Slug
	if !scope.valid() || config.Check == nil || request.Member != "lead" || request.ManagedResume.IsZero() || !request.IRCControl ||
		host.Descriptor.ReplacesRequestID == "" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	journal, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug)
	if err == nil && journal == nil && request.ManagedResume.Owner.BootID != host.BootID {
		_, err := admitSnajpagentColdWorker(ctx, config, transition, host, request, nil)
		return err
	}
	if err != nil || journal == nil || journal.Operation != "revive" || journal.Phase != "runtime_starting" || journal.ManagedRevive == nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if record, _, err := readSnajpagentArchivedRecord(scope, journal.ManagedRevive.ArchiveOperation); err != nil {
		return err
	} else if record.Cohort != nil {
		_, err := admitSnajpagentCohortResume(ctx, config, transition, host, request, nil)
		return err
	}
	runtimePath := filepath.Join(config.AuthorityDir, scope.Slug+".lock")
	runtime, err := os.OpenFile(runtimePath, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	defer runtime.Close()
	roster := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "codex-teams", scope.Workspace), scope.Slug+".json")
	check := func(ctx context.Context) error {
		if ctx.Err() != nil || !sameSnajpagentHistoryLock(runtime, runtimePath) ||
			!errors.Is(unix.Flock(int(runtime.Fd()), unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK) ||
			config.Check(ctx, transition, true) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		current, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug)
		if err != nil || current == nil || current.JournalID != journal.JournalID || current.Evidence != journal.Evidence ||
			current.Operation != journal.Operation || current.Phase != journal.Phase ||
			session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		if _, err := os.Lstat(roster); !errors.Is(err, os.ErrNotExist) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		if request.NativeDirect && (config.CheckDirectProviderMenu == nil || config.CheckDirectProviderMenu(ctx) != nil) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return ctx.Err()
	}
	if check(ctx) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	archive, _, err := readSnajpagentArchivedRecord(scope, journal.ManagedRevive.ArchiveOperation)
	if err != nil || archive.Phase != "drained" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	digest, err := snajpagentArchiveDigest(archive)
	cut, cutErr := snajpagentManagedResumeCut(archive, request)
	if err != nil || cutErr != nil || digest != journal.ManagedRevive.ArchiveSHA256 || request.ManagedResume.Cut != cut ||
		archive.Sample.Owner != request.ManagedResume.Owner || archive.Sample.Worker != request.ManagedResume.Predecessor {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	sample := archive.Sample
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || check(ctx) != nil {
			return SnajpagentReceiptAdmission{}, teamruntime.ErrSnajpagentTeamHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		return SnajpagentReceiptAdmission{DeletionHistorySHA256: epoch,
			ExpectedReceiptID: sample.ReceiptID, ExpectedReceiptSHA256: sample.ReceiptSHA256}, err
	}
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := bindings.LoadRetained(scope.Slug)
	if err != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	predecessor, err := openSnajpagentReadyLead(ctx, scope, binding, admit, true)
	if err == nil {
		predecessor, err = openSnajpagentArchivedPredecessor(ctx, scope, predecessor, archive)
	}
	if err != nil || !config.admitsAdoptedUpdate(predecessor) || !predecessor.Spec.Worker.IRCControl || predecessor.Owner != sample.Owner ||
		predecessor.Worker != sample.Worker.Worker || predecessor.Input.RequestID != sample.InitialRequestID ||
		predecessor.Input.Sequence != sample.InitialSequence {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	controller := snajpagentContinuityController(scope)
	controller.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
		if ref != sample.Target.Session || id != sample.ReceiptID {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return check(ctx)
	}
	progress, found, err := controller.InspectManagedResume(ctx, predecessor, journal.JournalID,
		sessionlaunch.ManagedResumeLink{ArchiveOperation: archive.OperationID, ArchiveSHA256: journal.ManagedRevive.ArchiveSHA256})
	ref, refErr := supervisor.LeadStageRef(host, request)
	if err != nil || refErr != nil || !found || progress.Phase != sessionlaunch.WorkerIssued || progress.Supervisor != host ||
		progress.Worker != ref || progress.Request.Spec.Worker != request || progress.Request.Spec.Descriptor != host.Descriptor {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return check(ctx)
}

// admitSnajpagentCohortResume borrows the runtime exclusion of the existing
// Revive command. It accepts only the staged and synced successor request.
func admitSnajpagentCohortResume(ctx context.Context, config SnajpagentTeamConfig, transition *os.File, host supervisor.Observation,
	request supervisor.WorkerRequest, wire *supervisor.WorkerWireRequest,
) (proof supervisor.MemberLaunchAdmission, result error) {
	scope := config.Scope
	scope.Slug = host.Descriptor.Slug
	if !scope.valid() || transition == nil || config.Check == nil || !config.Catalog.FullExecutionAccess() ||
		request.Action != supervisor.WorkerResume || request.ManagedResume.IsZero() || host.Descriptor.ReplacesRequestID == "" {
		return proof, teamruntime.ErrSnajpagentTeamHeld
	}
	progress, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug)
	if err != nil || progress == nil || progress.Operation != "revive" || progress.Phase != "runtime_starting" || progress.ManagedRevive == nil {
		return proof, teamruntime.ErrSnajpagentTeamHeld
	}
	record, _, err := readSnajpagentArchivedRecord(scope, progress.ManagedRevive.ArchiveOperation)
	if err != nil || record.Cohort == nil || record.Phase != "drained" {
		return proof, teamruntime.ErrSnajpagentTeamHeld
	}
	archiveSHA, err := snajpagentArchiveDigest(record)
	if err != nil || archiveSHA != progress.ManagedRevive.ArchiveSHA256 {
		return proof, teamruntime.ErrSnajpagentTeamHeld
	}
	runtimePath := filepath.Join(config.AuthorityDir, scope.Slug+".lock")
	runtime, err := os.OpenFile(runtimePath, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return proof, err
	}
	release := func() { _ = runtime.Close() }
	defer func() {
		if result != nil {
			release()
		}
	}()
	directEffect := request.NativeDirect && (wire == nil || wire.Operation == supervisor.WorkerWireResume)
	check := func(ctx context.Context) error {
		if ctx.Err() != nil || !sameSnajpagentHistoryLock(runtime, runtimePath) ||
			!errors.Is(unix.Flock(int(runtime.Fd()), unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK) || config.Check(ctx, transition, true) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		current, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug)
		if err != nil || current == nil || current.JournalID != progress.JournalID || current.Evidence != progress.Evidence ||
			current.Operation != progress.Operation || current.Phase != progress.Phase ||
			session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		if directEffect && (config.CheckDirectProviderMenu == nil || config.CheckDirectProviderMenu(ctx) != nil) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return ctx.Err()
	}
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil || check(ctx) != nil {
		return proof, teamruntime.ErrSnajpagentTeamHeld
	}
	unlock, err := teams.LockOperationShared(ctx, scope.Slug)
	if err != nil {
		return proof, err
	}
	release = func() { unlock(); _ = runtime.Close() }
	roster, err := teams.LoadSnajpagent(scope.Slug)
	c := record.Cohort
	if err != nil || len(roster.Members) != len(c.Members) ||
		c.Final == nil && inputdelivery.Digest(roster) != c.RosterSHA256 ||
		c.Final != nil && (inputdelivery.Digest(roster) != c.Final.RosterSHA256 || !c.matchesRevokedRoster(roster)) {
		return proof, teamruntime.ErrSnajpagentTeamHeld
	}
	sample := record.LeadCut()
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || check(ctx) != nil {
			return SnajpagentReceiptAdmission{}, teamruntime.ErrSnajpagentTeamHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		return SnajpagentReceiptAdmission{DeletionHistorySHA256: epoch,
			ExpectedReceiptID: sample.ReceiptID, ExpectedReceiptSHA256: sample.ReceiptSHA256}, err
	}
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := bindings.LoadRetained(scope.Slug)
	if err != nil || inputdelivery.Digest(binding) != sample.Target.BindingDigest {
		return proof, teamruntime.ErrSnajpagentTeamHeld
	}
	verify := func(ctx context.Context, original, current session.BackendBinding) error {
		retained, err := teams.LoadSnajpagent(scope.Slug)
		if err != nil || !reflect.DeepEqual(retained, roster) || roster.VerifyBinding(original, current) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return check(ctx)
	}
	predecessor, err := openSnajpagentLeadCustody(ctx, scope, binding, admit, true, verify, snajpagentCreationReceipt.hasInitialInput)
	if err == nil {
		predecessor, err = openSnajpagentArchivedPredecessor(ctx, scope, predecessor, record)
	}
	if err != nil || !config.admitsAdoptedUpdate(predecessor) || inputdelivery.Digest(predecessor) != sample.ReadySHA256 || predecessor.Owner != sample.Owner ||
		predecessor.Supervisor != sample.Worker.Host || predecessor.Worker != sample.Worker.Worker ||
		!record.matchesProvider(predecessor.Spec.Worker) || !record.matchesProvider(request) {
		return proof, teamruntime.ErrSnajpagentTeamHeld
	}
	controller := snajpagentContinuityController(scope)
	controller.ResumeTeam = &sessionlaunch.ManagedResumeTeamAdmission{Binding: verify}
	controller.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
		if ref != sample.Target.Session || id != sample.ReceiptID {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return check(ctx)
	}
	inspect := func(ctx context.Context) (sessionlaunch.ManagedResumeProgress, error) {
		current, found, err := controller.InspectManagedResume(ctx, predecessor, progress.JournalID,
			sessionlaunch.ManagedResumeLink{ArchiveOperation: record.OperationID, ArchiveSHA256: progress.ManagedRevive.ArchiveSHA256})
		if err != nil || !found || current.Supervisor != host || current.Request.Spec.Descriptor != host.Descriptor || current.Request.Cohort == nil ||
			current.Request.Cohort.BindingSHA256 != sample.Target.BindingDigest || current.Request.Cohort.RosterSHA256 != inputdelivery.Digest(roster) {
			return sessionlaunch.ManagedResumeProgress{}, teamruntime.ErrSnajpagentTeamHeld
		}
		return current, nil
	}
	current, err := inspect(ctx)
	if err != nil {
		return proof, err
	}
	if request.Member == "lead" {
		cut, err := snajpagentManagedResumeCut(record, request)
		if wire != nil || err != nil || current.Phase != sessionlaunch.WorkerIssued || current.Request.Spec.Worker != request ||
			request.ManagedResume.Cut != cut || request.ManagedResume.Predecessor != sample.Worker || request.ManagedResume.Owner != sample.Owner ||
			!predecessor.Spec.Worker.IRCControl || !request.IRCControl {
			return proof, teamruntime.ErrSnajpagentTeamHeld
		}
		release()
		return proof, nil
	}
	if record.authBound() {
		if _, err := snajpagentManagedResumeCut(record, predecessor.Spec.Worker); err != nil {
			return proof, err
		}
	}
	if current.Phase != sessionlaunch.LeadProved && (wire == nil || wire.Operation != supervisor.WorkerWireInspect || current.Phase != sessionlaunch.Ready) ||
		current.Owner == (ownerlaunch.Owner{}) || len(current.Members) > len(roster.Members) {
		return proof, teamruntime.ErrSnajpagentTeamHeld
	}
	for i, m := range roster.Members {
		if m.Selection.Address != request.Member {
			continue
		}
		if i >= len(current.Members) || i >= len(current.Request.Cohort.Members) || m.Ready == nil {
			return proof, teamruntime.ErrSnajpagentTeamHeld
		}
		seal, staged := c.Members[i], current.Request.Cohort.Members[i]
		cut, cutErr := snajpagentResumeJournalCut(c.memberCut(i), seal.Receipt.Proof)
		ref, refErr := supervisor.MemberStageRef(host, request)
		if cutErr != nil || request.ManagedResume.Cut != cut || refErr != nil || ref != current.Members[i] || staged.Request != request || !seal.matchesOrigin(staged.FirstInput, staged.Startup) ||
			request.ManagedResume.Predecessor != seal.Worker || request.ManagedResume.Owner != seal.Sampled.Owner ||
			request.ManagedResume.ReadySHA256 != seal.ReadySHA256 || !request.IRCControl || request.ConfigDigest != m.ConfigDigest ||
			!archivePeerLaunchMatches(m, request) || m.CatalogDigest != config.Catalog.CatalogDigest || m.ExecutionAccess != "full_access" ||
			wire != nil && (wire.Worker != ref || wire.Host != host.WorkerHost() ||
				wire.Operation != supervisor.WorkerWireResume && wire.Operation != supervisor.WorkerWireInspect) {
			return proof, teamruntime.ErrSnajpagentTeamHeld
		}
		store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, check)
		if err != nil {
			return proof, err
		}
		ready, readyErr := teamruntime.CurrentSnajpagentReadyMember(ctx, store, roster.Scope(), m, predecessor)
		closeErr := store.Close(context.WithoutCancel(ctx))
		if readyErr != nil || closeErr != nil || ready.WorkerRef != seal.Worker.Worker || ready.Worker.Owner != seal.Sampled.Owner ||
			!seal.matchesOrigin(ready.FirstInput, ready.Startup) || inputdelivery.Digest(ready) != seal.ReadySHA256 || check(ctx) != nil {
			return proof, teamruntime.ErrSnajpagentTeamHeld
		}
		if wire == nil {
			release()
			return proof, nil
		}
		proof = supervisor.MemberLaunchAdmission{LeadRef: current.Worker, Lead: supervisor.WorkerReceipt{RequestID: current.Worker.RequestID,
			State: supervisor.WorkerReady, Owner: current.Owner, PreviousOwner: sample.Owner}, Instructions: m.Selection.Instructions, ContextSHA256: m.HostContextSHA256,
			Release: release, Check: func(ctx context.Context) error {
				again, err := inspect(ctx)
				if err != nil || !reflect.DeepEqual(again, current) {
					return teamruntime.ErrSnajpagentTeamHeld
				}
				return check(ctx)
			}}
		return proof, proof.Check(ctx)
	}
	return proof, teamruntime.ErrSnajpagentTeamHeld
}
