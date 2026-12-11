//go:build linux

package ownerlaunch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type frontend struct {
	cmd     *exec.Cmd
	master  *os.File
	done    chan struct{}
	drained chan struct{}
	waitErr error
}

func startFrontend(cmd *exec.Cmd) (*frontend, error) {
	master, slave, err := openPTY()
	if err != nil {
		return nil, err
	}
	defer slave.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		master.Close()
		return nil, err
	}
	f := &frontend{cmd: cmd, master: master, done: make(chan struct{}), drained: make(chan struct{})}
	go func() {
		defer close(f.drained)
		// Provider output and startup diagnostics can contain private content.
		// Drain the PTY to keep the child moving without retaining its bytes.
		_, _ = io.Copy(io.Discard, master)
	}()
	go func() {
		defer close(f.done)
		f.waitErr = cmd.Wait()
	}()
	return f, nil
}

func openPTY() (master, slave *os.File, err error) {
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if err != nil {
			_ = unix.Close(fd)
		}
	}()
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		return nil, nil, err
	}
	index, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		return nil, nil, err
	}
	slave, err = os.OpenFile("/dev/pts/"+strconv.Itoa(index), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	if err := unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 32, Col: 132}); err != nil {
		slave.Close()
		return nil, nil, err
	}
	return os.NewFile(uintptr(fd), "snajpagent PTY"), slave, nil
}

func (f *frontend) pid() int32 { return int32(f.cmd.Process.Pid) }

func (f *frontend) startupError() error {
	if f.waitErr != nil {
		return fmt.Errorf("PTY frontend exited before readiness: %w", f.waitErr)
	}
	return errors.New("PTY frontend exited before readiness")
}

func (f *frontend) detach() { _ = f.master.Close() }

func (f *frontend) close() {
	f.detach()
	select {
	case <-f.done:
	default:
		// Never signal the process group or the native owner it may have forked.
		_ = f.cmd.Process.Kill()
		<-f.done
	}
	<-f.drained
}

func identifyProcess(pid int32) (parent int32, start uint64, err error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, err
	}
	// comm can contain spaces and parentheses. The remaining fields cannot.
	_, tail, ok := strings.Cut(string(data), "(")
	end := strings.LastIndex(tail, ") ")
	if !ok || end < 0 {
		return 0, 0, errors.New("invalid native process stat")
	}
	fields := strings.Fields(tail[end+2:])
	if len(fields) <= 19 || fields[0] == "Z" || fields[0] == "X" {
		return 0, 0, errors.New("native process is unavailable")
	}
	ppid, err := strconv.ParseInt(fields[1], 10, 32)
	if err != nil {
		return 0, 0, err
	}
	start, err = strconv.ParseUint(fields[19], 10, 64)
	return int32(ppid), start, err
}

func (o Owner) parentPID() int32 {
	parent, start, err := identifyProcess(o.PID)
	if err != nil || start != o.StartTicks {
		return 0
	}
	return parent
}

func (o Owner) verifyExecutable(path string) error {
	wanted, err := os.Stat(path)
	if err != nil {
		return err
	}
	found, err := os.Stat(fmt.Sprintf("/proc/%d/exe", o.PID))
	if err != nil {
		return err
	}
	if !os.SameFile(wanted, found) {
		return errors.New("native owner executable does not match the launched executable")
	}
	return nil
}
