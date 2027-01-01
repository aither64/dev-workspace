//go:build linux

package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

func (s *Server) finalizeSnajpagentIRCRoom(ctx context.Context, config SnajpagentTeamConfig, team *snajpagentNewTeam) error {
	return s.openSnajpagentIRCRoom(ctx, config, team, false)
}

func (s *Server) inspectSnajpagentIRCRoom(ctx context.Context, config SnajpagentTeamConfig, team *snajpagentNewTeam) error {
	return s.openSnajpagentIRCRoom(ctx, config, team, true)
}

func (s *Server) openSnajpagentIRCRoom(ctx context.Context, config SnajpagentTeamConfig, team *snajpagentNewTeam, statusOnly bool) (result error) {
	op, err := OpenSnajpagentTeamScope(ctx, config, !statusOnly, !statusOnly, "", nil)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, op.Close(ctx)) }()
	lead := op.Custody
	worker := lead.Spec.Worker
	var receipt snajpagentCreationReceipt
	if !statusOnly && (worker.NativeTeamFallback || worker.NativeDirect) {
		receipt, _, err = readSnajpagentLifecycleReceipt(config.Scope)
		if err != nil || receipt.ReceiptID != lead.Spec.ReceiptID || !matchesSnajpagentLeadCommitment(lead, receipt) ||
			!s.snajpagentNewTeamRouteAvailable(ctx, receipt.Snajpagent) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
	}
	if err := op.selectInitialRoomRecovery(ctx, receipt); err != nil {
		return err
	}
	config = op.config
	grant, err := snajpagentRoomCohort(ctx, op, team)
	if err != nil {
		return err
	}
	check := op.Check
	if !statusOnly && lead.Spec.Worker.GoalPolicyV1 {
		receipt, err := op.fullGoalReceipt()
		if err != nil {
			return err
		}
		view, peer, err := ownerlaunch.ConnectView(ctx, op.leadCaller().Identity.Directory,
			filepath.Join(config.PackageRoot, "bin", "snajpagent"), lead.Owner, lead.Supervisor.ControlGroup)
		if err != nil {
			return err
		}
		state, stateErr := view.NextState(ctx)
		if err := errors.Join(stateErr, peer(ctx), view.Close()); err != nil {
			return err
		}
		if err := s.checkSnajpagentLeadGoalPolicy(ctx, receipt, lead, receipt.Request.AutomaticGoal, state); err != nil {
			return err
		}
	}
	var enrollment *SnajpagentEnrollmentPin
	if !statusOnly && (worker.NativeTeamFallback || worker.NativeDirect) {
		if _, err := s.installedSnajpagentProviderConfig(receipt); err != nil {
			return err
		}
		pin, err := s.openInstalledSnajpagentNewEnrollment(ctx, receipt)
		if err != nil || pin == nil {
			return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
		}
		enrollment = pin
		defer func() { result = errors.Join(result, pin.Close()) }()
		if err := pin.sampleValid(ctx); err != nil {
			return err
		}
		for _, owner := range grant.Owners {
			dir := filepath.Join(lead.Spec.InstanceDirectory, "members", owner.Ref.Member, "dotdir")
			binary := filepath.Join(config.PackageRoot, "bin", "snajpagent")
			view, peer, err := ownerlaunch.ConnectView(ctx, dir, binary, owner.Owner, lead.Supervisor.ControlGroup)
			if err != nil {
				return err
			}
			state, stateErr := view.NextState(ctx)
			if err := errors.Join(stateErr, peer(ctx), view.Close()); err != nil || !pin.matches(state) {
				return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
			}
		}
		check = func(ctx context.Context) error { return errors.Join(op.Check(ctx), pin.check(ctx)) }
	}
	room, err := newSnajpagentIRCRoom(*op.Roster, lead.Supervisor, grant)
	if err != nil {
		return err
	}
	if saved := op.Roster.RoomIRC; saved != nil && saved.Recovery != nil {
		if config.checkRoomRecovery == nil || !bindSnajpagentRoomEpoch(*op.Roster, lead.Supervisor, &grant) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		room = *saved
	} else if !reflect.DeepEqual(op.Roster.RoomIRC, &room) {
		if statusOnly || op.Roster.RoomIRC != nil || lead.Spec.Worker.Action != supervisor.WorkerStart {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		if config.checkRoomRecovery != nil {
			recheck, err := config.checkRoomRecovery(ctx, op, grant, false)
			if err != nil || recheck == nil {
				return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
			}
			published, err := op.teams.WriteInitialSnajpagentIRCRoomRecovery(ctx, *op.Roster, room, func(ctx context.Context) error {
				return errors.Join(check(ctx), recheck(ctx))
			})
			if err != nil {
				return err
			}
			room = *published.RoomIRC
		} else if _, err := op.teams.WriteSnajpagentIRCRoom(ctx, *op.Roster, room, check); err != nil {
			return err
		}
	}
	// Drop runtime EX before the supervisor independently admits each FD 5
	// effect. Keep transition SH across the original Full New exchange so a
	// package transition cannot interrupt admission between peer attaches.
	if !statusOnly && lead.Spec.Worker.Action == supervisor.WorkerStart {
		transition := op.transition
		op.transition = nil
		defer func() { result = errors.Join(result, transition.Close()) }()
	}
	if err := op.Close(ctx); err != nil {
		return err
	}
	if enrollment != nil && (!s.snajpagentNewTeamRouteAvailable(ctx, receipt.Snajpagent) || enrollment.check(ctx) != nil) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	err = exchangeSnajpagentIRCRoom(ctx, config, s.config.SnajpagentNew.HostHelper, lead, room, statusOnly)
	if enrollment != nil {
		err = errors.Join(err, enrollment.check(ctx))
	}
	return err
}

type snajpagentRoomObserver interface {
	snajpagentHistoryHost
	ExchangeIRC(context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32, supervisor.IRCWireRequest) (supervisor.IRCWireReply, error)
}

func exchangeSnajpagentIRCRoom(ctx context.Context, config SnajpagentTeamConfig, helper string, lead sessionlaunch.LeadCustody,
	room teamruntime.SnajpagentIRCRoom, statusOnly bool,
) error {
	host, err := hostcontroller.New(config.HostStateRoot, helper)
	if err != nil {
		return err
	}
	fresh, ready, _, err := observeSnajpagentHistoryOwner(ctx, host, lead)
	if err != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return exchangeObservedSnajpagentIRCRoom(ctx, host, lead, fresh, ready, room, statusOnly)
}

func exchangeObservedSnajpagentIRCRoom(ctx context.Context, host snajpagentRoomObserver, lead sessionlaunch.LeadCustody,
	fresh hostcontroller.HostObservation, ready supervisor.Observation, room teamruntime.SnajpagentIRCRoom, statusOnly bool,
) error {
	if room.SupervisorSHA256 != inputdelivery.Digest(ready.WorkerHost()) || room.State != "enabled" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	exchange := func(operation, member, expected string) error {
		reply, err := host.ExchangeIRC(ctx, fresh, ready, lead.Spec.WorkspaceUID, supervisor.IRCWireRequest{
			Version: 2, Operation: operation, Host: ready.WorkerHost(), Member: member, Generation: room.Generation,
		})
		if err != nil || reply.Outcome != expected {
			return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
		}
		return nil
	}
	if statusOnly {
		return exchange(supervisor.IRCRoomStatus, "", "running")
	}
	for _, owner := range room.Owners[1:] {
		if err := exchange(supervisor.IRCRoomAttach, owner.Address, "attached"); err != nil {
			return err
		}
	}
	return exchange(supervisor.IRCRoomRun, "", "running")
}

// During startup the validated room still belongs to the ready prefix.
// Never project a missing member from the initial preset.
func roomOwnerRoster(r teamruntime.SnajpagentRoster) teamruntime.SnajpagentRoster {
	if r.RoomIRC != nil && len(r.Members) > 1 {
		last := r.Members[len(r.Members)-1]
		if last.Ready == nil && last.HostContextSHA256 != "" {
			if prior, ok := r.BeforeLastAdd(last.AddID); ok && prior != nil {
				return *prior
			}
		}
	}
	return r
}

func newSnajpagentIRCRoom(roster teamruntime.SnajpagentRoster, host supervisor.Observation, grant supervisor.IRCRoomGrant) (teamruntime.SnajpagentIRCRoom, error) {
	roster = roomOwnerRoster(roster)
	if len(grant.Owners) != len(roster.Members)+1 || len(grant.Owners) < 2 || grant.Owners[0].Ref.Member != "lead" ||
		grant.Endpoint != snajpagentTeamIRCEndpoint(roster) || roster.IRC != nil {
		return teamruntime.SnajpagentIRCRoom{}, teamruntime.ErrSnajpagentTeamHeld
	}
	hostSHA := inputdelivery.Digest(host.WorkerHost())
	room := teamruntime.SnajpagentIRCRoom{State: "enabled", RosterRevision: roster.Revision, Endpoint: grant.Endpoint,
		SupervisorSHA256: hostSHA, Generation: snajpagentLegacyRoomGeneration(roster.RootCreationID, hostSHA),
		Owners: make([]teamruntime.SnajpagentIRCRoomOwner, 0, len(grant.Owners))}
	for _, owner := range grant.Owners {
		room.Owners = append(room.Owners, teamruntime.SnajpagentIRCRoomOwner{Address: owner.Ref.Member,
			WorkerSHA256: inputdelivery.Digest(owner.Ref), Session: owner.Owner.SessionID, Instance: owner.Owner.InstanceID})
	}
	return room, nil
}

func snajpagentLegacyRoomGeneration(creation, host string) string {
	return teamruntime.SnajpagentOrdinaryRoomGeneration(creation, host)
}

func (op *SnajpagentTeamScope) fullIRCTeam(ctx context.Context) (*snajpagentNewTeam, error) {
	retained, err := openAdmittedSnajpagentReceipt(ctx, op.config.Scope, op.admit)
	if err != nil {
		return nil, err
	}
	defer retained.directory.Close()
	return retained.receipt.Request.Team, nil
}

func snajpagentRoomCohort(ctx context.Context, op *SnajpagentTeamScope, expected *snajpagentNewTeam) (supervisor.IRCRoomGrant, error) {
	var zero supervisor.IRCRoomGrant
	team, err := op.fullIRCTeam(ctx)
	if err != nil || team == nil || expected != nil && !reflect.DeepEqual(expected, team) {
		return zero, teamruntime.ErrSnajpagentTeamHeld
	}
	team, err = team.withRoster(op.Roster)
	if err != nil ||
		len(team.Preset.Members) != len(team.AddIDs) || len(team.Preset.Members) != len(op.Roster.Members) ||
		len(team.Preset.Members) == 0 || !snajpagentFixedIRCWorker(op.Custody.Spec.Worker) {
		return zero, teamruntime.ErrSnajpagentTeamHeld
	}
	store, err := op.Delivery(ctx)
	if err != nil {
		return zero, err
	}
	grant := supervisor.IRCRoomGrant{Endpoint: snajpagentTeamIRCEndpoint(*op.Roster),
		Owners: []supervisor.IRCRoomOwner{{Ref: op.Custody.Worker, Owner: op.Custody.Owner}}}
	owners := roomOwnerRoster(*op.Roster)
	for i, member := range owners.Members {
		selection := team.Preset.Members[i]
		if !reflect.DeepEqual(member.Selection, selection) || member.AddID != team.AddIDs[i] || member.Ready == nil {
			return zero, teamruntime.ErrSnajpagentTeamHeld
		}
		current, err := teamruntime.CurrentSnajpagentReadyMember(ctx, store, op.leadCaller().Session, member, op.Custody)
		if err != nil {
			return zero, err
		}
		grant.Owners = append(grant.Owners, supervisor.IRCRoomOwner{Ref: current.WorkerRef, Owner: current.Worker.Owner})
	}
	return grant, op.Check(ctx)
}

func snajpagentRoomAuthority(config SnajpagentTeamConfig, helper string) supervisor.IRCRoomAuthority {
	match := func(host supervisor.Observation, request supervisor.IRCWireRequest) bool {
		return host.Descriptor.Workspace == config.Scope.Workspace && host.Descriptor.AppStorePath == config.PackageRoot &&
			request.Version == 2 && request.Host == host.WorkerHost()
	}
	return supervisor.IRCRoomAuthority{
		Admit: func(ctx context.Context, host supervisor.Observation, request supervisor.IRCWireRequest, issue func(supervisor.IRCRoomGrant) error) (result error) {
			if !match(host, request) {
				return teamruntime.ErrSnajpagentTeamPolicy
			}
			scoped := config
			scoped.Scope.Slug = host.Descriptor.Slug
			if handled, err := trySnajpagentRecoveryRoom(ctx, scoped, host, request, issue); handled {
				return err
			}
			progress, err := session.PendingLifecycleProgress(config.Scope.Workspace, scoped.Scope.Slug)
			if err != nil {
				return err
			}
			if progress != nil {
				if request.Operation == supervisor.IRCRoomRelease {
					return admitSnajpagentLifecycleIRCRoomRelease(ctx, scoped, host, request, issue)
				}
				return admitSnajpagentLifecycleIRCRoomRevive(ctx, scoped, host, request, issue)
			}
			if handled, err := trySnajpagentColdRoom(ctx, scoped, host, request, issue); handled {
				return err
			}
			write := request.Operation == supervisor.IRCRoomAttach || request.Operation == supervisor.IRCRoomRun
			scoped.roomOperator = request.Operation == supervisor.IRCRoomOperator
			op, err := OpenSnajpagentTeamScope(ctx, scoped, write, false, "", nil)
			if err != nil {
				return err
			}
			defer func() { result = errors.Join(result, op.Close(ctx)) }()
			if err := op.selectRoomRecovery(ctx); err != nil {
				return err
			}
			scoped = op.config
			if op.Custody.Supervisor != host || op.Roster == nil || op.Roster.RoomIRC == nil ||
				op.Roster.RoomIRC.Generation != request.Generation {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			grant, err := snajpagentRoomCohort(ctx, op, nil)
			if err != nil {
				return err
			}
			if op.Roster.RoomIRC.Recovery != nil {
				if scoped.checkRoomRecovery == nil || op.Roster.RoomIRC.State != "enabled" ||
					request.Operation == supervisor.IRCRoomRelease || !bindSnajpagentRoomEpoch(*op.Roster, host, &grant) {
					return teamruntime.ErrSnajpagentTeamHeld
				}
				return issue(grant)
			}
			room, err := newSnajpagentIRCRoom(*op.Roster, host, grant)
			if request.Operation == supervisor.IRCRoomRelease {
				room.State = "closing"
			}
			if err != nil || !reflect.DeepEqual(room, *op.Roster.RoomIRC) {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			if request.Operation == supervisor.IRCRoomRun && op.Custody.Spec.Worker.GoalPolicyV1 &&
				op.Custody.Spec.Worker.Action == supervisor.WorkerStart {
				if err := op.checkInitialFullGoalRelease(ctx); err != nil {
					return err
				}
			}
			if request.Operation == supervisor.IRCRoomRun && op.Custody.Spec.Worker.NativeDirect &&
				(scoped.CheckDirectProviderMenu == nil || scoped.CheckDirectProviderMenu(ctx) != nil) {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			return issue(grant)
		},
		Watch: func(ctx context.Context, host supervisor.Observation, request supervisor.IRCWireRequest, alive func() bool, arm func(func() error), observeLoss func(error)) error {
			if !match(host, request) {
				return teamruntime.ErrSnajpagentTeamPolicy
			}
			return watchSnajpagentIRCRoom(ctx, config, host, request, alive, arm, observeLoss)
		},
		Fence: func(ctx context.Context, host supervisor.Observation, request supervisor.IRCWireRequest) error {
			if !match(host, request) {
				return teamruntime.ErrSnajpagentTeamPolicy
			}
			teams, err := teamruntime.NewStore(config.Scope.UserStateRoot, config.Scope.Workspace)
			if err != nil {
				return err
			}
			slug := host.Descriptor.Slug
			unlock, err := teams.LockOperation(ctx, slug)
			if err != nil {
				return err
			}
			defer unlock()
			roster, err := teams.LoadSnajpagent(slug)
			if err != nil || !matchesSnajpagentRoomAuthority(roster, host, request) {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			room := *roster.RoomIRC
			if room.State != "enabled" {
				return nil
			}
			room.State = "closing"
			_, err = teams.WriteSnajpagentIRCRoom(ctx, roster, room, func(ctx context.Context) error { return ctx.Err() })
			return err
		},
		Recovery: snajpagentRoomRecoveryAuthority(config),
	}
}

func (op *SnajpagentTeamScope) fullGoalReceipt() (snajpagentCreationReceipt, error) {
	receipt, _, err := readSnajpagentLifecycleReceipt(op.config.Scope)
	if err != nil || receipt.Request.Team == nil || !receipt.Snajpagent.GoalPolicyV1 ||
		receipt.ReceiptID != op.Custody.Spec.ReceiptID || receipt.Snajpagent.ConfigDigest != op.Custody.Spec.Worker.ConfigDigest ||
		!matchesSnajpagentLeadCommitment(op.Custody, receipt) {
		return snajpagentCreationReceipt{}, teamruntime.ErrSnajpagentTeamHeld
	}
	return receipt, nil
}

func (op *SnajpagentTeamScope) checkInitialFullGoalRelease(ctx context.Context) error {
	return op.checkFullGoalRelease(ctx, true)
}

func (op *SnajpagentTeamScope) checkFullGoalRelease(ctx context.Context, initial bool) error {
	receipt, err := op.fullGoalReceipt()
	if err != nil {
		return err
	}
	saved, err := (userstate.GoalPolicyStore{Root: op.config.Scope.UserStateRoot, Workspace: receipt.Workspace}).
		Load(snajpagentGoalPreference(receipt, op.Custody.Owner.SessionID))
	if err != nil || saved.Pending || initial && saved.Enabled != receipt.Request.AutomaticGoal {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if saved.Enabled && (op.config.CheckGoalPolicy == nil || op.config.CheckGoalPolicy(ctx) != nil) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return ctx.Err()
}

func matchesSnajpagentRoomAuthority(roster teamruntime.SnajpagentRoster, host supervisor.Observation, request supervisor.IRCWireRequest) bool {
	return roster.RoomIRC != nil && roster.SessionIncarnation == host.Descriptor.Incarnation &&
		roster.RoomIRC.Generation == request.Generation && roster.RoomIRC.SupervisorSHA256 == inputdelivery.Digest(request.Host)
}

func watchSnajpagentIRCRoom(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	request supervisor.IRCWireRequest, alive func() bool, arm func(func() error), observeLoss func(error),
) error {
	teams, err := teamruntime.NewStore(config.Scope.UserStateRoot, config.Scope.Workspace)
	if err != nil || len(config.IRCWatchPaths) == 0 {
		return errors.Join(err, ircWatchLoss(supervisor.IRCRoomWatchSetup, 0, 0))
	}
	slug, workspace := host.Descriptor.Slug, config.Scope.Workspace
	config.Scope.Slug = slug
	locks := filepath.Join(workspace, "worktrees", ".locks")
	loadRoster := teams.LoadSnajpagent
	if config.checkRoomRecovery != nil {
		loadRoster = teams.LoadSnajpagentRoomRecovery
	}
	var initial teamruntime.SnajpagentRoster
	checkRoom := func(ctx context.Context) (bool, error) {
		if !alive() {
			return false, ircWatchLoss(supervisor.IRCRoomWatchWriterControl, 0, 0)
		}
		roster, err := loadRoster(slug)
		if err != nil || !matchesSnajpagentRoomAuthority(roster, host, request) || roster.RoomIRC.State != "enabled" ||
			config.checkRoomRecovery != nil && roster.RoomIRC.Recovery == nil &&
				roster.RoomIRC.Generation != snajpagentLegacyRoomGeneration(roster.RootCreationID, roster.RoomIRC.SupervisorSHA256) {
			return false, ircWatchLoss(supervisor.IRCRoomWatchRoster, supervisor.IRCRoomComponentRoster, 0)
		}
		if initial.RoomIRC == nil {
			initial = roster
		}
		progress, err := session.PendingLifecycleProgress(workspace, slug)
		if err != nil {
			return false, errors.Join(err, ircWatchLoss(supervisor.IRCRoomWatchLifecycle, supervisor.IRCRoomComponentLifecycle, 0))
		}
		if progress != nil {
			err := checkSnajpagentLifecycleIRCRoomWatch(ctx, config, host, request)
			if err != nil {
				err = errors.Join(err, ircWatchLoss(supervisor.IRCRoomWatchLifecycle, supervisor.IRCRoomComponentLifecycle, 0))
			}
			return true, err
		}
		return false, nil
	}
	digest := sha256.Sum256([]byte(workspace))
	paths := append(slices.Clone(config.IRCWatchPaths),
		IRCAuthorityPath{Path: filepath.Join(config.Scope.UserStateRoot, "session-backends", hex.EncodeToString(digest[:]), slug+".json"), Component: supervisor.IRCRoomComponentBinding},
		IRCAuthorityPath{Path: filepath.Join(userstate.WorkspaceDirectory(config.Scope.UserStateRoot, "codex-teams", workspace), slug+".json"), Component: supervisor.IRCRoomComponentRoster},
		IRCAuthorityPath{Path: filepath.Join(config.AuthorityDir, slug+".lock"), Component: supervisor.IRCRoomComponentRuntimeLock},
		IRCAuthorityPath{Path: filepath.Join(locks, slug+".archive.json"), Component: supervisor.IRCRoomComponentLifecycle},
		IRCAuthorityPath{Path: filepath.Join(locks, slug+".removal.json"), Component: supervisor.IRCRoomComponentLifecycle})
	watch, err := watchIRCAuthorityPaths(paths)
	if err != nil {
		return err
	}
	defer watch.close()
	watch.observeLoss = observeLoss
	check := func(ctx context.Context, armed bool) (result error) {
		defer func() {
			var loss *supervisor.IRCRoomLoss
			if result != nil && (ctx.Err() == nil || !errors.Is(result, ctx.Err())) && !errors.As(result, &loss) {
				result = errors.Join(result, ircWatchLoss(supervisor.IRCRoomWatchAuthority, 0, 0))
			}
		}()
		if lifecycle, err := checkRoom(ctx); err != nil || lifecycle {
			return err
		}
		path := filepath.Join(config.Scope.UserStateRoot, "transition.lock")
		lock, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		defer lock.Close()
		err = unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB)
		if err == nil {
			return config.Check(ctx, lock, true)
		}
		if !armed || !errors.Is(err, unix.EWOULDBLOCK) || config.CheckIRCRoomWatch == nil {
			return err
		}
		// An unrelated exclusive holder cannot admit a Room or a new effect.
		// Recheck the existing Room without waiting for the transition lock.
		return config.CheckIRCRoomWatch(ctx, lock)
	}
	checkErr := check(ctx, false)
	if checkErr != nil && observeLoss != nil {
		observeLoss(checkErr)
	}
	if err := errors.Join(checkErr, watch.drain()); err != nil {
		return err
	}
	// A Full team's Add and Ready each atomically replace both files.
	// Revalidate those publications synchronously without taking the locks
	// held by the writer. Only the normal Attach admission can open a stream.
	if initial.RoomIRC != nil {
		bindings := session.BackendBindingStore{Root: config.Scope.UserStateRoot, Workspace: workspace}
		watch.publication = roomPublicationCheck(initial, loadRoster, bindings.LoadSnajpagentBindingSnapshot)
	}
	arm(watch.drain)
	return watch.wait(ctx, func(ctx context.Context) error {
		if err := check(ctx, true); err != nil {
			return err
		}
		return errors.Join(watch.drain(), ctx.Err())
	})
}

// Called under the watch mutex. Events can coalesce or arrive between
// the roster write and its binding CAS. Keep the exact prefix already seen.
func roomPublicationCheck(last teamruntime.SnajpagentRoster, load func(string) (teamruntime.SnajpagentRoster, error),
	binding func(string) (session.SnajpagentBindingSnapshot, error)) func(string, supervisor.IRCRoomWatchComponent) bool {
	var revision uint64 = last.Revision + 3
	return func(name string, component supervisor.IRCRoomWatchComponent) bool {
		if name != last.Slug+".json" || (component != supervisor.IRCRoomComponentRoster && component != supervisor.IRCRoomComponentBinding) {
			return false
		}
		for range 2 {
			snapshot, err := binding(last.Slug)
			if err != nil {
				continue
			}
			next, err := load(last.Slug)
			if err != nil {
				continue
			}
			current := snapshot.Binding()
			if current.Revision >= revision && next.ContinuesRoom(last, current) {
				last, revision = next, current.Revision
				return true
			}
		}
		return false
	}
}
