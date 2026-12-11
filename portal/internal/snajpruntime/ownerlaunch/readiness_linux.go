//go:build linux

package ownerlaunch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// VerifyDetached checks an already-identified native owner without acquiring a
// controller or starting a process. It never adopts a different live owner.
func VerifyDetached(ctx context.Context, dotdir, executable string, expected Owner) error {
	if !nativeID(expected.SessionID) || !nativeID(expected.InstanceID) ||
		expected.PID <= 0 || expected.StartTicks == 0 || expected.BootID == "" {
		return errors.New("native owner reconciliation requires a complete identity")
	}
	boot, err := currentBootID()
	if err != nil {
		return err
	}
	if boot != expected.BootID {
		return errors.New("native owner boot identity changed")
	}
	observed, attached, err := observe(ctx, filepath.Join(dotdir, "sessions"), expected.SessionID, boot)
	if err != nil {
		return err
	}
	if observed != expected || attached {
		return errors.New("native owner does not match the detached launch witness")
	}
	return observed.verifyExecutable(executable)
}

func currentBootID() (string, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("read current boot identity: %w", err)
	}
	bootID := strings.TrimSpace(string(boot))
	if bootID == "" {
		return "", errors.New("current boot identity is empty")
	}
	return bootID, nil
}

func openPrivateDir(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !private(info) {
		file.Close()
		return nil, fmt.Errorf("snajpagent directory is not owner-private: %w", os.ErrPermission)
	}
	return file, nil
}

func private(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0o077 == 0
}

func writerPID(sessionDir string) (int32, error) {
	directory, err := openPrivateDir(sessionDir)
	if err != nil {
		return 0, err
	}
	defer directory.Close()
	fd, err := unix.Openat(int(directory.Fd()), "lock", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	lock := os.NewFile(uintptr(fd), "snajpagent session lock")
	defer lock.Close()
	info, err := lock.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() || !private(info) {
		return 0, fmt.Errorf("invalid snajpagent session writer lock: %w", os.ErrPermission)
	}
	request := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
	if err := unix.FcntlFlock(lock.Fd(), unix.F_GETLK, &request); err != nil {
		return 0, err
	}
	if request.Type == unix.F_UNLCK {
		return 0, nil
	}
	if request.Type != unix.F_WRLCK || request.Pid <= 0 {
		return 0, errors.New("unexpected snajpagent session writer lock")
	}
	return request.Pid, nil
}

func observe(ctx context.Context, sessions, id, bootID string) (Owner, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	sessionDir := filepath.Join(sessions, id)
	identity, peer, err := sessionview.Probe(ctx, filepath.Join(sessionDir, "view.sock"), id)
	if err != nil {
		return Owner{}, false, err
	}
	if identity.SessionID != id || !nativeID(identity.InstanceID) || peer.PID <= 0 || peer.UID != uint32(os.Geteuid()) {
		return Owner{}, false, errors.New("snajpagent view identity does not match the requested owner")
	}
	_, start, err := identifyProcess(peer.PID)
	if err != nil {
		return Owner{}, false, err
	}
	attached, err := terminalStatus(ctx, sessionDir, peer.PID)
	if err != nil {
		return Owner{}, false, err
	}
	writer, err := writerPID(sessionDir)
	if err != nil {
		return Owner{}, false, err
	}
	if writer != peer.PID {
		return Owner{}, false, errors.New("snajpagent socket owner is not the native writer")
	}
	_, current, err := identifyProcess(peer.PID)
	if err != nil || current != start {
		return Owner{}, false, errors.New("snajpagent socket process changed during readiness")
	}
	return Owner{SessionID: id, InstanceID: identity.InstanceID, PID: peer.PID, StartTicks: start, BootID: bootID}, attached, nil
}

func terminalStatus(ctx context.Context, directory string, pid int32) (bool, error) {
	dir, err := openPrivateDir(directory)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	// Match the native relative-name behavior without changing process cwd or
	// exceeding the Unix address limit in a deep persistent state directory.
	address := fmt.Sprintf("/proc/self/fd/%d/terminal.sock", dir.Fd())
	info, err := os.Lstat(address)
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSocket == 0 || !private(info) {
		return false, fmt.Errorf("invalid private snajpagent terminal socket: %w", os.ErrPermission)
	}
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", address)
	if err != nil {
		return false, err
	}
	defer connection.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := connection.SetDeadline(deadline); err != nil {
			return false, err
		}
	}
	endRead := context.AfterFunc(ctx, func() { _ = connection.Close() })
	defer endRead()
	control, err := connection.(*net.UnixConn).SyscallConn()
	if err != nil {
		return false, err
	}
	var peer *unix.Ucred
	var peerErr error
	if err := control.Control(func(fd uintptr) {
		peer, peerErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return false, err
	}
	if peerErr != nil {
		return false, peerErr
	}
	if peer.Pid != pid || peer.Uid != uint32(os.Geteuid()) {
		return false, errors.New("snajpagent terminal and view peers differ")
	}

	// SA/5 STATUS (type 19) has no request body and replies with one boolean
	// byte. The read-only exchange never reserves the classic attachment.
	const header = "SA\x05\x13"
	if _, err := io.WriteString(connection, header+"\x00\x00\x00\x00"); err != nil {
		return false, err
	}
	var reply [9]byte
	if _, err := io.ReadFull(connection, reply[:]); err != nil {
		return false, err
	}
	if string(reply[:8]) != header+"\x01\x00\x00\x00" || reply[8] > 1 {
		return false, errors.New("invalid snajpagent terminal status reply")
	}
	return reply[8] == 1, nil
}
