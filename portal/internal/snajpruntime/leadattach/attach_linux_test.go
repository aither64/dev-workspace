//go:build linux

package leadattach

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

const (
	fixtureSession  = "1174c9f6a6b74e16bd5a23bb6dea622a"
	fixtureInstance = "9442baef9fca49ac8b5a8260cd0703a5"
	fixtureReserve  = "fixture-reserve"
	fixtureTimeout  = 8 * time.Second
)

func TestHeldAttachReleasesLocksBeforeDial(t *testing.T) {
	for _, test := range []struct {
		name  string
		calls string
	}{
		{"canceled", ""},
		{"creating", ""},
		{"stopped host", "host"},
		{"successor invocation", "host"},
		{"changed main pid", "host"},
		{"supervisor birth", "host supervisor"},
		{"worker held", "host supervisor worker"},
		{"pending worker", "host supervisor worker"},
		{"worker request", "host supervisor worker"},
		{"worker owner", "host supervisor worker"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAttachFixture(t)
			lead := f.lead
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if test.name == "canceled" {
				cancel()
			}
			if test.name == "creating" {
				lead.Binding.State = "creating"
			}
			err := run(ctx, lead, f.passive(test.name), f.runtime, f.transition, f.stdio, nil)
			want := ErrHeld
			if test.name == "canceled" {
				want = context.Canceled
			}
			if !errors.Is(err, want) || strings.Contains(err.Error(), "connect original terminal") {
				t.Fatalf("held attach: %v", err)
			}
			if got := strings.Join(f.calls, " "); got != test.calls {
				t.Fatalf("passive operations %q, want %q", got, test.calls)
			}
			f.checkReleased(t)
		})
	}
}

func TestAttachHandsOffOneAttestedStream(t *testing.T) {
	for _, mode := range []string{"ok", "fork", "busy", "eof", "exec failure", "wrong cgroup"} {
		t.Run(mode, func(t *testing.T) {
			f := newAttachFixture(t)
			ownerMode := mode
			if mode == "fork" {
				ownerMode = "ok"
				f.lead.Phase = sessionlaunch.ForkProved
			}
			releaseOwner := f.startOwner(t, ownerMode)
			if mode == "wrong cgroup" {
				f.lead.Running.ControlGroup += "-other"
				f.lead.Supervisor.ControlGroup = f.lead.Running.ControlGroup
			}
			if _, err := unix.FcntlInt(f.transition.Fd(), unix.F_SETFD, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := f.input.WriteString("S"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- run(ctx, f.lead, f.passive(mode), f.runtime, f.transition, f.stdio, nil) }()

			if mode != "exec failure" && mode != "wrong cgroup" {
				requireLine(t, f.output, "frontend fd3 and stdio")
				// The child is still using the stream. Both exclusive locks
				// must be obtainable before the interactive wait finishes.
				f.checkReleased(t)
				cancel()
				if err := os.Remove(filepath.Join(f.sessionDir(), "terminal.sock")); err != nil {
					t.Fatal(err)
				}
				successor := fixtureListen(t, f.sessionDir(), "terminal.sock")
				releaseOwner()
				err := waitAttach(t, done)
				code := map[string]int{"ok": 0, "busy": 17, "eof": 18}[mode]
				if code == 0 {
					if err != nil {
						t.Fatal(err)
					}
				} else {
					var exit *exec.ExitError
					if !errors.As(err, &exit) || exit.ExitCode() != code {
						t.Fatalf("frontend status: %v, want exit %d", err, code)
					}
				}
				requireLine(t, f.errors, "frontend stderr")
				if err := successor.SetDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
					t.Fatal(err)
				}
				conn, err := successor.AcceptUnix()
				if conn != nil {
					conn.Close()
				}
				var timeout net.Error
				if !errors.As(err, &timeout) || !timeout.Timeout() {
					t.Fatalf("unexpected second connection: %v", err)
				}
			} else {
				err := waitAttach(t, done)
				var want error = unix.EACCES
				if mode == "wrong cgroup" {
					want = sessionview.ErrIdentity
				}
				if !errors.Is(err, ErrHeld) || !errors.Is(err, want) {
					t.Fatalf("attach refusal: %v, want %v", err, want)
				}
				f.checkReleased(t)
			}
			if got := strings.Join(f.calls, " "); got != "host supervisor worker" {
				t.Fatalf("passive operations: %q", got)
			}
			if err := f.owner.Wait(); err != nil {
				t.Fatalf("original peer did not see the expected one-shot exchange and EOF: %v", err)
			}
		})
	}
}

type attachFixture struct {
	lead       sessionlaunch.LeadCustody
	runtime    *session.RuntimeLock
	transition *os.File
	stdio      Stdio
	input      *os.File
	output     *os.File
	errors     *os.File
	runtimeDir string
	owner      *exec.Cmd
	calls      []string
}

func newAttachFixture(t *testing.T) *attachFixture {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged workspace operator")
	}
	root := t.TempDir()
	runtimeDir := filepath.Join(root, "runtime")
	mustMkdir(t, runtimeDir)
	runtime, err := session.LockRuntimeShared(runtimeDir, "original")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	transitionPath := filepath.Join(root, "transition")
	transition, err := os.OpenFile(transitionPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transition.Close() })
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	in, input := fixturePipe(t)
	output, out := fixturePipe(t)
	stderr, errs := fixturePipe(t)
	desc := supervisor.Descriptor{Workspace: root, Slug: "original", AppStorePath: filepath.Join(root, "app"), InstanceID: "original-instance"}
	ref := hostcontroller.RequestRef{InstanceID: desc.InstanceID, RequestID: "original-host", Digest: "host-digest"}
	running := hostcontroller.HostObservation{InvocationRef: hostcontroller.InvocationRef{
		RequestRef: ref, BootID: "boot", InvocationID: "invocation", ControlGroup: "/fixture",
	}, Outcome: hostcontroller.Running, MainPID: 71}
	return &attachFixture{runtime: runtime, transition: transition, runtimeDir: runtimeDir,
		stdio: Stdio{In: in, Out: out, Err: errs}, input: input, output: output, errors: stderr,
		lead: sessionlaunch.LeadCustody{
			Spec: sessionlaunch.Spec{Descriptor: desc, InstanceDirectory: filepath.Join(root, "instance"), WorkspaceUID: uint32(os.Geteuid()),
				Worker: supervisor.WorkerRequest{Action: supervisor.WorkerStart, ID: "original-worker", Name: "fixture", Member: "lead"}},
			Phase: sessionlaunch.InputProved, Binding: session.BackendBinding{State: "ready", Revision: 3},
			Host: ref, Running: running, Owner: ownerlaunch.Owner{SessionID: fixtureSession, InstanceID: fixtureInstance},
			Supervisor: supervisor.Observation{Version: 1, Descriptor: desc, Digest: ref.Digest,
				BootID: running.BootID, InvocationID: running.InvocationID, ControlGroup: running.ControlGroup,
				PID: running.MainPID, PIDStart: "123"},
			Worker: supervisor.WorkerRequestRef{Member: "lead", RequestID: "original-worker", Digest: "worker-digest"},
		}}
}

func (f *attachFixture) passive(mode string) passiveHost {
	lead := f.lead
	return passiveHost{
		inspect: func(_ context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
			f.calls = append(f.calls, "host")
			if ref != lead.Host {
				return hostcontroller.HostObservation{}, errors.New("wrong original host reference")
			}
			fresh := lead.Running
			switch mode {
			case "stopped host":
				fresh.Outcome = hostcontroller.Stopped
			case "successor invocation":
				fresh.InvocationID += "-successor"
			case "changed main pid":
				fresh.MainPID++
			}
			return fresh, nil
		},
		observe: func(_ context.Context, descriptor supervisor.Descriptor, fresh hostcontroller.HostObservation,
			socket string, uid uint32,
		) (supervisor.Observation, error) {
			f.calls = append(f.calls, "supervisor")
			if descriptor != lead.Spec.Descriptor || fresh != lead.Running || uid != lead.Spec.WorkspaceUID ||
				socket != filepath.Join(lead.Spec.InstanceDirectory, "control.sock") {
				return supervisor.Observation{}, errors.New("wrong original supervisor reference")
			}
			ready := lead.Supervisor
			if mode == "supervisor birth" {
				ready.PIDStart = "124"
			}
			return ready, nil
		},
		worker: func(_ context.Context, fresh hostcontroller.HostObservation, ready supervisor.Observation,
			uid uint32, ref supervisor.WorkerRequestRef,
		) (supervisor.WorkerWireReply, error) {
			f.calls = append(f.calls, "worker")
			if fresh != lead.Running || ready != lead.Supervisor || uid != lead.Spec.WorkspaceUID || ref != lead.Worker {
				return supervisor.WorkerWireReply{}, errors.New("wrong original worker reference")
			}
			if err := f.checkHeld(); err != nil {
				return supervisor.WorkerWireReply{}, err
			}
			reply := supervisor.WorkerWireReply{
				Request: supervisor.WorkerWireRequest{Version: supervisor.WorkerWireVersion,
					Operation: supervisor.WorkerWireInspect, Host: ready.WorkerHost(), Worker: ref},
				Outcome: supervisor.WorkerFound, Receipt: &supervisor.WorkerReceipt{
					RequestID: ref.RequestID, State: supervisor.WorkerReady, Owner: lead.Owner,
				},
			}
			switch mode {
			case "worker held":
				reply.Outcome = supervisor.WorkerHeld
			case "pending worker":
				reply.Receipt.State = supervisor.WorkerPending
			case "worker request":
				reply.Receipt.RequestID += "-successor"
			case "worker owner":
				reply.Receipt.Owner.StartTicks++
			}
			return reply, nil
		},
	}
}

func (f *attachFixture) sessionDir() string {
	return filepath.Join(f.lead.Spec.InstanceDirectory, "members", "lead", "dotdir", "sessions", fixtureSession)
}

func (f *attachFixture) checkHeld() error {
	for _, path := range []string{filepath.Join(f.runtimeDir, "original.lock"), f.transition.Name()} {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		file.Close()
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("expected held shared lock, got %v", err)
		}
	}
	return nil
}

func (f *attachFixture) checkReleased(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	runtime, err := session.LockRuntimeExclusiveContext(ctx, f.runtimeDir, "original")
	if err != nil {
		t.Fatal("runtime lock still held:", err)
	}
	defer runtime.Close()
	transition, err := os.Open(f.transition.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer transition.Close()
	for {
		err := unix.Flock(int(transition.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) || ctx.Err() != nil {
			t.Fatal("transition lock still held:", err)
		}
		time.Sleep(time.Millisecond)
	}
}

func (f *attachFixture) startOwner(t *testing.T, mode string) func() {
	t.Helper()
	group := strings.TrimSpace(strings.TrimPrefix(fixtureRead(t, "/proc/self/cgroup"), "0::"))
	if group == "/" || !filepath.IsAbs(group) {
		t.Skip("requires a non-root cgroup v2")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	packageBin := filepath.Join(f.lead.Spec.Descriptor.AppStorePath, "bin")
	mustMkdir(t, packageBin)
	frontend := filepath.Join(packageBin, "snajpagent")
	if mode == "exec failure" {
		// Copy the fixture so a later permission failure preserves its live
		// owner's executable inode without changing the test-runner binary.
		data := fixtureRead(t, executable)
		if err := os.WriteFile(frontend, []byte(data), 0o700); err != nil {
			t.Fatal(err)
		}
	} else if err := os.Symlink(executable, frontend); err != nil {
		t.Fatal(err)
	}
	mustMkdir(t, f.sessionDir())
	ctx, cancel := context.WithTimeout(t.Context(), fixtureTimeout)
	t.Cleanup(cancel)
	f.owner = exec.CommandContext(ctx, frontend, "-test.run=^TestAttachOwnerFixture$")
	f.owner.Env = []string{"SNAJP_ATTACH_FIXTURE_DIR=" + f.sessionDir(), "SNAJP_ATTACH_FIXTURE_MODE=" + mode}
	f.owner.Stderr = os.Stderr
	gate, err := f.owner.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	status, err := f.owner.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.owner.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = gate.Close()
		if f.owner.ProcessState == nil {
			cancel()
			_ = f.owner.Wait()
		}
	})
	requireLine(t, status, "owner ready")
	if mode == "exec failure" {
		if err := os.Chmod(frontend, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pid := f.owner.Process.Pid
	stat := fixtureRead(t, fmt.Sprintf("/proc/%d/stat", pid))
	ticks, err := strconv.ParseUint(strings.Fields(stat[strings.LastIndex(stat, ") ")+2:])[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	boot := strings.TrimSpace(fixtureRead(t, "/proc/sys/kernel/random/boot_id"))
	f.lead.Owner.BootID, f.lead.Owner.PID, f.lead.Owner.StartTicks = boot, int32(pid), ticks
	f.lead.Running.BootID, f.lead.Running.ControlGroup = boot, group
	f.lead.Supervisor.BootID, f.lead.Supervisor.ControlGroup = boot, group
	return func() {
		if err := gate.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAttachOwnerFixture(t *testing.T) {
	dir := os.Getenv("SNAJP_ATTACH_FIXTURE_DIR")
	if dir == "" {
		t.Skip("subprocess fixture")
	}
	mode := os.Getenv("SNAJP_ATTACH_FIXTURE_MODE")
	writer, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := unix.FcntlFlock(writer.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}); err != nil {
		t.Fatal(err)
	}
	view := fixtureListen(t, dir, "view.sock")
	term := fixtureListen(t, dir, "terminal.sock")
	fmt.Fprintln(os.Stdout, "owner ready")
	v := fixtureAccept(t, view)
	defer v.Close()
	hello := fixtureFrame(`{"type":"hello","version":1}`)
	frame := make([]byte, len(hello))
	if _, err := io.ReadFull(v, frame); err != nil || string(frame) != string(hello) {
		t.Fatalf("expected only the SV/1 hello: %q, %v", frame, err)
	}
	capabilities := fmt.Sprintf(`{"type":"capabilities","version":1,"session":%q,"instance":%q,"features":["observe","control"]}`,
		fixtureSession, fixtureInstance)
	if _, err := v.Write(fixtureFrame(capabilities)); err != nil {
		t.Fatal(err)
	}
	requireEOF(t, v)
	c := fixtureAccept(t, term)
	defer c.Close()
	if mode == "exec failure" || mode == "wrong cgroup" {
		requireEOF(t, c) // Neither rejection may send terminal protocol bytes.
		return
	}
	requireLine(t, c, fixtureReserve)
	requireEOF(t, os.Stdin)
	if mode == "eof" {
		if err := c.CloseWrite(); err != nil {
			t.Fatal(err)
		}
	} else if _, err := fmt.Fprintln(c, mode); err != nil {
		t.Fatal(err)
	}
	requireEOF(t, c)
}

// The fixture frontend uses the same fixed invocation and one connected fd as
// the production frontend. Its synthetic replies test process custody and
// status propagation without claiming native controller binding semantics.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "--internal-session-attach-fd" {
		if os.Getenv("SNAJP_ATTACH_SIGNAL_TEST") != "" {
			os.Exit(fixtureInterruptFrontend())
		}
		os.Exit(fixtureFrontend())
	}
	os.Exit(m.Run())
}

func TestAttachInterruptRestoresPTY(t *testing.T) {
	for _, mode := range []string{"queued TERM", "targeted INT", "foreground TERM"} {
		t.Run(mode, func(t *testing.T) {
			masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(masterFD)
			if err := unix.IoctlSetPointerInt(masterFD, unix.TIOCSPTLCK, 0); err != nil {
				t.Fatal(err)
			}
			n, err := unix.IoctlGetInt(masterFD, unix.TIOCGPTN)
			if err != nil {
				t.Fatal(err)
			}
			slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer slave.Close()
			fd := int(slave.Fd())
			original, err := unix.IoctlGetTermios(fd, unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}
			conn, inherited := fixtureSocketPair(t)
			ctx, cancel := context.WithTimeout(t.Context(), fixtureTimeout)
			defer cancel()
			wrapper := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAttachInterruptWrapper$")
			wrapper.Env = append(os.Environ(), "SNAJP_ATTACH_SIGNAL_TEST="+mode, "TERM=xterm-256color", "LC_ALL=C.UTF-8")
			wrapper.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
			wrapper.Stdin, wrapper.Stdout, wrapper.Stderr = slave, slave, slave
			wrapper.Cancel = func() error { return unix.Kill(-wrapper.Process.Pid, unix.SIGTERM) }
			wrapper.WaitDelay = time.Second
			wrapper.ExtraFiles = []*os.File{inherited}
			if err := wrapper.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if wrapper.ProcessState == nil {
					_ = unix.Kill(-wrapper.Process.Pid, unix.SIGTERM)
					_ = wrapper.Wait()
				}
			}()
			if err := inherited.Close(); err != nil {
				t.Fatal(err)
			}
			ready := []byte("raw PTY\n")
			if os.Getenv("SNAJP_ATTACH_TEST_NATIVE") != "" {
				ready = []byte("SA\x05\x01\x00\x00\x00\x00") // RESERVE follows raw setup.
			}
			message := make([]byte, len(ready))
			if _, err := io.ReadFull(conn, message); err != nil || string(message) != string(ready) {
				t.Fatalf("frontend readiness: %q, %v", message, err)
			}
			if raw, err := unix.IoctlGetTermios(fd, unix.TCGETS); err != nil || raw.Lflag&(unix.ECHO|unix.ICANON) != 0 {
				t.Fatalf("frontend did not set raw termios: %v", err)
			}
			switch mode {
			case "queued TERM":
				err = wrapper.Process.Signal(syscall.SIGTERM)
			case "targeted INT":
				err = wrapper.Process.Signal(os.Interrupt)
			case "foreground TERM":
				err = unix.Kill(-wrapper.Process.Pid, unix.SIGTERM)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := wrapper.Wait(); err != nil {
				t.Fatal(err)
			}
			requireEOF(t, conn)
			if restored, err := unix.IoctlGetTermios(fd, unix.TCGETS); err != nil || *restored != *original {
				t.Fatalf("frontend failed to restore original termios: %v", err)
			}
		})
	}
}

func TestAttachInterruptWrapper(t *testing.T) {
	mode := os.Getenv("SNAJP_ATTACH_SIGNAL_TEST")
	if mode == "" {
		t.Skip("subprocess fixture")
	}
	inherited := os.NewFile(3, "attested terminal stream")
	conn, err := net.FileConn(inherited)
	inherited.Close()
	if err != nil {
		t.Fatal(err)
	}
	pidSignals := make(chan os.Signal, 1)
	signal.Notify(pidSignals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(pidSignals)
	command := os.Getenv("SNAJP_ATTACH_TEST_NATIVE")
	if command == "" {
		command = os.Args[0]
	}
	child, err := startFrontend(t.Context(), command, conn.(*net.UnixConn), Stdio{In: os.Stdin, Out: os.Stdout, Err: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	var interrupts <-chan os.Signal = pidSignals
	if mode == "queued TERM" {
		// Hold the wrapper between Start and Wait until the targeted signal
		// is pending, with the frontend already in raw mode.
		pending := make(chan os.Signal, 1)
		pending <- <-pidSignals
		interrupts = pending
	}
	var exit *exec.ExitError
	if err := waitFrontend(child, interrupts); !errors.As(err, &exit) {
		t.Fatalf("frontend signal status: %v", err)
	}
	status := exit.Sys().(syscall.WaitStatus)
	code := status.ExitStatus()
	if status.Signaled() {
		code = 128 + int(status.Signal())
	}
	want := 128 + int(syscall.SIGTERM)
	if mode == "targeted INT" {
		want = 128 + int(syscall.SIGINT)
	}
	if code != want {
		t.Fatalf("frontend exit = %d, want %d", code, want)
	}
}

func TestAttachCanceledBeforeExecClosesStream(t *testing.T) {
	peer, inherited := fixtureSocketPair(t)
	conn, err := net.FileConn(inherited)
	inherited.Close()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	child, err := startFrontend(ctx, os.Args[0], conn.(*net.UnixConn), Stdio{In: os.Stdin, Out: os.Stdout, Err: os.Stderr})
	if child != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("start after cancellation: child=%v err=%v", child, err)
	}
	requireEOF(t, peer)
}

func fixtureSocketPair(t *testing.T) (*net.UnixConn, *os.File) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	local := os.NewFile(uintptr(fds[0]), "terminal peer")
	inherited := os.NewFile(uintptr(fds[1]), "inherited stream")
	t.Cleanup(func() { _ = inherited.Close() })
	conn, err := net.FileConn(local)
	local.Close()
	if err != nil {
		t.Fatal(err)
	}
	peer := conn.(*net.UnixConn)
	t.Cleanup(func() { _ = peer.Close() })
	if err := peer.SetDeadline(time.Now().Add(fixtureTimeout)); err != nil {
		t.Fatal(err)
	}
	return peer, inherited
}

func fixtureInterruptFrontend() int {
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupt)
	original, err := unix.IoctlGetTermios(0, unix.TCGETS)
	if err != nil {
		return 97
	}
	raw := *original
	raw.Lflag &^= unix.ECHO | unix.ICANON | unix.ISIG
	if err := unix.IoctlSetTermios(0, unix.TCSETS, &raw); err != nil {
		return 98
	}
	defer unix.IoctlSetTermios(0, unix.TCSETS, original)
	terminal := os.NewFile(3, "connected stream")
	defer terminal.Close()
	if _, err := fmt.Fprintln(terminal, "raw PTY"); err != nil {
		return 99
	}
	return 128 + int((<-interrupt).(syscall.Signal))
}

func fixtureFrontend() int {
	group, err := unix.Getpgid(os.Getppid())
	if err != nil || group != unix.Getpgrp() {
		return 91
	}
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return 92
	}
	for _, entry := range fds {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd <= 3 {
			continue
		}
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err == nil && flags&unix.FD_CLOEXEC == 0 {
			return 93
		}
	}
	var input [1]byte
	if _, err := io.ReadFull(os.Stdin, input[:]); err != nil || input[0] != 'S' {
		return 94
	}
	terminal := os.NewFile(3, "terminal")
	defer terminal.Close()
	if _, err := fmt.Fprintln(terminal, fixtureReserve); err != nil {
		return 95
	}
	fmt.Fprintln(os.Stdout, "frontend fd3 and stdio")
	fmt.Fprintln(os.Stderr, "frontend stderr")
	reply, err := bufio.NewReader(terminal).ReadString('\n')
	switch {
	case reply == "ok\n" && err == nil:
		return 0
	case reply == "busy\n" && err == nil:
		return 17
	case reply == "" && err == io.EOF:
		return 18
	default:
		return 96
	}
}

func fixtureListen(t *testing.T, dir, name string) *net.UnixListener {
	t.Helper()
	handle, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle.Close() })
	path := fmt.Sprintf("/proc/self/fd/%d/%s", handle.Fd(), name)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	return listener
}

func fixtureAccept(t *testing.T, listener *net.UnixListener) *net.UnixConn {
	t.Helper()
	if err := listener.SetDeadline(time.Now().Add(fixtureTimeout)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(fixtureTimeout)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func fixtureFrame(body string) []byte {
	frame := make([]byte, 24+len(body))
	copy(frame, "SV\x01\x01")
	binary.LittleEndian.PutUint32(frame[4:8], uint32(16+len(body)))
	binary.LittleEndian.PutUint64(frame[16:24], uint64(len(body)))
	copy(frame[24:], body)
	return frame
}

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func fixtureRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func fixturePipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	if err := r.SetReadDeadline(time.Now().Add(fixtureTimeout)); err != nil {
		t.Fatal(err)
	}
	return r, w
}

func requireLine(t *testing.T, r io.Reader, want string) {
	t.Helper()
	got, err := bufio.NewReader(r).ReadString('\n')
	if err != nil || got != want+"\n" {
		t.Fatalf("line = %q, %v; want %q", got, err, want)
	}
}

func requireEOF(t *testing.T, r io.Reader) {
	t.Helper()
	var one [1]byte
	if n, err := r.Read(one[:]); n != 0 || err != io.EOF {
		t.Fatalf("expected EOF and zero bytes, got %q (%d), %v", one, n, err)
	}
}

func waitAttach(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(fixtureTimeout):
		t.Fatal("attach did not reap the frontend")
		return nil
	}
}
