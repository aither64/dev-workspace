package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/recoveryfinish"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

func handleSnajpagentRecoveryContinue(args []string) error {
	pins, err := parseSnajpagentRecoveryContinue(args)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	authority, err := loadInstalledSnajpagentNewAuthority()
	if err != nil || authority.Schema != snajpagentGatewayTurnsSchema || authority.OwnerUID != os.Geteuid() {
		return sessionlaunch.ErrHeld
	}
	paths, err := readSnajpagentTeamPaths(authority.HostHelper)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	original, err := filepath.EvalSymlinks(paths.HostProfile)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	options := serveOptions{
		workspace: authority.WorkspaceRoot, workspaceName: authority.WorkspaceName,
		userStateRoot: paths.UserStateRoot, registrationMarker: paths.Registry, packageRoot: original,
		hostProfile: paths.HostProfile, authorityDir: paths.AuthorityDir, pairedCommand: true,
		transitionLock: filepath.Join(paths.UserStateRoot, "transition.lock"),
	}
	executable, err := os.Executable()
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	borrow, err := openSnajpagentRecoveryBorrow(authority, paths, pins)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	defer borrow.close()
	selection, err := selectInstalledSnajpagentRecovery(ctx, authority, paths, options, borrow, executable)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	var assistance *hostcontroller.RecoveryAssistance
	if !pins.inspectIssued {
		assistance, err = hostcontroller.OpenRecoveryAssistance(os.Stdin)
		if err != nil {
			return sessionlaunch.ErrHeld
		}
		defer assistance.Close()
	}
	if err := borrow.take(ctx); err != nil {
		return sessionlaunch.ErrHeld
	}
	run, err := openInstalledSnajpagentRecoveryContinue(ctx, authority, paths, options, selection, borrow, assistance)
	if err != nil || run.Borrowed != borrow.files ||
		run.Scope.Workspace != authority.WorkspaceRoot || run.Scope.WorkspaceName != authority.WorkspaceName ||
		run.Scope.UserStateRoot != paths.UserStateRoot || run.Scope.Slug != borrow.slug ||
		run.Finish.Link.OperationID != pins.operation || run.Finish.Link.StoppedSHA256 != pins.stopped ||
		run.Finish.ReservationSHA256 != pins.reservation || run.Finish.HolderSHA256 != pins.holder ||
		run.Finish.BorrowGeneration != borrow.generation {
		return sessionlaunch.ErrHeld
	}
	if err := portalweb.RunSnajpagentRecoveryContinue(ctx, run); err != nil {
		return sessionlaunch.ErrHeld
	}
	proposal, err := borrow.finishProposal(ctx, run.Finish)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	return json.NewEncoder(os.Stdout).Encode(proposal)
}

type snajpagentRecoveryContinuePins struct {
	operation, reservation, holder, stopped string
	inspectIssued                           bool
}

func parseSnajpagentRecoveryContinue(args []string) (snajpagentRecoveryContinuePins, error) {
	var pins snajpagentRecoveryContinuePins
	if len(args) > 0 && args[0] == "--inspect-issued" {
		pins.inspectIssued = true
		args = args[1:]
	}
	fields := map[string]*string{
		"--operation-id": &pins.operation, "--reservation-sha256": &pins.reservation,
		"--holder-sha256": &pins.holder, "--stopped-sha256": &pins.stopped,
	}
	if len(args) != 2*len(fields) {
		return pins, sessionlaunch.ErrHeld
	}
	for i := 0; i < len(args); i += 2 {
		field := fields[args[i]]
		if field == nil || *field != "" || !snajpagentArchiveID.MatchString(args[i+1]) {
			return snajpagentRecoveryContinuePins{}, sessionlaunch.ErrHeld
		}
		*field = args[i+1]
	}
	return pins, nil
}

type snajpagentRecoveryReservation struct {
	Schema       int               `json:"schema"`
	Operation    string            `json:"operation"`
	TargetSHA256 string            `json:"target_sha256"`
	Attempt      string            `json:"attempt"`
	Locks        map[string]string `json:"locks"`
}

type snajpagentRecoveryHolder struct {
	Schema            int    `json:"schema"`
	ReservationSHA256 string `json:"reservation_sha256"`
	Identity          struct {
		Boot  string `json:"boot"`
		PID   int    `json:"pid"`
		Birth uint64 `json:"birth"`
	} `json:"identity"`
	Pins [][6]uint64 `json:"pins"`
}

type snajpagentRecoveryStoppedScope struct {
	Schema       int                          `json:"schema"`
	Operation    string                       `json:"operation"`
	OperationID  string                       `json:"operation_id"`
	TargetSHA256 string                       `json:"target_sha256"`
	ScopeSHA256  string                       `json:"scope_sha256"`
	Predecessor  hostcontroller.InvocationRef `json:"predecessor"`
	SourceApp    string                       `json:"source_app"`
	TargetApp    string                       `json:"target_app"`
}

type snajpagentRecoveryBorrow struct {
	pins        snajpagentRecoveryContinuePins
	root        *os.File
	attempt     *os.File
	files       [4]*os.File
	lockPaths   [4]string
	reservation snajpagentRecoveryReservation
	holder      snajpagentRecoveryHolder
	stopped     snajpagentRecoveryStoppedScope
	slug        string
	generation  uint64
	observation string
}

func (b *snajpagentRecoveryBorrow) close() {
	for _, file := range b.files {
		if file != nil {
			_ = file.Close()
		}
	}
	if b.attempt != nil {
		_ = b.attempt.Close()
	}
	_ = b.root.Close()
}

func openSnajpagentRecoveryBorrow(authority snajpagentNewAuthority, paths snajpagentTeamPaths,
	pins snajpagentRecoveryContinuePins,
) (*snajpagentRecoveryBorrow, error) {
	parent := userstate.WorkspaceDirectory(paths.UserStateRoot, "snajpagent", authority.WorkspaceRoot)
	rootPath := filepath.Join(parent, "recovery", pins.operation)
	root, err := snajpagentRecoveryDirectory(unix.AT_FDCWD, rootPath)
	if err != nil {
		return nil, err
	}
	b := &snajpagentRecoveryBorrow{pins: pins, root: root}
	accepted := false
	defer func() {
		if !accepted {
			b.close()
		}
	}()
	b.attempt, err = snajpagentRecoveryDirectory(int(root.Fd()), "attempt")
	if err != nil {
		return nil, err
	}
	stop, err := snajpagentRecoveryMember(b.attempt, "stopped.json", pins.stopped)
	if err != nil || json.Unmarshal(stop, &b.stopped) != nil || b.stopped.Schema != 1 ||
		b.stopped.OperationID != pins.operation ||
		sessionlaunch.RecoveryOperationID(b.stopped.Operation, b.stopped.TargetSHA256) != pins.operation ||
		!snajpagentArchiveID.MatchString(b.stopped.TargetSHA256) || !snajpagentArchiveID.MatchString(b.stopped.ScopeSHA256) ||
		b.stopped.Predecessor.BootID == "" || b.stopped.SourceApp == b.stopped.TargetApp {
		return nil, sessionlaunch.ErrHeld
	}
	scope, err := snajpagentRecoveryMember(b.attempt, "scope.json", b.stopped.ScopeSHA256)
	var target struct {
		Slug        string                       `json:"slug"`
		Predecessor hostcontroller.InvocationRef `json:"predecessor"`
		SourceApp   string                       `json:"source_app"`
		TargetApp   string                       `json:"target_app"`
	}
	if err != nil || json.Unmarshal(scope, &target) != nil || !session.ValidSlug(target.Slug) ||
		target.Predecessor != b.stopped.Predecessor || target.SourceApp != b.stopped.SourceApp ||
		target.TargetApp != b.stopped.TargetApp {
		return nil, sessionlaunch.ErrHeld
	}
	b.slug = target.Slug
	b.lockPaths = [4]string{
		filepath.Join(paths.UserStateRoot, "transition.lock"),
		filepath.Join(paths.UserStateRoot, "providers", authority.WorkspaceName, "creation-admission.lock"),
		filepath.Join(paths.AuthorityDir, b.slug+".creation.lock"),
		filepath.Join(paths.AuthorityDir, b.slug+".lock"),
	}
	reservation, err := snajpagentRecoveryMember(root, "reservation.json", pins.reservation)
	if err != nil || decodeSnajpagentInstalledObject(reservation, &b.reservation, "schema", "operation", "target_sha256", "attempt", "locks") != nil ||
		b.reservation.Schema != 1 || b.reservation.Operation != b.stopped.Operation || b.reservation.TargetSHA256 != b.stopped.TargetSHA256 ||
		b.reservation.Attempt != filepath.Join(rootPath, "attempt") || len(b.reservation.Locks) != 5 ||
		b.reservation.Locks["team"] != filepath.Join(userstate.WorkspaceDirectory(paths.UserStateRoot, "codex-teams",
			authority.WorkspaceRoot), b.slug+".operation.lock") {
		return nil, sessionlaunch.ErrHeld
	}
	for i, name := range []string{"transition", "provider_creation", "creation", "runtime"} {
		if b.lockPaths[i] != b.reservation.Locks[name] {
			return nil, sessionlaunch.ErrHeld
		}
	}
	held, err := snajpagentRecoveryMember(root, "holder.json", pins.holder)
	if err != nil || decodeSnajpagentInstalledObject(held, &b.holder, "schema", "reservation_sha256", "identity", "pins") != nil ||
		b.holder.Schema != 1 || b.holder.ReservationSHA256 != pins.reservation ||
		b.holder.Identity.Boot != b.stopped.Predecessor.BootID || b.holder.Identity.PID <= 0 ||
		b.holder.Identity.Birth == 0 || len(b.holder.Pins) != 5 {
		return nil, sessionlaunch.ErrHeld
	}
	if err := b.checkHandoff(); err != nil {
		return nil, err
	}
	accepted = true
	return b, nil
}

func snajpagentRecoveryDirectory(parent int, name string) (*os.File, error) {
	fd, err := unix.Openat(parent, name, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || info.Mode != unix.S_IFDIR|0700 || info.Uid != uint32(os.Geteuid()) {
		unix.Close(fd)
		return nil, sessionlaunch.ErrHeld
	}
	return os.NewFile(uintptr(fd), name), nil
}

func snajpagentRecoveryMember(dir *os.File, name, pin string) ([]byte, error) {
	parent := int(dir.Fd())
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	var before, after unix.Stat_t
	if unix.Fstat(fd, &before) != nil || before.Mode != unix.S_IFREG|0600 || before.Nlink != 1 ||
		before.Uid != uint32(os.Geteuid()) || before.Size <= 0 || before.Size > session.MaxManagedCohortLifecycleBytes {
		return nil, sessionlaunch.ErrHeld
	}
	raw, err := io.ReadAll(io.LimitReader(file, before.Size+1))
	if err != nil || int64(len(raw)) != before.Size || pin != "" && snajpagentRecoverySHA(raw) != pin ||
		unix.Fstatat(parent, name, &after, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		after.Dev != before.Dev || after.Ino != before.Ino || after.Mode != before.Mode ||
		after.Uid != before.Uid || after.Nlink != 1 || after.Size != before.Size || after.Ctim != before.Ctim {
		return nil, sessionlaunch.ErrHeld
	}
	return raw, nil
}

func snajpagentRecoverySHA(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func (b *snajpagentRecoveryBorrow) checkHandoff() error {
	var root, attempt, namedRoot, namedAttempt unix.Stat_t
	if unix.Fstat(int(b.root.Fd()), &root) != nil || unix.Fstat(int(b.attempt.Fd()), &attempt) != nil ||
		unix.Lstat(b.root.Name(), &namedRoot) != nil ||
		unix.Fstatat(int(b.root.Fd()), "attempt", &namedAttempt, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		root.Dev != namedRoot.Dev || root.Ino != namedRoot.Ino || root.Mode != unix.S_IFDIR|0700 ||
		attempt.Dev != namedAttempt.Dev || attempt.Ino != namedAttempt.Ino || attempt.Mode != unix.S_IFDIR|0700 {
		return sessionlaunch.ErrHeld
	}
	raw, err := snajpagentRecoveryMember(b.root, "team-released.json", "")
	var handoff struct {
		Holder  string `json:"holder_sha256"`
		Stopped string `json:"stopped_sha256"`
	}
	if err != nil || decodeSnajpagentInstalledObject(raw, &handoff, "holder_sha256", "stopped_sha256") != nil ||
		handoff.Holder != b.pins.holder || handoff.Stopped != b.pins.stopped {
		return sessionlaunch.ErrHeld
	}
	return nil
}

func (b *snajpagentRecoveryBorrow) take(ctx context.Context) error {
	reply, files, err := b.exchange(ctx, "successor", nil, len(b.files))
	if err != nil {
		return err
	}
	copy(b.files[:], files)
	if string(reply) != "ok" || !b.checkLocks() {
		return sessionlaunch.ErrHeld
	}
	b.generation, err = b.readGeneration(ctx)
	return err
}

func (b *snajpagentRecoveryBorrow) readGeneration(ctx context.Context) (uint64, error) {
	raw, _, err := b.exchange(ctx, "release-generation", nil, 0)
	if err != nil {
		return 0, err
	}
	generation, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil || generation == 0 || strconv.FormatUint(generation, 10) != string(raw) {
		return 0, sessionlaunch.ErrHeld
	}
	return generation, nil
}

func (b *snajpagentRecoveryBorrow) check(ctx context.Context) error {
	if ctx.Err() != nil || b.generation == 0 || !b.checkLocks() || b.checkHandoff() != nil {
		return sessionlaunch.ErrHeld
	}
	for _, member := range []struct {
		dir       *os.File
		name, pin string
	}{
		{b.root, "reservation.json", b.pins.reservation}, {b.root, "holder.json", b.pins.holder},
		{b.attempt, "stopped.json", b.pins.stopped},
	} {
		if _, err := snajpagentRecoveryMember(member.dir, member.name, member.pin); err != nil {
			return err
		}
	}
	generation, err := b.readGeneration(ctx)
	if err != nil || generation != b.generation {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

func (b *snajpagentRecoveryBorrow) checkLocks() bool {
	for i, file := range b.files {
		mode := "shared"
		if i >= 2 {
			mode = "exclusive"
		}
		if file == nil || !snajpagentArchiveLock(int(file.Fd()), b.lockPaths[i], mode) {
			return false
		}
		var info unix.Stat_t
		if unix.Fstat(int(file.Fd()), &info) != nil || info.Nlink != 1 ||
			[6]uint64{info.Dev, info.Ino, uint64(info.Uid), uint64(info.Mode), uint64(info.Nlink),
				uint64(info.Ctim.Sec)*1_000_000_000 + uint64(info.Ctim.Nsec)} != b.holder.Pins[i] {
			return false
		}
	}
	return true
}

func (b *snajpagentRecoveryBorrow) holderPeer(connection *net.UnixConn) bool {
	raw, err := connection.SyscallConn()
	if err != nil {
		return false
	}
	var cred *unix.Ucred
	pidfd := -1
	err = raw.Control(func(fd uintptr) {
		cred, _ = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if cred != nil && cred.Uid == uint32(os.Geteuid()) && int(cred.Pid) == b.holder.Identity.PID {
			if file, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD); err == nil {
				pidfd = file
				unix.CloseOnExec(pidfd)
			}
		}
	})
	if pidfd < 0 {
		return false
	}
	defer unix.Close(pidfd)
	id := b.holder.Identity
	birth, birthErr := processIdentity(id.PID)
	ready, pollErr := unix.Poll([]unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}, 0)
	return err == nil && birthErr == nil && birth == fmt.Sprintf("%s:%d:%d", id.Boot, id.PID, id.Birth) &&
		pollErr == nil && ready == 0
}

func (b *snajpagentRecoveryBorrow) exchange(ctx context.Context, action string, proof any, wantFDs int) ([]byte, []*os.File, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var dial net.Dialer
	addr := fmt.Sprintf("/proc/self/fd/%d/custody.sock", b.root.Fd())
	connection, err := dial.DialContext(ctx, "unixpacket", addr)
	if err != nil {
		return nil, nil, sessionlaunch.ErrHeld
	}
	conn := connection.(*net.UnixConn)
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if !b.holderPeer(conn) {
		return nil, nil, sessionlaunch.ErrHeld
	}
	payload, err := json.Marshal(struct {
		Reservation string `json:"reservation"`
		Holder      string `json:"holder"`
		Action      string `json:"action"`
		Proof       any    `json:"proof"`
	}{b.pins.reservation, b.pins.holder, action, proof})
	if err != nil {
		return nil, nil, sessionlaunch.ErrHeld
	}
	if n, err := conn.Write(payload); err != nil || n != len(payload) {
		return nil, nil, sessionlaunch.ErrHeld
	}
	// The protocol uses one packet and at most four descriptions. Parse
	// ancillary data even on refusal so every received copy is closed.
	var reply [20]byte
	oob := make([]byte, unix.CmsgSpace(4*4))
	n, oobn, flags, _, err := conn.ReadMsgUnix(reply[:], oob)
	files, ancillaryErr := snajpagentRecoveryRights(oob[:oobn])
	if err != nil || ancillaryErr != nil || len(files) != wantFDs ||
		flags&(unix.MSG_CTRUNC|unix.MSG_TRUNC) != 0 || ctx.Err() != nil || !b.holderPeer(conn) {
		for _, file := range files {
			file.Close()
		}
		return nil, nil, sessionlaunch.ErrHeld
	}
	return reply[:n], files, nil
}

func snajpagentRecoveryRights(oob []byte) ([]*os.File, error) {
	messages, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, err
	}
	var files []*os.File
	for _, message := range messages {
		fds, controlErr := unix.ParseUnixRights(&message)
		if controlErr != nil {
			err = controlErr
			continue
		}
		for _, fd := range fds {
			unix.CloseOnExec(fd)
			files = append(files, os.NewFile(uintptr(fd), "recovery custody"))
		}
	}
	return files, err
}

func (b *snajpagentRecoveryBorrow) bindObservation(ctx context.Context, observed supervisor.Observation) (string, error) {
	if b.check(ctx) != nil || observed.Descriptor.Slug != b.slug ||
		observed.Descriptor.AppStorePath != b.stopped.TargetApp ||
		observed.Descriptor.InstanceID != b.stopped.Predecessor.InstanceID ||
		observed.Descriptor.ReplacesRequestID != b.stopped.Predecessor.RequestID ||
		observed.BootID != b.stopped.Predecessor.BootID || observed.InvocationID == b.stopped.Predecessor.InvocationID {
		return "", sessionlaunch.ErrHeld
	}
	member := struct {
		Schema      int                    `json:"schema"`
		Operation   string                 `json:"operation"`
		Target      string                 `json:"target_sha256"`
		Stopped     string                 `json:"stopped_sha256"`
		Generation  uint64                 `json:"borrow_generation"`
		Observation supervisor.Observation `json:"observation"`
	}{1, b.stopped.Operation, b.stopped.TargetSHA256, b.pins.stopped, b.generation, observed}
	raw, err := json.Marshal(member)
	if err != nil {
		return "", sessionlaunch.ErrHeld
	}
	raw = append(raw, '\n')
	name := fmt.Sprintf("successor.%d.json", b.generation)
	digest := snajpagentRecoverySHA(raw)
	fd, err := unix.Openat(int(b.attempt.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err == nil {
		file := os.NewFile(uintptr(fd), name)
		_, writeErr := file.Write(raw)
		if err := errors.Join(writeErr, file.Sync(), file.Close(), b.attempt.Sync()); err != nil {
			return "", sessionlaunch.ErrHeld
		}
	} else if !errors.Is(err, unix.EEXIST) || b.observation != digest {
		// A file alone cannot prove that the earlier sync and bind completed.
		return "", sessionlaunch.ErrHeld
	}
	saved, err := snajpagentRecoveryMember(b.attempt, name, digest)
	if err != nil || !bytes.Equal(saved, raw) {
		return "", sessionlaunch.ErrHeld
	}
	reply, _, err := b.exchange(ctx, "bind-successor", map[string]string{
		"stopped_sha256": b.pins.stopped, "observation_sha256": digest,
	}, 0)
	if err != nil || string(reply) != "ok" || b.check(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	b.observation = digest
	return digest, nil
}

type snajpagentRecoveryFinishProposal struct {
	OperationID        string `json:"operation_id"`
	BorrowGeneration   uint64 `json:"borrow_generation"`
	VerificationSHA256 string `json:"verification_sha256"`
}

func (b *snajpagentRecoveryBorrow) finishProposal(ctx context.Context, binding recoveryfinish.Binding) (snajpagentRecoveryFinishProposal, error) {
	var zero snajpagentRecoveryFinishProposal
	if b.check(ctx) != nil || b.observation == "" {
		return zero, sessionlaunch.ErrHeld
	}
	raw, err := snajpagentRecoveryMember(b.attempt, fmt.Sprintf("finish.%d.verified.json", b.generation), "")
	var proof struct {
		Schema      int                    `json:"schema"`
		Operation   string                 `json:"operation"`
		Target      string                 `json:"target_sha256"`
		Disposition string                 `json:"disposition"`
		Verified    bool                   `json:"verified"`
		Generation  uint64                 `json:"borrow_generation"`
		Binding     recoveryfinish.Binding `json:"binding"`
		Observation string                 `json:"observation_sha256"`
	}
	if err != nil || json.Unmarshal(raw, &proof) != nil || proof.Schema != 1 ||
		proof.Operation != b.stopped.Operation || proof.Target != b.stopped.TargetSHA256 ||
		proof.Disposition != "finish" || !proof.Verified || proof.Generation != b.generation ||
		proof.Binding != binding || proof.Observation != b.observation {
		return zero, sessionlaunch.ErrHeld
	}
	return snajpagentRecoveryFinishProposal{b.pins.operation, b.generation, snajpagentRecoverySHA(raw)}, ctx.Err()
}
