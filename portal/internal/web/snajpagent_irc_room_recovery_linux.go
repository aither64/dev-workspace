//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

// snajpagentRoomRecoveryProof admits the exact installed launcher/reader
// pair, current provider and enrollment, policy, pending effects and native
// state. It supplies a recheck valid inside this locked Team scope.
type snajpagentRoomRecoveryProof func(context.Context, *SnajpagentTeamScope, supervisor.IRCRoomGrant, bool) (func(context.Context) error, error)

// CheckSnajpagentRoomRecoveryPackage reuses the installed native markers and
// the caller's independent package/authority selection.
func CheckSnajpagentRoomRecoveryPackage(ctx context.Context, app string, check func(context.Context) error) (bool, error) {
	enabled, err := supervisor.ReadRoomRecoveryMarker(app)
	if err != nil || !enabled {
		return false, err
	}
	if check == nil || check(ctx) != nil {
		return false, teamruntime.ErrSnajpagentTeamHeld
	}
	for _, marker := range []func(string) (bool, error){
		supervisor.ReadManagedSessionMarker, supervisor.ReadNativeTeamMarker, supervisor.ReadFixedPrimarySelectionMarker,
	} {
		if ok, err := marker(app); err != nil || !ok {
			return false, teamruntime.ErrSnajpagentTeamHeld
		}
	}
	return true, ctx.Err()
}

// SelectSnajpagentRoomRecovery binds the authority to this exact app. The
// Web scope calls it only after proving the actual launching package.
func (config *SnajpagentTeamConfig) SelectSnajpagentRoomRecovery(ctx context.Context) error {
	if config.CheckRoomRecoveryPackage == nil {
		return nil
	}
	selected, err := config.CheckRoomRecoveryPackage(ctx, config.PackageRoot)
	config.checkRoomRecovery = nil
	if err == nil && selected {
		config.checkRoomRecovery = checkSnajpagentRoomRecovery
	}
	return err
}

// Select the projection only for Room callers, after the locked scope
// resolves the actual launch. Ordinary Team consumers keep the raw roster.
func (op *SnajpagentTeamScope) selectRoomRecovery(ctx context.Context) error {
	if err := op.config.SelectSnajpagentRoomRecovery(ctx); err != nil {
		return err
	}
	if op.Roster == nil || op.config.checkRoomRecovery == nil {
		return nil
	}
	aware, err := op.teams.LoadSnajpagentRoomRecovery(op.config.Scope.Slug)
	if err == nil && op.roomPrefixRevision != 0 {
		prior, ok := aware.BeforeRoomPublication(op.roomPrefixRevision)
		if !ok || prior == nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		aware = *prior
	}
	if err != nil || inputdelivery.Digest(aware) != inputdelivery.Digest(*op.Roster) {
		return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	op.Roster = &aware
	return nil
}

// Choose the initial protocol from the admitted launch as well as the package.
// Saved Rooms keep their original protocol, including the staged handback.
func (op *SnajpagentTeamScope) selectInitialRoomRecovery(ctx context.Context, receipt snajpagentCreationReceipt) error {
	if op.Roster == nil || op.Roster.RoomIRC != nil {
		return op.selectRoomRecovery(ctx)
	}
	lead := op.Custody
	worker := lead.Spec.Worker
	if lead.Phase != sessionlaunch.InputProved || worker.Action != supervisor.WorkerStart ||
		!worker.ManagedResume.IsZero() || !worker.ForkRole.IsZero() || !snajpagentFixedIRCWorker(worker) ||
		receipt.Request.Kind != "new" || receipt.Request.Plan != nil || receipt.Request.WholeFork != nil ||
		receipt.Snajpagent.IRCControlVersion != 2 || !snajpagentFixedGatewayFallback(worker, receipt) {
		op.config.checkRoomRecovery = nil
		return ctx.Err()
	}
	return op.selectRoomRecovery(ctx)
}

func checkSnajpagentRoomRecovery(ctx context.Context, op *SnajpagentTeamScope, grant supervisor.IRCRoomGrant,
	closing bool,
) (func(context.Context) error, error) {
	worker := op.Custody.Spec.Worker
	if op.Roster == nil {
		return nil, teamruntime.ErrSnajpagentTeamHeld
	}
	initial := op.Roster.RoomIRC == nil
	fresh := initial || op.Roster.RoomIRC.State == "revoked"
	check := func(ctx context.Context) error {
		config := op.config
		if worker.NativeDirect && !closing &&
			(config.CheckDirectProviderMenu == nil || config.CheckDirectProviderMenu(ctx) != nil) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		if config.CheckRoomRecoveryPackage == nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		if ok, err := config.CheckRoomRecoveryPackage(ctx, config.PackageRoot); err != nil || !ok {
			return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
		}
		if !closing && worker.GoalPolicyV1 {
			if err := op.checkFullGoalRelease(ctx, initial); err != nil {
				return err
			}
		}
		if op.roomEnrollment != nil {
			if err := op.roomEnrollment.check(ctx); err != nil {
				return err
			}
		}
		return op.Check(ctx)
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	if fresh {
		if initial && (worker.Action != supervisor.WorkerStart || !worker.FixedPrimarySelection || closing ||
			!snajpagentInitialRoomRecoveryStartup(*op.Roster, op.Custody.Spec.Descriptor.AppStorePath)) {
			return nil, teamruntime.ErrSnajpagentTeamHeld
		}
		if pending, err := op.store.HasIntakeWork(ctx, op.Roster.Scope()); err != nil || pending {
			return nil, errors.Join(err, supervisor.ErrIRCRoomRecoveryWait)
		}
		// Initial Full already holds the Web enrollment pin across publication.
		// A successor attempt must obtain its own fresh enrollment observation.
		if !initial && (worker.NativeDirect || worker.NativeTeamFallback) {
			if op.config.OpenRoomRecoveryEnrollment == nil {
				return nil, teamruntime.ErrSnajpagentTeamHeld
			}
			pin, err := op.config.OpenRoomRecoveryEnrollment(ctx)
			if err != nil || pin == nil {
				return nil, errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
			}
			op.roomEnrollment = pin
			if err := pin.sampleValid(ctx); err != nil {
				return nil, err
			}
		}
		if err := CheckSnajpagentRoomRecoveryCohort(ctx, op.Custody, grant, op.config.RoomRecoveryAuthDirectory); err != nil {
			return nil, err
		}
	}
	return check, nil
}

func snajpagentInitialRoomRecoveryStartup(roster teamruntime.SnajpagentRoster, app string) bool {
	for _, seat := range roster.Members {
		if seat.PackageRoot != app || seat.HostContextSHA256 == "" || seat.Ready == nil ||
			seat.Ready.Startup == nil || !seat.Ready.Startup.Valid() || seat.Ready.Startup.ContextSHA256 != seat.HostContextSHA256 {
			return false
		}
	}
	return len(roster.Members) != 0
}

// CheckSnajpagentRoomRecoveryCohort is the prepublication passive check for an
// independently admitted fresh Full (including an authorized fresh successor).
func CheckSnajpagentRoomRecoveryCohort(ctx context.Context, lead sessionlaunch.LeadCustody,
	grant supervisor.IRCRoomGrant, authDirectory string,
) error {
	if len(grant.Owners) < 2 || grant.Owners[0].Ref != lead.Worker || grant.Owners[0].Owner != lead.Owner {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	binary := filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	enrolled := lead.Spec.Worker.NativeDirect || lead.Spec.Worker.NativeTeamFallback
	for _, seat := range grant.Owners {
		directory := filepath.Join(lead.Spec.InstanceDirectory, "members", seat.Ref.Member, "dotdir")
		view, peer, err := ownerlaunch.ConnectView(ctx, directory, binary, seat.Owner, lead.Supervisor.ControlGroup)
		if err != nil {
			return err
		}
		if !view.Supports("irc_room_reconnect_v1") || !view.SupportsPrivateIRC() {
			_ = view.Close()
			return teamruntime.ErrSnajpagentTeamHeld
		}
		state, err := view.NextState(ctx)
		if err := errors.Join(err, peer(ctx), view.Close()); err != nil {
			return err
		}
		if state.Active {
			return supervisor.ErrIRCRoomRecoveryWait
		}
		if state.Sequence == 0 || enrolled && (authDirectory == "" ||
			!ownerlaunch.MatchesManagedAuthDirectory(authDirectory, state.AuthDirectory)) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
	}
	return ctx.Err()
}

func snajpagentRoomRecoveryAuthority(config SnajpagentTeamConfig) *supervisor.IRCRoomRecoveryAuthority {
	if config.checkRoomRecovery == nil {
		return nil
	}
	withScope := func(ctx context.Context, host supervisor.Observation, epoch supervisor.IRCRoomRecoveryEpoch,
		state string, use func(*SnajpagentTeamScope, supervisor.IRCRoomGrant, func(context.Context) error) error) (result error) {
		scoped := config
		scoped.Scope.Slug = host.Descriptor.Slug
		if host.Descriptor.Workspace != scoped.Scope.Workspace || host.Descriptor.AppStorePath != scoped.PackageRoot {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		op, err := OpenSnajpagentTeamScope(ctx, scoped, true, true, "", nil)
		if err != nil {
			if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, context.DeadlineExceeded) {
				return supervisor.ErrIRCRoomRecoveryWait
			}
			return err
		}
		defer func() {
			if err := op.Close(ctx); err != nil {
				result = errors.Join(result, err)
			}
		}()
		if err := op.selectRoomRecovery(ctx); err != nil {
			return err
		}
		if op.config.checkRoomRecovery == nil || op.Custody.Supervisor != host || op.Roster == nil || !matchesSnajpagentRoomEpoch(*op.Roster, host, epoch) ||
			op.Roster.RoomIRC.State != state || op.Roster.RoomIRC.Recovery.Desired != teamruntime.SnajpagentRoomDesired {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		grant, err := snajpagentRoomCohort(ctx, op, nil)
		if err != nil {
			return err
		}
		if !bindSnajpagentRoomEpoch(*op.Roster, host, &grant) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		// Retirement must be able to drain exact outstanding receipts.
		// Fresh attachment cannot proceed with outstanding durable intake.
		if state != "closing" {
			pending, err := op.store.HasIntakeWork(ctx, op.Roster.Scope())
			if err != nil {
				return err
			}
			if pending {
				return supervisor.ErrIRCRoomRecoveryWait
			}
		}
		recheck, err := scoped.checkRoomRecovery(ctx, op, grant, state == "closing")
		if err != nil {
			return err
		}
		if recheck == nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		check := func(ctx context.Context) error {
			if err := op.Check(ctx); err != nil {
				return err
			}
			return recheck(ctx)
		}
		if err := check(ctx); err != nil {
			return err
		}
		return use(op, grant, check)
	}
	return &supervisor.IRCRoomRecoveryAuthority{
		Fence: func(ctx context.Context, host supervisor.Observation, epoch supervisor.IRCRoomRecoveryEpoch) error {
			// A loss still fences when the Full admission check cannot pass.
			// Match only the original creator and epoch under Team exclusion.
			if host.Descriptor.Workspace != config.Scope.Workspace || host.Descriptor.AppStorePath != config.PackageRoot {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			teams, err := teamruntime.NewStore(config.Scope.UserStateRoot, config.Scope.Workspace)
			if err != nil {
				return err
			}
			slug := host.Descriptor.Slug
			unlock, err := teams.LockOperation(ctx, slug)
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					return supervisor.ErrIRCRoomRecoveryWait
				}
				return err
			}
			defer unlock()
			roster, err := teams.LoadSnajpagentRoomRecovery(slug)
			if err != nil || !matchesSnajpagentRoomEpoch(roster, host, epoch) ||
				roster.RoomIRC.Recovery.Desired != teamruntime.SnajpagentRoomDesired {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			if roster.RoomIRC.State != "enabled" {
				return nil
			}
			next := *roster.RoomIRC
			next.State = "closing"
			_, err = teams.WriteSnajpagentIRCRoomRecovery(ctx, roster, next, context.Context.Err)
			return err
		},
		Admit: func(ctx context.Context, host supervisor.Observation, epoch supervisor.IRCRoomRecoveryEpoch, closing bool, issue func(supervisor.IRCRoomGrant) error) error {
			state := "enabled"
			if closing {
				state = "closing"
			}
			return withScope(ctx, host, epoch, state, func(_ *SnajpagentTeamScope, grant supervisor.IRCRoomGrant, _ func(context.Context) error) error {
				return issue(grant)
			})
		},
		Revoke: func(ctx context.Context, host supervisor.Observation, epoch supervisor.IRCRoomRecoveryEpoch) error {
			return withScope(ctx, host, epoch, "closing", func(op *SnajpagentTeamScope, _ supervisor.IRCRoomGrant, check func(context.Context) error) error {
				next := *op.Roster.RoomIRC
				next.State = "revoked"
				_, err := op.teams.WriteSnajpagentIRCRoomRecovery(ctx, *op.Roster, next, check)
				return err
			})
		},
		Next: func(ctx context.Context, host supervisor.Observation, epoch supervisor.IRCRoomRecoveryEpoch) (next supervisor.IRCRoomRecoveryEpoch, grant supervisor.IRCRoomGrant, err error) {
			err = withScope(ctx, host, epoch, "revoked", func(op *SnajpagentTeamScope, admitted supervisor.IRCRoomGrant, check func(context.Context) error) error {
				room, err := newSnajpagentIRCRoom(*op.Roster, host, admitted)
				if err != nil {
					return err
				}
				room, err = teamruntime.NextSnajpagentIRCRoomEpoch(*op.Roster, room)
				if err != nil {
					return err
				}
				if _, err := op.teams.WriteSnajpagentIRCRoomRecovery(ctx, *op.Roster, room, check); err != nil {
					return err
				}
				next = supervisor.IRCRoomRecoveryEpoch{Generation: room.Generation, Epoch: room.Recovery.Epoch}
				grant = admitted
				grant.RecoveryEpoch = next.Epoch
				return nil
			})
			return next, grant, err
		},
	}
}

func matchesSnajpagentRoomEpoch(roster teamruntime.SnajpagentRoster, host supervisor.Observation, epoch supervisor.IRCRoomRecoveryEpoch) bool {
	req := supervisor.IRCWireRequest{Host: host.WorkerHost(), Generation: epoch.Generation}
	return matchesSnajpagentRoomAuthority(roster, host, req) &&
		roster.RoomIRC.Recovery != nil && roster.RoomIRC.Recovery.Epoch == epoch.Epoch
}

func bindSnajpagentRoomEpoch(roster teamruntime.SnajpagentRoster, host supervisor.Observation, grant *supervisor.IRCRoomGrant) bool {
	saved := roster.RoomIRC
	expected, err := newSnajpagentIRCRoom(roster, host, *grant)
	if err != nil || saved == nil || saved.Recovery == nil || roster.Validate() != nil {
		return false
	}
	expected.State, expected.Generation, expected.Recovery = saved.State, saved.Generation, saved.Recovery
	if !reflect.DeepEqual(expected, *saved) {
		return false
	}
	grant.RecoveryEpoch = saved.Recovery.Epoch
	return true
}
