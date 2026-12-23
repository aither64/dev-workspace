//go:build linux

package web

import (
	"context"
	"errors"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

// snajpagentRoomRecoveryProof admits the exact installed launcher/reader
// pair, current provider and enrollment, policy, pending effects and native
// state. It supplies a recheck valid inside this locked Team scope.
type snajpagentRoomRecoveryProof func(context.Context, *SnajpagentTeamScope, supervisor.IRCRoomGrant, bool) (func(context.Context) error, error)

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
		if op.Custody.Supervisor != host || op.Roster == nil || !matchesSnajpagentRoomEpoch(*op.Roster, host, epoch) ||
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
