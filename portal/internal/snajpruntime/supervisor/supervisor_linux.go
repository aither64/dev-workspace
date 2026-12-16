//go:build linux

package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	protocolVersion = 1
	observeRequest  = "{\"version\":1,\"operation\":\"observe\"}\n"
	observeTimeout  = time.Second
)

// Observation is the passive protocol-v1 reply. A caller compares the peer's
// kernel credentials and these identities with its admitted host invocation.
type Observation struct {
	Version      int        `json:"version"`
	Descriptor   Descriptor `json:"descriptor"`
	Digest       string     `json:"digest"`
	BootID       string     `json:"boot_id"`
	InvocationID string     `json:"invocation_id"`
	ControlGroup string     `json:"control_group"`
	PID          int        `json:"pid"`
	PIDStart     string     `json:"pid_start"`
}

// Run validates startup before publishing the supervisor's private listener.
// Closing the context releases only this listener. Host lifecycle and retained
// member admission belong to the separate controller.
func Run(ctx context.Context, launch Launch) error {
	if os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		return fmt.Errorf("%w: supervisor requires the unprivileged workspace owner", ErrIdentity)
	}
	return run(ctx, launch, verifyAppExecutable)
}

func run(ctx context.Context, launch Launch, verifyExecutable func(string) error) error {
	if err := launch.validate(); err != nil {
		return err
	}
	descriptor, err := launch.readDescriptor()
	if err != nil {
		return err
	}
	if err := canonicalDirectory(descriptor.Workspace); err != nil {
		return fmt.Errorf("verify descriptor workspace: %w", err)
	}
	if err := verifyExecutable(descriptor.AppStorePath); err != nil {
		return fmt.Errorf("verify admitted supervisor app: %w", err)
	}
	if err := canonicalDirectory(launch.InstanceDirectory); err != nil {
		return fmt.Errorf("verify supervisor instance directory: %w", err)
	}
	dir, err := os.OpenFile(launch.InstanceDirectory, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return err
	}
	if !workspaceOwned(info) || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("%w: supervisor instance directory must be owner-private", ErrIdentity)
	}

	observation := Observation{Version: protocolVersion, Descriptor: descriptor, Digest: launch.Digest,
		InvocationID: launch.InvocationID, PID: os.Getpid()}
	if err := observation.identifyProcess(); err != nil {
		return fmt.Errorf("read supervisor process identity: %w", err)
	}
	var worker *workerServer
	if launch.AuthDirectory != "" {
		managedNew, err := ReadManagedNewMarker(descriptor.AppStorePath)
		if err != nil {
			return err
		}
		managedSessionV1, err := ReadManagedSessionMarker(descriptor.AppStorePath)
		if err != nil {
			return err
		}
		if managedSessionV1 && !managedNew {
			return ErrIdentity
		}
		nativeTeamFallback, err := ReadNativeTeamFallbackMarker(descriptor.AppStorePath)
		if err != nil {
			return err
		}
		if nativeTeamFallback {
			nativeTeam, err := ReadNativeTeamMarker(descriptor.AppStorePath)
			if err != nil {
				return err
			}
			if !managedSessionV1 || !nativeTeam {
				return ErrIdentity
			}
		}
		worker = &workerServer{scope: WorkerScope{
			Host: observation, InstanceDirectory: launch.InstanceDirectory,
			Executable:    filepath.Join(descriptor.AppStorePath, "bin", "snajpagent"),
			AuthDirectory: launch.AuthDirectory, Environment: workerEnvironment(), managedNew: managedNew, managedSessionV1: managedSessionV1,
			nativeTeamFallback: nativeTeamFallback,
		}, launch: LaunchWorker}
		if launch.Team != nil && managedSessionV1 {
			worker.bindTeam(ctx, *launch.Team)
		}
	}
	return serve(ctx, dir, observation, worker)
}

// ReadManagedNewMarker checks the package marker for the qualified native
// executable in the same immutable app as the supervisor.
func ReadManagedNewMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-managed-new.json", `{"schema":1,"managed_new_contract":1}`, false)
}

// ReadManagedSessionMarker checks the common managed-session capability in
// the same qualified application output. Its wire has one trailing LF.
func ReadManagedSessionMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-managed-session.json", "{\"schema\":1,\"managed_session_contract\":1}\n", true)
}

// ReadNativeTeamMarker checks optional proof for the app's managed native
// executable. The caller also checks the immutable executable link.
func ReadNativeTeamMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-native-team.json", "{\"schema\":1,\"native_team_contract\":1}\n", true)
}

// ReadNativeTeamFallbackMarker checks the package proof for native fallback
// on managed Team writers. The caller also checks the base Team qualification.
func ReadNativeTeamFallbackMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-native-team-fallback.json", "{\"schema\":1,\"native_team_fallback_contract\":1}\n", true)
}

func readManagedMarker(app, name, wire string, exact bool) (bool, error) {
	path := filepath.Join(app, "share", "dev-workspace", name)
	marker, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer marker.Close()
	info, err := marker.Stat()
	if err != nil {
		return false, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o444 {
		return false, ErrIdentity
	}
	if exact && (info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || info.Size() != int64(len(wire))) {
		return false, ErrIdentity
	}
	data, err := io.ReadAll(io.LimitReader(marker, 128))
	if err != nil {
		return false, err
	}
	if len(data) == 128 {
		return false, ErrIdentity
	}
	if !exact {
		data = bytes.TrimSpace(data)
	}
	if !bytes.Equal(data, []byte(wire)) {
		return false, ErrIdentity
	}
	return true, nil
}

func workspaceOwned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

func (o *Observation) identifyProcess() error {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return err
	}
	o.BootID = strings.TrimSpace(string(boot))
	if !idPattern.MatchString(o.BootID) {
		return ErrIdentity
	}
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return err
	}
	end := strings.LastIndex(string(stat), ") ")
	if end < 0 {
		return ErrIdentity
	}
	fields := strings.Fields(string(stat[end+2:]))
	if len(fields) <= 19 {
		return ErrIdentity
	}
	if start, err := strconv.ParseUint(fields[19], 10, 64); err != nil || start == 0 {
		return ErrIdentity
	}
	o.PIDStart = fields[19]
	cgroup, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return err
	}
	for _, row := range strings.Split(string(cgroup), "\n") {
		if group, ok := strings.CutPrefix(row, "0::"); ok && strings.HasPrefix(group, "/") {
			o.ControlGroup = group
			return nil
		}
	}
	return fmt.Errorf("%w: cgroup v2 is unavailable", ErrIdentity)
}

func serve(ctx context.Context, dir *os.File, observation Observation, worker *workerServer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(observation)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	path := filepath.Join("/proc/self/fd", strconv.FormatUint(uint64(dir.Fd()), 10), "control.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return fmt.Errorf("listen on supervisor control socket: %w", err)
	}
	// Never let an old listener's shutdown remove a successor's socket.
	listener.SetUnlinkOnClose(false)
	defer listener.Close()
	bound, err := os.Lstat(path)
	if err != nil {
		return err
	}
	defer func() {
		if current, err := os.Lstat(path); err == nil && os.SameFile(bound, current) {
			_ = os.Remove(path)
		}
	}()
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	stopClose := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stopClose()
	peers := make(chan struct{}, 8)
	var active sync.WaitGroup
	defer active.Wait()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if errors.Is(err, net.ErrClosed) && ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case peers <- struct{}{}:
			active.Add(1)
			go func() {
				defer active.Done()
				defer func() { <-peers }()
				servePeer(ctx, conn, data, worker)
			}()
		default:
			_ = conn.Close()
		}
	}
}

func servePeer(ctx context.Context, conn *net.UnixConn, data []byte, worker *workerServer) {
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	if !sameUID(conn) || conn.SetDeadline(time.Now().Add(observeTimeout)) != nil {
		return
	}
	var first [WorkerWireLimit]byte
	n, fds, err := contactAncillary(conn, first[:])
	if err != nil {
		return
	}
	defer closeContactFDs(fds)
	reader := bufio.NewReaderSize(io.MultiReader(bytes.NewReader(first[:n]), conn), WorkerWireLimit)
	input, err := reader.ReadSlice('\n')
	if err != nil {
		return
	}
	if string(input) == observeRequest && len(fds) == 0 {
		_, _ = conn.Write(data)
		return
	}
	if worker == nil {
		return
	}
	// Worker messages end with a write-half close to exclude extra input.
	if _, err := reader.ReadByte(); err != io.EOF {
		return
	}
	var reply any
	var request WorkerWireRequest
	if len(fds) == 0 && decodeWorkerJSON(input, WorkerWireLimit, &request) == nil && request.valid() {
		reply = worker.handle(ctx, request)
	} else {
		var contact ContactRequest
		if decodeWorkerJSON(input, WorkerWireLimit, &contact) == nil && contact.valid() {
			reply = worker.handleContact(ctx, contact, fds)
		} else {
			var irc IRCWireRequest
			if len(fds) != 0 || decodeWorkerJSON(input, WorkerWireLimit, &irc) != nil || !irc.valid() {
				return
			}
			reply = worker.handleIRC(ctx, irc)
		}
	}
	output, err := workerJSON(reply, WorkerWireLimit)
	if err == nil && conn.SetWriteDeadline(time.Now().Add(observeTimeout)) == nil {
		_, _ = conn.Write(output)
	}
}

func sameUID(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	allowed := false
	if err := raw.Control(func(fd uintptr) {
		peer, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		allowed = err == nil && peer.Pid > 0 && peer.Uid == uint32(os.Geteuid())
	}); err != nil {
		return false
	}
	return allowed
}
