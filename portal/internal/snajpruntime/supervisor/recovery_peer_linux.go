package supervisor

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type recoveryRequestPeerKey struct{}

type recoveryRequestPeer struct {
	conn *net.UnixConn
	cred syscall.Ucred
}

type RecoveryDriver struct {
	UID   uint32 `json:"uid"`
	PID   int32  `json:"pid"`
	Birth uint64 `json:"birth"`
	Boot  string `json:"boot"`
}

// RecoveryRequestDriver projects the kernel peer from the current supervisor
// request. The independent holder verifies this birth against its live pidfd.
func RecoveryRequestDriver(ctx context.Context) (RecoveryDriver, error) {
	bound, ok := ctx.Value(recoveryRequestPeerKey{}).(recoveryRequestPeer)
	if !ok || ctx.Err() != nil {
		return RecoveryDriver{}, ErrIdentity
	}
	peer := bound.cred
	access, err := bound.conn.SyscallConn()
	if err != nil {
		return RecoveryDriver{}, err
	}
	var pidfd int
	var pidfdErr error
	if err := access.Control(func(fd uintptr) {
		pidfd, pidfdErr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	}); err != nil || pidfdErr != nil {
		return RecoveryDriver{}, ErrIdentity
	}
	defer unix.Close(pidfd)
	process := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
	if n, err := unix.Poll(process, 0); err != nil || n != 0 {
		return RecoveryDriver{}, ErrIdentity
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", peer.Pid))
	if err != nil {
		return RecoveryDriver{}, err
	}
	end := strings.LastIndex(string(stat), ") ")
	if end < 0 {
		return RecoveryDriver{}, ErrIdentity
	}
	fields := strings.Fields(string(stat[end+2:]))
	if len(fields) <= 19 || fields[0] == "Z" || fields[0] == "X" {
		return RecoveryDriver{}, ErrIdentity
	}
	birth, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || birth == 0 {
		return RecoveryDriver{}, ErrIdentity
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	bootID := strings.TrimSpace(string(boot))
	if err != nil || !idPattern.MatchString(bootID) {
		return RecoveryDriver{}, ErrIdentity
	}
	if n, err := unix.Poll(process, 0); err != nil || n != 0 {
		return RecoveryDriver{}, ErrIdentity
	}
	return RecoveryDriver{UID: peer.Uid, PID: peer.Pid, Birth: birth, Boot: bootID}, ctx.Err()
}
