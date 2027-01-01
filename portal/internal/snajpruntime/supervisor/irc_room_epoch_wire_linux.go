//go:build linux

package supervisor

import (
	"context"
	"errors"
	"net"

	"golang.org/x/sys/unix"
)

const (
	ircRoomPrepare byte = 19 + iota
	ircRoomPrepared
	ircRoomRun
	ircRoomRunning
	ircRoomRelease
	ircRoomReleased
	ircRoomHold
	ircRoomHeld
	ircRoomPrepareBusy
	ircRoomRunBusy
	ircRoomReleaseBusy
)

// Use the original FD5 reservation until the exact acknowledgement is read.
// A positive BUSY is the only native reply that permits a new command.
type ircRoomEpochCommand struct {
	ircRoomCommand
	expected ircFrame
	busy     ircFrame
}

func (c *ircRoomEpochCommand) exchange(ctx context.Context, room *ircRoom, writer *ircWriter, side, command, response, busy byte, admit admitIRCEffect) error {
	if c.proved {
		return nil
	}
	latch := room.latch
	if extra := room.extraLatches[writer]; extra != nil {
		latch = extra
	}
	if latch == nil || writer.version != 2 || !writerChannelOpen(writer.channel) ||
		writer.pendingRelease != nil || writer.pendingContactRelease != nil ||
		(writer.pendingRun != nil && writer.pendingRun != &c.ircRoomCommand) {
		return ErrIdentity
	}
	if !c.issued {
		frame := writer.frame(side, command, room.grant.RecoveryEpoch, room.grant.Endpoint)
		latch.stamp(&frame)
		c.expected, c.busy = frame, frame
		c.expected[1], c.busy[1] = response, busy
		err := issueIRCEffect(ctx, admit, func() error {
			room.streamMu.Lock()
			defer room.streamMu.Unlock()
			retiring := command == ircRoomHold || command == ircRoomRelease
			if retiring != room.cut || (!retiring && room.watch.Err() != nil) {
				return errIRCRoomRecoveryCut
			}
			if err := ctx.Err(); err != nil {
				return ErrIRCRoomRecoveryWait
			}
			var rights []byte
			if command == ircRoomPrepare {
				if latch.peer < 0 {
					return errIRCRoomRecoveryCut
				}
				rights = unix.UnixRights(latch.peer)
			}
			c.issued, writer.pendingRun = true, &c.ircRoomCommand
			err := writeRoomEpochPacket(writer.channel, frame, rights)
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
				// sendmsg did not deliver this packet. No reply is pending.
				c.issued, writer.pendingRun = false, nil
				return ErrIRCRoomRecoveryWait
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	return c.drain(ctx, writer)
}

func (c *ircRoomEpochCommand) drain(ctx context.Context, writer *ircWriter) error {
	if !c.issued || c.proved {
		return nil
	}
	if writer.pendingRun != &c.ircRoomCommand {
		return ErrIdentity
	}
	ctx, cancel := context.WithTimeout(ctx, ircControlWait)
	defer cancel()
	var busy *ircFrame
	if c.busy[1] != 0 {
		busy = &c.busy
	}
	op, err := readIRCControlReply(ctx, writer, c.expected, busy)
	if op == 0 {
		if !errors.Is(err, ErrIdentity) && ircControlDelayed(err) {
			return ErrIRCRoomRecoveryWait
		}
		return err
	}
	writer.pendingRun = nil
	if busy != nil && op == busy[1] {
		c.issued = false
		return ErrIRCRoomRecoveryWait
	}
	c.proved = true
	return nil
}

// Do not wait on a full FD5 socket while holding streamMu. A wait there would
// delay shutdown of the cohort latch on watch loss.
func writeRoomEpochPacket(conn *net.UnixConn, frame ircFrame, rights []byte) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var sendErr error
	if err := raw.Control(func(fd uintptr) {
		n, err := unix.SendmsgN(int(fd), frame[:], rights, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
		if err == nil && n != len(frame) {
			err = ErrIdentity
		}
		sendErr = err
	}); err != nil {
		return err
	}
	return sendErr
}
