//go:build linux

package supervisor

import (
	"context"
	"io"
	"net"
	"os"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"golang.org/x/sys/unix"
)

// Each inherited channel has a separate role. The kernel authenticates the
// sender of each packet, not just the process that created the socketpair.
func newWriterChannel() (*net.UnixConn, *os.File, error) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	parent := os.NewFile(uintptr(pair[0]), "supervisor writer channel")
	defer parent.Close()
	child := os.NewFile(uintptr(pair[1]), "native writer channel")
	for _, fd := range pair {
		if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_PASSCRED, 1); err != nil {
			child.Close()
			return nil, nil, err
		}
	}
	conn, err := net.FileConn(parent)
	if err != nil {
		child.Close()
		return nil, nil, err
	}
	return conn.(*net.UnixConn), child, nil
}

func readWriterPacket(ctx context.Context, conn *net.UnixConn, body []byte, owner ownerlaunch.Owner) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := conn.SetReadDeadline(writerChannelDeadline(ctx)); err != nil {
		return 0, err
	}
	ancillary := make([]byte, unix.CmsgSpace(unix.SizeofUcred)+unix.CmsgSpace(4*4))
	n, size, flags, _, err := conn.ReadMsgUnix(body, ancillary)
	if err != nil {
		return 0, err
	}
	if n == 0 && size == 0 {
		return 0, io.EOF
	}
	messages, err := unix.ParseSocketControlMessage(ancillary[:size])
	if err != nil {
		return 0, ErrIdentity
	}
	for _, m := range messages {
		if m.Header.Level == unix.SOL_SOCKET && m.Header.Type == unix.SCM_RIGHTS {
			fds, _ := unix.ParseUnixRights(&m)
			for _, fd := range fds {
				_ = unix.Close(fd)
			}
		}
	}
	if flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 || len(messages) != 1 || owner.PID <= 0 {
		return 0, ErrIdentity
	}
	peer, err := unix.ParseUnixCredentials(&messages[0])
	if err != nil || peer.Pid != owner.PID || peer.Uid != uint32(os.Geteuid()) || peer.Gid != uint32(os.Getegid()) {
		return 0, ErrIdentity
	}
	return n, ctx.Err()
}

func writeWriterPacket(ctx context.Context, conn *net.UnixConn, body []byte, fds ...int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := conn.SetWriteDeadline(writerChannelDeadline(ctx)); err != nil {
		return err
	}
	var rights []byte
	if len(fds) != 0 {
		rights = unix.UnixRights(fds...)
	}
	n, size, err := conn.WriteMsgUnix(body, rights, nil)
	if (err == nil || n != 0 || size != 0) && (n != len(body) || size != len(rights)) {
		return io.ErrShortWrite
	}
	return err
}

func writerChannelDeadline(ctx context.Context) time.Time {
	deadline, _ := ctx.Deadline()
	return deadline
}

func closeWriterChannels(conns ...*net.UnixConn) {
	for _, conn := range conns {
		if conn != nil {
			_ = conn.Close()
		}
	}
}
