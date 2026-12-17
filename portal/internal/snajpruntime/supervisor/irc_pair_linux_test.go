//go:build linux

package supervisor

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"golang.org/x/sys/unix"
)

func TestIRCActivationStepKeepsParentDeadline(t *testing.T) {
	for _, tt := range []struct {
		name        string
		version     uint8
		parentAfter time.Duration
		capStep     bool
	}{
		{name: "legacy keeps aggregate deadline", version: 1, parentAfter: time.Minute},
		{name: "room bounds its step", version: 2, parentAfter: time.Minute, capStep: true},
		{name: "room keeps shorter parent deadline", version: 2, parentAfter: time.Second},
		{name: "room keeps expired parent deadline", version: 2, parentAfter: -time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			parent, cancel := context.WithTimeout(t.Context(), tt.parentAfter)
			defer cancel()
			want, _ := parent.Deadline()
			start := time.Now()
			checked := false
			admit := func(ctx context.Context, _ func() error) error {
				checked = true
				deadline, ok := ctx.Deadline()
				if !ok {
					t.Fatal("admission lost its deadline")
				}
				if tt.capStep {
					if deadline.Before(start.Add(ircControlWait)) || deadline.After(time.Now().Add(ircControlWait)) {
						t.Fatalf("step deadline = %v, want four-second bound", deadline)
					}
				} else if !deadline.Equal(want) {
					t.Fatalf("parent deadline changed from %v to %v", want, deadline)
				}
				if tt.parentAfter < 0 && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					t.Fatalf("expired parent was replaced: %v", ctx.Err())
				}
				return ErrIdentity
			}
			pair := &ircPair{}
			if err := pair.exchangeActivationStep(parent, &ircWriter{version: tt.version}, admit, ircFrame{}, ircFrame{}); !checked || !errors.Is(err, ErrIdentity) || pair.offered {
				t.Fatalf("refused admission reached the offer: %v", err)
			}
		})
	}
}

func TestIRCReleaseRecoversLateExactReplyWithoutResend(t *testing.T) {
	pair := &ircPair{streams: [2][2]int{{-1, -1}, {-1, -1}}}
	var peers [2]*net.UnixConn
	for side := range peers {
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
		peers[side] = peer.(*net.UnixConn)
		owner := ownerlaunch.Owner{PID: int32(os.Getpid())}
		pair.writers[side] = &ircWriter{owner: owner, channel: parent, paired: true}
		pair.offers[side] = ircControlFrame(owner, byte(side), ircOffer, 1, "team/fixture")
	}
	respond := func(side int) {
		t.Helper()
		frame := pair.offers[side]
		frame[1] = ircReleased
		if err := writeWriterPacket(t.Context(), peers[side], frame[:]); err != nil {
			t.Fatal(err)
		}
	}
	respond(0)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := pair.release(ctx); err == nil || !pair.streamsCut() || !pair.releaseProved[0] || pair.releaseProved[1] {
		t.Fatalf("release without second receipt: %v", err)
	}
	respond(1)
	if err := pair.release(t.Context()); err != nil || pair.writers[0].paired || pair.writers[1].paired {
		t.Fatalf("release with both receipts: %v", err)
	}
	for side, peer := range peers {
		want := pair.offers[side]
		want[1] = ircRelease
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		err := readIRCFrame(ctx, &ircWriter{owner: pair.writers[side].owner, channel: peer}, want)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := peer.SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		var packetErr error
		err = raw.Control(func(fd uintptr) {
			_, _, _, _, packetErr = unix.Recvmsg(int(fd), make([]byte, len(want)), nil, unix.MSG_DONTWAIT)
		})
		if err != nil || !errors.Is(packetErr, unix.EAGAIN) {
			t.Fatal("release sent more than one packet")
		}
	}
}
