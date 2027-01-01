//go:build linux

package supervisor

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const ircRoomReconnectCapability = "irc_room_reconnect_v1"

type ircRoomEpochWriter struct {
	cut                         uint64
	prepare, hold, run, release ircRoomEpochCommand
}

type ircRoomWireRecovery struct{ server *workerServer }

func (s *workerServer) roomAuthority() IRCRoomAuthority {
	authority := s.team.RoomIRC
	if authority.Recovery != nil && authority.recoveryNative == nil {
		authority.recoveryNative = ircRoomWireRecovery{server: s}
	}
	return authority
}

func (n ircRoomWireRecovery) hold(ctx context.Context, room *ircRoom, admit admitIRCEffect) error {
	s := n.server
	if lead := s.ircWriters["lead"]; lead.pendingContactRelease != nil {
		if err := lead.pendingContactRelease.releaseAdmitted(ctx, admit); err != nil {
			return roomRecoveryReplyError(err)
		}
	}
	for _, owner := range room.grant.Owners[1:] {
		if pair := room.pairs[owner.Ref.Member]; pair != nil {
			if err := pair.drainPendingRejoin(ctx); err != nil {
				return roomRecoveryReplyError(err)
			}
			if err := pair.drainIssuedRelease(ctx); err != nil {
				return roomRecoveryReplyError(err)
			}
		}
	}
	for _, owner := range room.grant.Owners {
		state := room.epochWriters[owner.Ref.Member]
		if state == nil {
			continue
		}
		writer := s.ircWriters[owner.Ref.Member]
		if err := state.prepare.drain(ctx, writer); err != nil {
			return err
		}
		if err := state.run.drain(ctx, writer); err != nil {
			return err
		}
	}
	for side, owner := range room.grant.Owners {
		state := room.epochWriters[owner.Ref.Member]
		if state == nil || !state.prepare.proved {
			continue
		}
		writer := s.ircWriters[owner.Ref.Member]
		if err := state.hold.exchange(ctx, room, writer, roomEpochSide(side == 0), ircRoomHold, ircRoomHeld, 0, admit); err != nil {
			return err
		}
	}
	return nil
}

func (n ircRoomWireRecovery) release(ctx context.Context, room *ircRoom, admit admitIRCEffect) error {
	for _, owner := range roomEpochLeadLast(room) {
		address := owner.Ref.Member
		state := room.epochWriters[address]
		if state == nil || !state.prepare.proved {
			continue
		}
		if !state.hold.proved {
			return ErrIdentity
		}
		writer := n.server.ircWriters[address]
		if err := state.release.exchange(ctx, room, writer, roomEpochSide(address == "lead"), ircRoomRelease, ircRoomReleased, ircRoomReleaseBusy, admit); err != nil {
			return err
		}
		writer.paired = false
	}
	// The scoped release retired native's old transfers. Dispose only our
	// copies here: ordinary pair RELEASE is invalid once native is held.
	for _, owner := range room.grant.Owners[1:] {
		address := owner.Ref.Member
		if pair := room.pairs[address]; pair != nil {
			pair.shutdownStreams()
			room.forget(address)
		}
	}
	room.holdPeer("")
	return nil
}

// The exact legacy lifecycle request already passed its dedicated admission.
// Repeat that authority at every scoped command; the ordinary recovery
// allowance is unavailable once the durable withdrawal has won.
func (s *workerServer) releaseLifecycleIRCRoomEpoch(ctx context.Context, room *ircRoom,
	request IRCWireRequest, authority IRCRoomAuthority,
) error {
	room.cutStreams()
	room.stop()
	if room.released {
		return nil
	}
	// An appended writer may have disappeared while its latch was
	// still closed. Keep checking its identity in the full grant, but
	// require control replies only from the remaining participants.
	var lost *ircWriter
	if w := s.ircWriters[room.joining]; w != nil && room.joining != "" {
		if latch := room.extraLatches[w]; latch != nil && !latch.enabled && !writerChannelOpen(w.channel) {
			lost = w
			delete(room.epochWriters, room.joining)
		}
	}
	admit := func(ctx context.Context, issue func() error) error {
		return authority.Admit(ctx, s.scope.Host, request, func(grant IRCRoomGrant) error {
			if !room.matches(grant) || grant.RecoveryEpoch != room.grant.RecoveryEpoch ||
				!s.roomWritersLiveExcept(grant, lost) {
				return ErrIdentity
			}
			return issue()
		})
	}
	if err := authority.recoveryNative.hold(ctx, room, admit); err != nil {
		return err
	}
	if err := authority.recoveryNative.release(ctx, room, admit); err != nil {
		return err
	}
	room.released = true
	return nil
}

func roomRecoveryHasTime(ctx context.Context, allowance time.Duration) bool {
	deadline, bounded := ctx.Deadline()
	return ctx.Err() == nil && (!bounded || time.Until(deadline) > allowance)
}

func (n ircRoomWireRecovery) rejoin(ctx context.Context, room *ircRoom, admit admitIRCEffect, yieldBetweenUnits bool) error {
	// Yield only between complete native effects. Each pass gets a chance
	// to advance; read-only route checks aren't progress toward that limit.
	advanced := false
	shouldYield := func(allowance time.Duration) bool {
		return yieldBetweenUnits && advanced && !roomRecoveryHasTime(ctx, allowance)
	}
	s := n.server
	// All seats must attest the negotiated capability and old ceiling before
	// selecting the capability on the first native control.
	for _, owner := range room.grant.Owners {
		address := owner.Ref.Member
		if room.epochWriters[address] == nil {
			cut, err := s.roomEpochStartCut(ctx, owner)
			if err != nil {
				return err
			}
			room.epochWriters[address] = &ircRoomEpochWriter{cut: cut}
		}
	}
	for side, owner := range room.grant.Owners {
		address := owner.Ref.Member
		state := room.epochWriters[address]
		if state.prepare.proved {
			continue
		}
		if shouldYield(ircControlWait) {
			return ErrIRCRoomRecoveryWait
		}
		if err := state.prepare.exchange(ctx, room, s.ircWriters[address], roomEpochSide(side == 0), ircRoomPrepare, ircRoomPrepared, ircRoomPrepareBusy, admit); err != nil {
			return err
		}
		advanced = true
	}
	pairAllowance := ircControlWait
	for _, owner := range room.grant.Owners[1:] {
		address := owner.Ref.Member
		if pair := room.pairs[address]; pair != nil && pair.streamsLive() {
			continue
		}
		if shouldYield(pairAllowance) {
			return ErrIRCRoomRecoveryWait
		}
		if room.joining == address {
			// Reuse the live peer repair protocol. A delayed acknowledgement
			// stays with this pair and is drained before another offer.
			if err := s.attachIRCRoomMember(ctx, room, address, admit, s.proveIRCRoomRejoinIdle); err != nil {
				return err
			}
			advanced = true
			continue
		}
		start := time.Now()
		_, err := activateIRCPair(ctx, s.ircWriters["lead"], s.ircWriters[address], room.grant.Endpoint, admit,
			func(pair *ircPair) {
				pair.epochRoom = room
				room.retain(address, pair)
			}, func(ctx context.Context) error { return ctx.Err() }, false)
		if err != nil {
			if pair := room.pairs[address]; pair != nil && pair.offered {
				// Drain under this now-cut epoch before another can be offered.
				return errIRCRoomRecoveryCut
			}
			return err
		}
		advanced = true
		pairAllowance = max(pairAllowance, time.Since(start))
	}
	if shouldYield(ircControlWait) {
		return ErrIRCRoomRecoveryWait
	}
	directory, err := n.proveRoutes(ctx, room)
	if err != nil {
		return err
	}
	runAdmit := admit
	if directory.Inode != 0 {
		runAdmit = func(ctx context.Context, issue func() error) error {
			return admit(ctx, func() error {
				if !ownerlaunch.MatchesManagedAuthDirectory(s.scope.AuthDirectory, directory) {
					return ErrIdentity
				}
				return issue()
			})
		}
	}
	for _, owner := range roomEpochLeadLast(room) {
		address := owner.Ref.Member
		state := room.epochWriters[address]
		if state.run.proved {
			continue
		}
		if shouldYield(ircControlWait) {
			return ErrIRCRoomRecoveryWait
		}
		if err := state.run.exchange(ctx, room, s.ircWriters[address], roomEpochSide(address == "lead"), ircRoomRun, ircRoomRunning, ircRoomRunBusy, runAdmit); err != nil {
			return err
		}
		advanced = true
	}
	if shouldYield(ircControlWait) {
		return ErrIRCRoomRecoveryWait
	}
	if _, err := n.proveRoutes(ctx, room); err != nil {
		return err
	}
	if shouldYield(ircControlWait) {
		return ErrIRCRoomRecoveryWait
	}
	for _, owner := range room.grant.Owners {
		address := owner.Ref.Member
		s.ircWriters[address].resumeRoomCut = room.epochWriters[address].cut
	}
	return nil
}

func (n ircRoomWireRecovery) proveRoutes(ctx context.Context, room *ircRoom) (sessionview.ManagedAuthDirectory, error) {
	var directory sessionview.ManagedAuthDirectory
	lead := n.server.ircWriters["lead"]
	enrolled := lead.nativeTeamFallback || lead.nativeDirect
	for _, owner := range room.grant.Owners {
		if !room.live() {
			return directory, errIRCRoomRecoveryCut
		}
		address := owner.Ref.Member
		if address != "lead" {
			pair := room.pairs[address]
			if pair == nil || !pair.streamsLive() {
				if room.joining == address {
					return directory, ErrIdentity
				}
				return directory, errIRCRoomRecoveryCut
			}
		}
		cut := room.epochWriters[address].cut
		// During an append only the joiner is latched. The other writers
		// have already released their update and must prove live routes.
		wait := !room.running || room.joining == address
		current, err := n.server.proveIRCWriterJoinsAfter(ctx, room.grant.Endpoint, owner, n.server.ircWriters[address], cut, wait)
		if err != nil {
			return directory, roomRecoveryReplyError(err)
		}
		if enrolled {
			if current.Inode == 0 || directory.Inode != 0 && current != directory ||
				!ownerlaunch.MatchesManagedAuthDirectory(n.server.scope.AuthDirectory, current) {
				return directory, ErrIdentity
			}
			directory = current
		}
	}
	return directory, nil
}

func (s *workerServer) roomEpochStartCut(ctx context.Context, owner IRCRoomOwner) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, ircControlWait)
	defer cancel()
	path := filepath.Join(s.scope.InstanceDirectory, "members", owner.Ref.Member, "dotdir")
	view, peer, err := ownerlaunch.ConnectView(ctx, path, s.scope.Executable, owner.Owner, s.scope.Host.ControlGroup)
	if err != nil {
		return 0, roomRecoveryReplyError(err)
	}
	defer view.Close()
	if !view.Supports(ircRoomReconnectCapability) || !view.SupportsPrivateIRC() {
		return 0, ErrIdentity
	}
	state, err := view.NextState(ctx)
	if err != nil {
		return 0, roomRecoveryReplyError(err)
	}
	if state.Active {
		return 0, ErrIRCRoomRecoveryWait
	}
	if state.Sequence == 0 {
		return 0, ErrIdentity
	}
	return state.Sequence, roomRecoveryReplyError(peer(ctx))
}

func roomRecoveryReplyError(err error) error {
	if !errors.Is(err, ErrIdentity) && ircControlDelayed(err) {
		return ErrIRCRoomRecoveryWait
	}
	return err
}

func roomEpochLeadLast(room *ircRoom) []IRCRoomOwner {
	return append(slices.Clone(room.grant.Owners[1:]), room.grant.Owners[0])
}

func roomEpochSide(lead bool) byte {
	if lead {
		return 0
	}
	return 1
}
