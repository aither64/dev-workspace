package hostcontroller

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

const (
	supervisorObserve             = "{\"version\":1,\"operation\":\"observe\"}\n"
	supervisorObserveLimit        = 64 << 10
	supervisorObserveWait         = time.Second
	supervisorNewObserveWait      = 2 * time.Second
	supervisorPublicationInterval = 10 * time.Millisecond
)

type supervisorObserveMode uint8

const (
	observeExistingSupervisor supervisorObserveMode = iota
	observeInitialSupervisor
	observeNewSupervisor
)

// ObserveNewReady allows late socket publication on the first managed New
// Start, within one total deadline. It still makes only one exchange.
func (c *Controller) ObserveNewReady(ctx context.Context, d supervisor.Descriptor, fresh HostObservation, socketPath string, workspaceUID uint32) (supervisor.Observation, error) {
	ctx, cancel := context.WithTimeout(ctx, supervisorNewObserveWait)
	defer cancel()
	return c.observeReady(ctx, d, fresh, socketPath, workspaceUID, observeNewSupervisor)
}

// ObserveUpdateReady shares the installed StartUpdate deadline for socket
// publication. The single exchange retains its own one-second cap.
func (c *Controller) ObserveUpdateReady(ctx context.Context, d supervisor.Descriptor, fresh HostObservation, socketPath string, workspaceUID uint32) (supervisor.Observation, error) {
	ctx, cancel := context.WithTimeout(ctx, HelperTimeout)
	defer cancel()
	return c.observeReady(ctx, d, fresh, socketPath, workspaceUID, observeNewSupervisor)
}

// ObserveInitialReady observes the supervisor for a newly started installed
// session, which can publish its socket just after the host reports Running.
func (c *Controller) ObserveInitialReady(ctx context.Context, d supervisor.Descriptor, fresh HostObservation, socketPath string, workspaceUID uint32) (supervisor.Observation, error) {
	return c.observeReady(ctx, d, fresh, socketPath, workspaceUID, observeInitialSupervisor)
}

// ObserveReady makes one passive request against the already authorized
// instance socket. The caller supplies a fresh host inspection for the exact
// invocation. A successful result binds the reply to that inspection and the
// live Unix peer. This observation grants no authority for later effects.
func (c *Controller) ObserveReady(ctx context.Context, d supervisor.Descriptor, fresh HostObservation, socketPath string, workspaceUID uint32) (supervisor.Observation, error) {
	return c.observeReady(ctx, d, fresh, socketPath, workspaceUID, observeExistingSupervisor)
}

func (c *Controller) observeReady(ctx context.Context, d supervisor.Descriptor, fresh HostObservation, socketPath string, workspaceUID uint32, mode supervisorObserveMode) (supervisor.Observation, error) {
	if err := ctx.Err(); err != nil {
		return supervisor.Observation{}, err
	}
	_, ref, err := c.descriptorBytes(d)
	if err != nil {
		return supervisor.Observation{}, err
	}
	expected := filepath.Join(c.stateRoot, "instances", ref.InstanceID, "control.sock")
	if workspaceUID == 0 || !cleanAbsolute(socketPath) || socketPath != expected ||
		fresh.Outcome != Running || !fresh.InvocationRef.valid() || fresh.RequestRef != ref || fresh.MainPID <= 0 {
		return supervisor.Observation{}, fmt.Errorf("%w: expected supervisor socket and host invocation", ErrIdentity)
	}

	if mode != observeNewSupervisor {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, supervisorObserveWait)
		defer cancel()
	}
	waitForPublication := mode != observeExistingSupervisor
	dir, err := openSupervisorSocketDir(ctx, socketPath, workspaceUID, waitForPublication)
	if err != nil {
		return supervisor.Observation{}, fmt.Errorf("dial supervisor: %w", err)
	}
	if mode == observeNewSupervisor {
		// Cap the exchange from verified publication, including the dial,
		// without extending the original observation deadline.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, supervisorObserveWait)
		defer cancel()
	}
	conn, err := dialSupervisorSocket(ctx, dir)
	_ = unix.Close(dir)
	if err != nil {
		return supervisor.Observation{}, fmt.Errorf("dial supervisor: %w", err)
	}
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return supervisor.Observation{}, fmt.Errorf("set supervisor deadline: %w", err)
	}
	peer, err := supervisorPeer(conn)
	if err != nil {
		return supervisor.Observation{}, fmt.Errorf("read supervisor peer credentials: %w", err)
	}
	if peer.UID != workspaceUID || peer.PID != fresh.MainPID {
		return supervisor.Observation{}, fmt.Errorf("%w: supervisor socket peer", ErrIdentity)
	}

	reply, err := readSupervisorReply(conn)
	if err != nil {
		if ctx.Err() != nil {
			return supervisor.Observation{}, ctx.Err()
		}
		return supervisor.Observation{}, err
	}
	peer.PIDStart, err = readPeerBirth(peer.PID)
	if err != nil {
		return supervisor.Observation{}, err
	}
	if err := ctx.Err(); err != nil {
		return supervisor.Observation{}, err
	}
	if err := c.VerifyReady(d, fresh, reply, peer, workspaceUID); err != nil {
		return supervisor.Observation{}, err
	}
	if waitForPublication && ctx.Err() != nil {
		return supervisor.Observation{}, ctx.Err()
	}
	return reply, nil
}

func dialSupervisor(ctx context.Context, socketPath string, uid uint32) (*net.UnixConn, error) {
	dir, err := openSupervisorSocketDir(ctx, socketPath, uid, false)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dir)
	return dialSupervisorSocket(ctx, dir)
}

func openSupervisorSocketDir(ctx context.Context, socketPath string, uid uint32, waitForPublication bool) (_ int, err error) {
	path := filepath.Dir(socketPath)
	if err := canonicalDirectory(path, false); err != nil {
		return -1, err
	}
	fd, err := unix.Open(path, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	defer func() {
		if err != nil {
			_ = unix.Close(fd)
		}
	}()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return -1, err
	}
	if stat.Uid != uid || stat.Mode&0o777 != 0o700 {
		return -1, fmt.Errorf("%w: supervisor instance directory", ErrIdentity)
	}
	if err := verifySupervisorSocket(ctx, fd, uid, waitForPublication); err != nil {
		return -1, err
	}
	return fd, nil
}

func dialSupervisorSocket(ctx context.Context, fd int) (*net.UnixConn, error) {
	// Pin the verified directory while connecting. The procfd address also
	// avoids the Unix socket pathname length limit on persistent state roots.
	socket := fmt.Sprintf("/proc/self/fd/%d/control.sock", fd)
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	return conn.(*net.UnixConn), nil
}

// A fresh supervisor binds under UMask=0077 before tightening the socket
// to 0600. Only that publication window can delay the single dial.
func verifySupervisorSocket(ctx context.Context, fd int, uid uint32, waitForPublication bool) error {
	modeMask := uint32(0o777)
	if waitForPublication {
		modeMask = 0o7777
	}
	var first unix.Stat_t
	seen := false
	var retry *time.Ticker
	for {
		if waitForPublication && ctx.Err() != nil {
			return ctx.Err()
		}
		var stat unix.Stat_t
		if err := unix.Fstatat(fd, "control.sock", &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if !waitForPublication || seen || err != unix.ENOENT {
				return err
			}
		} else {
			if stat.Uid != uid || stat.Mode&unix.S_IFMT != unix.S_IFSOCK {
				return fmt.Errorf("%w: supervisor socket type, owner or mode", ErrIdentity)
			}
			if seen && (stat.Dev != first.Dev || stat.Ino != first.Ino) {
				return fmt.Errorf("%w: supervisor socket changed during publication", ErrIdentity)
			}
			mode := stat.Mode & modeMask
			if mode == 0o600 {
				return nil
			}
			if !waitForPublication || mode != 0o700 {
				return fmt.Errorf("%w: supervisor socket type, owner or mode", ErrIdentity)
			}
			first, seen = stat, true
		}

		if retry == nil {
			retry = time.NewTicker(supervisorPublicationInterval)
			defer retry.Stop()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retry.C:
		}
	}
}

func supervisorPeer(conn *net.UnixConn) (AuthenticatedPeer, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return AuthenticatedPeer{}, err
	}
	var cred *unix.Ucred
	var optionErr error
	if err := raw.Control(func(fd uintptr) {
		cred, optionErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return AuthenticatedPeer{}, err
	}
	if optionErr != nil {
		return AuthenticatedPeer{}, optionErr
	}
	return AuthenticatedPeer{UID: cred.Uid, PID: int(cred.Pid)}, nil
}

func readSupervisorReply(conn *net.UnixConn) (supervisor.Observation, error) {
	if _, err := io.WriteString(conn, supervisorObserve); err != nil {
		return supervisor.Observation{}, fmt.Errorf("write supervisor observe: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(conn, supervisorObserveLimit+1))
	if err != nil {
		return supervisor.Observation{}, fmt.Errorf("read supervisor observe: %w", err)
	}
	if len(data) == 0 || len(data) > supervisorObserveLimit || bytes.Count(data, []byte{'\n'}) != 1 ||
		data[len(data)-1] != '\n' || !utf8.Valid(data) {
		return supervisor.Observation{}, fmt.Errorf("%w: supervisor observe frame", ErrIdentity)
	}

	var reply supervisor.Observation
	var descriptor json.RawMessage
	fields := map[string]any{
		"version": &reply.Version, "descriptor": &descriptor, "digest": &reply.Digest,
		"boot_id": &reply.BootID, "invocation_id": &reply.InvocationID, "control_group": &reply.ControlGroup,
		"pid": &reply.PID, "pid_start": &reply.PIDStart,
	}
	if err := decodeExactFields(data, fields); err != nil || len(fields) != 0 {
		return supervisor.Observation{}, fmt.Errorf("%w: supervisor observation fields", ErrIdentity)
	}
	d := &reply.Descriptor
	fields = map[string]any{
		"schema": &d.Schema, "workspace": &d.Workspace, "slug": &d.Slug,
		"session_incarnation": &d.Incarnation, "binding_revision": &d.BindingRevision,
		"instance_id": &d.InstanceID, "request_id": &d.RequestID, "app_store_path": &d.AppStorePath,
		"replaces_request_id": &d.ReplacesRequestID,
	}
	if err := decodeExactFields(descriptor, fields); err != nil {
		return supervisor.Observation{}, fmt.Errorf("%w: supervisor descriptor fields", ErrIdentity)
	}
	_, omitted := fields["replaces_request_id"]
	delete(fields, "replaces_request_id")
	if len(fields) != 0 || (!omitted && d.ReplacesRequestID == "") {
		return supervisor.Observation{}, fmt.Errorf("%w: incomplete supervisor descriptor", ErrIdentity)
	}
	return reply, nil
}

func readPeerBirth(pid int) (string, error) {
	const procStatLimit = 8 << 10
	pidText := strconv.Itoa(pid)
	file, err := os.Open(filepath.Join("/proc", pidText, "stat"))
	if err != nil {
		return "", fmt.Errorf("read supervisor process identity: %w", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, procStatLimit+1))
	if err != nil {
		return "", fmt.Errorf("read supervisor process identity: %w", err)
	}
	stat := string(data)
	end := strings.LastIndex(stat, ") ")
	if len(data) > procStatLimit || !strings.HasPrefix(stat, pidText+" (") || end < len(pidText)+2 {
		return "", fmt.Errorf("%w: supervisor process record", ErrIdentity)
	}
	fields := strings.Fields(stat[end+2:])
	// Field 3 is the state and field 22 is the process start tick.
	if len(fields) <= 19 || fields[0] == "Z" || fields[0] == "X" || fields[0] == "x" {
		return "", fmt.Errorf("%w: supervisor process is not live", ErrIdentity)
	}
	return fields[19], nil
}
