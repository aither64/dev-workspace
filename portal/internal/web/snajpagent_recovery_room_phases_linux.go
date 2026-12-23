package web

import (
	"context"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/recoveryfinish"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// bindSnajpagentHeldRoom uses the saved original roster and the staged Ready
// custody to select the first epoch. The runtime lock stays with the holder.
func bindSnajpagentHeldRoom(run *SnajpagentRecoveryContinueRun, config SnajpagentTeamConfig,
	teams *teamruntime.Store, predecessor teamruntime.SnajpagentRoster, host *hostcontroller.Controller,
	reader string, admitSuccessor func(teamruntime.SnajpagentIRCRoom),
) {
	var (
		successor sessionlaunch.LeadCustody
		installed teamruntime.SnajpagentRoster
	)
	check := run.Check
	open := func(ctx context.Context) (teamruntime.SnajpagentRoster, error) {
		current, err := teams.LoadSnajpagent(predecessor.Slug)
		if err != nil || current.RoomIRC == nil || predecessor.RoomIRC == nil || check(ctx) != nil {
			return teamruntime.SnajpagentRoster{}, sessionlaunch.ErrHeld
		}
		prior := current
		prior.RoomIRC = predecessor.RoomIRC
		if !reflect.DeepEqual(prior, predecessor) {
			return teamruntime.SnajpagentRoster{}, sessionlaunch.ErrHeld
		}
		return current, nil
	}
	run.PrepareRoom = func(ctx context.Context, lead sessionlaunch.LeadCustody, arm sessionlaunch.ManagedResumeRecord) error {
		current, err := open(ctx)
		if err != nil || predecessor.RoomIRC.State != "revoked" {
			return sessionlaunch.ErrHeld
		}
		grant := supervisor.IRCRoomGrant{Endpoint: snajpagentTeamIRCEndpoint(current),
			Owners: []supervisor.IRCRoomOwner{{Ref: lead.Worker, Owner: lead.Owner}}}
		for _, member := range lead.Members {
			grant.Owners = append(grant.Owners, supervisor.IRCRoomOwner{Ref: member.Worker, Owner: member.Ready.Owner})
		}
		planned, err := newSnajpagentIRCRoom(current, lead.Supervisor, grant)
		if err != nil {
			return err
		}
		planned.Generation = teamruntime.SnajpagentIRCRoomEpochGeneration(current.RootCreationID, planned.SupervisorSHA256, 1)
		admitSuccessor(planned)
		installed, err = prepareSnajpagentHeldRoomEpoch(ctx, config, current, *predecessor.RoomIRC, grant, arm, lead, reader, check)
		if err != nil {
			return err
		}
		successor = lead
		// The supervisor admits each effect under its own Team SH. Do not
		// retain the epoch CAS lock across any socket call.
		sameRoom := func(ctx context.Context) error {
			current, err := teams.LoadSnajpagentRoomRecovery(predecessor.Slug)
			if err != nil || !reflect.DeepEqual(current, installed) {
				return sessionlaunch.ErrHeld
			}
			return check(ctx)
		}
		return reconcileSnajpagentColdRoom(ctx, sameRoom, func(statusOnly bool) error {
			fresh, ready, _, err := observeSnajpagentHistoryOwner(ctx, host, lead)
			if err != nil {
				return err
			}
			return exchangeObservedSnajpagentIRCRoom(ctx, host, lead, fresh, ready, *installed.RoomIRC, statusOnly)
		})
	}
	run.CheckRoom = func(ctx context.Context) (recoveryfinish.Room, error) {
		var zero recoveryfinish.Room
		if installed.RoomIRC == nil || check(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		unlock, err := teams.LockOperationShared(ctx, predecessor.Slug)
		if err != nil {
			return zero, err
		}
		defer unlock()
		current, err := teams.LoadSnajpagentRoomRecovery(predecessor.Slug)
		if err != nil || !reflect.DeepEqual(current, installed) {
			return zero, sessionlaunch.ErrHeld
		}
		fresh, ready, _, err := observeSnajpagentHistoryOwner(ctx, host, successor)
		if err != nil {
			return zero, err
		}
		room := *current.RoomIRC
		// Full Status rechecks the joined routes of every owner and the
		// live epoch latch. Independently prove protected signed reads on
		// the fixed lead before reporting the epoch to the finish writer.
		if err := exchangeObservedSnajpagentIRCRoom(ctx, host, successor, fresh, ready, room, true); err != nil {
			return zero, err
		}
		if err := checkSnajpagentHeldSignedRoom(ctx, successor, room.Endpoint); err != nil {
			return zero, err
		}
		if err := check(ctx); err != nil {
			return zero, err
		}
		return recoveryfinish.Room{
			Epoch: room.Recovery.Epoch, Generation: room.Generation, Owners: room.Owners,
			RosterSHA256: inputdelivery.Digest(current), RosterRevision: current.Revision,
			SupervisorSHA256: room.SupervisorSHA256, JoinedProtected: true,
		}, nil
	}
}

func checkSnajpagentHeldSignedRoom(ctx context.Context, lead sessionlaunch.LeadCustody, endpoint string) error {
	dotdir := filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir")
	executable := filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	pin, view, peer, err := ownerlaunch.ConnectRoomHistory(ctx, dotdir, executable, lead.Owner, lead.Supervisor.ControlGroup)
	if err != nil {
		return err
	}
	defer pin.Close()
	defer view.Close()
	if !view.SupportsPrivateIRC() {
		return sessionlaunch.ErrHeld
	}
	routes, err := snajpagentLiveIRCRoutes(ctx, view, endpoint, lead.Spec.Worker)
	if err != nil {
		return err
	}
	var selected sessionview.IRCObservation
	for _, route := range routes {
		if isSnajpagentRoomOperatorRoute(route, endpoint) {
			if selected != (sessionview.IRCObservation{}) {
				return sessionlaunch.ErrHeld
			}
			selected = route
		}
	}
	if selected == (sessionview.IRCObservation{}) {
		return sessionlaunch.ErrHeld
	}
	state := pin.State
	cut := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	page, err := view.ReadIRC(ctx, selected, cut, 0)
	if err != nil || page.StreamReset || peer(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return pin.RecheckRoomPrefix(ctx, selected)
}
