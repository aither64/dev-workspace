//go:build linux

package supervisor

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"golang.org/x/sys/unix"
)

func TestRunningIRCRoomHoldsDroppedPeerWithoutLosingRoom(t *testing.T) {
	for _, mode := range []string{"before allocation", "before first offer", "after exact host acceptance",
		"after both accepts", "after host activation", "after both activations",
		"uncertain reply", "watch invalidated", "watch invalidated during idle observation"} {
		t.Run(mode, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			lead, leadPeer := rejoinTestWriter(t, int32(os.Getpid()), "a")
			member, memberPeer := rejoinTestWriter(t, int32(os.Getpid())+1, "b")
			denied := map[string]int{"before allocation": 2, "before first offer": 3,
				"after exact host acceptance": 4, "after both accepts": 5,
				"after host activation": 6, "after both activations": 7, "watch invalidated": 4}[mode]
			var joinClient func()
			if denied >= 5 {
				joinClient = rejoinTestStartClient(t, ctx, member, memberPeer)
			}
			old := &ircPair{writers: [2]*ircWriter{lead, member}, cut: true,
				streams: [2][2]int{{-1, -1}, {-1, -1}}, releaseIssued: [2]bool{true, true},
				releaseProved: [2]bool{true, true}}
			sibling := &ircPair{streams: [2][2]int{{-1, -1}, {-1, -1}}}
			t.Cleanup(sibling.shutdownStreams)
			for i := range sibling.streams {
				var err error
				sibling.streams[i], err = unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			const endpoint = "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			var watchErr error
			room := &ircRoom{watch: ctx, stop: stop, running: true, hostAttached: true,
				generation: strings.Repeat("a", 32), drain: func() error { return watchErr },
				pairs: map[string]*ircPair{"implementer0": old, "implementer1": sibling},
				grant: IRCRoomGrant{Endpoint: endpoint, Owners: []IRCRoomOwner{
					{Ref: WorkerRequestRef{Member: "lead"}, Owner: lead.owner},
					{Ref: WorkerRequestRef{Member: "implementer0"}, Owner: member.owner},
					{Ref: WorkerRequestRef{Member: "implementer1"}},
				}},
			}
			fences := 0
			s := &workerServer{teamContext: ctx, ircRoom: room, ircWriters: map[string]*ircWriter{
				"lead": lead, "implementer0": member,
			}, team: &TeamAuthority{RoomIRC: IRCRoomAuthority{
				Fence: func(context.Context, Observation, IRCWireRequest) error {
					fences++
					return nil
				},
			}}}
			s.scope.Host.Descriptor.ReplacesRequestID = "0c64bce8-189a-4a63-a884-3ac964bf2320"
			t.Cleanup(func() {
				if pair := room.pairs["implementer0"]; pair != nil {
					pair.shutdownStreams()
				}
			})

			checkIdle := func(ctx context.Context, owner IRCRoomOwner) error {
				if owner.Ref.Member != "implementer0" || owner.Owner != member.owner {
					t.Fatal("proved idle at a different seat")
				}
				if mode == "watch invalidated during idle observation" {
					watchErr = ErrIdentity
				}
				return ctx.Err()
			}
			var offer, accepted ircFrame
			admission := func() admitIRCEffect {
				calls := 0
				return func(_ context.Context, issue func() error) error {
					calls++
					if calls == denied {
						if mode == "watch invalidated" {
							watchErr = ErrIdentity
						}
						return unix.EWOULDBLOCK
					}
					if err := issue(); err != nil {
						return err
					}
					if calls == 3 {
						offer, accepted = rejoinTestReceiveOffer(t, ctx, leadPeer)
						if mode == "uncertain reply" {
							accepted[1] = ircActivated
						}
						return writeWriterPacket(ctx, leadPeer, accepted[:])
					}
					if calls == 5 && denied >= 6 {
						return rejoinTestAcknowledgeActivate(ctx, lead, leadPeer, offer)
					}
					return nil
				}
			}
			if err := s.attachIRCRoomMember(ctx, room, "implementer0", admission(), checkIdle); err == nil {
				t.Fatal("incomplete replacement reported attached")
			}
			if mode == "uncertain reply" || strings.HasPrefix(mode, "watch invalidated") {
				if room.live() || sibling.streamsLive() || fences != 1 {
					t.Fatal("room was kept after loss or uncertainty")
				}
				return
			}
			held := room.pairs["implementer0"]
			if held == nil || held.streamsLive() || !room.live() || !sibling.streamsLive() || fences != 0 ||
				!writerChannelOpen(lead.channel) || !writerChannelOpen(member.channel) {
				t.Fatalf("admission hold lost a live room or the dropped peer witness (held=%t fences=%d)", held != nil, fences)
			}
			if denied < 4 {
				return
			}

			// A later pass may release only the exact accepted host transfer.
			// After that receipt, stop at the next pre-offer admission again.
			released := offer
			released[1] = ircReleased
			if err := writeWriterPacket(ctx, leadPeer, released[:]); err != nil {
				t.Fatal(err)
			}
			calls := 0
			var replacement ircFrame
			err := s.attachIRCRoomMember(ctx, room, "implementer0", func(_ context.Context, issue func() error) error {
				calls++
				if calls == 2 && joinClient == nil {
					return unix.EWOULDBLOCK
				}
				if err := issue(); err != nil {
					return err
				}
				if calls == 2 {
					want := offer
					want[1] = ircRelease
					return readIRCFrame(ctx, &ircWriter{owner: lead.owner, channel: leadPeer}, want)
				}
				if calls == 3 {
					var reply ircFrame
					replacement, reply = rejoinTestReceiveOffer(t, ctx, leadPeer)
					return writeWriterPacket(ctx, leadPeer, reply[:])
				}
				if calls == 5 {
					return rejoinTestAcknowledgeActivate(ctx, lead, leadPeer, replacement)
				}
				return nil
			}, checkIdle)
			if joinClient != nil {
				if pair := room.pairs["implementer0"]; err != nil || pair == held || !pair.streamsLive() ||
					!room.live() || room.pairs["implementer1"] != sibling || !sibling.streamsLive() ||
					fences != 0 || !room.running || lead.transfer != 2 || member.transfer != 2 {
					t.Fatalf("exact cleanup did not reattach the same seat without affecting the room: %v", err)
				}
				rejoinTestNoPacket(t, leadPeer)
				joinClient()
				return
			}
			if !errors.Is(err, unix.EWOULDBLOCK) || room.pairs["implementer0"] != held || !sibling.streamsLive() || fences != 0 {
				t.Fatalf("settled host cleanup stranded the dropped peer: %v", err)
			}
			want := offer
			want[1] = ircRelease
			if err := readIRCFrame(ctx, &ircWriter{owner: lead.owner, channel: leadPeer}, want); err != nil {
				t.Fatalf("did not release exactly the accepted nonzero transfer: %v", err)
			}
			rejoinTestNoPacket(t, memberPeer)
		})
	}
}

func rejoinTestAcknowledgeActivate(ctx context.Context, lead *ircWriter, peer *net.UnixConn, offer ircFrame) error {
	offer[1] = ircActivate
	if err := readIRCFrame(ctx, &ircWriter{owner: lead.owner, channel: peer}, offer); err != nil {
		return err
	}
	offer[1] = ircActivated
	return writeWriterPacket(ctx, peer, offer[:])
}

func rejoinTestStartClient(t *testing.T, ctx context.Context, writer *ircWriter, peer *net.UnixConn) func() {
	t.Helper()
	file, err := peer.File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIRCRoomRejoinClient$")
	child.Env = append(os.Environ(), "SNAJPAGENT_TEST_IRC_REJOIN_CLIENT=1")
	child.ExtraFiles = []*os.File{file}
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	writer.owner.PID = int32(child.Process.Pid)
	_ = peer.Close()
	joined := false
	t.Cleanup(func() {
		if !joined {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	control := writer.channel
	return func() {
		_ = control.Close()
		err := child.Wait()
		joined = true
		if err != nil {
			t.Fatal("replacement client failed:", err)
		}
	}
}

func TestIRCRoomRejoinClient(t *testing.T) {
	if os.Getenv("SNAJPAGENT_TEST_IRC_REJOIN_CLIENT") != "1" {
		return
	}
	file := os.NewFile(3, "test client writer control")
	conn, err := net.FileConn(file)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	peer := conn.(*net.UnixConn)
	defer peer.Close()
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	var offer ircFrame
	for {
		frame, rights, eof := rejoinTestReceiveFrame(t, ctx, peer)
		if eof {
			return
		}
		switch frame[1] {
		case ircOffer:
			if offer != (ircFrame{}) {
				t.Fatal("offered replacement without settling the prior transfer")
			}
			offer = frame
			frame = rejoinTestAcceptOffer(t, frame, rights)
		case ircActivate, ircRelease:
			want := offer
			want[1] = frame[1]
			if offer == (ircFrame{}) || frame != want {
				t.Fatal("command did not match the previously accepted transfer")
			}
			if frame[1] == ircActivate {
				frame[1] = ircActivated
			} else {
				frame[1] = ircReleased
				offer = ircFrame{}
			}
		default:
			t.Fatal("unexpected command on the replacement control")
		}
		if err := writeWriterPacket(ctx, peer, frame[:]); err != nil {
			t.Fatal(err)
		}
	}
}

func rejoinTestNoPacket(t *testing.T, conn *net.UnixConn) {
	t.Helper()
	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var readErr error
	if err := raw.Read(func(fd uintptr) bool {
		var data ircFrame
		_, _, readErr = unix.Recvfrom(int(fd), data[:], unix.MSG_DONTWAIT)
		return true
	}); err != nil || !errors.Is(readErr, unix.EAGAIN) {
		t.Fatalf("unoffered client received a packet or lost control: %v %v", err, readErr)
	}
}

func TestIRCRoomWatchFencesClosedPeerControl(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	lead, _ := rejoinTestWriter(t, int32(os.Getpid()), "a")
	member, memberPeer := rejoinTestWriter(t, int32(os.Getpid())+1, "b")
	sibling, _ := rejoinTestWriter(t, int32(os.Getpid())+2, "c")
	s := &workerServer{teamContext: ctx, ircWriters: map[string]*ircWriter{
		"lead": lead, "implementer0": member, "implementer1": sibling,
	}}
	grant := IRCRoomGrant{Owners: []IRCRoomOwner{
		{Ref: WorkerRequestRef{Member: "lead"}, Owner: lead.owner},
		{Ref: WorkerRequestRef{Member: "implementer0"}, Owner: member.owner},
		{Ref: WorkerRequestRef{Member: "implementer1"}, Owner: sibling.owner},
	}}
	sample, healthy := make(chan struct{}), make(chan bool, 1)
	lost, fenced := make(chan struct{}), make(chan struct{})
	authority := IRCRoomAuthority{
		Watch: func(ctx context.Context, _ Observation, _ IRCWireRequest, alive func() bool, arm func(func() error)) error {
			// Keep the samples on one thread for the syscall interruption control.
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			arm(func() error { return nil })
			select {
			case <-sample:
				healthy <- alive()
			case <-ctx.Done():
				return ctx.Err()
			}
			select {
			case <-lost:
				if alive() {
					t.Error("closed required peer control was still authorized")
				}
				return ErrIdentity
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		Fence: func(context.Context, Observation, IRCWireRequest) error {
			close(fenced)
			return ErrIdentity
		},
	}
	generation := strings.Repeat("a", 32)
	room := s.startIRCRoom(ctx, IRCWireRequest{Generation: generation}, grant, authority)
	if room == nil || !room.live() {
		t.Fatal("watch did not arm")
	}
	close(sample)
	select {
	case open := <-healthy:
		if !open || !room.live() || room.generation != generation {
			t.Fatal("armed watch lost an open required control")
		}
	case <-ctx.Done():
		t.Fatal("watch did not sample the open controls", ctx.Err())
	}
	if err := memberPeer.Close(); err != nil {
		t.Fatal(err)
	}
	close(lost)
	select {
	case <-fenced:
		if room.live() || !writerChannelOpen(lead.channel) || !writerChannelOpen(sibling.channel) {
			t.Fatal("watch failed to fence the room without closing the healthy control")
		}
	case <-ctx.Done():
		t.Fatal("watch did not fence the room", ctx.Err())
	}
}

func TestIRCWriterZeroTimePollAfterInterruption(t *testing.T) {
	for _, mode := range []string{"open", "two interruptions", "hangup", "interrupted", "other error"} {
		t.Run(mode, func(t *testing.T) {
			fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(fds[0])
			if mode == "hangup" {
				if err := unix.Close(fds[1]); err != nil {
					t.Fatal(err)
				}
			} else {
				defer unix.Close(fds[1])
			}
			sample := []unix.PollFd{{Fd: int32(fds[0]), Events: unix.POLLRDHUP}}
			calls := 0
			n, err := pollWriterFDs(sample, func(borrowed []unix.PollFd, timeout int) (int, error) {
				calls++
				if len(borrowed) != 1 || &borrowed[0] != &sample[0] || borrowed[0].Fd != int32(fds[0]) || timeout != 0 {
					t.Fatal("resample changed the borrowed descriptor or waited")
				}
				if mode == "other error" {
					return -1, unix.EBADF
				}
				if calls == 1 || mode == "two interruptions" && calls == 2 || mode == "interrupted" {
					return -1, unix.EINTR
				}
				return unix.Poll(borrowed, timeout)
			})
			switch mode {
			case "open", "two interruptions":
				wantCalls := 2
				if mode == "two interruptions" {
					wantCalls = 3
				}
				if calls != wantCalls || err != nil || n != 0 || sample[0].Revents != 0 {
					t.Fatalf("open control did not survive EINTR: samples=%d events=%d err=%v", calls, sample[0].Revents, err)
				}
			case "hangup":
				if calls != 2 || err != nil || n != 1 || sample[0].Revents&(unix.POLLHUP|unix.POLLRDHUP) == 0 {
					t.Fatalf("resample hid the real hangup: samples=%d events=%d err=%v", calls, sample[0].Revents, err)
				}
			case "interrupted":
				if calls != 3 || !errors.Is(err, unix.EINTR) {
					t.Fatalf("interruption exhaustion did not hold: samples=%d err=%v", calls, err)
				}
			case "other error":
				if calls != 1 || !errors.Is(err, unix.EBADF) {
					t.Fatalf("unrelated poll failure was resampled: samples=%d err=%v", calls, err)
				}
			}
		})
	}
}

func rejoinTestWriter(t *testing.T, pid int32, id string) (*ircWriter, *net.UnixConn) {
	t.Helper()
	control, file, err := newWriterChannel()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = control.Close() })
	conn, err := net.FileConn(file)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &ircWriter{owner: ownerlaunch.Owner{PID: pid, SessionID: strings.Repeat(id, 32),
		InstanceID: strings.Repeat(id, 31) + "0"}, channel: control, version: 2}, conn.(*net.UnixConn)
}

func rejoinTestReceiveOffer(t *testing.T, ctx context.Context, conn *net.UnixConn) (ircFrame, ircFrame) {
	t.Helper()
	offer, rights, eof := rejoinTestReceiveFrame(t, ctx, conn)
	if eof || offer[1] != ircOffer {
		t.Fatal("expected host offer")
	}
	return offer, rejoinTestAcceptOffer(t, offer, rights)
}

func rejoinTestReceiveFrame(t *testing.T, ctx context.Context, conn *net.UnixConn) (ircFrame, []unix.SocketControlMessage, bool) {
	t.Helper()
	deadline, _ := ctx.Deadline()
	if err := conn.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var offer ircFrame
	rights := make([]byte, unix.CmsgSpace(unix.SizeofUcred)+unix.CmsgSpace(8))
	n, size, _, _, err := conn.ReadMsgUnix(offer[:], rights)
	if n == 0 && size == 0 && (err == nil || errors.Is(err, io.EOF)) {
		return offer, nil, true
	}
	if err != nil || n != len(offer) {
		t.Fatalf("wrong IRC frame: %v", err)
	}
	messages, err := unix.ParseSocketControlMessage(rights[:size])
	if err != nil {
		t.Fatal(err)
	}
	return offer, messages, false
}

func rejoinTestAcceptOffer(t *testing.T, offer ircFrame, messages []unix.SocketControlMessage) ircFrame {
	t.Helper()
	accepted := offer
	accepted[1] = ircAccepted
	for _, message := range messages {
		if message.Header.Type != unix.SCM_RIGHTS {
			continue
		}
		fds, err := unix.ParseUnixRights(&message)
		if err != nil || len(fds) != 2 {
			t.Fatalf("wrong offered streams: %v", err)
		}
		for i, fd := range fds {
			defer unix.Close(fd)
			var stat unix.Stat_t
			if err := unix.Fstat(fd, &stat); err != nil {
				t.Fatal(err)
			}
			at := 331 + i*16
			binary.LittleEndian.PutUint64(accepted[at:at+8], stat.Dev)
			binary.LittleEndian.PutUint64(accepted[at+8:at+16], stat.Ino)
		}
		return accepted
	}
	t.Fatal("host offer contained no stream descriptors")
	return accepted
}
