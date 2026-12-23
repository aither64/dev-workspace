//go:build linux

package supervisor

import (
	"context"
	"encoding/binary"

	"golang.org/x/sys/unix"
)

func (r *ircRoom) verifyEpochReady(ctx context.Context) error {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	if r.cut || r.watch.Err() != nil || !r.running || r.latch == nil || r.latch.control < 0 || !r.latch.enabled {
		return ErrIdentity
	}
	return ctx.Err()
}

// Each epoch owns its own latch. All prepared native owners receive a copy of
// the same passive end. Only the supervisor can queue the initial enable byte.
// The Room's streamMu serializes enable with shutdown and stream retirement.
type ircRoomLatch struct {
	control, peer int
	dev, ino      uint64
	enabled       bool
}

func newIRCRoomLatch() (*ircRoomLatch, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	latch := &ircRoomLatch{control: fds[0], peer: fds[1]}
	var stat unix.Stat_t
	if err := unix.Fstat(latch.peer, &stat); err != nil {
		latch.cut()
		return nil, err
	}
	latch.dev, latch.ino = stat.Dev, stat.Ino
	return latch, nil
}

func (l *ircRoomLatch) stamp(frame *ircFrame) {
	binary.LittleEndian.PutUint64(frame[331:339], l.dev)
	binary.LittleEndian.PutUint64(frame[339:347], l.ino)
}

func (l *ircRoomLatch) enable() error {
	if l == nil || l.control < 0 || l.enabled {
		return ErrIdentity
	}
	n, err := unix.SendmsgN(l.control, []byte{1}, nil, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
	if err != nil || n != 1 {
		l.cut()
		return ErrIdentity
	}
	l.enabled = true
	return nil
}

func (l *ircRoomLatch) cut() {
	if l != nil && l.control >= 0 {
		// Native polls HUP before checking a queued enable byte.
		_ = unix.Shutdown(l.control, unix.SHUT_RDWR)
		_ = unix.Close(l.control)
		_ = unix.Close(l.peer)
		l.control, l.peer = -1, -1
	}
}
