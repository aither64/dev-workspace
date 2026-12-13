//go:build linux

package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"golang.org/x/sys/unix"
)

var (
	ErrWorkerConflict = errors.New("snajpagent worker request conflicts with retained state")
	ErrWorkerHeld     = errors.New("snajpagent worker request is held")
)

var memberName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

type WorkerAction string

const (
	WorkerStart  WorkerAction = "start"
	WorkerResume WorkerAction = "resume"
)

type WorkerState string

const (
	WorkerPending WorkerState = "pending"
	WorkerReady   WorkerState = "ready"
	WorkerRefused WorkerState = "refused"
	WorkerUnknown WorkerState = "unknown"
)

// WorkerScope comes from the admitted supervisor invocation and trusted host
// configuration. It is an internal API; arguments from a control socket or
// browser must first pass the portal's member and host admission checks.
type WorkerScope struct {
	Host              Observation
	InstanceDirectory string
	Executable        string
	AuthDirectory     string
	Environment       []string
	managedNew        bool
}

// WorkerRequest binds a member and native settings to a durable operation ID.
// ConfigDigest covers the exact private config.ini prepared in the member
// directory. Resume fences the prior request and its retained native ID.
// AddID and MemberIncarnation bind a member-only start to its reservation.
type WorkerRequest struct {
	ID                    string       `json:"id"`
	Member                string       `json:"member"`
	Action                WorkerAction `json:"action"`
	WorkingDirectory      string       `json:"working_directory"`
	ConfigDigest          string       `json:"config_digest"`
	Name                  string       `json:"name,omitempty"`
	SessionID             string       `json:"session_id,omitempty"`
	PreviousRequestID     string       `json:"previous_request_id,omitempty"`
	AddID                 string       `json:"add_id,omitempty"`
	MemberIncarnation     string       `json:"member_incarnation,omitempty"`
	ManagedNewV1          string       `json:"managed_new_v1,omitempty"`
	AllowPrimarySelection bool         `json:"allow_primary_selection,omitempty"`
}

// WorkerReceipt describes the retained attempt, rather than current liveness.
// Pending may include a crash before any continuation was observed.
type WorkerReceipt struct {
	RequestID     string            `json:"request_id"`
	State         WorkerState       `json:"state"`
	Owner         ownerlaunch.Owner `json:"owner"`
	PreviousOwner ownerlaunch.Owner `json:"previous_owner"`
}

// InspectWorker reads this invocation's current member receipt without
// creating directories, probing native sockets, or repairing any record.
// For managed Ready this is diagnostic only. Use wire Inspect to verify
// durable publication by the original supervisor.
func InspectWorker(scope WorkerScope, member string) (WorkerReceipt, error) {
	record, err := inspectWorkerAttempt(scope, member)
	return record.receipt(), err
}

func inspectWorkerAttempt(scope WorkerScope, member string) (workerAttempt, error) {
	binding, err := scope.binding()
	if err != nil {
		return workerAttempt{}, err
	}
	directory, err := scope.memberDirectory(member)
	if err != nil {
		return workerAttempt{}, err
	}
	return readWorkerAttempt(directory, binding, member)
}

// LaunchWorker is the explicit admitted worker operation.
// A legacy retry can return or reconcile the original request. Managed
// recovery uses wire Inspect. Neither path launches a second worker.
func LaunchWorker(ctx context.Context, scope WorkerScope, request WorkerRequest) (WorkerReceipt, error) {
	return launchWorker(ctx, scope, request, ownerlaunch.Launch, ownerlaunch.VerifyDetached)
}

func launchWorker(ctx context.Context, scope WorkerScope, request WorkerRequest,
	start func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error),
	verify func(context.Context, string, string, ownerlaunch.Owner) error,
) (WorkerReceipt, error) {
	scope.Environment = slices.Clone(scope.Environment)
	binding, err := scope.binding()
	if err != nil {
		return WorkerReceipt{}, err
	}
	if err := request.validate(binding.Descriptor.Workspace); err != nil {
		return WorkerReceipt{}, err
	}
	if !scope.permitsLaunchMode(request) {
		return WorkerReceipt{}, ErrIdentity
	}
	current := scope.Host
	current.PID = os.Getpid()
	if err := current.identifyProcess(); err != nil {
		return WorkerReceipt{}, err
	}
	if current != scope.Host {
		return WorkerReceipt{}, ErrIdentity
	}
	directory, err := scope.memberDirectory(request.Member)
	if err != nil {
		return WorkerReceipt{}, err
	}
	dir, err := os.OpenFile(directory, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return WorkerReceipt{}, err
	}
	defer dir.Close()
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return WorkerReceipt{}, ErrWorkerHeld
		}
		return WorkerReceipt{}, err
	}
	existing, err := readWorkerAttempt(directory, binding, request.Member)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return WorkerReceipt{}, err
	}
	dotdir := filepath.Join(directory, "dotdir")
	if err == nil && existing.Request.ID == request.ID {
		if existing.Request != request {
			return existing.receipt(), ErrWorkerConflict
		}
		if existing.Request.ManagedNewV1 != "" {
			return existing.receipt(), ErrWorkerHeld
		}
		return replayWorker(ctx, directory, dotdir, &existing, verify)
	}
	if errors.Is(err, os.ErrNotExist) && request.Action != WorkerStart {
		return WorkerReceipt{}, ErrWorkerConflict
	}
	if err == nil {
		if existing.Request.ManagedNewV1 != "" || request.ManagedNewV1 != "" {
			return existing.receipt(), ErrWorkerHeld
		}
		if existing.State != WorkerReady {
			return existing.receipt(), ErrWorkerHeld
		}
		if request.Action != WorkerResume || request.PreviousRequestID != existing.Request.ID || request.SessionID != existing.Owner.SessionID || request.WorkingDirectory != existing.Request.WorkingDirectory {
			return existing.receipt(), ErrWorkerConflict
		}
	}

	if err := ctx.Err(); err != nil {
		return WorkerReceipt{}, err
	}
	if err := canonicalDirectory(request.WorkingDirectory); err != nil {
		return WorkerReceipt{}, err
	}
	if err := privateDirectory(dotdir); err != nil {
		return WorkerReceipt{}, err
	}
	if scope.AuthDirectory != "" {
		if err := privateDirectory(scope.AuthDirectory); err != nil {
			return WorkerReceipt{}, err
		}
	}
	frozen := configSnapshot(directory, request.ID)
	if _, err := os.Lstat(frozen); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = ErrWorkerConflict
		}
		return WorkerReceipt{}, err
	}
	config, err := readWorkerConfig(filepath.Join(directory, "config.ini"), request.ConfigDigest)
	if err != nil {
		return WorkerReceipt{}, err
	}
	record := workerAttempt{Schema: 1, Binding: binding, Request: request, State: WorkerPending,
		PreviousOwner: existing.Owner}
	if err := writeWorkerAttempt(directory, record, syncWorkerDirectory); err != nil {
		return record.receipt(), fmt.Errorf("%w: persist worker launch intent: %w", ErrWorkerHeld, err)
	}
	if err := writeNewWorkerConfig(frozen, config); err != nil {
		return finishWorker(directory, &record, WorkerRefused, err)
	}
	if err := ctx.Err(); err != nil {
		return finishWorker(directory, &record, WorkerRefused, err)
	}
	native := ownerlaunch.Request{
		Executable: binding.Executable, WorkingDirectory: request.WorkingDirectory,
		Dotdir: dotdir, ConfigPath: frozen, AuthDirectory: binding.AuthDirectory,
		Environment: scope.Environment, Name: request.Name, SessionID: request.SessionID,
	}
	if request.ManagedNewV1 != "" {
		native.ManagedNewV1 = request.ManagedNewV1
		native.ConfigDigest = request.ConfigDigest
		native.Cgroup = binding.ControlGroup
		native.AllowPrimarySelection = request.AllowPrimarySelection
	}
	owner, err := start(ctx, native)
	record.Owner = owner
	if errors.Is(err, ownerlaunch.ErrUncertain) {
		return finishWorker(directory, &record, WorkerUnknown, err)
	}
	if err != nil {
		return finishWorker(directory, &record, WorkerRefused, err)
	}
	if !record.completeOwner() {
		return finishWorker(directory, &record, WorkerUnknown, ErrIdentity)
	}
	return finishWorker(directory, &record, WorkerReady, nil)
}

func replayWorker(ctx context.Context, directory, dotdir string, record *workerAttempt,
	verify func(context.Context, string, string, ownerlaunch.Owner) error,
) (WorkerReceipt, error) {
	if record.State == WorkerReady {
		if err := syncWorkerDirectory(directory); err != nil {
			return record.receipt(), fmt.Errorf("%w: persist worker receipt: %w", ErrWorkerHeld, err)
		}
		return record.receipt(), nil
	}
	if record.State == WorkerUnknown && record.completeOwner() {
		if _, err := readWorkerConfig(configSnapshot(directory, record.Request.ID), record.Request.ConfigDigest); err != nil {
			return record.receipt(), fmt.Errorf("%w: verify frozen config: %w", ErrWorkerHeld, err)
		}
		if err := verify(ctx, dotdir, record.Binding.Executable, record.Owner); err != nil {
			return record.receipt(), fmt.Errorf("%w: verify the original owner: %w", ErrWorkerHeld, err)
		}
		return finishWorker(directory, record, WorkerReady, nil)
	}
	return record.receipt(), ErrWorkerHeld
}

func finishWorker(directory string, record *workerAttempt, state WorkerState, cause error) (WorkerReceipt, error) {
	return finishWorkerWithSync(directory, record, state, cause, syncWorkerDirectory)
}

func finishWorkerWithSync(directory string, record *workerAttempt, state WorkerState, cause error, syncDir func(string) error) (WorkerReceipt, error) {
	record.State = state
	if err := writeWorkerAttempt(directory, *record, syncDir); err != nil {
		record.State = WorkerUnknown
		return record.receipt(), fmt.Errorf("%w: persist worker launch outcome: %w", ErrWorkerHeld, err)
	}
	if cause != nil {
		return record.receipt(), fmt.Errorf("%w: %w", ErrWorkerHeld, cause)
	}
	return record.receipt(), nil
}

func (s WorkerScope) permitsLaunchMode(request WorkerRequest) bool {
	if request.ManagedNewV1 != "" {
		return s.managedNew && s.AuthDirectory != "" &&
			s.Executable == filepath.Join(s.Host.Descriptor.AppStorePath, "bin", "snajpagent") &&
			s.Host.ControlGroup != "/" && validPath(s.Host.ControlGroup)
	}
	return !s.managedNew || request.Member != "lead" || request.Action != WorkerStart
}

func (s WorkerScope) binding() (workerBinding, error) {
	host := s.Host
	data, err := json.Marshal(host.Descriptor)
	if err != nil {
		return workerBinding{}, err
	}
	if _, err := decodeDescriptor(data); err != nil {
		return workerBinding{}, err
	}
	ticks, err := strconv.ParseUint(host.PIDStart, 10, 64)
	if host.Version != protocolVersion || !digestPattern.MatchString(host.Digest) || !idPattern.MatchString(host.BootID) ||
		!invocationPattern.MatchString(host.InvocationID) || strings.Trim(host.InvocationID, "0") == "" ||
		host.PID <= 0 || err != nil || ticks == 0 || !strings.HasPrefix(host.ControlGroup, "/") {
		return workerBinding{}, ErrIdentity
	}
	bin := filepath.Dir(s.Executable)
	if !validPath(s.Executable) || filepath.Base(s.Executable) != "snajpagent" || filepath.Base(bin) != "bin" ||
		!storePattern.MatchString(filepath.Dir(bin)) || (s.AuthDirectory != "" && !validPath(s.AuthDirectory)) {
		return workerBinding{}, ErrIdentity
	}
	environment, err := json.Marshal(s.Environment)
	if err != nil {
		return workerBinding{}, err
	}
	return workerBinding{Observation: host, InstanceDirectory: s.InstanceDirectory,
		Executable: s.Executable, AuthDirectory: s.AuthDirectory, EnvironmentDigest: sumHex(environment)}, nil
}

func (s WorkerScope) memberDirectory(member string) (string, error) {
	instance := s.InstanceDirectory
	if !memberName.MatchString(member) || !validPath(instance) || filepath.Base(instance) != s.Host.Descriptor.InstanceID ||
		filepath.Base(filepath.Dir(instance)) != "instances" {
		return "", ErrIdentity
	}
	directory := filepath.Join(instance, "members", member)
	for _, dir := range []string{instance, filepath.Dir(directory), directory} {
		if err := privateDirectory(dir); err != nil {
			return "", err
		}
	}
	return directory, nil
}

func privateDirectory(path string) error {
	if err := canonicalDirectory(path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !workspaceOwned(info) || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return ErrIdentity
	}
	return nil
}

func (r WorkerRequest) validate(workspace string) error {
	relative, pathErr := filepath.Rel(workspace, r.WorkingDirectory)
	if !idPattern.MatchString(r.ID) || !memberName.MatchString(r.Member) || !digestPattern.MatchString(r.ConfigDigest) ||
		!validPath(r.WorkingDirectory) || pathErr != nil || relative == ".." || strings.HasPrefix(relative, "../") {
		return ErrIdentity
	}
	if r.ManagedNewV1 != "" && (r.Member != "lead" || r.Action != WorkerStart || !digestPattern.MatchString(r.ManagedNewV1)) {
		return ErrIdentity
	}
	if r.AllowPrimarySelection && r.ManagedNewV1 == "" {
		return ErrIdentity
	}
	if r.Member == "lead" {
		if r.AddID != "" || r.MemberIncarnation != "" {
			return ErrIdentity
		}
	} else if r.Action != WorkerStart || !reservedMember(r.Member, r.AddID, r.MemberIncarnation) {
		return ErrIdentity
	}
	switch r.Action {
	case WorkerStart:
		if r.PreviousRequestID == "" && r.SessionID == "" && r.Name != "" && len(r.Name) <= 16384 &&
			utf8.ValidString(r.Name) && !strings.ContainsFunc(r.Name, unicode.IsControl) {
			return nil
		}
	case WorkerResume:
		if r.Name == "" && invocationPattern.MatchString(r.SessionID) && idPattern.MatchString(r.PreviousRequestID) &&
			r.PreviousRequestID != r.ID {
			return nil
		}
	}
	return ErrIdentity
}

func sumHex(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}
