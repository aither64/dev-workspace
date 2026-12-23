package hostcontroller

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

// RecoveryAssistance is the inherited channel to the administrator who
// launched the synchronous recovery command. It carries no helper identity,
// privilege grant or borrowed descriptors.
type RecoveryAssistance struct {
	channel *net.UnixConn
	parent  int
	uid     uint32

	mu         sync.Mutex
	effectSent bool
}

// OpenRecoveryAssistance takes ownership of the command's otherwise unused
// stdin. Only a connected unnamed Linux seqpacket pair is accepted.
func OpenRecoveryAssistance(input *os.File) (*RecoveryAssistance, error) {
	if input == nil {
		return nil, ErrIdentity
	}
	defer input.Close()
	parent := os.Getppid()
	if parent <= 1 {
		return nil, ErrIdentity
	}
	fd := int(input.Fd())
	kind, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil || kind != unix.SOCK_SEQPACKET {
		return nil, ErrIdentity
	}
	if !anonymousRecoveryEndpoint(fd, unix.SYS_GETSOCKNAME) || !anonymousRecoveryEndpoint(fd, unix.SYS_GETPEERNAME) {
		return nil, ErrIdentity
	}
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_PASSCRED, 1); err != nil {
		return nil, ErrIdentity
	}
	// FileConn's independent descriptor is close-on-exec.
	channel, err := net.FileConn(input)
	if err != nil {
		return nil, ErrIdentity
	}
	conn, ok := channel.(*net.UnixConn)
	if !ok {
		_ = channel.Close()
		return nil, ErrIdentity
	}
	return &RecoveryAssistance{channel: conn, parent: parent, uid: 0}, nil
}

// Compare sockaddr length because a Linux abstract name can start with NUL.
func anonymousRecoveryEndpoint(fd int, operation uintptr) bool {
	var address unix.RawSockaddrUnix
	size := uint32(unsafe.Sizeof(address))
	_, _, errno := unix.Syscall(operation, uintptr(fd), uintptr(unsafe.Pointer(&address)), uintptr(unsafe.Pointer(&size)))
	return errno == 0 && address.Family == unix.AF_UNIX && size == uint32(unsafe.Offsetof(address.Path))
}

func (a *RecoveryAssistance) Close() error {
	return a.channel.Close()
}

func (a *RecoveryAssistance) run(ctx context.Context, _ string, args []string) ([]byte, int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.effectSent || ctx.Err() != nil || os.Getppid() != a.parent ||
		(len(args) != 1 && len(args) != 15) || args[0] != "start-update" {
		return nil, -1, ErrUnavailable
	}
	request, err := json.Marshal(args)
	if err != nil || len(request) > replyLimit {
		return nil, -1, ErrUnavailable
	}
	deadline, ok := ctx.Deadline()
	if !ok || a.channel.SetDeadline(deadline) != nil {
		return nil, -1, ErrUnavailable
	}
	stop := context.AfterFunc(ctx, func() { _ = a.Close() })
	defer stop()
	// Treat any issue exchange as consumed before writing. A lost response
	// must be reconciled via incumbent Inspect of the original request.
	a.effectSent = len(args) != 1
	if n, err := a.channel.Write(request); err != nil || n != len(request) {
		_ = a.Close()
		return nil, -1, ErrUnavailable
	}
	reply := make([]byte, replyLimit+1)
	ancillary := make([]byte, unix.CmsgSpace(unix.SizeofUcred)+unix.CmsgSpace(4*4))
	n, size, flags, _, err := a.channel.ReadMsgUnix(reply, ancillary)
	if err != nil || !validRecoveryAdministrator(ancillary[:size], flags, a.parent, a.uid) ||
		n == 0 || reply[0] > 1 || ctx.Err() != nil || os.Getppid() != a.parent {
		_ = a.Close()
		return nil, -1, ErrUnavailable
	}
	return reply[1:n], int(reply[0]), nil
}

func validRecoveryAdministrator(ancillary []byte, flags, parent int, uid uint32) bool {
	messages, err := unix.ParseSocketControlMessage(ancillary)
	if err != nil {
		return false
	}
	for _, message := range messages {
		if message.Header.Level == unix.SOL_SOCKET && message.Header.Type == unix.SCM_RIGHTS {
			fds, _ := unix.ParseUnixRights(&message)
			for _, fd := range fds {
				_ = unix.Close(fd)
			}
		}
	}
	if flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 || len(messages) != 1 {
		return false
	}
	peer, err := unix.ParseUnixCredentials(&messages[0])
	return err == nil && peer.Pid == int32(parent) && peer.Uid == uid
}
