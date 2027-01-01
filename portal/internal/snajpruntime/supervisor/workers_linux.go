//go:build linux

package supervisor

import (
	"bytes"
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
	Host                  Observation
	InstanceDirectory     string
	Executable            string
	AuthDirectory         string
	Environment           []string
	retryRefused          bool
	managedNew            bool
	managedSessionV1      bool
	nativeTeam            bool
	nativeTeamFallback    bool
	fixedPrimarySelection bool
	nativeTeamGoals       bool
	nativeDirect          bool
	nativeWholeFork       bool
}

// ManagedResumePredecessor identifies the exact retained Ready record that a
// lifecycle caller already joined to its terminal archive evidence. The
// supervisor reopens that record under the member lock before replacing it.
type ManagedResumePredecessor struct {
	Host              Observation      `json:"host"`
	Worker            WorkerRequestRef `json:"worker"`
	EnvironmentDigest string           `json:"environment_digest"`
}

func (p ManagedResumePredecessor) Valid() bool {
	h := p.Host
	version := WorkerWireVersion
	if p.Worker.Member != "lead" {
		version = MemberWorkerWireVersion
	}
	encoded, err := json.Marshal(h.Descriptor)
	if err != nil {
		return false
	}
	_, err = decodeDescriptor(encoded)
	return err == nil && h.Version == protocolVersion && h.WorkerHost().valid() &&
		p.Worker.valid(version) && digestPattern.MatchString(p.EnvironmentDigest)
}

// ManagedResumeProjection binds a new staged worker request to the stopped
// predecessor and the native cut. ReadySHA256 is rechecked by the lifecycle
// caller against the frozen LeadCustody before staging.
type ManagedResumeProjection struct {
	Predecessor       ManagedResumePredecessor `json:"predecessor"`
	Owner             ownerlaunch.Owner        `json:"owner"`
	ReadySHA256       string                   `json:"ready_sha256"`
	Cut               string                   `json:"cut"`
	RecoveryOperation string                   `json:"recovery_operation,omitempty"`
	UpdateOperationID string                   `json:"update_operation_id,omitempty"`
}

func (p ManagedResumeProjection) IsZero() bool {
	return p == (ManagedResumeProjection{})
}

// NativeUpdateOperationID is the wire form of the saved lifecycle ID. The
// full ID remains part of the authenticated worker stage and continuation.
func (p ManagedResumeProjection) NativeUpdateOperationID() string {
	if !digestPattern.MatchString(p.UpdateOperationID) {
		return ""
	}
	return p.UpdateOperationID[:32]
}

func (p ManagedResumeProjection) valid() bool {
	return p.Predecessor.Valid() &&
		completeWorkerOwner(p.Owner, p.Predecessor.Host.BootID) &&
		digestPattern.MatchString(p.ReadySHA256) &&
		(p.RecoveryOperation == "" || invocationPattern.MatchString(p.RecoveryOperation) && p.UpdateOperationID == "") &&
		(p.UpdateOperationID == "" || digestPattern.MatchString(p.UpdateOperationID)) && ownerlaunch.ValidResumeCut(p.Cut)
}

// WorkerRequest binds a member and native settings to a durable operation ID.
// ConfigDigest covers the exact private config.ini prepared in the member
// directory. Resume fences the prior request and its retained native ID.
// AddID and MemberIncarnation bind a member-only start to its reservation.
type WorkerRequest struct {
	ID                    string                  `json:"id"`
	Member                string                  `json:"member"`
	Action                WorkerAction            `json:"action"`
	WorkingDirectory      string                  `json:"working_directory"`
	ConfigDigest          string                  `json:"config_digest"`
	Name                  string                  `json:"name,omitempty"`
	SessionID             string                  `json:"session_id,omitempty"`
	PreviousRequestID     string                  `json:"previous_request_id,omitempty"`
	AddID                 string                  `json:"add_id,omitempty"`
	MemberIncarnation     string                  `json:"member_incarnation,omitempty"`
	ManagedNewV1          string                  `json:"managed_new_v1,omitempty"`
	AllowPrimarySelection bool                    `json:"allow_primary_selection,omitempty"`
	FixedPrimarySelection bool                    `json:"fixed_primary_selection,omitempty"`
	GoalPolicyV1          bool                    `json:"goal_policy_v1,omitempty"`
	Fork                  ownerlaunch.ForkSeed    `json:"fork,omitzero"`
	ForkRole              ownerlaunch.ForkRoleRef `json:"fork_role,omitzero"`
	ManagedResume         ManagedResumeProjection `json:"managed_resume,omitzero"`
	HostToolSHA256        string                  `json:"host_tool_sha256,omitempty"`
	HostContext           string                  `json:"host_context,omitempty"`
	HostContextSHA256     string                  `json:"host_context_sha256,omitempty"`
	IRCStartupPeer        bool                    `json:"irc_startup_peer,omitempty"`
	NativeTeamFallback    bool                    `json:"native_team_fallback,omitempty"`
	NativeDirect          bool                    `json:"native_direct,omitempty"`
	PrimaryDaybreak       bool                    `json:"primary_daybreak,omitempty"`
	IRCControl            bool                    `json:"irc_control,omitempty"`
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
	if request.HostToolSHA256 != "" || request.HostContextSHA256 != "" || request.IRCControl {
		return WorkerReceipt{}, ErrIdentity
	}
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
	managedResume := !request.ManagedResume.IsZero()
	existing, err := readWorkerAttempt(directory, binding, request.Member)
	if managedResume {
		switch {
		case err == nil:
			// A record under the successor binding means this request has
			// already crossed the issue boundary. Recovery is Inspect-only.
			return existing.receipt(), ErrWorkerHeld
		case errors.Is(err, os.ErrNotExist):
			// Absence is loss, not permission to synthesize PreviousOwner.
			return WorkerReceipt{}, ErrWorkerHeld
		case !errors.Is(err, ErrWorkerHeld):
			return WorkerReceipt{}, err
		}
		oldBinding, bindErr := managedResumeBinding(scope, binding, request.ManagedResume)
		if bindErr != nil {
			return WorkerReceipt{}, bindErr
		}
		existing, err = readWorkerAttempt(directory, oldBinding, request.Member)
		if err != nil {
			return WorkerReceipt{}, ErrWorkerHeld
		}
		if err := validateManagedResumePredecessor(request, existing); err != nil {
			return existing.receipt(), err
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return WorkerReceipt{}, err
	}
	dotdir := filepath.Join(directory, "dotdir")
	if scope.retryRefused {
		// Repeat the witness check under the member lock. A refused Start
		// has no native owner. Its private config snapshots (including
		// partial writes) can be recreated from the original staged input.
		if err != nil || existing.Request != request || !request.IRCStartupPeer || request.Action != WorkerStart ||
			existing.receipt() != (WorkerReceipt{RequestID: request.ID, State: WorkerRefused}) {
			return WorkerReceipt{}, ErrWorkerHeld
		}
		for _, path := range []string{configSnapshot(directory, request.ID), TeamConfigPath(directory, request.ID)} {
			if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				return existing.receipt(), ErrWorkerHeld
			}
		}
		err = os.ErrNotExist
	}
	if err == nil && existing.Request.ID == request.ID {
		if existing.Request != request {
			return existing.receipt(), ErrWorkerConflict
		}
		if existing.Request.managed() {
			return existing.receipt(), ErrWorkerHeld
		}
		return replayWorker(ctx, directory, dotdir, &existing, verify)
	}
	if !managedResume && errors.Is(err, os.ErrNotExist) && request.Action != WorkerStart {
		return WorkerReceipt{}, ErrWorkerConflict
	}
	if err == nil && !managedResume {
		if existing.Request.managed() || request.managed() {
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
	configPath := filepath.Join(directory, "config.ini")
	if managedResume {
		configPath = configSnapshot(directory, existing.Request.ID)
	}
	config, err := readWorkerConfig(configPath, request.ConfigDigest)
	if err != nil {
		return WorkerReceipt{}, err
	}
	effective, err := teamConfig(binding.Descriptor.AppStorePath, request, config)
	if err != nil {
		return WorkerReceipt{}, err
	}
	var forkPayload []byte
	if !request.ForkRole.IsZero() {
		forkPayload, err = readForkRoleSeed(filepath.Join(directory, "requests"), request)
		if err != nil {
			return WorkerReceipt{}, err
		}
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
	if request.managed() {
		native.ManagedNewV1 = request.ManagedNewV1
		native.IRCStartupPeer = request.IRCStartupPeer
		native.NativeTeamFallback = request.NativeTeamFallback
		native.NativeDirect = request.NativeDirect
		native.PrimaryDaybreak = request.PrimaryDaybreak
		native.ConfigDigest = request.ConfigDigest
		if !bytes.Equal(effective, config) {
			native.ConfigPath = TeamConfigPath(directory, request.ID)
			native.ConfigDigest = sumHex(effective)
			if err := writeNewWorkerConfig(native.ConfigPath, effective); err != nil {
				return finishWorker(directory, &record, WorkerRefused, err)
			}
		}
		native.Cgroup = binding.ControlGroup
		native.ResumeCut = request.ManagedResume.Cut
		if request.ManagedResume.RecoveryOperation != "" {
			native.RecoveryOperation = request.ManagedResume.RecoveryOperation
			native.RecoveryPredecessor = request.ManagedResume.Owner.InstanceID
		}
		native.UpdateOperationID = request.ManagedResume.NativeUpdateOperationID()
		native.AllowPrimarySelection = request.AllowPrimarySelection
		native.FixedPrimarySelection = request.FixedPrimarySelection
		native.GoalPolicyV1 = request.GoalPolicyV1
		native.Fork = request.Fork
		native.ForkRole, native.ForkRolePayload = request.ForkRole, forkPayload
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

func managedResumeBinding(scope WorkerScope, current workerBinding, projection ManagedResumeProjection) (workerBinding, error) {
	old, next := projection.Predecessor.Host, scope.Host
	oldDescriptor, nextDescriptor := old.Descriptor, next.Descriptor
	recovering := projection.RecoveryOperation != ""
	crossesApp := oldDescriptor.AppStorePath != nextDescriptor.AppStorePath
	if !projection.valid() || nextDescriptor.ReplacesRequestID != oldDescriptor.RequestID ||
		(recovering || projection.UpdateOperationID != "") != crossesApp || recovering && (next.BootID != old.BootID || next.InvocationID == old.InvocationID) ||
		oldDescriptor.InstanceID != nextDescriptor.InstanceID || oldDescriptor.InstanceID != filepath.Base(scope.InstanceDirectory) ||
		oldDescriptor.Workspace != nextDescriptor.Workspace || oldDescriptor.Slug != nextDescriptor.Slug ||
		oldDescriptor.Incarnation != nextDescriptor.Incarnation || oldDescriptor.BindingRevision != nextDescriptor.BindingRevision ||
		current.InstanceDirectory != scope.InstanceDirectory ||
		current.Executable != filepath.Join(nextDescriptor.AppStorePath, "bin", "snajpagent") {
		return workerBinding{}, ErrIdentity
	}
	// The host can replace an app only through its drained update admission.
	// Reopen the old Ready record under its own descriptor and executable.
	return workerBinding{Observation: old, InstanceDirectory: scope.InstanceDirectory,
		Executable: filepath.Join(oldDescriptor.AppStorePath, "bin", "snajpagent"), AuthDirectory: current.AuthDirectory,
		EnvironmentDigest: projection.Predecessor.EnvironmentDigest}, nil
}

func validateManagedResumePredecessor(request WorkerRequest, record workerAttempt) error {
	projection := request.ManagedResume
	stageRef := LeadStageRef
	if request.Member != "lead" {
		stageRef = MemberStageRef
	}
	ref, err := stageRef(projection.Predecessor.Host, record.Request)
	if err != nil || ref != projection.Predecessor.Worker || record.State != WorkerReady ||
		record.Owner != projection.Owner || record.Request.Member != request.Member ||
		!record.Request.managed() || record.Request.ManagedNewV1 != request.ManagedNewV1 ||
		record.Request.IRCStartupPeer != request.IRCStartupPeer || record.Request.HostContext != request.HostContext ||
		record.Request.HostContextSHA256 != request.HostContextSHA256 || record.Request.NativeTeamFallback != request.NativeTeamFallback ||
		record.Request.NativeDirect != request.NativeDirect || record.Request.PrimaryDaybreak != request.PrimaryDaybreak ||
		record.Request.ConfigDigest != request.ConfigDigest || record.Request.WorkingDirectory != request.WorkingDirectory ||
		record.Request.AddID != request.AddID || record.Request.MemberIncarnation != request.MemberIncarnation ||
		record.Request.HostToolSHA256 != request.HostToolSHA256 ||
		record.Request.IRCControl != request.IRCControl ||
		record.Request.AllowPrimarySelection != request.AllowPrimarySelection ||
		record.Request.FixedPrimarySelection != request.FixedPrimarySelection ||
		record.Request.GoalPolicyV1 != request.GoalPolicyV1 || record.Owner.SessionID != request.SessionID {
		return ErrWorkerHeld
	}
	return nil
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
	if request.NativeTeamFallback && !s.nativeTeamFallback ||
		request.FixedPrimarySelection && !s.fixedPrimarySelection ||
		request.NativeDirect && (!s.nativeDirect || request.HostContextSHA256 != "" && !s.nativeTeam) ||
		request.GoalPolicyV1 && request.HostContextSHA256 != "" && !s.nativeTeamGoals ||
		!request.ForkRole.IsZero() && (!s.nativeWholeFork || !s.managedSessionV1 ||
			request.HostContextSHA256 != "" && !s.nativeTeam) {
		return false
	}
	if !s.managedSessionV1 && (request.GoalPolicyV1 || request.NativeDirect || request.AllowPrimarySelection || !request.Fork.IsZero() ||
		request.AddID != "" || request.IRCControl || request.HostToolSHA256 != "" || request.HostContextSHA256 != "" || !request.ManagedResume.IsZero()) {
		return false
	}
	if request.managed() {
		return s.managedNew && s.AuthDirectory != "" &&
			s.Executable == filepath.Join(s.Host.Descriptor.AppStorePath, "bin", "snajpagent") &&
			s.Host.ControlGroup != "/" && validPath(s.Host.ControlGroup)
	}
	return !s.managedNew || request.Action != WorkerStart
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
	directory, err := s.logicalMemberDirectory(member)
	if err != nil {
		return "", err
	}
	for _, dir := range []string{s.InstanceDirectory, filepath.Dir(directory), directory} {
		if err := privateDirectory(dir); err != nil {
			return "", err
		}
	}
	return directory, nil
}

func (s WorkerScope) logicalMemberDirectory(member string) (string, error) {
	instance := s.InstanceDirectory
	if !memberName.MatchString(member) || !validPath(instance) || filepath.Base(instance) != s.Host.Descriptor.InstanceID ||
		filepath.Base(filepath.Dir(instance)) != "instances" {
		return "", ErrIdentity
	}
	return filepath.Join(instance, "members", member), nil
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

func (r WorkerRequest) managed() bool { return r.ManagedNewV1 != "" || r.IRCStartupPeer }

// ValidForkRole matches a fresh role commitment to its worker mode. It is
// independent of the exact staged bytes, which are checked before issue.
func (r WorkerRequest) ValidForkRole() bool {
	ref := r.ForkRole
	soloDirectIRC := r.NativeDirect && !r.NativeTeamFallback && r.Member == "lead" && !r.IRCStartupPeer &&
		r.HostContext == "" && r.HostContextSHA256 == ""
	if !ref.Valid() || ref.Address != r.Member || !r.Fork.IsZero() || !r.ManagedResume.IsZero() ||
		r.Action != WorkerStart || r.PreviousRequestID != "" || r.SessionID != "" || r.Name == "" ||
		r.AllowPrimarySelection || r.HostToolSHA256 != "" || !soloDirectIRC && r.IRCControl != (r.HostContextSHA256 != "") {
		return false
	}
	if r.Member == "lead" {
		return !r.IRCStartupPeer && r.ManagedNewV1 == ref.SHA256
	}
	return r.IRCStartupPeer && r.HostContextSHA256 != "" && r.ManagedNewV1 == "" && !r.GoalPolicyV1
}

func (r WorkerRequest) validate(workspace string) error {
	relative, pathErr := filepath.Rel(workspace, r.WorkingDirectory)
	if !idPattern.MatchString(r.ID) || !memberName.MatchString(r.Member) || !digestPattern.MatchString(r.ConfigDigest) ||
		!validPath(r.WorkingDirectory) || pathErr != nil || relative == ".." || strings.HasPrefix(relative, "../") {
		return ErrIdentity
	}
	managedResume := !r.ManagedResume.IsZero()
	managedFork := !r.Fork.IsZero()
	if r.ManagedResume.RecoveryOperation != "" && (!r.ManagedResume.valid() || r.HostContextSHA256 == "" || !r.IRCControl) {
		return ErrIdentity
	}
	if !r.ForkRole.IsZero() && !r.ValidForkRole() {
		return ErrIdentity
	}
	if r.managed() {
		if (!r.IRCStartupPeer && !digestPattern.MatchString(r.ManagedNewV1)) ||
			(managedResume && r.Action != WorkerResume || !managedResume && r.Action != WorkerStart) {
			return ErrIdentity
		}
	} else if managedResume {
		return ErrIdentity
	}
	if managedFork {
		digest, err := r.Fork.SHA256()
		if err != nil || digest != r.ManagedNewV1 || managedResume || r.AllowPrimarySelection ||
			r.Name == "" || r.SessionID != "" || r.PreviousRequestID != "" ||
			r.Fork.Goals != "" && !r.GoalPolicyV1 {
			return ErrIdentity
		}
	}
	if r.AllowPrimarySelection && r.ManagedNewV1 == "" {
		return ErrIdentity
	}
	if r.FixedPrimarySelection && (r.Member != "lead" || r.ManagedNewV1 == "" ||
		r.HostContextSHA256 == "" || !r.IRCControl || r.IRCStartupPeer ||
		r.AllowPrimarySelection || managedFork || !(r.NativeTeamFallback || r.NativeDirect)) {
		return ErrIdentity
	}
	if r.GoalPolicyV1 && (r.Member != "lead" || r.ManagedNewV1 == "") {
		return ErrIdentity
	}
	if r.PrimaryDaybreak && !r.NativeDirect ||
		r.NativeDirect && (!r.managed() || r.NativeTeamFallback || r.AllowPrimarySelection || r.HostToolSHA256 != "" || managedFork) {
		return ErrIdentity
	}
	if (r.HostContext != "" || r.HostContextSHA256 != "") && (!r.managed() || !r.IRCControl || managedFork ||
		r.AllowPrimarySelection || r.HostToolSHA256 != "" || !validTeamHostContext(r.HostContext, r.HostContextSHA256)) ||
		r.IRCStartupPeer && (r.Member == "lead" || r.ManagedNewV1 != "" || r.HostContextSHA256 == "") ||
		(r.Member != "lead" && !r.IRCStartupPeer && r.HostContextSHA256 != "") ||
		(r.NativeTeamFallback && r.HostContextSHA256 == "") ||
		(managedResume && (r.IRCStartupPeer != ownerlaunch.IsPeerResumeCut(r.ManagedResume.Cut) ||
			r.NativeDirect && r.HostContextSHA256 == "" && !ownerlaunch.ResumeCutHasAuthRevision(r.ManagedResume.Cut) ||
			r.HostContextSHA256 != "" && !ownerlaunch.MatchesNativeTeamResumeCut(r.ManagedResume.Cut, r.HostContextSHA256, r.IRCStartupPeer, r.NativeTeamFallback || r.NativeDirect))) {
		return ErrIdentity
	}
	if r.HostToolSHA256 != "" && (r.Member == "lead" || !digestPattern.MatchString(r.HostToolSHA256)) ||
		((r.HostToolSHA256 != "" || r.IRCControl) && (!r.managed() || managedFork)) {
		return ErrIdentity
	}
	if r.Member == "lead" {
		if r.AddID != "" || r.MemberIncarnation != "" {
			return ErrIdentity
		}
	} else if r.Action != WorkerStart && !managedResume || managedFork || r.AllowPrimarySelection ||
		managedResume && r.HostToolSHA256 == "" && !r.IRCStartupPeer ||
		!reservedMember(r.Member, r.AddID, r.MemberIncarnation) {
		return ErrIdentity
	}
	switch r.Action {
	case WorkerStart:
		if !managedResume && r.PreviousRequestID == "" && r.SessionID == "" && r.Name != "" && len(r.Name) <= 16384 &&
			utf8.ValidString(r.Name) && !strings.ContainsFunc(r.Name, unicode.IsControl) {
			return nil
		}
	case WorkerResume:
		if r.Name == "" && invocationPattern.MatchString(r.SessionID) && idPattern.MatchString(r.PreviousRequestID) &&
			r.PreviousRequestID != r.ID && (!managedResume || r.ManagedResume.valid() &&
			r.ManagedResume.Predecessor.Worker.Member == r.Member &&
			r.ManagedResume.Predecessor.Worker.AddID == r.AddID &&
			r.ManagedResume.Predecessor.Worker.MemberIncarnation == r.MemberIncarnation &&
			r.PreviousRequestID == r.ManagedResume.Predecessor.Worker.RequestID &&
			r.SessionID == r.ManagedResume.Owner.SessionID) {
			return nil
		}
	}
	return ErrIdentity
}

func sumHex(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}
