//go:build linux

package supervisor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

func TestIRCRoomOnlyReplacementRunGetsLongerExchange(t *testing.T) {
	for _, tc := range []struct {
		name        string
		version     int
		operation   string
		replacement bool
		handler     time.Duration
		caller      time.Duration
	}{
		{"replacement RUN", 2, IRCRoomRun, true, 30 * time.Second, 33 * time.Second},
		{"fresh RUN", 2, IRCRoomRun, false, 15 * time.Second, 18 * time.Second},
		{"Attach", 2, IRCRoomAttach, true, 15 * time.Second, 18 * time.Second},
		{"Status", 2, IRCRoomStatus, true, 15 * time.Second, 18 * time.Second},
		{"Operator", 2, IRCRoomOperator, true, 15 * time.Second, 18 * time.Second},
		{"Release", 2, IRCRoomRelease, true, 15 * time.Second, 18 * time.Second},
		{"v1", 1, "irc-activate", true, 15 * time.Second, 18 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var host Observation
				if tc.replacement {
					host.Descriptor.ReplacesRequestID = "0c64bce8-189a-4a63-a884-3ac964bf2320"
				}
				request := IRCWireRequest{Version: tc.version, Operation: tc.operation, Host: host.WorkerHost()}
				if handler, caller := request.RoomTimeouts(host.Descriptor); handler != tc.handler || caller != tc.caller {
					t.Errorf("handler/caller timeouts = %v/%v, want %v/%v", handler, caller, tc.handler, tc.caller)
				}
				if tc.version != 2 {
					return
				}
				var admitted time.Duration
				worker := workerServer{scope: WorkerScope{Host: host}, team: &TeamAuthority{RoomIRC: IRCRoomAuthority{
					Admit: func(ctx context.Context, _ Observation, _ IRCWireRequest, _ func(IRCRoomGrant) error) error {
						deadline, _ := ctx.Deadline()
						admitted = time.Until(deadline)
						return ErrIdentity
					},
					Watch: func(context.Context, Observation, IRCWireRequest, func() bool, func(func() error), func(error)) error {
						return ErrIdentity
					},
					Fence: func(context.Context, Observation, IRCWireRequest) error { return ErrIdentity },
				}}}
				if reply := worker.handleIRCRoom(t.Context(), request); reply.Outcome != "held" || admitted != tc.handler {
					t.Errorf("refused exchange = %q at %v, want held at %v", reply.Outcome, admitted, tc.handler)
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if reply := worker.handleIRCRoom(ctx, request); reply.Outcome != "held" || admitted != time.Second {
					t.Errorf("exchange with shorter parent = %q at %v", reply.Outcome, admitted)
				}
			})
		})
	}
}

func TestIRCRoomInitialReplacementAttachAdmissions(t *testing.T) {
	for _, tc := range []struct {
		name        string
		replacement bool
		crossUpdate bool
		refuseAt    int
		loseAck     bool
		watchLoss   bool
		want        int
	}{
		{name: "replacement", replacement: true, want: 6},
		{name: "crossed update", replacement: true, crossUpdate: true, want: 1},
		{name: "original", want: 7},
		{name: "first offer refused", replacement: true, refuseAt: 2, want: 2},
		{name: "second offer refused", replacement: true, refuseAt: 3, want: 3},
		{name: "first activation refused", replacement: true, refuseAt: 4, want: 4},
		{name: "second activation refused", replacement: true, refuseAt: 5, want: 5},
		{name: "confirmation refused", replacement: true, refuseAt: 6, want: 6},
		{name: "second offer acknowledgement lost", replacement: true, loseAck: true, want: 3},
		{name: "watch loss while the second offer is outstanding", replacement: true, loseAck: true, watchLoss: true, want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			team, cancelTeam := context.WithCancel(t.Context())
			defer cancelTeam()
			ctx, cancel := context.WithTimeout(team, 8*time.Second)
			defer cancel()
			lead, leadPeer := rejoinTestWriter(t, int32(os.Getpid()), "a")
			member, memberPeer := rejoinTestWriter(t, int32(os.Getpid())+1, "b")
			if tc.crossUpdate {
				lead.updateResume.OperationID = strings.Repeat("c", 32)
				member.updateResume.OperationID = strings.Repeat("d", 32)
			}
			defer rejoinTestStartClient(t, team, lead, leadPeer)()
			if !tc.loseAck {
				defer rejoinTestStartClient(t, team, member, memberPeer)()
			}
			leadRef, memberRef := WorkerRequestRef{Member: "lead"}, WorkerRequestRef{Member: "implementer0"}
			grant := IRCRoomGrant{Endpoint: "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Owners: []IRCRoomOwner{
				{Ref: leadRef, Owner: lead.owner}, {Ref: memberRef, Owner: member.owner},
			}}
			var host Observation
			if tc.replacement {
				host.Descriptor.ReplacesRequestID = "0c64bce8-189a-4a63-a884-3ac964bf2320"
			}
			request := IRCWireRequest{Version: 2, Host: host.WorkerHost(), Operation: IRCRoomAttach,
				Member: memberRef.Member, Generation: strings.Repeat("a", 32)}
			admissions := 0
			fences := 0
			offerSent, lossObserved, finishWatch := make(chan struct{}), make(chan struct{}), make(chan struct{})
			defer close(finishWatch)
			var packetBudgets []time.Duration
			firstPacket := 3
			if tc.replacement {
				firstPacket = 2
			}
			worker := workerServer{
				scope: WorkerScope{Host: host}, teamContext: team,
				ircWriters: map[string]*ircWriter{"lead": lead, memberRef.Member: member},
				team: &TeamAuthority{RoomIRC: IRCRoomAuthority{
					Admit: func(ctx context.Context, _ Observation, got IRCWireRequest, issue func(IRCRoomGrant) error) error {
						if got != request {
							return ErrIdentity
						}
						admissions++
						if admissions >= firstPacket && admissions < firstPacket+4 {
							deadline, _ := ctx.Deadline()
							packetBudgets = append(packetBudgets, time.Until(deadline))
						}
						if admissions == tc.refuseAt {
							return ErrIdentity
						}
						err := issue(grant)
						if tc.loseAck && admissions == 3 {
							// The second writer has no responder. End the wait after its offer.
							if tc.watchLoss {
								close(offerSent)
								select {
								case <-lossObserved:
								case <-ctx.Done():
									t.Error("watch did not record the loss during the offer")
								}
							}
							cancel()
						}
						return err
					},
					Watch: func(ctx context.Context, _ Observation, _ IRCWireRequest, _ func() bool, arm func(func() error), observeLoss func(error)) error {
						arm(func() error { return nil })
						if tc.watchLoss {
							select {
							case <-offerSent:
								loss := &IRCRoomLoss{Kind: IRCRoomWatchComponentChanged, Component: IRCRoomComponentRegistry, Event: IRCRoomEventMove}
								observeLoss(loss)
								close(lossObserved)
								<-finishWatch
								return loss
							case <-ctx.Done():
							}
						}
						<-ctx.Done()
						return ctx.Err()
					},
					Fence: func(_ context.Context, _ Observation, got IRCWireRequest) error {
						if got != request {
							t.Error("fenced a different replacement Room")
						}
						fences++
						return nil
					},
				}},
			}
			worker.managedReady.Store(&workerOutcomeWitness{ref: leadRef, receipt: WorkerReceipt{State: WorkerReady, Owner: lead.owner}})
			worker.memberOutcomes.Store(memberRef.Member, workerOutcomeWitness{ref: memberRef, receipt: WorkerReceipt{State: WorkerReady, Owner: member.owner}})
			reply := worker.handleIRCRoom(ctx, request)
			if worker.ircRoom != nil {
				defer worker.ircRoom.cutStreams()
				defer worker.ircRoom.stop()
			}
			if admissions != tc.want {
				t.Fatalf("Attach used %d admissions, want %d", admissions, tc.want)
			}
			for _, limit := range packetBudgets {
				if limit <= 0 || limit > ircControlWait {
					t.Fatalf("writer step outside the original control window: %v", limit)
				}
			}
			held := tc.crossUpdate || tc.refuseAt != 0 || tc.loseAck
			fenced := tc.refuseAt >= 3 || tc.loseAck
			if held {
				if reply.Outcome != "held" || (fences != 0) != fenced || (fenced && fences != 1) {
					t.Fatalf("refused replacement Attach = %s with %d fences", reply.Outcome, fences)
				}
				if !fenced && !writerChannelOpen(lead.channel) {
					t.Fatal("refusal before first offer closed the lead control")
				}
				if fenced {
					if worker.ircRoom.live() || writerChannelOpen(lead.channel) || writerChannelOpen(member.channel) {
						t.Fatal("partial transfer did not cut the Room and both writer controls")
					}
					wantLoss := IRCRoomUncertainOffer
					if tc.watchLoss {
						wantLoss = IRCRoomWatchComponentChanged
					}
					if loss := worker.ircRoom.loss.Load(); loss == nil || loss.Kind != wantLoss {
						t.Fatalf("partial transfer loss = %+v, want %d", loss, wantLoss)
					}
					if worker.ircRoom.released {
						t.Fatal("incomplete transfer gained a release")
					}
				}
				return
			}
			if reply.Outcome != "attached" || fences != 0 || len(packetBudgets) != 4 ||
				worker.ircRoom == nil || !worker.ircRoom.live() ||
				!worker.ircRoom.pairs[memberRef.Member].streamsLive() {
				t.Fatalf("valid initial Attach = %s with %d fences", reply.Outcome, fences)
			}
		})
	}
}

func TestIRCRoomRequiresBothJoinedRoles(t *testing.T) {
	agent := sessionview.IRCObservation{Route: sessionview.IRCRoute{Room: "#team", Identity: "agent",
		Connection: strings.Repeat("a", 32), Generation: 1}, Connected: true, Joined: true}
	operator := agent
	operator.Route.Identity = "operator"
	wrongRoom, connecting, disconnected, wrongPair, wrongGeneration := operator, operator, operator, operator, operator
	wrongRoom.Route.Room = "#contact"
	connecting.Joined = false
	disconnected.Connected = false
	wrongPair.Route.Connection = strings.Repeat("b", 32)
	wrongGeneration.Route.Generation++
	for _, c := range []struct {
		name        string
		routes      []sessionview.IRCObservation
		want        bool
		wantResumed bool
	}{
		{"both", []sessionview.IRCObservation{agent, operator}, true, true},
		{"only agent", []sessionview.IRCObservation{agent}, false, false},
		{"wrong room", []sessionview.IRCObservation{agent, wrongRoom}, false, false},
		{"partial join", []sessionview.IRCObservation{agent, connecting}, false, false},
		{"disconnected", []sessionview.IRCObservation{agent, disconnected}, false, false},
		{"ambiguous operator", []sessionview.IRCObservation{agent, operator, operator}, false, false},
		{"mixed connections", []sessionview.IRCObservation{agent, wrongPair}, true, false},
		{"mixed generations", []sessionview.IRCObservation{agent, wrongGeneration}, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := JoinedIRCRoom(c.routes, false); got != c.want {
				t.Fatalf("joined = %v, want %v", got, c.want)
			}
			if got := JoinedIRCRoom(c.routes, true); got != c.wantResumed {
				t.Fatalf("resumed joined = %v, want %v", got, c.wantResumed)
			}
		})
	}
}

func TestIRCRoomRunRecoversJoinObservationWithoutReissuing(t *testing.T) {
	testIRCRoomRunAfterJoin(t, "", false)
}

func TestMixedIRCRoomRechecksEnrollmentBeforeEachRun(t *testing.T) {
	for _, change := range []string{"renewed", "replaced during JOIN", "removed during peer RUN"} {
		t.Run(change, func(t *testing.T) { testIRCRoomRunAfterJoin(t, change, false) })
	}
}

func TestDirectIRCRoomRechecksEnrollmentBeforeEachRun(t *testing.T) {
	for _, change := range []string{"renewed", "replaced during JOIN", "removed during peer RUN"} {
		t.Run(change, func(t *testing.T) { testIRCRoomRunAfterJoin(t, change, true) })
	}
}

func testIRCRoomRunAfterJoin(t *testing.T, change string, direct bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	watch, stop := context.WithCancel(ctx)
	defer stop()
	const endpoint = "team/3f46cfabf6f74080a17c829e4f6e0015"
	worker := workerServer{ircWriters: make(map[string]*ircWriter), teamContext: ctx}
	var directory sessionview.ManagedAuthDirectory
	if change != "" {
		worker.scope.AuthDirectory = filepath.Join(t.TempDir(), "auth")
		if err := os.Mkdir(worker.scope.AuthDirectory, 0700); err != nil {
			t.Fatal(err)
		}
		var stat unix.Stat_t
		if err := unix.Lstat(worker.scope.AuthDirectory, &stat); err != nil {
			t.Fatal(err)
		}
		directory = sessionview.ManagedAuthDirectory{Device: uint64(stat.Dev), Inode: stat.Ino}
	}
	room := &ircRoom{generation: strings.Repeat("a", 32), grant: IRCRoomGrant{Endpoint: endpoint},
		pairs: make(map[string]*ircPair), run: make(map[string]*ircRoomCommand), watch: watch, stop: stop,
		drain: func() error { return nil }, hostAttached: true}
	worker.ircRoom = room
	peers := make(map[string]*ircWriter)
	addresses := []string{"lead", "implementer0", "implementer1"}
	closing := false
	fences := 0
	worker.team = &TeamAuthority{RoomIRC: IRCRoomAuthority{
		Admit: func(ctx context.Context, _ Observation, request IRCWireRequest, issue func(IRCRoomGrant) error) error {
			if (request.Operation == IRCRoomRelease) != closing {
				return ErrIdentity
			}
			return issue(room.grant)
		},
		Watch: func(context.Context, Observation, IRCWireRequest, func() bool, func(func() error), func(error)) error {
			return ErrIdentity // The fixture starts after the watch is armed.
		},
		Fence: func(context.Context, Observation, IRCWireRequest) error {
			fences++
			closing = true
			return nil
		},
	}}
	for i, address := range addresses {
		parent, file, err := newWriterChannel()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = parent.Close() })
		peer, err := net.FileConn(file)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = peer.Close() })
		owner := ownerlaunch.Owner{PID: int32(os.Getpid())}
		writer := &ircWriter{owner: owner, channel: parent, version: 2, paired: true,
			nativeTeamFallback: change != "" && !direct, nativeDirect: direct, primaryDaybreak: direct}
		worker.ircWriters[address] = writer
		peers[address] = &ircWriter{owner: owner, channel: peer.(*net.UnixConn), version: 2}
		ref := WorkerRequestRef{Member: address}
		room.grant.Owners = append(room.grant.Owners, IRCRoomOwner{Ref: ref, Owner: owner})
		witness := workerOutcomeWitness{ref: ref, receipt: WorkerReceipt{State: WorkerReady, Owner: owner}}
		if i == 0 {
			worker.managedReady.Store(&witness)
			continue
		}
		worker.memberOutcomes.Store(address, witness)
		host := worker.ircWriters["lead"]
		host.transfer, writer.transfer = uint64(i), 1
		pair := &ircPair{writers: [2]*ircWriter{host, writer}, streams: [2][2]int{{-1, -1}, {-1, -1}},
			offers: [2]ircFrame{host.frame(0, ircOffer, host.transfer, endpoint), writer.frame(1, ircOffer, writer.transfer, endpoint)}}
		t.Cleanup(pair.shutdownStreams)
		for role := range pair.streams {
			streams, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			pair.streams[role] = streams
		}
		room.pairs[address] = pair
	}
	request := IRCWireRequest{Version: 2, Operation: IRCRoomRun, Host: worker.scope.Host.WorkerHost(), Generation: room.generation}
	if direct {
		member := worker.ircWriters["implementer0"]
		member.primaryDaybreak = false
		if worker.matchesIRCRoom(room.grant) {
			t.Fatal("room accepted a different Daybreak choice")
		}
		member.nativeDirect, member.primaryDaybreak = false, true
		if worker.matchesIRCRoom(room.grant) {
			t.Fatal("room accepted a different provider route")
		}
		member.nativeDirect = true
	}
	for _, observation := range []error{io.ErrUnexpectedEOF, ErrIdentity} {
		held := worker.handleIRCRoomRequest(ctx, request, func(context.Context, *ircRoom) (sessionview.ManagedAuthDirectory, error) {
			return directory, observation
		})
		if held.Outcome != "held" || !room.live() || closing || fences != 0 || len(room.run) != 0 {
			t.Fatalf("failed JOIN proof %v changed the admitted room: %v, live %v, closing %v, fences %d, RUNs %d",
				observation, held.Outcome, room.live(), closing, fences, len(room.run))
		}
		for _, address := range addresses[1:] {
			pair := room.pairs[address]
			attach := request
			attach.Operation, attach.Member = IRCRoomAttach, address
			if result := worker.handleIRCRoom(ctx, attach); result.Outcome != "attached" || room.pairs[address] != pair || !pair.streamsLive() {
				t.Fatalf("exact retry did not retain the live pair for %s: %v", address, result.Outcome)
			}
		}
		for address, peer := range peers {
			if err := assertNoIRCRoomFrame(peer.channel); err != nil {
				t.Fatalf("failed JOIN proof or repeated attach sent control to %s: %v", address, err)
			}
		}
	}
	joinProof := func(context.Context, *ircRoom) (sessionview.ManagedAuthDirectory, error) {
		switch change {
		case "replaced during JOIN":
			if err := os.Rename(worker.scope.AuthDirectory, worker.scope.AuthDirectory+"-old"); err != nil {
				return directory, err
			}
			return directory, os.Mkdir(worker.scope.AuthDirectory, 0700)
		case "renewed":
			return directory, os.WriteFile(filepath.Join(worker.scope.AuthDirectory, "renewed"), []byte("fixture"), 0600)
		}
		return directory, nil
	}
	respond := func(address string, side, command, response byte, transfer uint64) {
		t.Helper()
		peer := peers[address]
		if err := readIRCFrame(ctx, peer, peer.frame(side, command, transfer, endpoint)); err != nil {
			t.Fatal(err)
		}
		frame := peer.frame(side, response, transfer, endpoint)
		if err := writeWriterPacket(ctx, peer.channel, frame[:]); err != nil {
			t.Fatal(err)
		}
	}
	replies := make(chan IRCWireReply, 1)
	go func() { replies <- worker.handleIRCRoomRequest(ctx, request, joinProof) }()
	if change == "replaced during JOIN" {
		if got := (<-replies).Outcome; got != "held" || room.running {
			t.Fatalf("replaced directory released the room: %q", got)
		}
		for address, peer := range peers {
			if err := assertNoIRCRoomFrame(peer.channel); err != nil {
				t.Fatalf("replaced directory sent RUN to %s: %v", address, err)
			}
		}
		return
	}
	if change == "removed during peer RUN" {
		peer := peers["implementer0"]
		if err := readIRCFrame(ctx, peer, peer.frame(1, ircRun, 0, endpoint)); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(worker.scope.AuthDirectory, worker.scope.AuthDirectory+"-withdrawn"); err != nil {
			t.Fatal(err)
		}
		frame := peer.frame(1, ircRunning, 0, endpoint)
		if err := writeWriterPacket(ctx, peer.channel, frame[:]); err != nil {
			t.Fatal(err)
		}
		if got := (<-replies).Outcome; got != "held" || room.running {
			t.Fatalf("removed directory released the room: %q", got)
		}
		for _, address := range []string{"implementer1", "lead"} {
			if err := assertNoIRCRoomFrame(peers[address].channel); err != nil {
				t.Fatalf("removed directory sent RUN to %s: %v", address, err)
			}
		}
		return
	}
	respond("implementer0", 1, ircRun, ircRunning, 0)
	if err := assertNoIRCRoomFrame(peers["lead"].channel); err != nil {
		t.Fatal("lead got a frame before last member RUNNING", err)
	}
	respond("implementer1", 1, ircRun, ircRunning, 0)
	respond("lead", 0, ircRun, ircRunning, 0)
	if outcome := (<-replies).Outcome; outcome != "running" || !room.running {
		t.Fatalf("recovered RUN: %s, running %v", outcome, room.running)
	}
	if outcome := worker.handleIRCRoomRequest(ctx, request, joinProof).Outcome; outcome != "running" {
		t.Fatalf("exact RUN retry: %s", outcome)
	}
	status := request
	status.Operation = IRCRoomStatus
	if reply := worker.handleIRCRoomRequest(ctx, status, joinProof); reply.Outcome != "running" ||
		worker.ircRoom != room || !room.live() || room.generation != status.Generation {
		t.Fatalf("confirmed Status lost the original running Room: %s", reply.Outcome)
	}
	for address, peer := range peers {
		if err := assertNoIRCRoomFrame(peer.channel); err != nil {
			t.Fatalf("retry or Status sent another RUN for %s: %v", address, err)
		}
	}
	closing = true
	release := request
	release.Operation = IRCRoomRelease
	go func() { replies <- worker.handleIRCRoom(ctx, release) }()
	for i, address := range addresses[1:] {
		respond("lead", 0, ircRelease, ircReleased, uint64(i+1))
		respond(address, 1, ircRelease, ircReleased, 1)
	}
	respond("lead", 0, ircRelease, ircReleased, 0)
	if outcome := (<-replies).Outcome; outcome != "released" || !room.released || room.live() || len(room.pairs) != 0 {
		t.Fatalf("exact room closure after retry: %s, released %v, live %v, links %d", outcome, room.released, room.live(), len(room.pairs))
	}
}

func assertNoIRCRoomFrame(conn *net.UnixConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var readErr error
	err = raw.Control(func(fd uintptr) {
		_, _, _, _, readErr = unix.Recvmsg(int(fd), make([]byte, len(ircFrame{})), nil, unix.MSG_DONTWAIT)
	})
	if err == nil && !errors.Is(readErr, unix.EAGAIN) {
		return errors.New("control socket was readable")
	}
	return err
}

func TestIRCRoomWireSeparatesPairAndRoomOperations(t *testing.T) {
	host := WorkerHostRef{InstanceID: "838162ff-5b58-495c-b5c4-5e1ba54ac19d", RequestID: "35f54ad9-3d4d-40bc-9379-c58e87b31e0a",
		Digest: strings.Repeat("c", 64), BootID: "b2637cb7-17f0-424c-8a3d-368bd2cdcb7c", InvocationID: strings.Repeat("d", 32),
		PID: 1, PIDStart: "1"}
	for _, c := range []struct {
		version int
		op      string
		member  string
		want    bool
	}{
		{1, "irc-activate", "implementer0", true},
		{1, IRCRoomRun, "", false},
		{2, "irc-activate", "implementer0", false},
		{2, IRCRoomRun, "", true},
		{2, IRCRoomRelease, "", true},
		{2, IRCRoomStatus, "", true},
		{2, IRCRoomOperator, "", true},
		{2, IRCRoomStatus, "implementer0", false},
		{2, IRCRoomAttach, "implementer0", true},
		{2, IRCRoomAttach, "lead", false},
	} {
		r := IRCWireRequest{Version: c.version, Operation: c.op, Member: c.member, Host: host, Generation: strings.Repeat("e", 32)}
		if _, err := r.Encode(); (err == nil) != c.want {
			t.Errorf("v%d %s %q: %v", c.version, c.op, c.member, err)
		}
	}
}

func TestIRCRoomLateRUNReceiptCannotAuthorizeAnotherCommand(t *testing.T) {
	parent, file, err := newWriterChannel()
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	peer, err := net.FileConn(file)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	owner := ownerlaunch.Owner{PID: int32(os.Getpid())}
	writer := &ircWriter{owner: owner, channel: parent, version: 2}
	receiver := &ircWriter{owner: owner, channel: peer.(*net.UnixConn), version: 2}
	const endpoint = "team/3f46cfabf6f74080a17c829e4f6e0015"
	var run, release ircRoomCommand
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	err = run.exchange(ctx, writer, 0, ircRun, ircRunning, endpoint, nil)
	cancel()
	if err == nil || !run.issued || run.proved || !writer.hasPendingIRC() {
		t.Fatalf("first RUN should be issued with an unknown result: %v", err)
	}
	if err := release.exchange(t.Context(), writer, 0, ircRelease, ircReleased, endpoint, nil); !errors.Is(err, ErrIdentity) || release.issued {
		t.Fatalf("release consumed an unrelated pending command: %v", err)
	}
	if err := readIRCFrame(t.Context(), receiver, receiver.frame(0, ircRun, 0, endpoint)); err != nil {
		t.Fatal(err)
	}
	late := receiver.frame(0, ircRunning, 0, endpoint)
	if err := writeWriterPacket(t.Context(), receiver.channel, late[:]); err != nil {
		t.Fatal(err)
	}
	if err := run.exchange(t.Context(), writer, 0, ircRun, ircRunning, endpoint, nil); err != nil || writer.hasPendingIRC() {
		t.Fatalf("late RUNNING did not settle the original command: %v", err)
	}
	if err := assertNoIRCRoomFrame(receiver.channel); err != nil {
		t.Fatal("late-receipt recovery sent a second frame", err)
	}
}

func TestIRCRoomWatchReportsFirstLossAfterFence(t *testing.T) {
	for _, cause := range []string{"component", "writer", "cancel", "transfer after watch loss"} {
		t.Run(cause, func(t *testing.T) {
			var output bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&output)
			t.Cleanup(func() { log.SetOutput(previous) })

			synctest.Test(t, func(t *testing.T) {
				team, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := make(chan struct{})
				observed, finishWatch := make(chan struct{}), make(chan struct{})
				loss := &IRCRoomLoss{Kind: IRCRoomWatchComponentChanged, Component: IRCRoomComponentRegistry, Event: IRCRoomEventMove}
				grant := IRCRoomGrant{Endpoint: "private-fixture-endpoint", Owners: []IRCRoomOwner{
					{Ref: WorkerRequestRef{Member: "lead"}},
					{Ref: WorkerRequestRef{Member: "implementer0"}},
				}}
				worker := workerServer{teamContext: team, ircWriters: map[string]*ircWriter{
					"lead": {}, "implementer0": {},
				}}
				request := IRCWireRequest{Generation: "private-fixture-generation"}
				var fences int
				authority := IRCRoomAuthority{
					Admit: func(context.Context, Observation, IRCWireRequest, func(IRCRoomGrant) error) error {
						t.Error("diagnosing loss attempted fresh admission")
						return ErrIdentity
					},
					Watch: func(ctx context.Context, _ Observation, _ IRCWireRequest, alive func() bool, arm func(func() error), observeLoss func(error)) error {
						arm(func() error { return nil })
						<-start
						if cause == "component" || cause == "transfer after watch loss" {
							observeLoss(loss)
							close(observed)
							if cause == "transfer after watch loss" {
								<-finishWatch
							}
							return loss
						}
						if cause == "cancel" {
							return ctx.Err()
						}
						if cause == "writer" && alive() {
							t.Error("closed writer control was still live")
						}
						return errors.New("private-fixture-error")
					},
					Fence: func(_ context.Context, _ Observation, got IRCWireRequest) error {
						if cause == "transfer after watch loss" && got.Operation != IRCRoomAttach {
							t.Error("the watcher replaced the incomplete transfer's fence")
						}
						if worker.ircRoom.live() || output.Len() != 0 {
							t.Error("Room streams or diagnostics preceded the fence")
						}
						fences++
						if cause == "writer" {
							return errors.New("private-fixture-fence-error")
						}
						return nil
					},
				}
				worker.team = &TeamAuthority{RoomIRC: authority}
				worker.ircRoom = worker.startIRCRoom(t.Context(), request, grant, authority)
				if worker.ircRoom == nil {
					t.Fatal("Room did not arm")
				}
				if cause == "cancel" {
					cancel()
				}
				close(start)
				if cause == "transfer after watch loss" {
					<-observed
					// The exchange began while authority was live. It now reaches
					// its failure path while Watch is still paused before return.
					worker.fenceIncompleteIRCRoom(worker.ircRoom, "implementer0", IRCRoomUncertainOffer)
					synctest.Wait()
					if fences != 1 || !strings.Contains(output.String(), "reason=component_changed") {
						t.Errorf("before Watch returned: %d fences, diagnostic %q", fences, output.String())
					}
					close(finishWatch)
				}
				synctest.Wait()
				if cause == "cancel" {
					if fences != 0 || output.Len() != 0 {
						t.Fatal("expected cancellation fenced or emitted a diagnostic")
					}
					return
				}
				want := "reason=component_changed component=registry event=move fence=accepted release=released"
				switch cause {
				case "writer":
					want = "reason=writer_control_closed component=unknown event=unknown fence=unknown release=unknown"
				case "transfer after watch loss":
					want = "reason=component_changed component=registry event=move fence=accepted release=unknown"
					if worker.ircRoom.released {
						t.Error("incomplete transfer gained a release")
					}
				}
				want = "snajpagent_room_fence " + want
				line := output.String()
				if fences != 1 || strings.Count(line, "\n") != 1 ||
					!strings.HasSuffix(line, want+"\n") || strings.Contains(line, "private-fixture") {
					t.Fatalf("unexpected diagnostics (%d fences): %q", fences, line)
				}
			})
		})
	}
}
