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
		nativeTeamGoals, err := ReadNativeTeamGoalsMarker(descriptor.AppStorePath)
		if err != nil {
			return err
		}
		nativeDirect, err := ReadNativeDirectMarker(descriptor.AppStorePath)
		if err != nil {
			return err
		}
		fixedPrimarySelection, err := ReadFixedPrimarySelectionMarker(descriptor.AppStorePath)
		if err != nil {
			return err
		}
		nativeWholeFork, err := ReadNativeWholeForkMarker(descriptor.AppStorePath)
		if err != nil || nativeWholeFork && !managedSessionV1 {
			return errors.Join(err, ErrIdentity)
		}
		var nativeTeam bool
		if nativeTeamFallback || nativeTeamGoals || nativeDirect || fixedPrimarySelection {
			nativeTeam, err = ReadNativeTeamMarker(descriptor.AppStorePath)
			if err != nil {
				return err
			}
			if !managedSessionV1 || !nativeTeam && (nativeTeamFallback || nativeTeamGoals || fixedPrimarySelection) {
				return ErrIdentity
			}
		}
		worker = &workerServer{scope: WorkerScope{
			Host: observation, InstanceDirectory: launch.InstanceDirectory,
			Executable:    filepath.Join(descriptor.AppStorePath, "bin", "snajpagent"),
			AuthDirectory: launch.AuthDirectory, Environment: workerEnvironment(""), managedNew: managedNew, managedSessionV1: managedSessionV1,
			nativeTeam: nativeTeam, nativeTeamFallback: nativeTeamFallback, nativeTeamGoals: nativeTeamGoals, nativeDirect: nativeDirect,
			fixedPrimarySelection: fixedPrimarySelection,
			nativeWholeFork:       nativeWholeFork,
		}, launch: LaunchWorker}
		if launch.Team != nil && managedSessionV1 {
			worker.bindTeam(ctx, *launch.Team)
			worker.fullEnvironment = workerEnvironment(descriptor.AppStorePath)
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

// ReadRoomRecoveryMarker checks the installed capability of the launching
// pair. Writer/reader selection and live cohort proof remain separate.
func ReadRoomRecoveryMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-room-recovery.json", "{\"schema\":1,\"room_recovery_contract\":1}\n", true)
}

// ReadNativeTeamFallbackMarker checks the package proof for native fallback
// on managed Team writers. The caller also checks the base Team qualification.
func ReadNativeTeamFallbackMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-native-team-fallback.json", "{\"schema\":1,\"native_team_fallback_contract\":1}\n", true)
}

// ReadNativeTeamGoalsMarker checks the package proof for fixed native Team
// lead goal policy. The caller also checks the base Team qualification.
func ReadNativeTeamGoalsMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-native-team-goals.json", "{\"schema\":1,\"native_team_goals_contract\":1}\n", true)
}

// ReadNativeDirectMarker checks the package proof for fixed direct native
// subscription. Team writers also require the native Team proof.
func ReadNativeDirectMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-native-direct.json", "{\"schema\":1,\"native_direct_contract\":1}\n", true)
}

// ReadNativeFileContinuityMarker checks the package proof for retaining
// private file input through managed shutdown and Resume.
func ReadNativeFileContinuityMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-native-file-continuity.json", "{\"schema\":1,\"native_file_continuity_contract\":1}\n", true)
}

// ReadFixedPrimarySelectionMarker checks qualification for the Full lead writer.
func ReadFixedPrimarySelectionMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-native-team-primary-selection.json", "{\"schema\":1,\"native_team_primary_selection_contract\":1}\n", true)
}

// ReadTeamProviderMarker qualifies switching the primary of a running Team lead.
func ReadTeamProviderMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-native-team-provider.json", "{\"schema\":1,\"native_team_provider_contract\":1}\n", true)
}

// ReadNativeWholeForkMarker qualifies the installed v3 private role import.
func ReadNativeWholeForkMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-native-whole-fork.json", "{\"schema\":1,\"native_whole_fork_contract\":3}\n", true)
}

// ReadNativeWholeForkDirectV1Marker qualifies v3 import with Solo Direct IRC v1.
func ReadNativeWholeForkDirectV1Marker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-native-whole-fork-direct-v1.json", "{\"schema\":1,\"native_whole_fork_direct_v1_contract\":1}\n", true)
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
	started := time.Now()
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	peer := sameUIDPeer(conn)
	if peer == nil || conn.SetDeadline(started.Add(observeTimeout)) != nil {
		return
	}
	var first [WorkerWireLimit]byte
	n, fds, err := contactAncillary(conn, first[:])
	late := err != nil
	if late {
		// Final installed admission runs on this connection before Start sends
		// any bytes. A retained maintenance owner can take longer than a frame.
		if n > 0 || len(fds) != 0 || !errors.Is(err, os.ErrDeadlineExceeded) ||
			ctx.Err() != nil || !worker.awaitingInitialLead() {
			return
		}
		limit := started.Add(WorkerWireLaunchWait)
		if conn.SetReadDeadline(limit) != nil {
			return
		}
		n, fds, err = contactAncillary(conn, first[:])
		if err != nil {
			return
		}
	}
	defer closeContactFDs(fds)
	var rest io.Reader = conn
	if late {
		deadline := time.Now().Add(observeTimeout)
		if limit := started.Add(WorkerWireLaunchWait); limit.Before(deadline) {
			deadline = limit
		}
		if n == 0 || len(fds) != 0 || conn.SetReadDeadline(deadline) != nil {
			return
		}
		rest = leadStartFrameReader{conn}
	}
	reader := bufio.NewReaderSize(io.MultiReader(bytes.NewReader(first[:n]), rest), WorkerWireLimit)
	input, err := reader.ReadSlice('\n')
	if err != nil {
		return
	}
	if !late && string(input) == observeRequest && len(fds) == 0 {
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
	ctx = context.WithValue(ctx, recoveryRequestPeerKey{}, recoveryRequestPeer{conn, *peer})
	var reply any
	var request WorkerWireRequest
	if len(fds) == 0 && decodeWorkerJSON(input, WorkerWireLimit, &request) == nil && request.valid() {
		if late && !worker.admitsLateLeadStart(ctx, request) {
			return
		}
		reply = worker.handle(ctx, request)
	} else {
		if late {
			return
		}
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

func (s *workerServer) awaitingInitialLead() bool {
	return s != nil && s.scope.managedNew && s.scope.Host.Descriptor.BindingRevision == 1 &&
		s.scope.Host.Descriptor.ReplacesRequestID == "" && s.managedReady.Load() == nil
}

func (s *workerServer) admitsLateLeadStart(ctx context.Context, wire WorkerWireRequest) bool {
	if !s.awaitingInitialLead() || wire.Version != WorkerWireVersion || wire.Operation != WorkerWireStart ||
		wire.Host != s.scope.Host.WorkerHost() || ctx.Err() != nil {
		return false
	}
	request, err := readStagedWorker(s.scope, wire)
	return err == nil && request.Action == WorkerStart && request.ManagedNewV1 != "" &&
		request.Fork.IsZero() && ctx.Err() == nil
}

// The extended connection admits only a rights-free Start, including any
// fragments received after its first bytes.
type leadStartFrameReader struct{ conn *net.UnixConn }

func (r leadStartFrameReader) Read(data []byte) (int, error) {
	n, fds, err := contactAncillary(r.conn, data)
	closeContactFDs(fds)
	if err != nil {
		return 0, err
	}
	if len(fds) != 0 {
		return 0, ErrIdentity
	}
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

func sameUIDPeer(conn *net.UnixConn) *syscall.Ucred {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil
	}
	var caller *syscall.Ucred
	if err := raw.Control(func(fd uintptr) {
		peer, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if err == nil && peer.Pid > 0 && peer.Uid == uint32(os.Geteuid()) {
			caller = peer
		}
	}); err != nil {
		return nil
	}
	return caller
}

// ReadPeerSelectionMarker qualifies model changes on an existing managed peer.
func ReadPeerSelectionMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-native-peer-selection.json", "{\"schema\":1,\"native_peer_selection_contract\":1}\n", true)
}

func ReadResumedTeamAdditionMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-team-add-resume", "1\n", true)
}

func ReadTeamAdditionMarker(app string) (bool, error) {
	return readManagedMarker(app, "snajpagent-team-add-v2", "1\n", true)
}
