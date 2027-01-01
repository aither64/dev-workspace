//go:build linux

package supervisor

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestIRCRoomEpochExactControlAndLatch(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	writer, peer := rejoinTestWriter(t, int32(os.Getpid()), "a")
	server := workerServer{teamContext: ctx}
	room := server.newIRCRoom(IRCWireRequest{Generation: "00000000000000000000000000000002"},
		IRCRoomGrant{Endpoint: "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RecoveryEpoch: 2})
	defer room.stop()
	defer room.cutStreams()
	if room.latch == nil {
		t.Fatal("no epoch latch")
	}
	admit := func(_ context.Context, issue func() error) error { return issue() }
	type preparedFrame struct {
		frame ircFrame
		fd    int
	}
	received := make(chan preparedFrame, 1)
	go func() {
		frame, messages, eof := rejoinTestReceiveFrame(t, ctx, peer)
		if eof || len(messages) != 2 || messages[0].Header.Type != unix.SCM_CREDENTIALS || messages[1].Header.Type != unix.SCM_RIGHTS {
			t.Error("PREPARE did not carry one latch")
			return
		}
		rights, err := unix.ParseUnixRights(&messages[1])
		if err != nil || len(rights) != 1 {
			t.Error("wrong PREPARE rights", err)
			return
		}
		received <- preparedFrame{frame, rights[0]}
	}()
	var prepare ircRoomEpochCommand
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	err := prepare.exchange(short, room, writer, 0, ircRoomPrepare, ircRoomPrepared, ircRoomPrepareBusy, admit)
	cancel()
	if !onlyRoomRecoveryError(err, ErrIRCRoomRecoveryWait) || !prepare.issued || prepare.proved {
		t.Fatalf("unread exact PREPARE was not retained: %v", err)
	}
	var saved preparedFrame
	select {
	case saved = <-received:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer unix.Close(saved.fd)
	var stat unix.Stat_t
	if err := unix.Fstat(saved.fd, &stat); err != nil {
		t.Fatal(err)
	}
	kind, err := unix.GetsockoptInt(saved.fd, unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil || kind != unix.SOCK_SEQPACKET || saved.frame[0] != 2 || saved.frame[1] != 19 ||
		binary.LittleEndian.Uint64(saved.frame[67:75]) != 2 ||
		binary.LittleEndian.Uint64(saved.frame[331:339]) != stat.Dev ||
		binary.LittleEndian.Uint64(saved.frame[339:347]) != stat.Ino ||
		binary.LittleEndian.Uint64(saved.frame[347:355]) != 0 || binary.LittleEndian.Uint64(saved.frame[355:363]) != 0 {
		t.Fatal("PREPARE did not bind the exact epoch and latch")
	}
	var peek [1]byte
	if _, _, err := unix.Recvfrom(saved.fd, peek[:], unix.MSG_PEEK|unix.MSG_DONTWAIT); !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("latch opened before RUN: %v", err)
	}
	reply := saved.frame
	reply[1] = ircRoomPrepared
	if err := writeWriterPacket(ctx, peer, reply[:]); err != nil {
		t.Fatal(err)
	}
	if err := prepare.exchange(ctx, room, writer, 0, ircRoomPrepare, ircRoomPrepared, ircRoomPrepareBusy, admit); err != nil || !prepare.proved {
		t.Fatalf("late exact acknowledgement did not settle PREPARE: %v", err)
	}
	rejoinTestNoPacket(t, peer)

	runResult := make(chan error, 1)
	var run ircRoomEpochCommand
	for _, response := range []byte{ircRoomRunBusy, ircRoomRunning} {
		go func() {
			runResult <- run.exchange(ctx, room, writer, 0, ircRoomRun, ircRoomRunning, ircRoomRunBusy, admit)
		}()
		frame, rights, eof := rejoinTestReceiveFrame(t, ctx, peer)
		if eof || len(rights) != 1 || rights[0].Header.Type != unix.SCM_CREDENTIALS ||
			frame[1] != ircRoomRun || !slices.Equal(frame[331:], saved.frame[331:]) {
			t.Fatal("RUN transferred files or lost its latch identity")
		}
		frame[1] = response
		if err := writeWriterPacket(ctx, peer, frame[:]); err != nil {
			t.Fatal(err)
		}
		err := <-runResult
		if response == ircRoomRunBusy && (!onlyRoomRecoveryError(err, ErrIRCRoomRecoveryWait) || run.issued) ||
			response == ircRoomRunning && (err != nil || !run.proved) {
			t.Fatalf("wrong disposition for RUN reply %d: %v", response, err)
		}
	}
	room.streamMu.Lock()
	room.running = true
	room.streamMu.Unlock()
	if room.verifyEpochReady(ctx) == nil {
		t.Fatal("RUN without an opened latch was called ready")
	}
	room.streamMu.Lock()
	err = room.latch.enable()
	room.streamMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := room.verifyEpochReady(ctx); err != nil {
		t.Fatal("an exact RUN with an opened latch was not ready", err)
	}
	if count, _, err := unix.Recvfrom(saved.fd, peek[:], unix.MSG_PEEK|unix.MSG_DONTWAIT); err != nil || count != 1 || peek[0] != 1 {
		t.Fatal("native passive end did not see the exact enable byte")
	}
	var pair ircPair
	pair.streams = [2][2]int{{-1, -1}, {-1, -1}}
	pair.cutStreams()
	poll := []unix.PollFd{{Fd: int32(saved.fd), Events: unix.POLLRDHUP}}
	if _, err := unix.Poll(poll, 0); err != nil || poll[0].Revents != 0 {
		t.Fatalf("peer-only cut revoked the whole latch: %v", err)
	}
	room.cutStreams()
	if room.verifyEpochReady(ctx) == nil {
		t.Fatal("cut epoch was called ready")
	}
	if _, err := unix.Poll(poll, 0); err != nil || poll[0].Revents&(unix.POLLHUP|unix.POLLRDHUP) == 0 {
		t.Fatalf("whole cut left a queued byte as apparent authority: %v", err)
	}
	room.streamMu.Lock()
	err = room.latch.enable()
	room.streamMu.Unlock()
	if err == nil {
		t.Fatal("old epoch reopened")
	}
}

func TestIRCRoomEpochRetiresPreparedOwnersLeadLast(t *testing.T) {
	for _, mode := range []string{"attached", "late pair reply", "one pair side issued", "wrong reply", "lost reply"} {
		t.Run(mode, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			lead, leadPeer := rejoinTestWriter(t, int32(os.Getpid()), "a")
			member, memberPeer := rejoinTestWriter(t, int32(os.Getpid()), "b")
			peers := [2]*net.UnixConn{leadPeer, memberPeer}
			server := workerServer{teamContext: ctx, ircWriters: map[string]*ircWriter{"lead": lead, "implementer0": member}}
			room := server.newIRCRoom(IRCWireRequest{Generation: "00000000000000000000000000000001"},
				IRCRoomGrant{Endpoint: "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RecoveryEpoch: 1,
					Owners: []IRCRoomOwner{{Ref: WorkerRequestRef{Member: "lead"}, Owner: lead.owner},
						{Ref: WorkerRequestRef{Member: "implementer0"}, Owner: member.owner}}})
			defer room.stop()
			defer room.cutStreams()
			for _, owner := range room.grant.Owners {
				room.epochWriters[owner.Ref.Member] = &ircRoomEpochWriter{
					prepare: ircRoomEpochCommand{ircRoomCommand: ircRoomCommand{issued: true, proved: true}},
				}
			}
			pair := &ircPair{writers: [2]*ircWriter{lead, member}, streams: [2][2]int{{-1, -1}, {-1, -1}}}
			defer pair.shutdownStreams()
			for role := range pair.streams {
				var err error
				pair.streams[role], err = unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			sockets := pair.streams
			for side, writer := range pair.writers {
				writer.paired = true
				pair.offers[side] = writer.frame(byte(side), ircOffer, uint64(7+side), room.grant.Endpoint)
			}
			room.retain("implementer0", pair)
			control := ircRoomWireRecovery{server: &server}
			admit := func(_ context.Context, issue func() error) error { return issue() }
			var issued []ircFrame
			if mode != "attached" {
				room.running = true
				pair.cutStreams()
				effects := 0
				err := server.attachIRCRoomMember(ctx, room, "implementer0", func(_ context.Context, issue func() error) error {
					effects++
					if err := issue(); err != nil {
						return err
					}
					if effects == 2 && mode == "one pair side issued" {
						room.cutStreams()
					}
					if effects == 3 {
						return context.DeadlineExceeded // Original command remains issued.
					}
					return nil
				}, func(context.Context, IRCRoomOwner) error {
					t.Fatal("idle proof started while an ordinary pair release was pending")
					return ErrIdentity
				})
				if !errors.Is(err, errIRCRoomRecoveryCut) && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("ordinary release did not leave the original ACK pending: %v", err)
				}
				for side, peer := range peers {
					if !pair.releaseIssued[side] {
						rejoinTestNoPacket(t, peer)
						continue
					}
					frame, messages, eof := rejoinTestReceiveFrame(t, ctx, peer)
					want := pair.offers[side]
					want[1] = ircRelease
					if eof || frame != want || len(messages) != 1 || messages[0].Header.Type != unix.SCM_CREDENTIALS {
						t.Fatal("wrong original pair release")
					}
					frame[1] = ircReleased
					issued = append(issued, frame)
				}
			}
			room.cutStreams()
			if len(issued) != 0 {
				short, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
				err := control.hold(short, room, admit)
				cancel()
				if !onlyRoomRecoveryError(err, ErrIRCRoomRecoveryWait) || pair.releaseProved[0] {
					t.Fatalf("unread pair ACK failed to hold before HOLD: %v", err)
				}
				rejoinTestNoPacket(t, leadPeer)
				rejoinTestNoPacket(t, memberPeer)
				if mode == "lost reply" {
					_ = leadPeer.Close()
				} else {
					if mode == "wrong reply" {
						issued[0][67]++
					}
					for side, reply := range issued {
						if err := writeWriterPacket(ctx, peers[side], reply[:]); err != nil {
							t.Fatal(err)
						}
					}
				}
				if mode == "lost reply" || mode == "wrong reply" {
					if err := control.hold(ctx, room, admit); !errors.Is(err, ErrIdentity) ||
						pair.releaseProved[0] || lead.pendingRelease != pair {
						t.Fatalf("credited an uncertain pair reply: %v", err)
					}
					rejoinTestNoPacket(t, memberPeer)
					return
				}
			}
			result := make(chan error, 1)
			go func() {
				if err := control.hold(ctx, room, admit); err != nil {
					result <- err
					return
				}
				result <- control.release(ctx, room, admit)
			}()
			for _, want := range []struct{ side, op, ack byte }{
				{0, ircRoomHold, ircRoomHeld},
				{1, ircRoomHold, ircRoomHeld},
				{1, ircRoomRelease, ircRoomReleased},
				{0, ircRoomRelease, ircRoomReleased},
			} {
				peer := peers[want.side]
				frame, messages, eof := rejoinTestReceiveFrame(t, ctx, peer)
				expected := pair.writers[want.side].frame(want.side, want.op, 1, room.grant.Endpoint)
				room.latch.stamp(&expected)
				if eof || len(messages) != 1 || messages[0].Header.Type != unix.SCM_CREDENTIALS || frame != expected {
					t.Fatalf("wrong retirement command %d at side %d, want %d", frame[1], frame[2], want.op)
				}
				reply := frame
				reply[1] = want.ack
				if err := writeWriterPacket(ctx, peer, reply[:]); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			if pair.releaseProved != pair.releaseIssued || lead.hasPendingIRC() || member.hasPendingIRC() ||
				lead.paired || member.paired || room.pairs["implementer0"] != nil {
				t.Fatal("old pair custody or an ordinary reply remained after scoped release")
			}
			if mode == "attached" {
				for _, role := range sockets {
					for _, old := range role {
						if _, err := unix.FcntlInt(uintptr(old), unix.F_GETFD, 0); !errors.Is(err, unix.EBADF) {
							t.Fatalf("controller kept an old stream: %v", err)
						}
					}
				}
			}
			rejoinTestNoPacket(t, leadPeer)
			rejoinTestNoPacket(t, memberPeer)
			if len(issued) == 0 {
				return
			}

			grant := room.grant
			grant.RecoveryEpoch++
			next := server.newIRCRoom(IRCWireRequest{Generation: "00000000000000000000000000000002"}, grant)
			defer next.stop()
			defer next.cutStreams()
			for side, peer := range peers {
				writer := pair.writers[side]
				var prepare ircRoomEpochCommand
				go func() {
					result <- prepare.exchange(ctx, next, writer, byte(side), ircRoomPrepare, ircRoomPrepared, ircRoomPrepareBusy, admit)
				}()
				frame, messages, eof := rejoinTestReceiveFrame(t, ctx, peer)
				if eof || len(messages) != 2 || messages[0].Header.Type != unix.SCM_CREDENTIALS ||
					frame[1] != ircRoomPrepare || frame[2] != byte(side) || binary.LittleEndian.Uint64(frame[67:75]) != 2 ||
					!slices.Equal(frame[3:67], pair.offers[side][3:67]) {
					t.Fatal("successor PREPARE did not use the same verified owner control")
				}
				rights, err := unix.ParseUnixRights(&messages[1])
				if err != nil || len(rights) != 1 {
					t.Fatal("wrong successor latch rights", err)
				}
				_ = unix.Close(rights[0])
				frame[1] = ircRoomPrepared
				if err := writeWriterPacket(ctx, peer, frame[:]); err != nil {
					t.Fatal(err)
				}
				if err := <-result; err != nil || !prepare.proved {
					t.Fatal("successor PREPARE failed", err)
				}
				rejoinTestNoPacket(t, peer)
			}
		})
	}
}

func TestIRCRoomRouteLossDuringAppend(t *testing.T) {
	recovery := ircRoomWireRecovery{server: &workerServer{ircWriters: map[string]*ircWriter{"lead": {}}}}
	room := &ircRoom{watch: t.Context(), joining: "peer", grant: IRCRoomGrant{Owners: []IRCRoomOwner{{Ref: WorkerRequestRef{Member: "peer"}}}}}
	if _, err := recovery.proveRoutes(t.Context(), room); !errors.Is(err, ErrIdentity) {
		t.Fatalf("missing new stream: %v", err)
	}
	room.joining = ""
	if _, err := recovery.proveRoutes(t.Context(), room); !errors.Is(err, errIRCRoomRecoveryCut) {
		t.Fatalf("missing established stream: %v", err)
	}
}
