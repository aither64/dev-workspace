//go:build linux

package supervisor

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"golang.org/x/sys/unix"
)

func TestRunningIRCRoomHoldsDroppedPeerWithoutLosingRoom(t *testing.T) {
	for _, mode := range []string{"before allocation", "before first offer", "after exact host acceptance",
		"after both accepts", "after host activation", "after both activations",
		"unread host offer", "unread client offer", "unread host activation", "unread client activation",
		"ordered lifecycle release", "revoked with unread offer", "shared contact receipt", "wrong late reply", "uncertain reply",
		"watch invalidated", "watch invalidated during idle observation", "canceled at idle check", "busy after idle precheck"} {
		t.Run(mode, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			lead, leadPeer := rejoinTestWriter(t, int32(os.Getpid()), "a")
			member, memberPeer := rejoinTestWriter(t, int32(os.Getpid())+1, "b")
			siblingWriter, _ := rejoinTestWriter(t, int32(os.Getpid())+2, "c")
			denied := map[string]int{"before allocation": 2, "before first offer": 3,
				"after exact host acceptance": 4, "after both accepts": 5,
				"after host activation": 6, "after both activations": 7, "watch invalidated": 4, "shared contact receipt": 4}[mode]
			lateAt := map[string]int{"unread host offer": 3, "unread client offer": 4,
				"unread host activation": 5, "unread client activation": 6, "wrong late reply": 3,
				"ordered lifecycle release": 3, "revoked with unread offer": 3}[mode]
			revoked := mode == "revoked with unread offer"
			lifecycle := revoked || mode == "ordered lifecycle release"
			attempt, cancelAttempt := context.WithCancel(ctx)
			defer cancelAttempt()
			var joinClient func()
			if denied >= 5 || lateAt != 0 && mode != "wrong late reply" && !lifecycle {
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
			life, stopRoom := context.WithCancel(ctx)
			defer stopRoom()
			room := &ircRoom{watch: life, stop: stopRoom, running: true, hostAttached: true,
				generation: strings.Repeat("a", 32), drain: func() error { return watchErr },
				pairs: map[string]*ircPair{"implementer0": old, "implementer1": sibling},
				grant: IRCRoomGrant{Endpoint: endpoint, Owners: []IRCRoomOwner{
					{Ref: WorkerRequestRef{Member: "lead"}, Owner: lead.owner},
					{Ref: WorkerRequestRef{Member: "implementer0"}, Owner: member.owner},
					{Ref: WorkerRequestRef{Member: "implementer1"}, Owner: siblingWriter.owner},
				}},
			}
			fences := 0
			s := &workerServer{teamContext: ctx, ircRoom: room, ircWriters: map[string]*ircWriter{
				"lead": lead, "implementer0": member, "implementer1": siblingWriter,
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

			idleChecks := 0
			checkIdle := func(ctx context.Context, owner IRCRoomOwner) error {
				if owner.Ref.Member != "implementer0" || owner.Owner != member.owner {
					t.Fatal("proved idle at a different seat")
				}
				idleChecks++
				switch {
				case mode == "watch invalidated during idle observation" && idleChecks == 2:
					watchErr = ErrIdentity // the host already accepted its OFFER
				case mode == "canceled at idle check":
					cancelAttempt()
				case mode == "busy after idle precheck" && idleChecks == 2:
					return ErrIdentity
				}
				return ctx.Err()
			}
			var contact *contactConnection
			if mode == "shared contact receipt" {
				contact = &contactConnection{writer: lead, issued: true, stopWatch: func() {}}
				contact.frame = lead.frame(0, contactReadyOp, 7, "contact.alpha.zulu/3f46cfabf6f74080a17c829e4f6e0015")
				contact.pendingReply = contact.frame
				lead.pendingContactRelease = contact
				released := contact.frame
				released[1] = contactReleasedOp
				for _, response := range []ircFrame{contact.frame, released} {
					if err := writeWriterPacket(ctx, leadPeer, response[:]); err != nil {
						t.Fatal(err)
					}
				}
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
					if calls == 2 && contact != nil {
						want := contact.frame
						want[1] = contactReleaseOp
						if !contact.released || lead.hasPendingIRC() ||
							readIRCFrame(ctx, &ircWriter{owner: lead.owner, channel: leadPeer}, want) != nil {
							t.Fatal("repair did not settle the earlier Contact before offering")
						}
					}
					if calls == lateAt {
						cancelAttempt()
						if revoked {
							watchErr = ErrIdentity
						}
					}
					if calls == 3 {
						offer, accepted = rejoinTestReceiveOffer(t, ctx, leadPeer)
						if mode == "uncertain reply" || mode == "wrong late reply" {
							accepted[1] = ircActivated
						}
						if calls != lateAt {
							return writeWriterPacket(ctx, leadPeer, accepted[:])
						}
					}
					if calls == 5 && (denied >= 6 || lateAt >= 5) {
						return rejoinTestAcknowledgeActivate(ctx, lead, leadPeer, offer)
					}
					return nil
				}
			}
			if err := s.attachIRCRoomMember(attempt, room, "implementer0", admission(), checkIdle); err == nil {
				t.Fatal("incomplete replacement reported attached")
			}
			if mode == "canceled at idle check" {
				if room.pairs["implementer0"] != old || !room.live() || fences != 0 || lead.transfer != 0 {
					t.Fatal("canceled precheck offered a host transfer or discarded the retry witness")
				}
				rejoinTestNoPacket(t, leadPeer)
				rejoinTestNoPacket(t, memberPeer)
				return
			}
			if mode == "busy after idle precheck" {
				if room.heldPeer != "implementer0" || !room.live() || fences != 0 || lead.transfer != 1 {
					t.Fatal("busy client after precheck did not retain the exact accepted host transfer")
				}
				rejoinTestNoPacket(t, memberPeer)
				// Exercise the exact host RELEASE below.
				denied = 4
			}
			if mode == "uncertain reply" || strings.HasPrefix(mode, "watch invalidated") {
				if room.live() || sibling.streamsLive() || fences != 1 {
					t.Fatal("room was kept after loss or uncertainty")
				}
				return
			}
			if lifecycle {
				if revoked && (room.live() || sibling.streamsLive() || fences != 1) {
					t.Fatal("revocation left streams open")
				}
				if !writerChannelOpen(lead.channel) || !writerChannelOpen(member.channel) {
					t.Fatal("the pending reply lost its open control")
				}
				rejoinTestNoPacket(t, leadPeer)
				if err := writeWriterPacket(ctx, leadPeer, accepted[:]); err != nil {
					t.Fatal(err)
				}
				sibling.writers = [2]*ircWriter{lead, siblingWriter}
				sibling.releaseIssued = [2]bool{true, true}
				sibling.releaseProved = [2]bool{true, true}
				if !revoked {
					// Put another pair first to prove it cannot overtake
					// the held reply on the shared lead.
					room.grant.Owners[1], room.grant.Owners[2] = room.grant.Owners[2], room.grant.Owners[1]
				}
				peerRelease := offer
				peerRelease[1] = ircReleased
				hostRelease := lead.frame(0, ircReleased, 0, endpoint)
				for _, response := range []ircFrame{peerRelease, hostRelease} {
					if err := writeWriterPacket(ctx, leadPeer, response[:]); err != nil {
						t.Fatal(err)
					}
				}
				if err := s.releaseIRCRoom(ctx, room); err != nil || !room.released || sibling.streamsLive() || lead.hasPendingIRC() {
					t.Fatalf("lifecycle did not settle the held peer first: %v", err)
				}
				for _, request := range []ircFrame{peerRelease, hostRelease} {
					request[1] = ircRelease
					if err := readIRCFrame(ctx, &ircWriter{owner: lead.owner, channel: leadPeer}, request); err != nil {
						t.Fatal("lifecycle release order was wrong", err)
					}
				}
				rejoinTestNoPacket(t, leadPeer)
				rejoinTestNoPacket(t, memberPeer)
				return
			}
			held := room.pairs["implementer0"]
			if held == nil || held.streamsLive() || !room.live() || !sibling.streamsLive() || fences != 0 ||
				!writerChannelOpen(lead.channel) || !writerChannelOpen(member.channel) {
				t.Fatalf("admission hold lost a live room or the dropped peer witness (held=%t fences=%d)", held != nil, fences)
			}
			if lateAt != 0 {
				side := (lateAt - 3) % 2
				if held.writers[side].pendingRelease != held || room.heldPeer != "implementer0" || !writerChannelOpen(siblingWriter.channel) {
					t.Fatal("late reply lost its exact dropped-peer reservation")
				}
				for _, stream := range sibling.streams {
					if n, err := unix.Write(stream[0], []byte{'s'}); n != 1 || err != nil {
						t.Fatalf("sibling stopped sending during the hold: %v", err)
					}
					var got [1]byte
					if n, err := unix.Read(stream[1], got[:]); n != 1 || err != nil || got[0] != 's' {
						t.Fatalf("sibling lost traffic during the hold: %v", err)
					}
				}
				if err := s.attachIRCRoomMember(ctx, room, "implementer1", func(context.Context, func() error) error {
					t.Fatal("a second dropped peer overtook the outstanding receipt")
					return nil
				}, checkIdle); !errors.Is(err, ErrIdentity) {
					t.Fatal("second peer was not held", err)
				}
				if lateAt == 3 {
					if err := held.releasePair(attempt, true); !errors.Is(err, context.Canceled) || lead.pendingRelease != held {
						t.Fatal("empty wait lost the host reservation", err)
					}
					rejoinTestNoPacket(t, leadPeer)
					if err := writeWriterPacket(ctx, leadPeer, accepted[:]); err != nil {
						t.Fatal(err)
					}
				}

				if mode == "wrong late reply" {
					if err := s.attachIRCRoomMember(ctx, room, "implementer0", admission(), checkIdle); !errors.Is(err, ErrIdentity) ||
						room.live() || sibling.streamsLive() || fences != 1 {
						t.Fatal("wrong late reply failed to fence the cohort", err)
					}
					if loss := room.loss.Load(); loss == nil || loss.Kind != IRCRoomInvalidRelease {
						t.Fatalf("wrong late reply loss = %+v", loss)
					}
					return
				}
			} else if denied < 4 {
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
				wantMemberTransfer := uint64(2)
				if lateAt == 3 {
					wantMemberTransfer = 1
				}
				if pair := room.pairs["implementer0"]; err != nil || pair == held || !pair.streamsLive() ||
					!room.live() || room.pairs["implementer1"] != sibling || !sibling.streamsLive() ||
					fences != 0 || !room.running || lead.transfer != 2 || member.transfer != wantMemberTransfer {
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
	return rejoinTestStartClientWithView(t, ctx, writer, peer, "")
}

func rejoinTestStartClientWithView(t *testing.T, ctx context.Context, writer *ircWriter, peer *net.UnixConn, directory string) func() {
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
	var ready io.Reader
	if directory != "" {
		child.Stdout = nil
		child.Env = append(child.Env, "SNAJPAGENT_TEST_IRC_REJOIN_VIEW="+directory,
			"SNAJPAGENT_TEST_IRC_REJOIN_SESSION="+writer.owner.SessionID,
			"SNAJPAGENT_TEST_IRC_REJOIN_INSTANCE="+writer.owner.InstanceID)
		ready, err = child.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
	}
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
	if directory != "" {
		var signal [1]byte
		if _, err := io.ReadFull(ready, signal[:]); err != nil || signal[0] != 'R' {
			t.Fatalf("rejoin view did not arm: %v", err)
		}
		go func() { _, _ = io.Copy(os.Stdout, ready) }()
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", writer.owner.PID))
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(string(stat)[strings.LastIndex(string(stat), ") ")+2:])
		writer.owner.StartTicks, err = strconv.ParseUint(fields[19], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
	}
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
	if directory := os.Getenv("SNAJPAGENT_TEST_IRC_REJOIN_VIEW"); directory != "" {
		rejoinTestServeView(t, directory)
	}
	type acceptedOffer struct {
		frame     ircFrame
		activated bool
	}
	offers := map[uint64]acceptedOffer{}
	var last uint64
	for {
		frame, rights, eof := rejoinTestReceiveFrame(t, ctx, peer)
		if eof {
			return
		}
		transfer := binary.LittleEndian.Uint64(frame[67:75])
		switch frame[1] {
		case ircOffer:
			if transfer <= last || frame[2] == 1 && len(offers) != 0 {
				t.Fatal("offered replacement without settling the prior transfer")
			}
			last = transfer
			offers[transfer] = acceptedOffer{frame: frame}
			frame = rejoinTestAcceptOffer(t, frame, rights)
		case ircActivate, ircRelease:
			offer, exists := offers[transfer]
			want := offer.frame
			want[1] = frame[1]
			if !exists || frame != want {
				t.Fatal("command did not match the previously accepted transfer")
			}
			if frame[1] == ircActivate {
				if offer.activated {
					t.Fatal("activated a transfer twice")
				}
				offer.activated = true
				offers[transfer] = offer
				frame[1] = ircActivated
			} else {
				frame[1] = ircReleased
				delete(offers, transfer)
			}
		default:
			t.Fatal("unexpected command on the replacement control")
		}
		if err := writeWriterPacket(ctx, peer, frame[:]); err != nil {
			t.Fatal(err)
		}
	}
}

func rejoinTestServeView(t *testing.T, directory string) {
	t.Helper()
	lock, err := os.OpenFile(filepath.Join(directory, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	writer := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
	if err := unix.FcntlFlock(lock.Fd(), unix.F_SETLK, &writer); err != nil {
		_ = lock.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	path := filepath.Join(directory, "view.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	frame := func(body string) []byte {
		p := make([]byte, 24+len(body))
		copy(p, "SV\x01\x01")
		binary.LittleEndian.PutUint32(p[4:], uint32(16+len(body)))
		binary.LittleEndian.PutUint64(p[16:], uint64(len(body)))
		copy(p[24:], body)
		return p
	}
	done := make(chan struct{})
	t.Cleanup(func() { _ = listener.Close(); <-done })
	go func() {
		defer close(done)
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					t.Error(err)
				}
				return
			}
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			hello := frame(`{"type":"hello","version":1}`)
			request := make([]byte, len(hello))
			_, err = io.ReadFull(conn, request)
			if err == nil && string(request) != string(hello) {
				err = errors.New("expected passive hello on rejoin view")
			}
			if err == nil {
				_, busyErr := os.Stat(filepath.Join(directory, "busy"))
				if busyErr != nil && !errors.Is(busyErr, os.ErrNotExist) {
					t.Error(busyErr)
				}
				active := busyErr == nil
				capabilities := frame(fmt.Sprintf(`{"type":"capabilities","version":1,"session":%q,"instance":%q,"features":["observe","control"]}`,
					os.Getenv("SNAJPAGENT_TEST_IRC_REJOIN_SESSION"), os.Getenv("SNAJPAGENT_TEST_IRC_REJOIN_INSTANCE")))
				turn := "null"
				if active {
					turn = `"1234567890abcdef1234567890abcdef"`
				}
				state := frame(fmt.Sprintf(`{"type":"state","state":{"seq":4,"end":128,"schema":4,"sha256":%q,"active":%t,"active_turn_id":%s,"provider":"fixture","model":"none","effort":"low","service_tier":""}}`,
					strings.Repeat("a", 64), active, turn))
				_, err = conn.Write(append(capabilities, state...))
			}
			_ = conn.Close()
			if err != nil {
				t.Error(err)
			}
		}
	}()
	_, _ = os.Stdout.WriteString("R")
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

func TestIRCRoomWatchRejoinsPastBusyPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var host Observation
	if err := host.identifyProcess(); err != nil || host.ControlGroup == "/" {
		t.Skipf("requires an existing non-root cgroup v2: %q, %v", host.ControlGroup, err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Keep the socket paths short even on builders with a long TMPDIR.
	instance, err := os.MkdirTemp("/tmp", "irc-rejoin-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(instance) })
	lead, leadPeer := rejoinTestWriter(t, int32(os.Getpid()), "a")
	t.Cleanup(rejoinTestStartClient(t, context.WithoutCancel(ctx), lead, leadPeer))
	first, firstPeer := rejoinTestWriter(t, 0, "b")
	second, secondPeer := rejoinTestWriter(t, 0, "c")
	sibling, siblingPeer := rejoinTestWriter(t, int32(os.Getpid()), "d")
	const firstSeat, secondSeat, siblingSeat = "implementer0", "implementer1", "implementer2"
	writers := map[string]*ircWriter{"lead": lead, firstSeat: first, secondSeat: second, siblingSeat: sibling}
	views := map[string]string{}
	for _, seat := range []struct {
		name string
		peer *net.UnixConn
	}{{firstSeat, firstPeer}, {secondSeat, secondPeer}} {
		writer := writers[seat.name]
		directory := filepath.Join(instance, "members", seat.name, "dotdir", "sessions", writer.owner.SessionID)
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		views[seat.name] = directory
		writer.owner.BootID = host.BootID
		join := rejoinTestStartClientWithView(t, context.WithoutCancel(ctx), writer, seat.peer, directory)
		t.Cleanup(join)
	}
	busy := filepath.Join(views[firstSeat], "busy")
	if err := os.WriteFile(busy, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Establish that both STATE paths are authenticated before driving the watch.
	s := &workerServer{teamContext: ctx, ircWriters: writers, scope: WorkerScope{
		Host: host, InstanceDirectory: instance, Executable: executable,
	}}
	grant := IRCRoomGrant{Endpoint: "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	for _, address := range []string{"lead", firstSeat, secondSeat, siblingSeat} {
		ref := WorkerRequestRef{Member: address}
		witness := workerOutcomeWitness{ref: ref, receipt: WorkerReceipt{State: WorkerReady, Owner: writers[address].owner}}
		if address == "lead" {
			s.managedReady.Store(&witness)
		} else {
			s.memberOutcomes.Store(address, witness)
		}
		grant.Owners = append(grant.Owners, IRCRoomOwner{Ref: ref, Owner: witness.receipt.Owner})
	}
	if err := s.proveIRCRoomRejoinIdle(ctx, grant.Owners[1]); !errors.Is(err, ErrIdentity) {
		t.Fatalf("busy STATE did not refuse idle proof: %v", err)
	}
	if err := s.proveIRCRoomRejoinIdle(ctx, grant.Owners[2]); err != nil {
		t.Fatalf("untouched idle STATE did not attest: %v", err)
	}

	var admissionHeld, withdrawn atomic.Bool
	sample := make(chan chan bool)
	fenced, watcherDone := make(chan struct{}), make(chan struct{})
	authority := IRCRoomAuthority{
		Admit: func(ctx context.Context, _ Observation, _ IRCWireRequest, admit func(IRCRoomGrant) error) error {
			if admissionHeld.Load() || withdrawn.Load() {
				return ErrIdentity
			}
			return admit(grant)
		},
		Watch: func(ctx context.Context, _ Observation, _ IRCWireRequest, checkWriters func() bool, arm func(func() error), _ func(error)) error {
			defer close(watcherDone)
			arm(func() error {
				if withdrawn.Load() {
					return ErrIdentity
				}
				return nil
			})
			for {
				select {
				case ready := <-sample:
					if withdrawn.Load() {
						ready <- false
						return &IRCRoomLoss{Kind: IRCRoomWatchAuthority}
					}
					ready <- checkWriters()
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		},
		Fence: func(context.Context, Observation, IRCWireRequest) error {
			close(fenced)
			return ErrIdentity // Recovery owns any subsequent retirement.
		},
	}
	s.team = &TeamAuthority{RoomIRC: authority}
	request := IRCWireRequest{Version: 2, Host: host.WorkerHost(), Generation: strings.Repeat("a", 32)}
	room := s.startIRCRoom(ctx, request, grant, authority)
	if room == nil {
		t.Fatal("Room watch did not arm")
	}
	defer func() { room.stop(); <-watcherDone }()
	s.ircRoom = room
	room.running, room.hostAttached = true, true
	for _, address := range []string{firstSeat, secondSeat} {
		room.retain(address, &ircPair{writers: [2]*ircWriter{lead, writers[address]}, cut: true,
			streams: [2][2]int{{-1, -1}, {-1, -1}}, releaseIssued: [2]bool{true, true},
			releaseProved: [2]bool{true, true}})
	}
	healthy := &ircPair{streams: [2][2]int{{-1, -1}, {-1, -1}}}
	for i := range healthy.streams {
		healthy.streams[i], err = unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
	}
	room.retain(siblingSeat, healthy)
	t.Cleanup(func() {
		for _, pair := range room.pairs {
			pair.shutdownStreams()
		}
	})
	tick := func() bool {
		t.Helper()
		ready := make(chan bool, 1)
		select {
		case sample <- ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case alive := <-ready:
			waitFor(t, func() bool { return !room.recovering.Load() })
			return alive
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return false
		}
	}
	if !tick() || !tick() {
		t.Fatal("watch cut the Room during a busy peer hold")
	}
	if !room.pairs[secondSeat].streamsLive() {
		t.Fatalf("idle second peer starved behind the busy first peer (host transfers: %d)", lead.transfer)
	}
	if room.pairs[firstSeat].streamsLive() || lead.transfer != 1 || first.transfer != 0 || second.transfer != 1 {
		t.Fatal("busy first peer received an offer or idle peer did not rejoin exactly once")
	}
	if err := os.Remove(busy); err != nil {
		t.Fatal(err)
	}
	admissionHeld.Store(true)
	if !tick() || room.pairs[firstSeat].streamsLive() || lead.transfer != 1 {
		t.Fatal("denied authorization changed a peer transfer")
	}
	admissionHeld.Store(false)
	if !tick() || !room.pairs[firstSeat].streamsLive() || first.transfer != 1 || lead.transfer != 2 {
		t.Fatal("first peer did not rejoin once it became idle")
	}
	for role := range 2 {
		pair := room.pairs[secondSeat]
		if err := unix.Shutdown(pair.streams[role][1], unix.SHUT_RDWR); err != nil {
			t.Fatal(err)
		}
		if !tick() || room.pairs[secondSeat] == pair || !room.pairs[secondSeat].streamsLive() ||
			second.transfer != uint64(role+2) || lead.transfer != uint64(role+3) {
			t.Fatalf("repeated loss at role %d did not use a fresh transfer", role)
		}
	}
	if room.pairs[siblingSeat] != healthy || !healthy.streamsLive() || !room.hostAttached || room.generation != request.Generation {
		t.Fatal("rejoin changed the shared core, generation or healthy sibling")
	}
	rejoinTestNoPacket(t, siblingPeer)
	withdrawn.Store(true)
	if tick() {
		t.Fatal("watch admitted a withdrawn grant")
	}
	select {
	case <-fenced:
		if room.live() || healthy.streamsLive() || lead.transfer != 4 {
			t.Fatal("withdrawal left streams live or offered a replacement")
		}
	case <-ctx.Done():
		t.Fatal("withdrawal did not fence the Room")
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
		Watch: func(ctx context.Context, _ Observation, _ IRCWireRequest, alive func() bool, arm func(func() error), _ func(error)) error {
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
