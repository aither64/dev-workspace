//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

// A supervisor request borrows the live lifecycle fence. The retained journal
// and worker receipts identify which operation may use that exclusion.
func withSnajpagentLifecycleRoom(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	wire supervisor.IRCWireRequest, write, requireRuntimeEX bool,
	run func(SnajpagentReceiptScope, func(context.Context) error) error,
) error {
	scope := config.Scope
	scope.Slug = host.Descriptor.Slug
	if !scope.valid() || config.Check == nil || host.Descriptor.Workspace != scope.Workspace ||
		host.Descriptor.AppStorePath != config.PackageRoot || wire.Version != 2 || wire.Host != host.WorkerHost() {
		return sessionlaunch.ErrHeld
	}
	transitionPath := filepath.Join(scope.UserStateRoot, "transition.lock")
	transition, err := os.OpenFile(transitionPath, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer transition.Close()
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		return err
	}
	runtimePath := filepath.Join(config.AuthorityDir, scope.Slug+".lock")
	runtime, err := os.OpenFile(runtimePath, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer runtime.Close()
	check := func(ctx context.Context) error {
		if ctx.Err() != nil || !sameSnajpagentHistoryLock(transition, transitionPath) ||
			!sameSnajpagentHistoryLock(runtime, runtimePath) ||
			requireRuntimeEX && !errors.Is(unix.Flock(int(runtime.Fd()), unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK) ||
			config.Check(ctx, transition, write) != nil {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	if err := check(ctx); err != nil {
		return err
	}
	return run(scope, check)
}

func admitSnajpagentLifecycleIRCRoomRelease(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	wire supervisor.IRCWireRequest, issue func(supervisor.IRCRoomGrant) error,
) error {
	if issue == nil || wire.Operation != supervisor.IRCRoomRelease {
		return sessionlaunch.ErrHeld
	}
	return withSnajpagentLifecycleRoom(ctx, config, host, wire, false, true, func(scope SnajpagentReceiptScope, authority func(context.Context) error) error {
		progress, record, err := readSnajpagentManagedDrain(scope.Workspace, scope.Slug)
		cohort := record.Cohort
		if err != nil || record.Phase != "quiescing" || cohort == nil || cohort.RoomIRC == nil || cohort.Final != nil ||
			cohort.ReleaseGeneration() != wire.Generation || record.Sample.Worker.Host != host ||
			!(progress.Operation == "archive" && progress.Phase == "prepared" || progress.Operation == "delete" && progress.Phase == "thread_retiring") {
			return sessionlaunch.ErrHeld
		}
		check := func(ctx context.Context) error {
			current, saved, err := readSnajpagentManagedDrain(scope.Workspace, scope.Slug)
			if err != nil || !reflect.DeepEqual(current, progress) || !reflect.DeepEqual(saved, record) {
				return sessionlaunch.ErrHeld
			}
			return authority(ctx)
		}
		verifyRecovery := config.CheckReleasedRecovery
		if progress.Operation == "archive" {
			verifyRecovery = nil // The legacy Archive grant has no sealed released-owner retirement authority.
		}
		store, roster, lead, unlock, err := openSnajpagentLifecycleRoomCohort(ctx, scope, record, check, verifyRecovery, true,
			func(r teamruntime.SnajpagentRoster) bool {
				return r.RoomIRC != nil && r.RoomIRC.State == "closing" && cohort.matchesRosterTransition(r)
			})
		if err != nil {
			return err
		}
		defer unlock()
		if lead.Supervisor != host || lead.Owner != record.Sample.Owner || lead.Worker != record.Sample.Worker.Worker ||
			inputdelivery.Digest(lead) != record.Sample.ReadySHA256 {
			return sessionlaunch.ErrHeld
		}
		grant, err := snajpagentLifecycleRoomOwners(ctx, scope, lead, roster, check, &record)
		if err != nil {
			return err
		}
		current, err := store.LoadSnajpagentRoomRecovery(scope.Slug)
		if err != nil || !reflect.DeepEqual(current, roster) || check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		grant.Endpoint = roster.RoomIRC.Endpoint
		if roster.RoomIRC.Recovery != nil {
			if config.checkRoomRecovery == nil || !bindSnajpagentRoomEpoch(roster, host, &grant) {
				return sessionlaunch.ErrHeld
			}
			if _, err := withdrawSnajpagentLifecycleRoom(ctx, store, roster, check); err != nil {
				return err
			}
		}
		return issue(grant)
	})
}

func openSnajpagentLifecycleRoomCohort(ctx context.Context, scope SnajpagentReceiptScope, record SnajpagentArchiveRecord,
	check func(context.Context) error, recovery SnajpagentReleasedRecoveryCheck, withdraw bool, allowed func(teamruntime.SnajpagentRoster) bool,
) (*teamruntime.Store, teamruntime.SnajpagentRoster, sessionlaunch.LeadCustody, func(), error) {
	fail := func() (*teamruntime.Store, teamruntime.SnajpagentRoster, sessionlaunch.LeadCustody, func(), error) {
		return nil, teamruntime.SnajpagentRoster{}, sessionlaunch.LeadCustody{}, nil, sessionlaunch.ErrHeld
	}
	store, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return fail()
	}
	lock := store.LockOperationShared
	load := store.LoadSnajpagent
	if withdraw {
		lock, load = store.LockOperation, store.LoadSnajpagentRoomRecovery
	}
	unlock, err := lock(ctx, scope.Slug)
	if err != nil {
		return fail()
	}
	r, err := load(scope.Slug)
	b, bindErr := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	if err != nil || bindErr != nil || !allowed(r) || b.Revision != record.Sample.Target.BindingRevision ||
		inputdelivery.Digest(b) != record.Sample.Target.BindingDigest {
		unlock()
		return fail()
	}
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || check(ctx) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		return SnajpagentReceiptAdmission{DeletionHistorySHA256: epoch, ExpectedReceiptID: record.Sample.ReceiptID,
			ExpectedReceiptSHA256: record.Sample.ReceiptSHA256}, err
	}
	lead, err := openSnajpagentCommandTeamLead(ctx, scope, b, admit, func(_ context.Context, original, current session.BackendBinding) error {
		return r.VerifyBinding(original, current)
	}, recovery)
	receipt, raw, receiptErr := readSnajpagentLifecycleReceipt(scope)
	if err != nil || receiptErr != nil || planDigest(string(raw)) != record.Sample.ReceiptSHA256 ||
		!matchesSnajpagentFullLifecycleRoster(receipt, r) || !matchesSnajpagentLeadCommitment(lead, receipt) ||
		!record.matchesReceiptProvider(receipt.Snajpagent) || !record.matchesProvider(lead.Spec.Worker) {
		unlock()
		return fail()
	}
	return store, r, lead, unlock, nil
}

func snajpagentLifecycleRoomOwners(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody,
	roster teamruntime.SnajpagentRoster, check func(context.Context) error, record *SnajpagentArchiveRecord,
) (_ supervisor.IRCRoomGrant, result error) {
	var zero supervisor.IRCRoomGrant
	store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, check)
	if err != nil {
		return zero, err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	var receiptSHA string
	if record != nil {
		receiptSHA = record.Sample.ReceiptSHA256
	}
	fork, err := readWholeForkForCustody(scope, lead, receiptSHA)
	if err != nil {
		return zero, err
	}
	if fork != nil {
		if err := verifyWholeForkCohort(ctx, store, lead, roster, fork); err != nil {
			return zero, err
		}
	}
	grant := supervisor.IRCRoomGrant{Endpoint: snajpagentTeamIRCEndpoint(roster), Owners: []supervisor.IRCRoomOwner{{Ref: lead.Worker, Owner: lead.Owner}}}
	for i, m := range roster.Members {
		ready, err := teamruntime.CurrentSnajpagentReadyMember(ctx, store, roster.Scope(), m, lead)
		if err != nil || ready.Startup == nil {
			return zero, sessionlaunch.ErrHeld
		}
		if record != nil {
			seal := record.Cohort.Members[i]
			if ready.WorkerRef != seal.Worker.Worker || ready.Worker.Owner != seal.Sampled.Owner ||
				!seal.matchesOrigin(ready.FirstInput, ready.Startup) || inputdelivery.Digest(ready) != seal.ReadySHA256 {
				return zero, sessionlaunch.ErrHeld
			}
		}
		grant.Owners = append(grant.Owners, supervisor.IRCRoomOwner{Ref: ready.WorkerRef, Owner: ready.Worker.Owner})
	}
	return grant, check(ctx)
}

func matchesSnajpagentFullLifecycleRoster(receipt snajpagentCreationReceipt, roster teamruntime.SnajpagentRoster) bool {
	team, err := receipt.Request.Team.withRoster(&roster)
	if err != nil || team == nil || receipt.Snajpagent.IRCControlVersion != 2 || len(team.Preset.Members) != len(roster.Members) || len(team.AddIDs) != len(roster.Members) ||
		receipt.ReceiptID != roster.RootCreationID || roster.IRC != nil {
		return false
	}
	for i, m := range roster.Members {
		if m.Selection != team.Preset.Members[i] || m.AddID != team.AddIDs[i] || m.Ready == nil ||
			m.Ready.Startup == nil || !m.Ready.Startup.Valid() || m.HostContextSHA256 != m.Ready.Startup.ContextSHA256 ||
			m.CatalogDigest != team.Preset.CatalogDigest {
			return false
		}
		if fork := receipt.Request.WholeFork; fork != nil {
			role := fork.role(m.Selection.Address)
			if role == nil || role.Ref.Child != m.Ready.SessionID || m.Ready.InputID != "" || m.PackageRoot != fork.DestinationApp {
				return false
			}
		}
	}
	return receipt.Request.WholeFork == nil || len(receipt.Request.WholeFork.Roles) == len(roster.Members)+1
}

// A retry with an installed successor grant still proves the same archived
// roster. Reconstruct only the generation field of the frozen roster.
func snajpagentRoomRevivePredecessor(record SnajpagentArchiveRecord, roster teamruntime.SnajpagentRoster) (teamruntime.SnajpagentRoster, bool) {
	c := record.Cohort
	if c == nil || c.RoomIRC == nil {
		return roster, c != nil && c.matchesTerminalRoster(roster)
	}
	saved := *c.RoomIRC
	saved.State = "revoked"
	original := roster
	original.RoomIRC = &saved
	return original, c.matchesTerminalRoster(original)
}

func admitSnajpagentLifecycleIRCRoomRevive(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	wire supervisor.IRCWireRequest, issue func(supervisor.IRCRoomGrant) error,
) error {
	if issue == nil || wire.Operation != supervisor.IRCRoomAttach && wire.Operation != supervisor.IRCRoomRun && wire.Operation != supervisor.IRCRoomStatus {
		return sessionlaunch.ErrHeld
	}
	return proveSnajpagentLifecycleIRCRoomRevive(ctx, config, host, wire, true, issue)
}

func proveSnajpagentLifecycleIRCRoomRevive(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	wire supervisor.IRCWireRequest, effect bool, issue func(supervisor.IRCRoomGrant) error,
) error {
	return withSnajpagentLifecycleRoom(ctx, config, host, wire, true, effect, func(scope SnajpagentReceiptScope, authority func(context.Context) error) error {
		progress, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug)
		if err == nil && progress == nil && !effect {
			return authority(ctx)
		}
		if err != nil || progress == nil || progress.Operation != "revive" || progress.ManagedRevive == nil ||
			(progress.Phase != "runtime_starting" && (effect || progress.Phase != "runtime_started" && progress.Phase != "revived")) ||
			config.Catalog == nil || !config.Catalog.FullExecutionAccess() {
			return sessionlaunch.ErrHeld
		}
		record, _, err := readSnajpagentArchivedRecord(scope, progress.ManagedRevive.ArchiveOperation)
		digest, digestErr := snajpagentArchiveDigest(record)
		if err != nil || digestErr != nil || digest != progress.ManagedRevive.ArchiveSHA256 || record.Phase != "drained" ||
			record.Cohort == nil || record.Cohort.RoomIRC == nil || record.Sample.Worker.Host == host {
			return sessionlaunch.ErrHeld
		}
		check := func(ctx context.Context) error {
			current, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug)
			if err == nil && current == nil && !effect {
				return authority(ctx)
			}
			if err != nil || current == nil || current.JournalID != progress.JournalID || current.Evidence != progress.Evidence ||
				effect && current.Phase != progress.Phase || session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
				return sessionlaunch.ErrHeld
			}
			return authority(ctx)
		}
		store, roster, lead, unlock, err := openSnajpagentLifecycleRoomCohort(ctx, scope, record, check, config.CheckReleasedRecovery, false, func(r teamruntime.SnajpagentRoster) bool {
			_, ok := snajpagentRoomRevivePredecessor(record, r)
			return ok && r.RoomIRC != nil && r.RoomIRC.State == "enabled" && r.RoomIRC.Generation == wire.Generation
		})
		if err != nil {
			return err
		}
		defer unlock()
		controller := snajpagentCommandContinuity(scope, record.Sample.ReceiptSHA256, check, config.CheckReleasedRecovery)
		if lead.Supervisor != host || !config.admitsAdoptedUpdate(lead) ||
			!matchesSnajpagentRoomReviveLink(ctx, &controller, lead, record, progress.JournalID, digest) {
			return sessionlaunch.ErrHeld
		}
		grant, err := snajpagentLifecycleRoomOwners(ctx, scope, lead, roster, check, nil)
		if err != nil {
			return err
		}
		derived, err := newSnajpagentIRCRoom(roster, host, grant)
		if err != nil || !reflect.DeepEqual(derived, *roster.RoomIRC) {
			return sessionlaunch.ErrHeld
		}
		if current, err := store.LoadSnajpagent(scope.Slug); err != nil || !reflect.DeepEqual(current, roster) || check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		if effect && wire.Operation == supervisor.IRCRoomRun && lead.Spec.Worker.NativeDirect &&
			(config.CheckDirectProviderMenu == nil || config.CheckDirectProviderMenu(ctx) != nil) {
			return sessionlaunch.ErrHeld
		}
		grant.Endpoint = derived.Endpoint
		return issue(grant)
	})
}

func matchesSnajpagentRoomReviveLink(ctx context.Context, controller *sessionlaunch.Controller, lead sessionlaunch.LeadCustody,
	record SnajpagentArchiveRecord, operation, digest string,
) bool {
	resume, err := controller.CompletedResume(ctx, lead)
	return err == nil && resume != nil && resume.Phase == sessionlaunch.Ready && resume.Request.OperationID == operation &&
		resume.Request.Archive != nil && resume.Request.Archive.ArchiveOperation == record.OperationID &&
		resume.Request.Archive.ArchiveSHA256 == digest && resume.Request.Cohort != nil &&
		resume.Request.Cohort.BindingSHA256 == record.Sample.Target.BindingDigest &&
		resume.Request.Cohort.RosterSHA256 == snajpagentTerminalRosterDigest(record.Cohort)
}

func snajpagentTerminalRosterDigest(c *SnajpagentArchiveCohort) string {
	if c.Final != nil {
		return c.Final.RosterSHA256
	}
	return c.RosterSHA256
}

func checkSnajpagentLifecycleIRCRoomWatch(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	wire supervisor.IRCWireRequest,
) error {
	wire.Operation = supervisor.IRCRoomStatus
	// Ruby checkpoints completion after the effect command returns and the
	// borrowed runtime descriptor closes. Watch only the verified room during
	// that handoff, without granting another mutation.
	return proveSnajpagentLifecycleIRCRoomRevive(ctx, config, host, wire, false, func(supervisor.IRCRoomGrant) error { return nil })
}

func finishSnajpagentRoomRevive(ctx context.Context, options SnajpagentManagedResumeOptions, scope SnajpagentReceiptScope,
	lead sessionlaunch.LeadCustody, record SnajpagentArchiveRecord, check func(context.Context) error,
) error {
	installed, config := options.Config.SnajpagentNew, options.Config
	teams, err := agentteams.LoadInstalled(config.PackageRoot)
	if err != nil || !teams.Managed || teams.Catalog == nil || !teams.Catalog.FullExecutionAccess() ||
		installed.GatewayTurns != GatewayTurnsWrite || installed.CheckTeam == nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	store, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return err
	}
	unlock, err := store.LockOperation(ctx, scope.Slug)
	if err != nil {
		return err
	}
	room, err := func() (teamruntime.SnajpagentIRCRoom, error) {
		defer unlock()
		var zero teamruntime.SnajpagentIRCRoom
		roster, err := store.LoadSnajpagent(scope.Slug)
		receipt, raw, receiptErr := readSnajpagentLifecycleReceipt(scope)
		if err != nil || receiptErr != nil || planDigest(string(raw)) != record.Sample.ReceiptSHA256 ||
			!matchesSnajpagentFullLifecycleRoster(receipt, roster) || receipt.Request.Team.Preset.CatalogDigest != teams.Catalog.CatalogDigest {
			return zero, sessionlaunch.ErrHeld
		}
		if _, ok := snajpagentRoomRevivePredecessor(record, roster); !ok || roster.RoomIRC == nil {
			return zero, sessionlaunch.ErrHeld
		}
		grant, err := snajpagentLifecycleRoomOwners(ctx, scope, lead, roster, check, nil)
		if err != nil {
			return zero, err
		}
		next, err := newSnajpagentIRCRoom(roster, lead.Supervisor, grant)
		if err != nil {
			return zero, err
		}
		if roster.RoomIRC.State == "enabled" {
			if !reflect.DeepEqual(next, *roster.RoomIRC) {
				return zero, sessionlaunch.ErrHeld
			}
			return next, nil
		}
		_, err = store.WriteSnajpagentIRCRoom(ctx, roster, next, check)
		return next, err
	}()
	if err != nil {
		return err
	}
	roomConfig := SnajpagentTeamConfig{Scope: scope, PackageRoot: config.PackageRoot, HostStateRoot: installed.HostStateRoot,
		AuthorityDir: config.AuthorityDir, Catalog: teams.Catalog, Check: func(ctx context.Context, transition *os.File, _ bool) error {
			if transition != options.Transition || installed.CheckTeam(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			return check(ctx)
		}}
	if err := exchangeSnajpagentIRCRoom(ctx, roomConfig, installed.HostHelper, lead, room, true); err == nil {
		return check(ctx)
	}
	if err := exchangeSnajpagentIRCRoom(ctx, roomConfig, installed.HostHelper, lead, room, false); err != nil {
		return err
	}
	return check(ctx)
}
