//go:build linux

package supervisor

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const (
	IRCRoomAttach   = "irc-room-attach"
	IRCRoomRun      = "irc-room-run"
	IRCRoomStatus   = "irc-room-status"
	IRCRoomOperator = "irc-room-operator"
	IRCRoomRelease  = "irc-room-release"
)

// RoomTimeouts returns the handler and caller limits for a Room exchange.
// A replacement RUN serially admits every owner before confirming the room.
func (r IRCWireRequest) RoomTimeouts(host Descriptor) (handler, caller time.Duration) {
	if r.Version == 2 && r.Operation == IRCRoomRun && host.ReplacesRequestID != "" {
		return 30 * time.Second, 33 * time.Second
	}
	return 15 * time.Second, WorkerWireLaunchWait
}

type IRCRoomOwner struct {
	Ref   WorkerRequestRef
	Owner ownerlaunch.Owner
}

type IRCRoomGrant struct {
	Endpoint      string
	Owners        []IRCRoomOwner // lead, then roster order
	RecoveryEpoch uint64         // zero for the legacy, terminal-cut protocol
	// HeldInitialAdmit belongs to the original synchronous recovery request.
	// Clear it before retaining the grant in a room or starting its watch.
	HeldInitialAdmit func(context.Context, func(IRCRoomGrant) error) error `json:"-"`
}

type IRCRoomAuthority struct {
	Admit func(context.Context, Observation, IRCWireRequest, func(IRCRoomGrant) error) error
	// Watch reports a typed loss as it is recorded, before returning.
	Watch          func(context.Context, Observation, IRCWireRequest, func() bool, func(func() error), func(error)) error
	Fence          func(context.Context, Observation, IRCWireRequest) error
	Recovery       *IRCRoomRecoveryAuthority
	recoveryNative ircRoomRecoveryNative
}

// A room lives only in the supervisor that owns the authenticated writer
// descriptors. The authority watcher can shut streams down immediately without
// taking the mutation slot or closing descriptors in use by an offer.
type ircRoom struct {
	generation   string
	grant        IRCRoomGrant
	stop         context.CancelFunc
	drain        func() error
	watch        context.Context
	pairs        map[string]*ircPair
	latch        *ircRoomLatch
	epochWriters map[string]*ircRoomEpochWriter
	run          map[string]*ircRoomCommand
	release      ircRoomCommand
	running      bool
	hostAttached bool
	released     bool
	streamMu     sync.Mutex
	// Published with the append-only owner list under streamMu.
	controls        map[string]*net.UnixConn
	extraLatches    map[*ircWriter]*ircRoomLatch
	joining         string // protected by the mutation slot
	cut             bool
	recovering      atomic.Bool
	recoveryStarted atomic.Bool
	recoveryBlocked bool // protected by the supervisor mutation slot
	loss            atomic.Pointer[IRCRoomLoss]
	reportLoss      atomic.Bool
	heldPeer        string // written under mutation and streamMu, observed by the watch
	nextPeer        int    // next watch scan start in peer order, under streamMu
}

func (r *ircRoom) cutStreams() {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	r.latch.cut()
	for _, latch := range r.extraLatches {
		latch.cut()
	}
	r.cut = true
	for _, pair := range r.pairs {
		pair.cutStreams()
	}
}

func (r *ircRoom) retain(address string, pair *ircPair) {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	if r.cut {
		pair.cutStreams()
	}
	r.pairs[address] = pair
}

func (r *ircRoom) live() bool {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	return !r.cut && r.watch.Err() == nil
}

func (r *ircRoom) forget(address string) {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	delete(r.pairs, address)
}

func (r *ircRoom) holdPeer(address string) {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	r.heldPeer = address
}

// Never send a second command over a channel where the first exact reply may
// still be queued. The command stays owned by the original room and owner.
type ircRoomCommand struct {
	issued bool
	proved bool
}

func (c *ircRoomCommand) exchange(ctx context.Context, w *ircWriter, side, command, response byte, endpoint string, admit admitIRCEffect) error {
	if c.proved {
		return ctx.Err()
	}
	if w.pendingRelease != nil || w.pendingRun != nil && w.pendingRun != c ||
		w.pendingContactRelease != nil || !writerChannelOpen(w.channel) {
		return ErrIdentity
	}
	frame := w.frame(side, command, 0, endpoint)
	if !c.issued {
		issue := func() error {
			c.issued = true
			w.pendingRun = c
			return writeWriterPacket(ctx, w.channel, frame[:])
		}
		if admit == nil {
			if err := issue(); err != nil {
				return err
			}
		} else if err := issueIRCEffect(ctx, admit, issue); err != nil {
			return err
		}
	}
	frame[1] = response
	if err := readIRCFrame(ctx, w, frame); err != nil {
		return err
	}
	c.proved = true
	w.pendingRun = nil
	return nil
}

func (s *workerServer) handleIRCRoom(ctx context.Context, request IRCWireRequest) IRCWireReply {
	return s.handleIRCRoomRequest(ctx, request, s.proveIRCRoomJoins)
}

func (s *workerServer) handleIRCRoomRequest(ctx context.Context, request IRCWireRequest, proveJoins func(context.Context, *ircRoom) (sessionview.ManagedAuthDirectory, error)) IRCWireReply {
	reply := IRCWireReply{Request: request, Outcome: "held"}
	if request.Host != s.scope.Host.WorkerHost() || s.team == nil {
		return reply
	}
	authority := s.roomAuthority()
	if authority.Admit == nil || authority.Watch == nil || authority.Fence == nil {
		return reply
	}
	generation := s.mutation.Load()
	if generation%2 != 0 || !s.mutation.CompareAndSwap(generation, generation+1) {
		return reply
	}
	defer s.mutation.Add(1)

	wait, _ := request.RoomTimeouts(s.scope.Host.Descriptor)
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var grant IRCRoomGrant
	if err := authority.Admit(ctx, s.scope.Host, request, func(current IRCRoomGrant) error {
		if !s.matchesIRCRoom(current) {
			return ErrIdentity
		}
		grant = current
		return nil
	}); err != nil || len(grant.Owners) < 2 {
		return reply
	}
	heldInitial := grant.HeldInitialAdmit
	grant.HeldInitialAdmit = nil
	if heldInitial != nil && (grant.RecoveryEpoch != 1 || request.Operation != IRCRoomAttach) {
		return reply
	}
	room := s.ircRoom
	if room != nil {
		if room.generation != request.Generation || room.grant.RecoveryEpoch != grant.RecoveryEpoch {
			return reply
		}
		if !room.admits(request.Operation, grant) && !s.appendRoomOwner(room, request, grant) {
			return reply
		}
	}
	if grant.RecoveryEpoch != 0 {
		if !authority.canRecover() {
			return reply
		}
		if request.Operation == IRCRoomRelease {
			if room != nil && s.releaseLifecycleIRCRoomEpoch(ctx, room, request, authority) == nil {
				reply.Outcome = "released"
			}
			return reply
		}
		// The initial Full launcher must already have written the capable
		// grant. An ordinary request cannot restart or rebind a later epoch.
		if room == nil && grant.RecoveryEpoch == 1 && request.Operation == IRCRoomAttach && s.ircPair == nil {
			var err error
			room, err = s.activateInitialIRCRoomEpoch(ctx, request, grant, authority, heldInitial)
			if err != nil {
				return reply
			}
		}
		if room == nil || !room.running {
			return reply
		}
	}
	if room == nil {
		if request.Operation != IRCRoomAttach || s.ircPair != nil {
			return reply
		}
		room = s.startIRCRoom(ctx, request, grant, authority)
		if room == nil {
			return reply
		}
		s.ircRoom = room
	}
	if request.Operation == IRCRoomRelease {
		if s.releaseIRCRoom(ctx, room) == nil {
			reply.Outcome = "released"
		}
		return reply
	}
	if !room.live() || room.released {
		return reply
	}
	admit := func(ctx context.Context, issue func() error) error {
		return authority.Admit(ctx, s.scope.Host, request, func(current IRCRoomGrant) error {
			if !room.admits(request.Operation, current) || room.grant.RecoveryEpoch != current.RecoveryEpoch ||
				!s.matchesIRCRoom(current) || !room.live() || room.drain() != nil {
				return ErrIdentity
			}
			return issue()
		})
	}
	publish := ctx.Err
	if room.grant.RecoveryEpoch != 0 {
		publish = func() error { return room.verifyEpochReady(ctx) }
	}
	switch request.Operation {
	case IRCRoomAttach:
		if room.joining != "" {
			if room.joining != request.Member {
				return reply
			}
			// The existing seats have proved Prepare and Run. Only the
			// appended seat needs a new, initially closed latch.
			if grant.RecoveryEpoch != 0 {
				if err := authority.recoveryNative.rejoin(ctx, room, admit, false); err != nil {
					if errors.Is(err, errIRCRoomRecoveryCut) {
						room.cutStreams()
						room.stop()
						go s.recoverCutIRCRoom(room, room.recoveryRequest(s.scope.Host), authority)
					}
					return reply
				}
			} else {
				if s.attachIRCRoomMember(ctx, room, request.Member, admit, s.proveIRCRoomRejoinIdle) != nil {
					return reply
				}
				directory, err := s.proveIRCWriterJoins(ctx, grant.Endpoint, grant.Owners[len(grant.Owners)-1], true)
				if err != nil || s.runIRCRoom(ctx, room, admit, directory) != nil {
					return reply
				}
			}
			if issueIRCEffect(ctx, admit, func() error {
				return room.admitJoiner(ctx, request.Member, s.ircWriters[request.Member])
			}) != nil {
				return reply
			}
			if publish() == nil {
				reply.Outcome = "attached"
			}
		} else if s.attachIRCRoomMember(ctx, room, request.Member, admit, s.proveIRCRoomRejoinIdle) == nil {
			reply.Outcome = "attached"
		}
	case IRCRoomOperator:
		if !room.running {
			return reply
		}
		_, err := s.proveIRCWriterJoins(ctx, room.grant.Endpoint, room.grant.Owners[0], false)
		if err == nil &&
			issueIRCEffect(ctx, admit, publish) == nil {
			reply.Outcome = "running"
		}
	case IRCRoomRun, IRCRoomStatus:
		if request.Operation == IRCRoomStatus && (!room.running || room.joining != "") {
			return reply
		}
		directory, err := proveJoins(ctx, room)
		if err != nil {
			// JOIN proof is a read. Keep the grant and attached streams so
			// the same room can retry. Transport and authority loss have
			// their own release and fencing paths.
			return reply
		}
		if !room.running && s.runIRCRoom(ctx, room, admit, directory) != nil {
			return reply
		}
		if issueIRCEffect(ctx, admit, publish) == nil {
			reply.Outcome = "running"
		}
	}
	return reply
}

// Publish the control to the watch in the same step that opens the
// latch. A disconnect before this point must leave the latch closed.
func (r *ircRoom) admitJoiner(ctx context.Context, address string, writer *ircWriter) error {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	if r.cut || r.watch.Err() != nil || ctx.Err() != nil || !writerChannelOpen(writer.channel) {
		return ErrIdentity
	}
	if r.grant.RecoveryEpoch != 0 {
		if err := r.extraLatches[writer].enable(); err != nil {
			return err
		}
	}
	r.controls[address] = writer.channel
	r.pairs[address].joining = false
	r.joining = ""
	return nil
}

// The fresh grant and all writer witnesses have already been checked
// under the server mutation slot. A live room may only gain its last peer.
func (s *workerServer) appendRoomOwner(room *ircRoom, request IRCWireRequest, grant IRCRoomGrant) bool {
	n := len(room.grant.Owners)
	if request.Operation != IRCRoomAttach && request.Operation != IRCRoomRelease || n < 2 || len(grant.Owners) != n+1 ||
		room.grant.Endpoint != grant.Endpoint || !slices.Equal(room.grant.Owners, grant.Owners[:n]) ||
		request.Operation == IRCRoomAttach && grant.Owners[n].Ref.Member != request.Member || room.joining != "" || room.released {
		return false
	}
	address := grant.Owners[n].Ref.Member
	writer := s.ircWriters[address]
	room.streamMu.Lock()
	defer room.streamMu.Unlock()
	if request.Operation == IRCRoomRelease {
		// Ready was committed but the joining writer may never have
		// received Prepare. Release retires only prepared writers.
		room.grant.Owners = slices.Clone(grant.Owners)
		return true
	}
	if writer == nil || !room.running || room.watch.Err() != nil || room.cut || room.heldPeer != "" ||
		room.controls == nil || room.controls[address] != nil || !writerChannelOpen(writer.channel) {
		return false
	}
	if grant.RecoveryEpoch != 0 {
		latch, err := newIRCRoomLatch()
		if err != nil {
			return false
		}
		if room.extraLatches == nil {
			room.extraLatches = make(map[*ircWriter]*ircRoomLatch)
		}
		room.extraLatches[writer] = latch
	}
	// The watch only covers established writers. Admit this control
	// after the new pair has joined and its latch has opened.
	room.grant.Owners = slices.Clone(grant.Owners)
	room.joining = request.Member
	return true
}

func (r *ircRoom) admits(operation string, grant IRCRoomGrant) bool {
	if r.matches(grant) {
		return true
	}
	// The lead still owns the operator route between Ready and Attach.
	// Status and further Add requests require the entire roster.
	n := len(r.grant.Owners)
	return operation == IRCRoomOperator && r.running && r.joining == "" && n >= 2 &&
		len(grant.Owners) == n+1 && r.grant.Endpoint == grant.Endpoint &&
		slices.Equal(r.grant.Owners, grant.Owners[:n])
}

func (r *ircRoom) matches(grant IRCRoomGrant) bool {
	return r.grant.Endpoint == grant.Endpoint && slices.Equal(r.grant.Owners, grant.Owners)
}

// Only workers resumed together carry the same native update ID. A peer
// started in this supervisor after release has no update to replay. Its
// launch and Ready witness are still bound to the exact roster grant.
func (w *ircWriter) matchesRoomUpdate(lead *ircWriter) bool {
	if w.startedPeer {
		return w.updateResume.OperationID == "" && w.recoveryOperation == ""
	}
	return w.updateResume.OperationID == lead.updateResume.OperationID
}

func (s *workerServer) matchesIRCRoom(grant IRCRoomGrant) bool {
	if len(grant.Owners) < 2 || grant.Owners[0].Ref.Member != "lead" {
		return false
	}
	lead := s.managedReady.Load()
	leadWriter := s.ircWriters["lead"]
	if leadWriter == nil {
		return false
	}
	seen := make(map[string]bool, len(grant.Owners))
	for _, owner := range grant.Owners {
		address := owner.Ref.Member
		if seen[address] {
			return false
		}
		seen[address] = true
		writer := s.ircWriters[address]
		if writer == nil || writer.version != 2 || writer.owner != owner.Owner ||
			writer.nativeTeamFallback != leadWriter.nativeTeamFallback ||
			writer.nativeDirect != leadWriter.nativeDirect || writer.primaryDaybreak != leadWriter.primaryDaybreak ||
			!writer.matchesRoomUpdate(leadWriter) {
			return false
		}
		if address == "lead" {
			if lead == nil || lead.ref != owner.Ref || lead.receipt.State != WorkerReady || lead.receipt.Owner != owner.Owner {
				return false
			}
			continue
		}
		value, _ := s.memberOutcomes.Load(address)
		member, ok := value.(workerOutcomeWitness)
		if !ok || member.ref != owner.Ref || member.receipt.State != WorkerReady || member.receipt.Owner != owner.Owner {
			return false
		}
	}
	return true
}

func (s *workerServer) startIRCRoom(ctx context.Context, request IRCWireRequest, grant IRCRoomGrant, authority IRCRoomAuthority) *ircRoom {
	room := s.newIRCRoom(request, grant)
	if !s.watchIRCRoom(ctx, room, request, authority) {
		return nil
	}
	return room
}

func (s *workerServer) newIRCRoom(request IRCWireRequest, grant IRCRoomGrant) *ircRoom {
	watch, stop := context.WithCancel(s.teamContext)
	room := &ircRoom{generation: request.Generation, grant: grant, stop: stop, watch: watch,
		pairs: make(map[string]*ircPair), run: make(map[string]*ircRoomCommand)}
	if grant.RecoveryEpoch != 0 {
		// A persisted epoch without a latch is still an allocated epoch.
		// It must stay closed and follow ordinary exact retirement.
		room.latch, _ = newIRCRoomLatch()
		room.epochWriters = make(map[string]*ircRoomEpochWriter, len(grant.Owners))
	}
	return room
}

func (s *workerServer) watchIRCRoom(ctx context.Context, room *ircRoom, request IRCWireRequest, authority IRCRoomAuthority) bool {
	grant, watch := room.grant, room.watch
	if grant.RecoveryEpoch != 0 && room.latch == nil {
		room.cutStreams()
		room.stop()
		return false
	}
	armed := make(chan func() error, 1)
	controls := make(map[string]*net.UnixConn, len(grant.Owners))
	for _, owner := range grant.Owners {
		address := owner.Ref.Member
		controls[address] = s.ircWriters[address].channel
	}
	room.controls = controls
	checkWriters := func() bool {
		room.streamMu.Lock()
		for _, control := range controls {
			if !writerChannelOpen(control) {
				room.streamMu.Unlock()
				room.rememberLoss(&IRCRoomLoss{Kind: IRCRoomWatchWriterControl})
				return false
			}
		}
		room.streamMu.Unlock()
		s.reconnectIRCRoomPeer(room, request, controls)
		return true
	}
	go func() {
		err := authority.Watch(watch, s.scope.Host, request, checkWriters,
			func(drain func() error) { armed <- drain }, room.rememberLoss)
		lost := watch.Err() == nil
		if lost {
			room.rememberLoss(err)
		}
		room.cutStreams()
		room.stop()
		if lost {
			if grant.RecoveryEpoch != 0 && authority.canRecover() {
				s.recoverCutIRCRoom(room, request, authority)
				return
			}
			report := room.claimLossReport(IRCRoomLoss{Kind: IRCRoomWatchUnknown})
			fence, cancel := context.WithTimeout(s.teamContext, ircControlWait)
			defer cancel()
			fenced := authority.Fence(fence, s.scope.Host, request) == nil
			released := fenced && s.retireIRCRoom(fence, room)
			if report {
				room.logLoss(fenced, released)
			}
		}
	}()
	select {
	case room.drain = <-armed:
		if room.drain != nil && room.live() {
			return true
		}
	case <-watch.Done():
	case <-ctx.Done():
	}
	room.cutStreams()
	room.stop()
	return false
}

// Authority loss closes streams before trying the mutation slot. If native
// still owns control, retain an exact release witness for ordinary recovery.
func (s *workerServer) retireIRCRoom(ctx context.Context, room *ircRoom) bool {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		generation := s.mutation.Load()
		if generation%2 == 0 && s.mutation.CompareAndSwap(generation, generation+1) {
			defer s.mutation.Add(1)
			return s.ircRoom == room && s.releaseIRCRoom(ctx, room) == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
	return false
}

func (s *workerServer) attachIRCRoomMember(ctx context.Context, room *ircRoom, address string, admit admitIRCEffect,
	checkIdle func(context.Context, IRCRoomOwner) error,
) error {
	index := slices.IndexFunc(room.grant.Owners[1:], func(owner IRCRoomOwner) bool { return owner.Ref.Member == address })
	previous := room.pairs[address]
	if index < 0 || room.running && (previous == nil && room.joining != address || room.heldPeer != "" && room.heldPeer != address) {
		return ErrIdentity
	}
	var checkClient func(context.Context) error
	if room.joining == address {
		checkClient = func(ctx context.Context) error { return ctx.Err() }
	}
	if previous != nil {
		if previous.streamsLive() {
			return issueIRCEffect(ctx, admit, ctx.Err)
		}
		if err := issueIRCEffect(ctx, admit, ctx.Err); err != nil {
			return err
		}
		if room.running {
			if lead := s.ircWriters["lead"]; lead.pendingContactRelease != nil {
				if err := lead.pendingContactRelease.release(ctx); err != nil {
					return err
				}
			}
		}
		var releaseAdmit admitIRCEffect
		if room.running && room.grant.RecoveryEpoch != 0 {
			releaseAdmit = func(ctx context.Context, issue func() error) error {
				return admit(ctx, func() error {
					room.streamMu.Lock()
					defer room.streamMu.Unlock()
					if room.cut || room.watch.Err() != nil {
						return errIRCRoomRecoveryCut
					}
					if err := ctx.Err(); err != nil {
						return err
					}
					return issue()
				})
			}
		}
		if err := previous.releasePairAdmitted(ctx, room.running, releaseAdmit); err != nil {
			if room.running {
				if previous.releaseInvalid {
					s.fenceIncompleteIRCRoom(room, address, IRCRoomInvalidRelease)
				} else {
					room.holdPeer(address)
				}
			}
			return err
		}
		if room.running {
			room.holdPeer("")
			// Keep the released pair as the retry witness until its
			// replacement has reached a provable transfer boundary.
			// A busy client must not keep reserving the shared host.
			owner := room.grant.Owners[index+1]
			if err := checkIdle(ctx, owner); err != nil {
				return err
			}
			checkClient = func(ctx context.Context) error {
				if err := checkIdle(ctx, owner); err != nil {
					return err
				}
				if !room.live() || room.drain() != nil {
					return ErrIdentity
				}
				return ctx.Err()
			}
		} else {
			room.forget(address)
		}
	}
	var attempted *ircPair
	admittedInitialAttach := previous == nil && s.scope.Host.Descriptor.ReplacesRequestID != ""
	_, err := activateIRCPair(ctx, s.ircWriters["lead"], s.ircWriters[address], room.grant.Endpoint, admit, func(pair *ircPair) {
		attempted = pair
		pair.joining = room.joining == address
		if room.grant.RecoveryEpoch != 0 && pair.joining {
			pair.epochRoom = room
		}
		room.retain(address, pair)
	}, checkClient, admittedInitialAttach)
	if err == nil {
		room.hostAttached = true
		return nil
	}
	if attempted == nil {
		return err
	}
	if attempted.offered {
		if attempted.rejoinHeld {
			// Keep the receipt owner for retirement even if authority
			// was lost while the replacement was in flight.
			room.holdPeer(address)
			if room.live() && room.drain() == nil {
				return err
			}
		}
		// An interrupted descriptor transfer can retire the host control.
		// Shut down every link on this endpoint before reporting the hold.
		s.fenceIncompleteIRCRoom(room, address, IRCRoomUncertainOffer)
	} else if checkClient != nil && previous != nil {
		room.retain(address, previous)
	} else {
		room.forget(address)
	}
	return err
}

func (s *workerServer) fenceIncompleteIRCRoom(room *ircRoom, address string, kind IRCRoomLossKind) {
	authority := s.roomAuthority()
	if room.grant.RecoveryEpoch != 0 && authority.canRecover() {
		room.rememberLoss(&IRCRoomLoss{Kind: kind})
		room.recoveryBlocked = true
		room.cutStreams()
		room.stop()
		go s.recoverCutIRCRoom(room, room.recoveryRequest(s.scope.Host), authority)
		return
	}
	report := room.claimLossReport(IRCRoomLoss{Kind: kind})
	room.cutStreams()
	room.stop()
	fence, cancel := context.WithTimeout(s.teamContext, ircControlWait)
	defer cancel()
	err := s.team.RoomIRC.Fence(fence, s.scope.Host, IRCWireRequest{
		Version: 2, Host: s.scope.Host.WorkerHost(), Operation: IRCRoomAttach, Member: address, Generation: room.generation,
	})
	if report {
		// Avoid holding the caller's mutation slot while writing diagnostics.
		go room.logLoss(err == nil, false)
	}
}

// The room's existing authority watch also observes peer stream loss. One
// bounded attempt can replace an exact old pair, after native release proves
// it retired. The shared core and the other peers stay connected.
func (s *workerServer) reconnectIRCRoomPeer(room *ircRoom, request IRCWireRequest, controls map[string]*net.UnixConn) {
	room.streamMu.Lock()
	defer room.streamMu.Unlock()
	if !room.running || room.cut || room.watch.Err() != nil || room.recovering.Load() {
		return
	}
	peers := room.grant.Owners[1:]
	for offset := range peers {
		index := (room.nextPeer + offset) % len(peers)
		address := peers[index].Ref.Member
		if room.heldPeer != "" && room.heldPeer != address {
			continue
		}
		if pair := room.pairs[address]; pair != nil && !pair.streamsLive() && writerChannelOpen(controls[address]) {
			if !room.recovering.CompareAndSwap(false, true) {
				return
			}
			room.nextPeer = (index + 1) % len(peers)
			request.Operation, request.Member = IRCRoomAttach, address
			go func() {
				defer room.recovering.Store(false)
				ctx, cancel := context.WithTimeout(room.watch, 2*ircControlWait)
				defer cancel()
				_ = s.handleIRCRoom(ctx, request)
			}()
			return
		}
	}
}

func (p *ircPair) streamsLive() bool {
	p.streamMu.Lock()
	defer p.streamMu.Unlock()
	if p.cut {
		return false
	}
	var poll [4]unix.PollFd
	for role, streams := range p.streams {
		for side, fd := range streams {
			if fd < 0 {
				return false
			}
			poll[role*2+side] = unix.PollFd{Fd: int32(fd), Events: unix.POLLRDHUP}
		}
	}
	n, err := pollWriterFDs(poll[:], unix.Poll)
	return err == nil && n == 0
}

func (s *workerServer) proveIRCRoomJoins(ctx context.Context, room *ircRoom) (sessionview.ManagedAuthDirectory, error) {
	var directory sessionview.ManagedAuthDirectory
	lead := s.ircWriters["lead"]
	enrolled := !room.running && (lead.nativeTeamFallback || lead.nativeDirect)
	for _, owner := range room.grant.Owners {
		if address := owner.Ref.Member; address != "lead" {
			pair := room.pairs[address]
			if pair == nil || !pair.streamsLive() {
				return sessionview.ManagedAuthDirectory{}, ErrIdentity
			}
		}
		current, err := s.proveIRCWriterJoins(ctx, room.grant.Endpoint, owner, !room.running)
		if err != nil {
			return sessionview.ManagedAuthDirectory{}, err
		}
		if enrolled {
			if current.Inode == 0 || directory.Inode != 0 && current != directory {
				return sessionview.ManagedAuthDirectory{}, ErrIdentity
			}
			directory = current
		}
	}
	return directory, ctx.Err()
}

func (s *workerServer) proveIRCWriterJoins(ctx context.Context, endpoint string, owner IRCRoomOwner, wait bool) (sessionview.ManagedAuthDirectory, error) {
	writer := s.ircWriters[owner.Ref.Member]
	if writer == nil {
		return sessionview.ManagedAuthDirectory{}, ErrIdentity
	}
	return s.proveIRCWriterJoinsAfter(ctx, endpoint, owner, writer, writer.resumeRoomCut, wait)
}

func (s *workerServer) proveIRCWriterJoinsAfter(ctx context.Context, endpoint string, owner IRCRoomOwner,
	writer *ircWriter, cut uint64, wait bool,
) (sessionview.ManagedAuthDirectory, error) {
	if writer == nil || writer.owner != owner.Owner {
		return sessionview.ManagedAuthDirectory{}, ErrIdentity
	}
	recovery := writer.recoveryOperation
	dotdir := filepath.Join(s.scope.InstanceDirectory, "members", owner.Ref.Member, "dotdir")
	ctx, cancel := context.WithTimeout(ctx, ircControlWait)
	defer cancel()
	view, peer, err := ownerlaunch.ConnectView(ctx, dotdir, s.scope.Executable, owner.Owner, s.scope.Host.ControlGroup)
	if err != nil {
		return sessionview.ManagedAuthDirectory{}, err
	}
	defer view.Close()
	if !view.SupportsPrivateIRC() {
		return sessionview.ManagedAuthDirectory{}, ErrIdentity
	}
	for {
		state, err := view.NextState(ctx)
		if err != nil {
			return sessionview.ManagedAuthDirectory{}, err
		}
		update := state.UpdateResume
		if update.Status != "" || writer.updateResume.OperationID != "" {
			// Only the exact staged successor can bind a post-cut join.
			// An initial RUN requires every seat to still be latched.
			if !update.Matches(writer.updateResume) || update.Status == sessionview.UpdateResumeReleased && wait {
				return sessionview.ManagedAuthDirectory{}, ErrIdentity
			}
			if update.Status == sessionview.UpdateResumeHeld {
				if wait {
					continue
				}
				return sessionview.ManagedAuthDirectory{}, ErrIdentity
			}
		}
		var routes []sessionview.IRCObservation
		if cut != 0 {
			routes, err = view.ResumedRoomRoutes(ctx, endpoint, cut)
		} else {
			routes, err = view.IRCRoutes(ctx, endpoint)
		}
		if err != nil {
			return sessionview.ManagedAuthDirectory{}, err
		}
		if recovery != "" && state.ContextRecovery.Operation != recovery {
			return sessionview.ManagedAuthDirectory{}, ErrIdentity
		}
		if JoinedIRCRoom(routes, cut != 0 || recovery != "") &&
			(recovery == "" || state.ContextRecovery.Status == "joining" || state.ContextRecovery.Status == "released") {
			return state.AuthDirectory, peer(ctx)
		}
		if !wait {
			return sessionview.ManagedAuthDirectory{}, ErrIdentity
		}
	}
}

func (s *workerServer) proveIRCRoomRejoinIdle(ctx context.Context, owner IRCRoomOwner) error {
	dotdir := filepath.Join(s.scope.InstanceDirectory, "members", owner.Ref.Member, "dotdir")
	view, peer, err := ownerlaunch.ConnectView(ctx, dotdir, s.scope.Executable, owner.Owner, s.scope.Host.ControlGroup)
	if err != nil {
		return err
	}
	state, stateErr := view.NextState(ctx)
	peerErr, closeErr := peer(ctx), view.Close()
	if stateErr != nil || peerErr != nil || closeErr != nil || state.Active || state.ActiveTurnID != "" {
		return ErrIdentity
	}
	return ctx.Err()
}

// JoinedIRCRoom verifies both participant joins on the selected endpoint.
func JoinedIRCRoom(routes []sessionview.IRCObservation, samePair bool) bool {
	var agent, operator sessionview.IRCRoute
	for _, route := range routes {
		if route.Route.Room != "#team" || !route.Connected || !route.Joined {
			continue
		}
		switch route.Route.Identity {
		case "agent":
			if agent.Room != "" {
				return false
			}
			agent = route.Route
		case "operator":
			if operator.Room != "" {
				return false
			}
			operator = route.Route
		}
	}
	return agent.Room != "" && operator.Room != "" &&
		(!samePair || agent.Connection == operator.Connection && agent.Generation == operator.Generation)
}

func (s *workerServer) runIRCRoom(ctx context.Context, room *ircRoom, admit admitIRCEffect, directory sessionview.ManagedAuthDirectory) error {
	lead := s.ircWriters["lead"]
	if lead.nativeTeamFallback || lead.nativeDirect {
		roomAdmit := admit
		admit = func(ctx context.Context, issue func() error) error {
			return roomAdmit(ctx, func() error {
				if !ownerlaunch.MatchesManagedAuthDirectory(s.scope.AuthDirectory, directory) || ctx.Err() != nil {
					return ErrIdentity
				}
				return issue()
			})
		}
	}
	// The lead can only issue work after every peer was released.
	owners := append(slices.Clone(room.grant.Owners[1:]), room.grant.Owners[0])
	for _, owner := range owners {
		address := owner.Ref.Member
		command := room.run[address]
		if command == nil {
			command = &ircRoomCommand{}
			room.run[address] = command
		}
		side := byte(1)
		if address == "lead" {
			side = 0
			for _, pair := range room.pairs {
				if !pair.streamsLive() {
					return ErrIdentity
				}
			}
		}
		step, cancel := context.WithTimeout(ctx, ircControlWait)
		err := command.exchange(step, s.ircWriters[address], side, ircRun, ircRunning, room.grant.Endpoint, admit)
		cancel()
		if err != nil {
			return err
		}
	}
	room.streamMu.Lock()
	room.running = true
	room.streamMu.Unlock()
	return nil
}

func (s *workerServer) releaseIRCRoom(ctx context.Context, room *ircRoom) error {
	room.cutStreams()
	room.stop()
	if room.released {
		return nil
	}
	// Lifecycle releases the Team room before fencing the contacts. Clear
	// only the exact pending receipt on the shared lead lane first.
	if lead := s.ircWriters["lead"]; lead != nil && lead.pendingContactRelease != nil {
		if err := lead.pendingContactRelease.release(ctx); err != nil {
			return err
		}
	}
	for _, owner := range room.grant.Owners {
		address := owner.Ref.Member
		command := room.run[address]
		if command == nil || !command.issued || command.proved {
			continue
		}
		side := byte(1)
		if address == "lead" {
			side = 0
		}
		if err := command.exchange(ctx, s.ircWriters[address], side, ircRun, ircRunning, room.grant.Endpoint, nil); err != nil {
			return err
		}
	}
	if address := room.heldPeer; address != "" {
		if err := room.pairs[address].releasePair(ctx, true); err != nil {
			return err
		}
		room.forget(address)
		room.holdPeer("")
	}
	for _, member := range room.grant.Owners[1:] {
		if pair := room.pairs[member.Ref.Member]; pair != nil {
			if err := pair.release(ctx); err != nil {
				return err
			}
			room.forget(member.Ref.Member)
		}
	}
	if room.hostAttached {
		if err := room.release.exchange(ctx, s.ircWriters["lead"], 0, ircRelease, ircReleased, room.grant.Endpoint, nil); err != nil {
			return err
		}
	}
	room.released = true
	return nil
}
