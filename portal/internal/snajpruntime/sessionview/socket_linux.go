package sessionview

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

func dialOwner(ctx context.Context, socketPath string) (*net.UnixConn, PeerIdentity, error) {
	if !filepath.IsAbs(socketPath) || filepath.Clean(socketPath) != socketPath || filepath.Base(socketPath) != "view.sock" {
		return nil, PeerIdentity{}, ErrIdentity
	}
	directory := filepath.Dir(socketPath)
	fd, err := syscall.Open(directory, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, PeerIdentity{}, err
	}
	dir := os.NewFile(uintptr(fd), directory)
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return nil, PeerIdentity{}, err
	}
	if !info.IsDir() || !private(info) {
		return nil, PeerIdentity{}, ErrIdentity
	}
	// Pin the verified directory while dialing and keep the Unix address short.
	path := fmt.Sprintf("/proc/self/fd/%d/view.sock", dir.Fd())
	info, err = os.Lstat(path)
	if err != nil {
		return nil, PeerIdentity{}, err
	}
	if info.Mode()&os.ModeSocket == 0 || !private(info) {
		return nil, PeerIdentity{}, ErrIdentity
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, PeerIdentity{}, err
	}
	unix := conn.(*net.UnixConn)
	peer, err := verifyPeer(unix)
	if err != nil {
		unix.Close()
		return nil, PeerIdentity{}, err
	}
	return unix, peer, nil
}

func private(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0o077 == 0
}

func verifyPeer(conn *net.UnixConn) (PeerIdentity, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return PeerIdentity{}, err
	}
	var peer *syscall.Ucred
	var peerErr error
	if err := raw.Control(func(fd uintptr) {
		peer, peerErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return PeerIdentity{}, err
	}
	if peerErr != nil {
		return PeerIdentity{}, peerErr
	}
	if peer.Uid != uint32(os.Geteuid()) || peer.Pid <= 0 {
		return PeerIdentity{}, ErrIdentity
	}
	return PeerIdentity{PID: peer.Pid, UID: peer.Uid}, nil
}
