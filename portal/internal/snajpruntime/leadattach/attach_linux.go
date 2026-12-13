//go:build linux

// Package leadattach hands one admitted original lead to the native terminal
// frontend. Workspace admission and CLI dispatch belong to the caller.
package leadattach

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

const admissionTimeout = 30 * time.Second

// ErrHeld reports that the exact original ready lead could not be handed off.
var ErrHeld = errors.New("managed snajpagent lead attach held")

// Stdio supplies the original foreground terminal files. The caller retains
// ownership of these files.
type Stdio struct {
	In, Out, Err *os.File
}

// Run takes ownership of the caller's held runtime and transition shared locks.
// The caller has verified the inherited transition descriptor and admitted the
// exact original ready lead and compatible installed package under both locks.
// Run releases runtime then transition on every return and before waiting for
// the frontend. A frontend exit is returned as an exec.ExitError when nonzero.
// The context bounds admission through the decision to start. After a successful
// Start, an interrupt can reach the same foreground frontend through interrupts.
func Run(ctx context.Context, lead sessionlaunch.LeadCustody, host *hostcontroller.Controller,
	runtimeLock *session.RuntimeLock, transitionLock *os.File, streams Stdio, interrupts <-chan os.Signal,
) error {
	var passive passiveHost
	if host != nil {
		passive = passiveHost{
			inspect: host.Inspect,
			observe: host.ObserveReady,
			worker: func(ctx context.Context, fresh hostcontroller.HostObservation, ready supervisor.Observation,
				uid uint32, ref supervisor.WorkerRequestRef,
			) (supervisor.WorkerWireReply, error) {
				return host.ExchangeWorker(ctx, fresh, ready, uid, supervisor.WorkerWireInspect, ref)
			},
		}
	}
	return run(ctx, lead, passive, runtimeLock, transitionLock, streams, interrupts)
}

type passiveHost struct {
	inspect func(context.Context, hostcontroller.RequestRef) (hostcontroller.HostObservation, error)
	observe func(context.Context, supervisor.Descriptor, hostcontroller.HostObservation, string, uint32) (supervisor.Observation, error)
	worker  func(context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32, supervisor.WorkerRequestRef) (supervisor.WorkerWireReply, error)
}

func run(ctx context.Context, lead sessionlaunch.LeadCustody, host passiveHost,
	runtimeLock *session.RuntimeLock, transitionLock *os.File, streams Stdio, interrupts <-chan os.Signal,
) (result error) {
	release := func() error {
		var runtimeErr, transitionErr error
		if runtimeLock != nil {
			runtimeErr = runtimeLock.Close()
			runtimeLock = nil
		}
		if transitionLock != nil {
			transitionErr = transitionLock.Close()
			transitionLock = nil
		}
		return errors.Join(runtimeErr, transitionErr)
	}
	defer func() {
		if err := release(); err != nil {
			result = errors.Join(result, err)
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, admissionTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if runtimeLock == nil || transitionLock == nil || streams.In == nil || streams.Out == nil || streams.Err == nil ||
		host.inspect == nil || host.observe == nil || host.worker == nil {
		return fmt.Errorf("%w: incomplete attach scope", ErrHeld)
	}
	// The runtime lock was opened close-on-exec. Ruby explicitly maps the
	// transition lock into this process, so restore close-on-exec here.
	if _, err := unix.FcntlInt(transitionLock.Fd(), unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
		return fmt.Errorf("%w: prepare transition descriptor: %w", ErrHeld, err)
	}

	spec := lead.Spec
	if lead.Phase != sessionlaunch.InputProved || lead.Binding.State != "ready" || lead.Binding.Revision != 3 ||
		spec.WorkspaceUID == 0 || spec.WorkspaceUID != uint32(os.Geteuid()) {
		return fmt.Errorf("%w: original ready lead required", ErrHeld)
	}
	fresh, err := host.inspect(ctx, lead.Host)
	if err != nil {
		return fmt.Errorf("%w: inspect original host: %w", ErrHeld, err)
	}
	if fresh.Outcome != hostcontroller.Running || fresh.RequestRef != lead.Host ||
		fresh.InvocationRef != lead.Running.InvocationRef || fresh.MainPID <= 0 || fresh.MainPID != lead.Running.MainPID {
		return fmt.Errorf("%w: original host invocation is not current", ErrHeld)
	}
	ready, err := host.observe(ctx, spec.Descriptor, fresh, filepath.Join(spec.InstanceDirectory, "control.sock"), spec.WorkspaceUID)
	if err != nil {
		return fmt.Errorf("%w: observe original supervisor: %w", ErrHeld, err)
	}
	if ready != lead.Supervisor {
		return fmt.Errorf("%w: original supervisor identity changed", ErrHeld)
	}
	reply, err := host.worker(ctx, fresh, ready, spec.WorkspaceUID, lead.Worker)
	if err != nil {
		return fmt.Errorf("%w: inspect original worker: %w", ErrHeld, err)
	}
	expected := supervisor.WorkerWireRequest{Version: supervisor.WorkerWireVersion,
		Operation: supervisor.WorkerWireInspect, Host: ready.WorkerHost(), Worker: lead.Worker}
	if reply.Request != expected || reply.Outcome != supervisor.WorkerFound || reply.Receipt == nil ||
		reply.Receipt.State != supervisor.WorkerReady || reply.Receipt.RequestID != lead.Worker.RequestID ||
		reply.Receipt.Owner != lead.Owner || reply.Receipt.PreviousOwner != (ownerlaunch.Owner{}) {
		return fmt.Errorf("%w: original worker is not ready", ErrHeld)
	}

	executable := filepath.Join(spec.Descriptor.AppStorePath, "bin", "snajpagent")
	dotdir := filepath.Join(spec.InstanceDirectory, "members", "lead", "dotdir")
	terminal, err := ownerlaunch.ConnectTerminal(ctx, dotdir, executable, lead.Owner, fresh.ControlGroup)
	if err != nil {
		return fmt.Errorf("%w: connect original terminal: %w", ErrHeld, err)
	}
	child, err := startFrontend(ctx, executable, terminal, streams)
	if err != nil {
		return fmt.Errorf("%w: start terminal frontend: %w", ErrHeld, err)
	}
	// Start hands the stream to a runnable frontend. An admission deadline
	// cannot roll back that handoff, even during the fork/exec handshake.
	closeErr := release()
	cancel()
	waitErr := waitFrontend(child, interrupts)
	if closeErr != nil {
		return errors.Join(waitErr, closeErr)
	}
	return waitErr
}

func waitFrontend(child *exec.Cmd, interrupts <-chan os.Signal) error {
	if interrupts == nil {
		return child.Wait()
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	select {
	case err := <-done:
		return err
	case sig := <-interrupts:
		// Forward only to the frontend. The foreground group may already have
		// delivered the same signal; native restores termios before leaving.
		err := child.Process.Signal(sig)
		if err != nil && !errors.Is(err, os.ErrProcessDone) {
			return errors.Join(<-done, fmt.Errorf("interrupt terminal frontend: %w", err))
		}
		return <-done
	}
}

// RunTerminal connects the independently admitted exact current Team owner
// and hands its terminal to the same foreground client as the lead route.
// The caller supplies and releases its complete admission after Start.
func RunTerminal(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, cgroup string,
	check func(context.Context) error, release func() error, streams Stdio, interrupts <-chan os.Signal,
) (result error) {
	if check == nil || release == nil {
		return ErrHeld
	}
	defer func() {
		if release != nil {
			result = errors.Join(result, release())
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, admissionTimeout)
	defer cancel()
	if err := check(ctx); err != nil {
		return err
	}
	terminal, err := ownerlaunch.ConnectTerminal(ctx, dotdir, executable, owner, cgroup)
	if err != nil {
		return err
	}
	if err := check(ctx); err != nil {
		terminal.Close()
		return err
	}
	child, err := startFrontend(ctx, executable, terminal, streams)
	if err != nil {
		return err
	}
	closeErr := release()
	release = nil
	cancel()
	return errors.Join(waitFrontend(child, interrupts), closeErr)
}

func startFrontend(ctx context.Context, executable string, terminal *net.UnixConn, streams Stdio) (*exec.Cmd, error) {
	defer terminal.Close()
	fd, err := terminal.File()
	if err != nil {
		return nil, err
	}
	defer fd.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	child := exec.Command(executable, "--internal-session-attach-fd")
	child.Stdin, child.Stdout, child.Stderr = streams.In, streams.Out, streams.Err
	child.ExtraFiles = []*os.File{fd}
	if err := child.Start(); err != nil {
		return nil, err
	}
	return child, nil
}
