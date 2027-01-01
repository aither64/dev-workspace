//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

func (s *Server) admitSnajpagentLeadTeam(ctx context.Context, scope SnajpagentReceiptScope,
	binding session.BackendBinding, waitForTeam bool, loadRoom snajpagentRoomLandingLoad,
) (func(), sessionlaunch.TeamBindingRead, *teamruntime.SnajpagentRoster, error) {
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return nil, nil, nil, err
	}
	lock := teams.TryLockOperationShared
	lockContext := ctx
	if waitForTeam {
		budget := 200 * time.Millisecond
		if plain, _ := ctx.Value(snajpagentWebPlainSendKey{}).(bool); plain {
			budget = snajpagentSnapshotTimeout
		}
		var cancel context.CancelFunc
		lockContext, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
		lock = teams.LockOperationShared
	}
	unlock, err := lock(lockContext, scope.Slug)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, nil, errSnajpagentHistoryBusy
		}
		return nil, nil, nil, err
	}
	var roomRoster *teamruntime.SnajpagentRoster
	if loadRoom != nil && s.snajpagentTeamPackageAvailable() {
		roomRoster, err = loadRoom(ctx, teams, binding)
		if err != nil {
			unlock()
			return nil, nil, nil, err
		}
	}
	var roster teamruntime.SnajpagentRoster
	if roomRoster != nil {
		// The paired loader validates the Room record. Verify the rest
		// of that exact snapshot against both saved bindings below.
		if prior, ok := roomRoster.BeforeRoomPublication(binding.Revision); ok {
			// Project only the last committed roster for this read. The
			// binding check below still verifies every conversation.
			roomRoster = prior
		}
		roster = *roomRoster
		roster.RoomIRC = nil
	} else {
		roster, err = teams.LoadSnajpagent(scope.Slug)
		if errors.Is(err, os.ErrNotExist) && binding.Revision == 3 && len(binding.Conversations) == 1 {
			return unlock, nil, nil, nil
		}
	}
	if err != nil || !s.snajpagentTeamPackageAvailable() || s.config.SnajpagentNew.CheckTeam(ctx) != nil {
		unlock()
		return nil, nil, nil, sessionlaunch.ErrHeld
	}
	return unlock, func(ctx context.Context, original, current session.BackendBinding) error {
		if !reflect.DeepEqual(current, binding) || s.config.SnajpagentNew.CheckTeam(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return roster.VerifyBinding(original, current)
	}, roomRoster, nil
}

type SnajpagentTeamConfig struct {
	Scope                       SnajpagentReceiptScope
	PackageRoot                 string
	HostStateRoot               string
	AuthorityDir                string
	Catalog                     *agentteams.Catalog
	Check                       func(context.Context, *os.File, bool) error
	CheckWriterPackage          func(context.Context, string) error
	CheckReleasedRecovery       SnajpagentReleasedRecoveryCheck
	CheckRecoveryCommandPackage func(context.Context, string) error
	RecoveryWriterBoundaries    SnajpagentRecoveryWriterBoundaries
	CheckGoalPolicy             func(context.Context) error
	CheckDirectProviderMenu     func(context.Context) error
	// Select only a separately qualified Room recovery launcher and readers.
	CheckRoomRecoveryPackage   func(context.Context, string) (bool, error)
	RoomRecoveryAuthDirectory  string
	OpenRoomRecoveryEnrollment func(context.Context) (*SnajpagentEnrollmentPin, error)
	checkRoomRecovery          snajpagentRoomRecoveryProof
	IRCWatchPaths              []IRCAuthorityPath
	requireSavedFullRoster     bool
	historyRead                bool
	roomOperator               bool
	liveRoomGeneration         string
	liveRoomRecovery           *SnajpagentNewServices
	reportDuringUpdateGrace    bool
	// CheckIRCRoomWatch can only withdraw an armed Full Room. It does not
	// establish the transition lock ownership required by Check.
	CheckIRCRoomWatch func(context.Context, *os.File) error
	// OpenRecovery selects the exact administrative successor independently of
	// the inbound wire. A known recovery without its current proof must hold.
	OpenRecovery func(context.Context, supervisor.Observation) (SnajpagentRecoverySupervisorProof, bool, error)
	// ReleasedColdSupervisor is selected structurally by the installed command.
	// The private launch proof still needs current locks and the exact issue.
	ReleasedColdSupervisor bool
	// OrdinaryUpdateSource is the measured source app for a detached successor.
	// Its existing worker and Room admissions must prove this exact lineage.
	OrdinaryUpdateSource string
}

func (c SnajpagentTeamConfig) admitsAdoptedUpdate(lead sessionlaunch.LeadCustody) bool {
	if c.OrdinaryUpdateSource == "" {
		return true
	}
	update, ok := lead.AdoptedUpdate()
	return ok && update.SourceApp == c.OrdinaryUpdateSource && update.TargetApp == c.PackageRoot
}

func (c SnajpagentTeamConfig) checkWriterPackage(ctx context.Context, app string) error {
	if c.CheckWriterPackage != nil {
		return c.CheckWriterPackage(ctx, app)
	}
	if app != c.PackageRoot {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return ctx.Err()
}

func (c SnajpagentTeamConfig) ircWatchPathNames() []string {
	paths := make([]string, len(c.IRCWatchPaths))
	for i, entry := range c.IRCWatchPaths {
		paths[i] = entry.Path
	}
	return paths
}

// SnajpagentTeamScope keeps the exact current Team and receipt under the
// registered transition, runtime and Team locks through use.
type SnajpagentTeamScope struct {
	roomPrefixRevision uint64
	config             SnajpagentTeamConfig
	transition         *os.File
	borrowedTransition bool
	runtime            *os.File
	release            func()
	teams              *teamruntime.Store
	bindings           session.BackendBindingStore
	store              *inputdelivery.ManagedStore
	roomEnrollment     *SnajpagentEnrollmentPin
	journalRoom        bool
	Roster             *teamruntime.SnajpagentRoster
	Original           session.BackendBinding
	Custody            sessionlaunch.LeadCustody
	admit              SnajpagentReceiptAdmit
	admitReceipt       SnajpagentReceiptAdmit
	recovery           SnajpagentRecoveryPackages
	write              bool
	partialReady       *teamruntime.SnajpagentRoster
	partialPeerAdd     bool
	reportGrace        snajpagentUpdateReportGrace
}

// Only classify waits at the lock sites. A deadline from a later authority
// check is not evidence that the scoped transcript can be retained.
func (config SnajpagentTeamConfig) lockError(err error) error {
	if config.historyRead && (errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, context.DeadlineExceeded)) {
		return errSnajpagentHistoryBusy
	}
	return err
}

// OpenSnajpagentTeamScope opens an independently qualified Team operation.
// The only exception to the full roster/binding join is retry of the same
// roster-first Add. No delivery or reader calls this with an Add ID.
func OpenSnajpagentTeamScope(ctx context.Context, config SnajpagentTeamConfig, write, exclusive bool, addID string, assignment *teamruntime.SnajpagentTeamAssignment) (_ *SnajpagentTeamScope, resultErr error) {
	return openSnajpagentTeamScope(ctx, config, write, exclusive, addID, assignment, "")
}

func openSnajpagentTeamScope(ctx context.Context, config SnajpagentTeamConfig, write, exclusive bool, addID string,
	assignment *teamruntime.SnajpagentTeamAssignment, startupAddress string,
) (_ *SnajpagentTeamScope, resultErr error) {
	scope := config.Scope
	if !scope.valid() || config.Check == nil || !config.Catalog.FullExecutionAccess() ||
		config.PackageRoot == "" || config.HostStateRoot == "" || config.AuthorityDir == "" || config.reportDuringUpdateGrace {
		return nil, teamruntime.ErrSnajpagentTeamUnavailable
	}
	transitionPath := filepath.Join(scope.UserStateRoot, "transition.lock")
	transition, err := os.OpenFile(transitionPath, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = transition.Close()
		}
	}()
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		return nil, config.lockError(err)
	}
	lockRuntime := session.LockExistingRuntimeSharedContext
	if exclusive {
		lockRuntime = session.LockRuntimeExclusiveContext
	}
	lock, err := lockRuntime(ctx, config.AuthorityDir, scope.Slug)
	if err != nil {
		return nil, config.lockError(err)
	}
	defer lock.Close()
	operation, err := openSnajpagentTeamScopeLocked(ctx, config, transition, lock, write, exclusive, addID, assignment, startupAddress)
	if err == nil {
		operation.borrowedTransition = false
		keep = true
	}
	return operation, err
}

// OpenSnajpagentTeamScopeBorrowed uses transition and runtime SH already
// owned by a synchronous caller. Only the duplicate runtime FD and Team
// guard belong to the result. It cannot enter Add or partial Ready recovery.
func OpenSnajpagentTeamScopeBorrowed(ctx context.Context, config SnajpagentTeamConfig, transition *os.File,
	runtime *session.RuntimeLock,
) (*SnajpagentTeamScope, error) {
	return openSnajpagentTeamScopeLocked(ctx, config, transition, runtime, false, false, "", nil, "")
}

func openSnajpagentTeamScopeLocked(ctx context.Context, config SnajpagentTeamConfig, transition *os.File,
	lock *session.RuntimeLock, write, exclusive bool, addID string, assignment *teamruntime.SnajpagentTeamAssignment, startupAddress string,
) (_ *SnajpagentTeamScope, resultErr error) {
	scope := config.Scope
	if !scope.valid() || config.Check == nil || !config.Catalog.FullExecutionAccess() ||
		config.PackageRoot == "" || config.HostStateRoot == "" || config.AuthorityDir == "" || transition == nil || lock == nil ||
		config.reportDuringUpdateGrace && (write || exclusive || addID != "" || assignment != nil || startupAddress != "") {
		return nil, teamruntime.ErrSnajpagentTeamUnavailable
	}
	file, err := lock.DuplicateForChild()
	if err != nil {
		return nil, err
	}
	operation := &SnajpagentTeamScope{config: config, transition: transition, borrowedTransition: true, runtime: file, write: write}
	defer func() {
		if resultErr != nil {
			_ = operation.Close(ctx)
		}
	}()
	if err := operation.Check(ctx); err != nil {
		return nil, err
	}
	operation.teams, err = teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return nil, err
	}
	lockTeam := operation.teams.LockOperationShared
	if exclusive {
		lockTeam = operation.teams.LockOperation
	}
	operation.release, err = lockTeam(ctx, scope.Slug)
	if err != nil {
		return nil, config.lockError(err)
	}
	operation.bindings = session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := operation.bindings.LoadRetained(scope.Slug)
	if err != nil || binding.Backend != snajpagentNewBackend {
		return nil, teamruntime.ErrSnajpagentTeamHeld
	}
	epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
	if err != nil {
		return nil, err
	}
	frozen := SnajpagentReceiptAdmission{ExpectedReceiptID: binding.CreationReceiptID, DeletionHistorySHA256: epoch}
	admitWithCheck := func(ctx context.Context, requested SnajpagentReceiptScope, check func(context.Context) error) (SnajpagentReceiptAdmission, error) {
		if requested != scope {
			return SnajpagentReceiptAdmission{}, teamruntime.ErrSnajpagentTeamPolicy
		}
		if err := check(ctx); err != nil {
			return SnajpagentReceiptAdmission{}, err
		}
		current, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil || current != epoch {
			return SnajpagentReceiptAdmission{}, teamruntime.ErrSnajpagentTeamHeld
		}
		return frozen, nil
	}
	operation.admitReceipt = func(ctx context.Context, requested SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		return admitWithCheck(ctx, requested, operation.checkAuthority)
	}
	operation.admit = func(ctx context.Context, requested SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		return admitWithCheck(ctx, requested, operation.Check)
	}
	roster, err := operation.teams.LoadSnajpagent(scope.Slug)
	if err == nil {
		// An interrupted Add can leave the roster one write ahead. Only
		// existing IRC routes may use the last published prefix. Verify
		// it against the complete binding in verifyTeam as usual.
		if config.roomOperator && !exclusive && startupAddress == "" && addID == "" && assignment == nil {
			if prior, ok := roster.BeforeRoomPublication(binding.Revision); ok && prior != nil {
				roster = *prior
				operation.roomPrefixRevision = binding.Revision
			}
		}
		operation.Roster = &roster
		if config.liveRoomRecovery != nil && roster.RoomIRC != nil && config.liveRoomGeneration == roster.RoomIRC.Generation {
			operation.config = config.withReleasedRecovery(config.liveRoomRecovery)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	verifyTeam := func(_ context.Context, original, current session.BackendBinding) error {
		operation.Original = original
		if operation.Roster == nil {
			if current.Revision != original.Revision {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			return nil
		}
		if roster.VerifyBinding(original, current) == nil {
			return nil
		}
		if (exclusive && write || startupAddress != "") && addID != "" {
			if prior, ok := roster.BeforeLastAdd(addID); ok &&
				(prior == nil && current.Revision == original.Revision || prior != nil && prior.VerifyBinding(original, current) == nil) {
				operation.partialPeerAdd = startupAddress != ""
				return nil
			}
		}
		address := startupAddress
		if address == "" && exclusive && write && addID != "" && roster.RoomIRC != nil && len(roster.Members) > 0 {
			// A browser retry knows the UUID, but has no address until
			// the original Add is resolved under this lock.
			address = roster.Members[len(roster.Members)-1].Selection.Address
		}
		if address != "" {
			if prior, ok := roster.BeforeLastPeerReady(address, addID); ok &&
				prior.VerifyBinding(original, current) == nil {
				operation.partialReady = prior
				return nil
			}
		}
		if write && assignment != nil {
			if prior, ok := roster.BeforeLastReady(assignment.To, assignment.MessageID); ok &&
				prior.VerifyBinding(original, current) == nil {
				operation.partialReady = prior
				return nil
			}
		}
		return teamruntime.ErrSnajpagentTeamHeld
	}
	var creation snajpagentCreationReceipt
	qualifyReceipt := func(receipt snajpagentCreationReceipt) bool {
		creation = receipt
		return !config.requireSavedFullRoster || operation.Roster != nil && matchesSnajpagentFullLifecycleRoster(receipt, *operation.Roster)
	}
	startup := snajpagentForkPeerStartup{roster: operation.Roster, address: startupAddress, addID: addID}
	operation.Custody, _, err = openSnajpagentLeadCustodyWithResume(ctx, scope, binding, operation.admitReceipt, false,
		verifyTeam, qualifyReceipt, startup, operation.config.CheckReleasedRecovery)
	if err != nil {
		return nil, err
	}
	spec := operation.Custody.Spec
	if spec.WorkspaceUID != uint32(os.Geteuid()) ||
		spec.InstanceDirectory != filepath.Join(config.HostStateRoot, "instances", spec.Descriptor.InstanceID) ||
		spec.Worker.WorkingDirectory != filepath.Join(scope.Workspace, "work", scope.Slug) {
		return nil, teamruntime.ErrSnajpagentTeamHeld
	}
	if err := operation.checkAuthority(ctx); err != nil {
		return nil, err
	}
	operation.recovery, err = operation.checkCustodyPackage(ctx)
	if err != nil {
		return nil, err
	}
	operation.config.PackageRoot = spec.Descriptor.AppStorePath
	if _, adopted := operation.Custody.AdoptedUpdate(); adopted {
		operation.journalRoom = snajpagentUpdateRoomDisplay(spec.Worker, creation)
	}
	return operation, nil
}

func (s *SnajpagentTeamScope) Check(ctx context.Context) error {
	if err := s.checkAuthority(ctx); err != nil {
		return err
	}
	if s.Custody.Spec.Descriptor.AppStorePath != "" {
		packages, err := s.checkCustodyPackage(ctx)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(packages, s.recovery) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
	}
	return ctx.Err()
}

func (s *SnajpagentTeamScope) checkCustodyPackage(ctx context.Context) (SnajpagentRecoveryPackages, error) {
	if !s.config.admitsAdoptedUpdate(s.Custody) {
		return SnajpagentRecoveryPackages{}, teamruntime.ErrSnajpagentTeamHeld
	}
	return checkSnajpagentRetainedPackage(ctx, s.config.Scope, s.Custody, s.admitReceipt, s.config.CheckReleasedRecovery,
		s.config.checkWriterPackage, s.config.CheckRecoveryCommandPackage)
}

func (s *SnajpagentTeamScope) checkAuthority(ctx context.Context) error {
	scope := s.config.Scope
	if ctx.Err() != nil || !sameSnajpagentHistoryLock(s.transition, filepath.Join(scope.UserStateRoot, "transition.lock")) ||
		!sameSnajpagentHistoryLock(s.runtime, filepath.Join(s.config.AuthorityDir, scope.Slug+".lock")) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if err := s.config.Check(ctx, s.transition, s.write); err != nil {
		return err
	}
	if s.config.reportDuringUpdateGrace {
		if err := s.reportGrace.check(scope); err != nil {
			return err
		}
	} else if requireNoSnajpagentUpdate(scope) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if lifecycle, err := session.PendingLifecycle(scope.Workspace, scope.Slug); err != nil || lifecycle != "" ||
		session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return ctx.Err()
}

func (s *SnajpagentTeamScope) Delivery(ctx context.Context) (*inputdelivery.ManagedStore, error) {
	if s.store != nil {
		return s.store, s.Check(ctx)
	}
	if err := s.Check(ctx); err != nil {
		return nil, err
	}
	scope := s.config.Scope
	// Lock ownership is already established outside SQLite. Cleanup retains
	// that lease even if the request has been canceled or its grant withdrawn.
	store, err := inputdelivery.OpenProvisionedManaged(ctx, scope.UserStateRoot,
		inputdelivery.ManagedProvisionScope{WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, StoreVersion: 2},
		func(_ context.Context, run func() error) error { return run() })
	s.store = store
	return store, err
}

func (s *SnajpagentTeamScope) Close(ctx context.Context) error {
	var err error
	if s.roomEnrollment != nil {
		err = s.roomEnrollment.Close()
		s.roomEnrollment = nil
	}
	if s.store != nil {
		err = errors.Join(err, s.store.Close(context.WithoutCancel(ctx)))
		s.store = nil
	}
	if s.release != nil {
		s.release()
		s.release = nil
	}
	if s.runtime != nil {
		err = errors.Join(err, s.runtime.Close())
		s.runtime = nil
	}
	if s.transition != nil {
		if !s.borrowedTransition {
			err = errors.Join(err, s.transition.Close())
		}
		s.transition = nil
	}
	return err
}

func (s *SnajpagentTeamScope) lockForReady(ctx context.Context) error {
	s.release()
	s.release = nil
	if err := s.runtime.Close(); err != nil {
		s.runtime = nil
		return err
	}
	s.runtime = nil
	lock, err := session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, s.config.Scope.Slug)
	if err != nil {
		return err
	}
	defer lock.Close()
	s.runtime, err = lock.DuplicateForChild()
	if err != nil {
		return err
	}
	s.release, err = s.teams.LockOperation(ctx, s.config.Scope.Slug)
	if err != nil {
		return err
	}
	return s.Check(ctx)
}

func (s *Server) snajpagentTeamLifecycleControls(ctx context.Context, bindings session.BackendBindingStore, binding session.BackendBinding) bool {
	teams, err := teamruntime.NewStore(bindings.Root, bindings.Workspace)
	if err != nil || !s.snajpagentTeamPackageAvailable() {
		return false
	}
	roster, err := teams.LoadSnajpagent(binding.Slug)
	if err != nil {
		return false
	}
	for _, member := range roster.Members {
		if member.Ready == nil {
			return false
		}
	}
	lead, err := sessionlaunch.InspectRetained(ctx, bindings, binding.Slug,
		func(_ context.Context, original, current session.BackendBinding) error {
			return roster.VerifyBinding(original, current)
		})
	if err != nil || !reflect.DeepEqual(lead.Binding, binding) {
		return false
	}
	if lead.Phase == sessionlaunch.InputProved {
		return true
	}
	scope := SnajpagentReceiptScope{WorkspaceName: s.config.WorkspaceName, Workspace: bindings.Workspace,
		UserStateRoot: bindings.Root, Slug: binding.Slug}
	receipt, _, err := readSnajpagentLifecycleReceipt(scope)
	return err == nil && lead.Phase == sessionlaunch.ForkProved && receipt.ReceiptID == binding.CreationReceiptID &&
		receipt.Request.WholeFork != nil && matchesSnajpagentLeadCommitment(lead, receipt) &&
		matchesWholeForkBinding(receipt.Request.WholeFork, binding, true) && matchesSnajpagentFullLifecycleRoster(receipt, roster)
}
