//go:build linux

package supervisor

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"golang.org/x/sys/unix"
)

func TestContactSupervisorExactSocketCustody(t *testing.T) {
	t.Run("delayed control", testDelayedContactControl)

	scope, _, _ := workerFixture(t)
	scope.Host.Descriptor.Slug = "2026-12-16-alpha"
	scope.Host.Descriptor.Incarnation = strings.Repeat("a", 64)
	first := ContactLead{Conversation: agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: scope.Host.Descriptor.Workspace, Slug: scope.Host.Descriptor.Slug, Incarnation: scope.Host.Descriptor.Incarnation},
		Backend: "snajpagent", Member: "lead", Incarnation: strings.Repeat("b", 64), NativeID: strings.Repeat("c", 32),
	}, Supervisor: scope.Host.WorkerHost(), Owner: ownerlaunch.Owner{SessionID: strings.Repeat("c", 32), InstanceID: strings.Repeat("d", 32),
		PID: int32(os.Getpid()), StartTicks: 1, BootID: scope.Host.BootID}}
	second := first
	second.Conversation.Session.Slug = "2026-12-16-zulu"
	second.Owner.PID++
	second.Owner.SessionID = strings.Repeat("e", 32)
	second.Owner.InstanceID = strings.Repeat("f", 32)
	second.Supervisor.PID++
	second.Conversation.NativeID = second.Owner.SessionID
	binding := ContactBinding{Grant: strings.Repeat("1", 32), Attempt: strings.Repeat("2", 32), Leads: [2]ContactLead{first, second}}
	if want := "contact.2026-12-16-alpha.2026-12-16-zulu/"; !binding.valid() || !strings.HasPrefix(binding.endpoint(), want) || len(binding.endpoint()) != len(want)+32 {
		t.Fatal("contact endpoint lost exact ordered registered labels", binding.endpoint())
	}
	alternate := binding
	alternate.Leads[1].Conversation.Session.Slug = "2026-12-16-zulu-two"
	alternate.Grant = strings.Repeat("3", 32)
	if !alternate.valid() || alternate.endpoint() == binding.endpoint() {
		t.Fatal("separate approved peer reused the first endpoint")
	}
	swapped := binding
	swapped.Leads = [2]ContactLead{second, first}
	if swapped.valid() {
		t.Fatal("swapped labels could redefine host and client")
	}
	tooLong := binding
	tooLong.Leads[1].Conversation.Session.Slug += strings.Repeat("z", 255)
	if tooLong.valid() {
		t.Fatal("oversized endpoint labels would truncate the authority binding")
	}
	control, file, err := newWriterChannel()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = control.Close() })
	peer, err := net.FileConn(file)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	native := peer.(*net.UnixConn)
	t.Cleanup(func() { _ = native.Close() })
	lost := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	worker := &workerServer{scope: scope, teamContext: ctx, ircWriters: map[string]*ircWriter{
		"lead": {owner: first.Owner, channel: control, paired: true, transfer: 31, version: 2},
	}, team: &TeamAuthority{Contact: ContactAuthority{
		Admit: func(_ context.Context, r ContactRequest, effect func() error) error {
			if r.Binding.Leads != binding.Leads || r.Binding.Grant != binding.Grant {
				return ErrIdentity
			}
			return effect()
		},
		Watch: func(ctx context.Context, _ ContactRequest, arm func(func() error)) error {
			arm(func() error { return nil })
			select {
			case <-lost:
				return ErrIdentity
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}}}
	worker.managedReady.Store(&workerOutcomeWitness{receipt: WorkerReceipt{State: WorkerReady, Owner: first.Owner}})
	address := serveWorkerFixture(t, worker)
	call := func(r ContactRequest, fds ...int) ContactReply {
		t.Helper()
		body, err := r.Encode()
		if err != nil {
			t.Fatal(err)
		}
		conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: address, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		if err := writeWriterPacket(t.Context(), conn, body, fds...); err != nil {
			t.Fatal(err)
		}
		if err := conn.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		body, err = io.ReadAll(conn)
		if err != nil {
			t.Fatal(err)
		}
		out, err := DecodeContactReply(body, r)
		if err != nil {
			t.Fatalf("reply for %s: %v", r.Operation, err)
		}
		return out
	}
	r := ContactRequest{Version: 1, Operation: ContactIdentify, Lead: first}
	if out := call(r); out.Outcome != "capable" {
		t.Fatal(out.Outcome)
	}
	wrong := r
	wrong.Lead.Owner.InstanceID = strings.Repeat("7", 32)
	if out := call(wrong); out.Outcome != "held" {
		t.Fatal("foreign owner was admitted", out.Outcome)
	}
	wrong.Lead.Conversation.Member = "implementer0"
	if _, err := wrong.Encode(); err == nil {
		t.Fatal("non-lead was admitted")
	}
	var streams [2][2]int
	for role := range streams {
		streams[role], err = unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeContactFDs(streams[role][:]) })
	}
	const teamEndpoint = "team/3f46cfabf6f74080a17c829e4f6e0015"
	received := make(chan []int, 1)
	releaseRead := make(chan struct{})
	releaseReply := make(chan struct{})
	nativeDone := make(chan error, 1)
	go func() {
		_ = native.SetDeadline(time.Now().Add(3 * time.Second))
		transfers := []struct{ command, ack byte }{
			{contactOfferOp, contactAcceptedOp}, {contactActivateOp, contactActivatedOp},
			{contactProbeOp, contactPendingOp}, {contactProbeOp, contactReadyOp}, {contactReleaseOp, contactReleasedOp},
			{ircRelease, ircReleased},
		}
		for _, transfer := range transfers {
			var packet ircFrame
			var rights [128]byte
			n, size, _, _, err := native.ReadMsgUnix(packet[:], rights[:])
			want := ircControlFrame(first.Owner, 0, transfer.command, 32, binding.endpoint())
			if transfer.command == ircRelease {
				want = ircControlFrame(first.Owner, 0, ircRelease, 0, teamEndpoint)
			}
			want[0] = 2
			if err != nil || n != len(want) || packet != want {
				nativeDone <- errors.Join(err, ErrIdentity)
				return
			}
			messages, err := unix.ParseSocketControlMessage(rights[:size])
			if err != nil {
				nativeDone <- err
				return
			}
			if transfer.command == contactOfferOp {
				var fds []int
				for _, message := range messages {
					if message.Header.Type == unix.SCM_RIGHTS {
						fds, err = unix.ParseUnixRights(&message)
					}
				}
				if err != nil || !validContactStreams(fds) {
					closeContactFDs(fds)
					nativeDone <- errors.Join(err, ErrIdentity)
					return
				}
				defer closeContactFDs(fds)
				for role, fd := range fds {
					var stat unix.Stat_t
					if err := unix.Fstat(fd, &stat); err != nil {
						nativeDone <- err
						return
					}
					at := 331 + role*16
					binary.LittleEndian.PutUint64(packet[at:at+8], stat.Dev)
					binary.LittleEndian.PutUint64(packet[at+8:at+16], stat.Ino)
				}
				received <- fds
			}
			if transfer.command == contactReleaseOp {
				close(releaseRead)
				select {
				case <-releaseReply:
				case <-ctx.Done():
					nativeDone <- ctx.Err()
					return
				}
				if err := assertNoIRCRoomFrame(native); err != nil {
					nativeDone <- err
					return
				}
			}
			packet[1] = transfer.ack
			if _, err := native.Write(packet[:]); err != nil {
				nativeDone <- err
				return
			}
		}
		nativeDone <- nil
	}()
	r.Operation, r.Binding = ContactOffer, binding
	if out := call(r, streams[0][0], streams[1][0]); out.Outcome != "offered" {
		t.Fatal("offer not acknowledged", out.Outcome)
	}
	r.Operation = ContactActivate
	if out := call(r); out.Outcome != "activated" {
		t.Fatal("activate not acknowledged", out.Outcome)
	}
	r.Operation = ContactProbe
	if out := call(r); out.Outcome != "pending" {
		t.Fatal("unjoined route marked ready", out.Outcome)
	}
	if out := call(r); out.Outcome != "ready" {
		t.Fatal("joined route unavailable", out.Outcome)
	}
	fds := <-received
	for role, fd := range fds {
		for _, pair := range [][2]int{{fd, streams[role][1]}, {streams[role][1], fd}} {
			if _, err := unix.Write(pair[0], []byte{byte('a' + role)}); err != nil {
				t.Fatal(err)
			}
			var data [1]byte
			if n, err := unix.Read(pair[1], data[:]); err != nil || n != 1 || data[0] != byte('a'+role) {
				t.Fatal("crossed descriptor or direction", data, err)
			}
		}
	}
	r.Operation = ContactRelease
	stale := r
	stale.Binding.Attempt = strings.Repeat("3", 32)
	if out := call(stale); out.Outcome != "held" {
		t.Fatal("stale attempt changed custody", out.Outcome)
	}
	close(lost)
	for _, pair := range streams {
		poll := []unix.PollFd{{Fd: int32(pair[1]), Events: unix.POLLRDHUP}}
		if n, err := unix.Poll(poll, 1000); n != 1 || err != nil || poll[0].Revents&unix.POLLRDHUP == 0 {
			t.Fatal("loss failed to cut the remote stream", poll, err)
		}
	}
	wait, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	held := worker.handleContact(wait, r, nil)
	stop()
	select {
	case <-releaseRead:
	case <-time.After(time.Second):
		t.Fatal("native did not receive RELEASE")
	}
	writer := worker.ircWriters["lead"]
	if held.Outcome != "held" || !writerChannelOpen(writer.channel) || !writer.hasPendingIRC() {
		t.Fatalf("unread release lost the original control channel: %s", held.Outcome)
	}
	var teamRun ircRoomCommand
	if err := teamRun.exchange(ctx, writer, 0, ircRun, ircRunning, binding.endpoint(), nil); !errors.Is(err, ErrIdentity) || teamRun.issued {
		t.Fatalf("crossed Team RUN reached the pending contact lane: %v", err)
	}
	probe := r
	probe.Operation = ContactProbe
	if out := call(probe); out.Outcome != "held" {
		t.Fatal("contact probe used the pending control lane", out.Outcome)
	}
	discover := r
	discover.Operation = ContactDiscover
	discover.Binding.Attempt = ""
	if out := call(discover); out.Outcome != "found" || out.Attempt != binding.Attempt {
		t.Fatal("exact contact became undiscoverable while release was pending", out.Outcome)
	}
	close(releaseReply)
	// Lifecycle releases the Team room before fencing remaining contacts.
	// It must settle the already-issued contact RELEASE on the shared lane.
	room := &ircRoom{stop: func() {}, hostAttached: true, grant: IRCRoomGrant{Endpoint: teamEndpoint,
		Owners: []IRCRoomOwner{{Ref: WorkerRequestRef{Member: "lead"}, Owner: first.Owner}}}}
	if err := worker.releaseIRCRoom(ctx, room); err != nil || writer.hasPendingIRC() || !room.released {
		t.Fatal("Team release could not settle the late contact ACK", err)
	}
	if out := call(r); out.Outcome != "released" {
		t.Fatal("exact contact retry did not reuse the settled receipt", out.Outcome)
	}
	r.Operation, r.Binding = ContactFence, ContactBinding{}
	if out := call(r); out.Outcome != "released" {
		t.Fatal("local lifecycle cut was not proved", out.Outcome)
	}
	if out := call(r); out.Outcome != "released" || !worker.ircWriters["lead"].paired {
		t.Fatal("contact cleanup affected Team or duplicated retirement", out.Outcome)
	}
	if err := <-nativeDone; err != nil {
		t.Fatal(err)
	}
}

func testDelayedContactControl(t *testing.T) {
	for _, tt := range []struct {
		name     string
		command  byte
		want     byte
		ack      byte
		before   bool
		consumed bool
		callback bool
	}{
		{name: "before issue", command: contactOfferOp, want: contactAcceptedOp, before: true},
		{name: "accepted offer", command: contactOfferOp, want: contactAcceptedOp, ack: contactAcceptedOp, callback: true},
		{name: "pending offer", command: contactOfferOp, want: contactAcceptedOp, ack: contactPendingOp},
		{name: "activated", command: contactActivateOp, want: contactActivatedOp, ack: contactActivatedOp},
		{name: "consumed ready", command: contactProbeOp, want: contactReadyOp, ack: contactReadyOp, consumed: true},
		{name: "wrong operation", command: contactProbeOp, want: contactReadyOp, ack: contactActivatedOp},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
			defer stop()
			writer, peer := rejoinTestWriter(t, int32(os.Getpid()), "a")
			writer.paired = true
			c := &contactConnection{writer: writer, issued: tt.command != contactOfferOp, stopWatch: func() {}}
			c.frame = writer.frame(1, contactOfferOp, 4, "contact.alpha.zulu/3f46cfabf6f74080a17c829e4f6e0015")
			defer c.fence()
			var otherEnds []int
			defer func() { closeContactFDs(otherEnds) }()
			for range 2 {
				pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
				if err != nil {
					t.Fatal(err)
				}
				c.streams = append(c.streams, pair[0])
				otherEnds = append(otherEnds, pair[1])
			}
			attempt, cancel := context.WithCancel(ctx)
			defer cancel()
			op, err := c.exchange(attempt, func(step context.Context, issue func() error) error {
				if tt.before {
					cancel()
				}
				err := issue()
				cancel()
				if tt.callback {
					return step.Err()
				}
				return err
			}, tt.command, tt.want)
			if op != 0 || !errors.Is(err, context.Canceled) || !writerChannelOpen(writer.channel) {
				t.Fatalf("delayed exchange reported success or poisoned the shared writer: op=%d err=%v", op, err)
			}
			if tt.before {
				if writer.hasPendingIRC() || c.issued {
					t.Fatal("unissued cancellation reserved a writer")
				}
				rejoinTestNoPacket(t, peer)
				return
			}
			request, rights, eof := rejoinTestReceiveFrame(t, ctx, peer)
			want := c.frame
			want[1] = tt.command
			if eof || request != want || c.healthy() == nil || writer.pendingContactRelease != c {
				t.Fatal("wrong request, live Contact streams or missing original receipt reservation")
			}
			if tt.command == contactOfferOp {
				request = rejoinTestAcceptOffer(t, request, rights)
			}
			var run ircRoomCommand
			if err := run.exchange(ctx, writer, 0, ircRun, ircRunning, "team/fixture", nil); !errors.Is(err, ErrIdentity) || run.issued {
				t.Fatalf("second caller crossed the outstanding receipt: %v", err)
			}
			if err := c.release(attempt); !errors.Is(err, context.Canceled) || writer.pendingContactRelease != c {
				t.Fatalf("empty wait forgot the original receipt: %v", err)
			}
			rejoinTestNoPacket(t, peer)
			reply := request
			reply[1] = tt.ack
			if tt.ack == contactPendingOp {
				reply = c.frame
				reply[1] = tt.ack
			}
			if err := writeWriterPacket(ctx, peer, reply[:]); err != nil {
				t.Fatal(err)
			}
			if tt.consumed {
				late := &expireAfterWriterRead{Context: ctx}
				if got, err := c.readReply(late); got != tt.ack || !errors.Is(err, context.DeadlineExceeded) ||
					c.pendingReply != (ircFrame{}) || writer.pendingContactRelease != c {
					t.Fatalf("authenticated late reply was lost or authorized another step: %d %v", got, err)
				}
			}
			if tt.ack == contactPendingOp || tt.ack != tt.want {
				err := c.release(ctx)
				if tt.ack == contactPendingOp {
					if err != nil || c.issued || writer.hasPendingIRC() {
						t.Fatalf("exact pending offer did not prove no transfer: %v", err)
					}
					rejoinTestNoPacket(t, peer)
				} else if !errors.Is(err, ErrIdentity) || writerChannelOpen(writer.channel) {
					t.Fatalf("wrong late operation escaped the identity fence: %v", err)
				}
				return
			}
			done := make(chan error, 1)
			go func() { done <- c.release(ctx) }()
			release := c.frame
			release[1] = contactReleaseOp
			if err := readIRCFrame(ctx, &ircWriter{owner: writer.owner, channel: peer}, release); err != nil {
				t.Fatal("exact release did not follow the original receipt", err)
			}
			release[1] = contactReleasedOp
			if err := writeWriterPacket(ctx, peer, release[:]); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil || !c.released || writer.hasPendingIRC() || !writer.paired || !writerChannelOpen(writer.channel) {
				t.Fatalf("exact cleanup lost the established writer: %v", err)
			}
			rejoinTestNoPacket(t, peer)
		})
	}
}

// The read checks cancellation before receiving and again after validating
// the kernel's credentials. Expire exactly at the second check.
type expireAfterWriterRead struct {
	context.Context
	checked bool
}

func (c *expireAfterWriterRead) Err() error {
	if c.checked {
		return context.DeadlineExceeded
	}
	c.checked = true
	return nil
}

func TestContactSupervisorReleaseRejectsUnprovedClosure(t *testing.T) {
	for _, tc := range []struct {
		name string
		ack  byte
		open bool
	}{
		{"wrong transfer", contactReleasedOp, false},
		{"explicit pending", contactPendingOp, true},
		{"control EOF", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			control, file, err := newWriterChannel()
			if err != nil {
				t.Fatal(err)
			}
			defer control.Close()
			peer, err := net.FileConn(file)
			file.Close()
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			owner := ownerlaunch.Owner{PID: int32(os.Getpid())}
			writer := &ircWriter{owner: owner, channel: control, version: 2}
			native := &ircWriter{owner: owner, channel: peer.(*net.UnixConn), version: 2}
			const endpoint = "contact.alpha.zulu/3f46cfabf6f74080a17c829e4f6e0015"
			contact := &contactConnection{issued: true, writer: writer, frame: writer.frame(0, contactOfferOp, 1, endpoint), stopWatch: func() {}}
			result := make(chan error, 1)
			go func() { result <- contact.release(ctx) }()
			if err := readIRCFrame(ctx, native, native.frame(0, contactReleaseOp, 1, endpoint)); err != nil {
				t.Fatal(err)
			}
			if tc.ack == 0 {
				peer.Close()
			} else {
				transfer := uint64(1)
				if tc.ack == contactReleasedOp {
					transfer++
				}
				reply := native.frame(0, tc.ack, transfer, endpoint)
				if err := writeWriterPacket(ctx, native.channel, reply[:]); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-result; !errors.Is(err, ErrIdentity) || contact.released || writerChannelOpen(control) != tc.open {
				t.Fatalf("unproved release: %v, released %v, control open %v", err, contact.released, writerChannelOpen(control))
			}
			if err := contact.release(ctx); !errors.Is(err, ErrIdentity) || contact.released {
				t.Fatalf("retry accepted unproved release: %v", err)
			}
			if tc.open {
				if err := assertNoIRCRoomFrame(native.channel); err != nil || writer.hasPendingIRC() {
					t.Fatalf("consumed negative reply was retried or kept the writer lane: %v", err)
				}
			}
		})
	}
}
