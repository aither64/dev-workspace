package piruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

type Host interface {
	Start(context.Context, RuntimeRef) (HostObservation, error)
	Inspect(context.Context, RuntimeRef) (HostObservation, error)
}
type Config struct {
	teamConflictPredecessorContract                         func(string) error
	inputRecoveryContract                                   func(string) (bool, error)
	teamConflictRecoveryContract                            func(string) (bool, error)
	teamConflictTerminalRefusalContract                     func(string) (bool, error)
	teamConflictTerminalProducerContract                    func(string) error
	UtilityAuthority                                        UtilityAuthority
	UtilityReadAuthority                                    UtilityReadAuthority
	AccountBindings                                         []AccountBinding
	DirectAccountBindings                                   []AccountBinding
	UserStateRoot, HostStateRoot, AuthDirectory, HostHelper string
	Host                                                    Host
	Dial                                                    func(context.Context, string) (net.Conn, error)
	retainPackage                                           func(context.Context, string, string) error
	verifyProcess                                           func(HostObservation) error
	verifyDrain                                             func(HostObservation) error
	validatePackage                                         func(string) error
	transcriptSnapshotContract                              func(string) (bool, error)
	inputDeliveryContract                                   func(string) (bool, error)
	conversationIdentityContract                            func(string) (bool, error)
	checkedInputContract                                    func(string) (bool, error)
	activityContract                                        func(string) (bool, error)
	forkContract                                            func(string) (bool, error)
}
type Manager struct{ config Config }

// ErrHostIntentAbsent is only the strict helper's exact unknown_request reply.
// General unavailability never establishes that an original start is unsent.
var ErrHostIntentAbsent = fmt.Errorf("Pi host intent absent: %w", ErrUnavailable)

type runtimeConfig struct {
	Schema                   int              `json:"schema"`
	Scope                    LaunchScope      `json:"scope"`
	InstanceID               string           `json:"instance_id"`
	RequestID                string           `json:"request_id"`
	Generation               string           `json:"generation"`
	LaunchDigest             string           `json:"launch_request_sha256"`
	UserStateRoot            string           `json:"user_state_root"`
	AuthDirectory            string           `json:"auth_directory"`
	AccountBindings          []AccountBinding `json:"account_bindings"`
	DirectSubscription       bool             `json:"direct_subscription,omitempty"`
	SubscriptionAccountProof string           `json:"subscription_account_proof,omitempty"`
}
type runtimeRecord struct {
	Schema                              int
	Start                               StartRequest
	Runtime                             RuntimeRef
	RuntimeConfigSHA256                 string
	Phase, HostStateRoot, AuthDirectory string
	AccountBindings                     []AccountBinding
}

func ownedDirectory(path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", ErrUnavailable
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0700 != 0700 {
		return "", ErrUnavailable
	}
	if err := syscall.Access(canonical, 7); err != nil {
		return "", err
	}
	return canonical, nil
}

func NewManager(config Config) (*Manager, error) {
	var err error
	if err := validateAccountBindings(config.AccountBindings); err != nil {
		return nil, err
	}
	config.AccountBindings = append([]AccountBinding{}, config.AccountBindings...)
	if len(config.DirectAccountBindings) != 0 {
		if validateAccountBindings(config.DirectAccountBindings) != nil {
			return nil, ErrUnavailable
		}
		config.DirectAccountBindings = append([]AccountBinding{}, config.DirectAccountBindings...)
	}
	if config.AuthDirectory, err = ownedDirectory(config.AuthDirectory); err != nil {
		return nil, fmt.Errorf("Pi auth directory unavailable: %w", err)
	}
	if config.UserStateRoot, err = ownedDirectory(config.UserStateRoot); err != nil {
		return nil, err
	}
	if config.HostStateRoot, err = ownedDirectory(config.HostStateRoot); err != nil {
		return nil, err
	}
	if strings.ContainsAny(config.HostStateRoot, " \t\n\r:%") {
		return nil, ErrScope
	}
	if strings.HasPrefix(config.AuthDirectory, config.UserStateRoot+"/pi-runtime/") || strings.HasPrefix(config.AuthDirectory, config.HostStateRoot+"/") {
		return nil, ErrScope
	}
	if config.Host == nil {
		path := config.HostHelper
		if path == "" {
			path = "/run/current-system/sw/bin/workspace-pi-host"
		}
		path, err = filepath.EvalSymlinks(path)
		if err != nil || !storeFile(path) || filepath.Base(path) != "workspace-pi-host" {
			return nil, ErrUnavailable
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || syscall.Access(path, 1) != nil {
			return nil, ErrUnavailable
		}
		config.Host = nativeHost{path: path}
	}
	if config.Dial == nil {
		config.Dial = func(ctx context.Context, path string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}
	}
	if config.verifyProcess == nil {
		config.verifyProcess = verifyProcess
	}
	if config.verifyDrain == nil {
		config.verifyDrain = verifyCurrentDrain
	}
	if config.validatePackage == nil {
		config.validatePackage = ValidatePackage
	}
	if config.inputDeliveryContract == nil {
		config.inputDeliveryContract = readInputDeliveryContract
	}
	if config.conversationIdentityContract == nil {
		config.conversationIdentityContract = readConversationIdentityContract
	}
	if config.checkedInputContract == nil {
		config.checkedInputContract = readCheckedInputContract
	}
	if config.transcriptSnapshotContract == nil {
		config.transcriptSnapshotContract = readTranscriptSnapshotContract
	}
	if config.forkContract == nil {
		config.forkContract = readForkContract
	}
	if config.activityContract == nil {
		config.activityContract = readActivityContract
	}
	if config.retainPackage == nil {
		config.retainPackage = func(ctx context.Context, root, app string) error {
			return exec.CommandContext(ctx, "nix-store", "--add-root", root, "--indirect", "--realise", app).Run()
		}
	}
	return &Manager{config: config}, nil
}

func stateDirectory(root string, ref agentbackend.SessionRef) (string, error) {
	if err := validateSession(ref); err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(ref.Workspace))
	return filepath.Join(root, "pi-runtime", hex.EncodeToString(digest[:]), ref.Slug, ref.Incarnation), nil
}

// SessionStateDirectory returns the validated owning root without creating it.
func SessionStateDirectory(root string, ref agentbackend.SessionRef) (string, error) {
	if !filepath.IsAbs(root) {
		return "", ErrScope
	}
	return stateDirectory(root, ref)
}
func (m *Manager) instance(ref RuntimeRef) string {
	return filepath.Join(m.config.HostStateRoot, "instances", ref.InstanceID)
}
func runtimeLock(directory string) (func(), error) {
	if err := makePrivateDirectory(directory); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(directory, "runtime.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, ErrHeld
	}
	return func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN); _ = file.Close() }, nil
}
func freezeBytes(path string, data []byte) error {
	old, err := readPrivateBytes(path, 65536)
	if err == nil {
		if string(old) != string(data) {
			return ErrConflict
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writePrivateBytes(path, data)
}

func (m *Manager) Ensure(ctx context.Context, start StartRequest) (RuntimeStatus, error) {
	directory, err := stateDirectory(m.config.UserStateRoot, start.Session)
	if err != nil {
		return RuntimeStatus{}, err
	}
	if !uuidPattern.MatchString(start.RequestID) || start.BindingRevision == 0 || !storePattern.MatchString(start.AppStorePath) || !filepath.IsAbs(start.ProfilePath) || start.ProfileGeneration == "" || (start.ReplacesRequestID != "" && !uuidPattern.MatchString(start.ReplacesRequestID)) {
		return RuntimeStatus{}, ErrScope
	}
	if err := m.checkSubscriptionExecution(start); err != nil {
		return RuntimeStatus{}, err
	}
	release, err := runtimeLock(directory)
	if err != nil {
		return RuntimeStatus{}, err
	}
	defer release()

	records, err := m.records(start.Session)
	var record runtimeRecord
	if err == nil {
		existing, exists := records.Requests[start.RequestID]
		if exists {
			if existing.Start != start {
				return RuntimeStatus{}, ErrConflict
			}
			if records.CurrentRequestID != start.RequestID {
				return m.Inspect(ctx, existing.Runtime)
			}
		} else if start.ReplacesRequestID == "" {
			return RuntimeStatus{}, ErrConflict
		}
		if start.ReplacesRequestID != "" {
			return m.prepareSuccessor(ctx, start, records)
		}
		record = existing
	}
	if err == nil {
		if record.Start != start {
			return RuntimeStatus{}, ErrConflict
		}
		if record.Phase != "preparing" {
			return m.Inspect(ctx, record.Runtime)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return RuntimeStatus{}, err
	} else {
		if start.ReplacesRequestID != "" {
			return RuntimeStatus{}, ErrScope
		}
		record, err = m.reserveRuntimeRecord(start, "")
		if err != nil {
			return RuntimeStatus{}, err
		}
		// Reserve the only instance/generation before preparation can be interrupted.
		if err := writePrivate(filepath.Join(directory, "runtime.json"), record); err != nil {
			return RuntimeStatus{}, err
		}
	}
	ref := record.Runtime
	instance := m.instance(ref)
	for _, name := range []string{"receipts", "tmp", "var-tmp", "requests/" + ref.RequestID} {
		if err := makePrivateDirectory(filepath.Join(instance, name)); err != nil {
			return RuntimeStatus{}, err
		}
	}
	lock, err := os.OpenFile(filepath.Join(instance, "launch.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return RuntimeStatus{}, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return RuntimeStatus{}, ErrHeld
	}
	launch := launchFor(start, ref)
	encoded, _ := json.Marshal(launch)
	encoded = append(encoded, '\n')
	_, digest, err := DecodeLaunch(encoded)
	if err != nil || digest != ref.Digest {
		return RuntimeStatus{}, ErrConflict
	}
	if err := freezeBytes(filepath.Join(instance, "launch.json"), encoded); err != nil {
		return RuntimeStatus{}, err
	}
	configBytes, _ := json.Marshal(m.runtimeConfiguration(launch, ref, record.Start))
	configBytes = append(configBytes, '\n')
	sum := sha256.Sum256(configBytes)
	if hex.EncodeToString(sum[:]) != record.RuntimeConfigSHA256 {
		return RuntimeStatus{}, ErrConflict
	}
	if err := freezeBytes(filepath.Join(instance, "requests", ref.RequestID, "runtime-config.json"), configBytes); err != nil {
		return RuntimeStatus{}, err
	}
	root := filepath.Join(instance, "package-root")
	if target, err := os.Readlink(root); err == nil {
		if target != start.AppStorePath {
			return RuntimeStatus{}, ErrConflict
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := os.Symlink(start.AppStorePath, root); err != nil {
			return RuntimeStatus{}, err
		}
	} else {
		return RuntimeStatus{}, err
	}
	folder, err := os.Open(instance)
	if err != nil {
		return RuntimeStatus{}, err
	}
	syncErr := folder.Sync()
	_ = folder.Close()
	if syncErr != nil {
		return RuntimeStatus{}, syncErr
	}
	if err := m.config.retainPackage(ctx, root, start.AppStorePath); err != nil {
		return RuntimeStatus{}, fmt.Errorf("retain Pi closure: %w", err)
	}
	record.Phase = "starting"
	if err := m.saveCurrentRecord(directory, record); err != nil {
		return RuntimeStatus{}, err
	}
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	observation, err := m.config.Host.Start(ctx, ref)
	status := RuntimeStatus{Runtime: ref, Phase: "unknown", Observation: observation, ObservedAt: time.Now().UTC()}
	if err != nil {
		return status, err
	}
	return m.inspectObservation(ctx, record, observation)
}
func launchFor(start StartRequest, ref RuntimeRef) LaunchRequest {
	return LaunchRequest{Schema: 1, HostContract: 1, Scope: LaunchScope{Workspace: start.Session.Workspace, Slug: start.Session.Slug, SessionIncarnation: start.Session.Incarnation, Backend: "pi", BackendContract: 1, BindingRevision: start.BindingRevision}, InstanceID: ref.InstanceID, RequestID: ref.RequestID, Generation: ref.Generation, AppStorePath: start.AppStorePath, ProfilePath: start.ProfilePath, ProfileGeneration: start.ProfileGeneration, ReplacesRequestID: start.ReplacesRequestID}
}
func (m *Manager) startAccountBindings(start StartRequest) []AccountBinding {
	if start.DirectSubscription {
		return m.config.DirectAccountBindings
	}
	return m.config.AccountBindings
}

func (m *Manager) runtimeConfiguration(launch LaunchRequest, ref RuntimeRef, start StartRequest) runtimeConfig {
	return runtimeConfig{Schema: 1, Scope: launch.Scope, InstanceID: ref.InstanceID, RequestID: ref.RequestID, Generation: ref.Generation, LaunchDigest: ref.Digest, UserStateRoot: m.config.UserStateRoot, AuthDirectory: m.config.AuthDirectory, AccountBindings: append([]AccountBinding{}, m.startAccountBindings(start)...), DirectSubscription: start.DirectSubscription, SubscriptionAccountProof: start.SubscriptionAccountProof}
}

func (m *Manager) Inspect(ctx context.Context, ref RuntimeRef) (RuntimeStatus, error) {
	record, current, err := m.recordFor(ref)
	if err != nil {
		return RuntimeStatus{}, err
	}
	return m.inspectRecord(ctx, record, current)
}

func (m *Manager) inspectRecord(ctx context.Context, record runtimeRecord, current bool) (RuntimeStatus, error) {
	ref := record.Runtime
	observation, err := m.config.Host.Inspect(ctx, ref)
	if err != nil {
		return RuntimeStatus{Runtime: ref, Phase: "unknown"}, err
	}
	if !current && observation.Outcome == "running" {
		return RuntimeStatus{Runtime: ref, Phase: "unknown", Observation: observation}, ErrHeld
	}
	return m.inspectObservation(ctx, record, observation)
}

// ResumeInitialStart is for the trusted original creation owner, after it has
// proved there is no native creation intent. Ensure and Inspect never resume.
func (m *Manager) ResumeInitialStart(ctx context.Context, start StartRequest) (RuntimeStatus, error) {
	if err := ctx.Err(); err != nil {
		return RuntimeStatus{}, err
	}
	if err := m.checkSubscriptionExecution(start); err != nil {
		return RuntimeStatus{}, err
	}
	// Do not create a missing namespace or reconstruct a lost reservation.
	if _, err := m.readSavedRuntimeRecord(ctx, start.Session); err != nil {
		return RuntimeStatus{}, err
	}
	directory, err := stateDirectory(m.config.UserStateRoot, start.Session)
	if err != nil {
		return RuntimeStatus{}, err
	}
	lockPath := filepath.Join(directory, "runtime.lock")
	canonical, err := filepath.EvalSymlinks(lockPath)
	if err != nil || canonical != lockPath {
		return RuntimeStatus{}, ErrHeld
	}
	info, err := os.Lstat(lockPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != 0 {
		return RuntimeStatus{}, ErrHeld
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Geteuid()) {
		return RuntimeStatus{}, ErrHeld
	}
	release, err := runtimeLock(directory)
	if err != nil {
		return RuntimeStatus{}, err
	}
	defer release()
	for _, path := range []string{directory, m.config.HostStateRoot} {
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil || canonical != path {
			return RuntimeStatus{}, ErrHeld
		}
	}
	records, err := m.records(start.Session)
	if err != nil {
		return RuntimeStatus{}, err
	}
	record := records.Requests[records.CurrentRequestID]
	if records.Schema != 1 || len(records.Requests) != 1 || record.Start != start || start.ReplacesRequestID != "" || start.BindingRevision != 1 || record.Phase != "starting" {
		return RuntimeStatus{}, ErrHeld
	}
	ref := record.Runtime
	instance := m.instance(ref)
	canonical, err = filepath.EvalSymlinks(instance)
	if err != nil || canonical != instance {
		return RuntimeStatus{}, ErrHeld
	}
	for _, path := range []string{filepath.Join(directory, "runtime.json"), filepath.Join(instance, "launch.json"), filepath.Join(instance, "requests", ref.RequestID, "runtime-config.json")} {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return RuntimeStatus{}, ErrHeld
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil || canonical != path {
			return RuntimeStatus{}, ErrHeld
		}
	}
	data, err := readPrivateBytes(filepath.Join(instance, "launch.json"), 65536)
	if err != nil {
		return RuntimeStatus{}, err
	}
	launch, digest, err := DecodeLaunch(data)
	if err != nil || digest != ref.Digest || launch != launchFor(start, ref) {
		return RuntimeStatus{}, ErrConflict
	}
	configuration, hash, err := readRuntimeConfiguration(filepath.Join(instance, "requests", ref.RequestID, "runtime-config.json"), launch, digest)
	if err != nil || hash != record.RuntimeConfigSHA256 || !equalJSON(configuration, m.runtimeConfiguration(launch, ref, record.Start)) {
		return RuntimeStatus{}, ErrConflict
	}
	target, err := os.Readlink(filepath.Join(instance, "package-root"))
	if err != nil || target != start.AppStorePath {
		return RuntimeStatus{}, ErrConflict
	}
	if err := m.config.validatePackage(start.AppStorePath); err != nil {
		return RuntimeStatus{}, err
	}
	if err := ctx.Err(); err != nil {
		return RuntimeStatus{}, err
	}
	observation, err := m.config.Host.Inspect(ctx, ref)
	if errors.Is(err, ErrHostIntentAbsent) && ctx.Err() == nil {
		// No launch.lock is held here: the helper owns its atomic intent check.
		observation, err = m.config.Host.Start(ctx, ref)
	}
	if err != nil {
		return RuntimeStatus{Runtime: ref, Phase: "unknown"}, err
	}
	return m.inspectObservation(ctx, record, observation)
}
func (m *Manager) inspectObservation(ctx context.Context, record runtimeRecord, observed HostObservation) (RuntimeStatus, error) {
	status := RuntimeStatus{Runtime: record.Runtime, Phase: "unknown", Observation: observed, ObservedAt: time.Now().UTC()}
	ref := record.Runtime
	if observed.LaunchRequest != launchFor(record.Start, ref) || observed.InstanceID != ref.InstanceID || observed.RequestID != ref.RequestID || observed.Digest != ref.Digest || observed.Generation != ref.Generation || observed.AppStorePath != record.Start.AppStorePath {
		return status, ErrScope
	}
	if observed.Outcome != "running" {
		status.Phase = observed.Outcome
		return status, nil
	}
	var handshake Handshake
	if err := m.callRaw(ctx, ref, "handshake", struct{}{}, &handshake); err != nil {
		status.Phase = "starting"
		// H0 can report running before this original supervisor binds its owned
		// socket. Only dial-stage absence/refusal is pending startup; a failed
		// connection, handshake or authority check remains an error.
		var dial *net.OpError
		if observed.Phase == "running" && !observed.StopRequested && observed.ErrorCode == "" && observed.ActiveState != "deactivating" &&
			ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) &&
			errors.As(err, &dial) && dial.Op == "dial" && dial.Net == "unix" &&
			(errors.Is(dial.Err, syscall.ENOENT) || errors.Is(dial.Err, syscall.ECONNREFUSED)) {
			return status, nil
		}
		return status, err
	}
	if handshake.RuntimeConfigSHA256 != record.RuntimeConfigSHA256 || !sameExecution(observed, handshake.HostObservation) {
		return status, ErrScope
	}
	if err := m.config.verifyProcess(observed); err != nil {
		return status, err
	}
	status.Phase = "ready"
	status.Handshake = &handshake
	return status, nil
}
func sameExecution(a, b HostObservation) bool {
	return a.Schema == 1 && b.Schema == 1 && a.HostContract == 1 && a.Scope == b.Scope && a.InstanceID == b.InstanceID && a.RequestID == b.RequestID && a.Digest == b.Digest && a.Generation == b.Generation && a.AppStorePath == b.AppStorePath && a.BootID != "" && a.BootID == b.BootID && a.InvocationID != "" && a.InvocationID == b.InvocationID && a.ControlGroup != "" && a.ControlGroup == b.ControlGroup && a.MainPID > 0 && a.MainPID == b.MainPID && a.PIDStart != "" && a.PIDStart == b.PIDStart && a.MountNamespace != "" && a.MountNamespace == b.MountNamespace && a.UserNamespace != "" && a.UserNamespace == b.UserNamespace
}

type nativeHost struct{ path string }

func (h nativeHost) request(ctx context.Context, verb string, ref RuntimeRef) (HostObservation, error) {
	cmd := exec.CommandContext(ctx, "/run/wrappers/bin/sudo", "-n", h.path, verb, "--instance", ref.InstanceID, "--request", ref.RequestID, "--digest", ref.Digest)
	output, err := cmd.Output()
	var exit *exec.ExitError
	var status *syscall.WaitStatus
	if errors.As(err, &exit) && exit.ProcessState != nil {
		if value, ok := exit.ProcessState.Sys().(syscall.WaitStatus); ok {
			status = &value
		}
	}
	return nativeHostOutput(verb, ref, ctx.Err(), output, err, status)
}

func nativeHostOutput(verb string, ref RuntimeRef, contextErr error, output []byte, commandErr error, status *syscall.WaitStatus) (HostObservation, error) {
	var result HostObservation
	if commandErr != nil {
		if verb == "inspect" {
			response, code := hostInspectRejection(ref, output, contextErr, status)
			emitRuntimeUnavailable(hostInspectUnavailableLine(ref, contextErr, commandErr, status) +
				" host_response=" + response + " host_code=" + code)
			if response == "controller_rejected" && code == "unknown_request" &&
				!errors.Is(commandErr, context.Canceled) && !errors.Is(commandErr, context.DeadlineExceeded) {
				return result, ErrHostIntentAbsent
			}
		}
		return result, ErrUnavailable
	}
	if err := strictDecode(output, &result, recordLimit); err != nil {
		return result, err
	}
	return result, nil
}

// Only classify already-returned stdout from an uncanceled exit1. These private
// envelopes identify a lossy helper boundary, not a particular HTTP call or cause.
func hostInspectRejection(ref RuntimeRef, output []byte, contextErr error, status *syscall.WaitStatus) (string, string) {
	if contextErr != nil || status == nil || !status.Exited() || status.ExitStatus() != 1 {
		return "not_applicable", "none"
	}
	if len(output) == 0 {
		return "absent", "none"
	}
	if len(output) > 4096 {
		return "unrecognized", "none"
	}
	var controller struct {
		Schema     int     `json:"schema"`
		Outcome    string  `json:"outcome"`
		ErrorCode  *string `json:"error_code"`
		InstanceID string  `json:"instance_id"`
		RequestID  string  `json:"request_id"`
	}
	if strictDecode(output, &controller, 4096) == nil && controller.Schema == 1 && controller.Outcome == "rejected" && controller.ErrorCode != nil &&
		uuidPattern.MatchString(controller.InstanceID) && uuidPattern.MatchString(controller.RequestID) &&
		controller.InstanceID == ref.InstanceID && controller.RequestID == ref.RequestID {
		code := "unclassified"
		switch *controller.ErrorCode {
		case "instance_busy", "invalid_ownership", "missing_input", "noncanonical_path", "missing_path",
			"invalid_path", "invalid_string", "invalid_fields", "input_too_large", "invalid_utf8",
			"invalid_json", "duplicate_json_key", "invalid_receipt_ownership", "invalid_receipt",
			"unknown_request", "noncurrent_request", "request_digest_mismatch", "request_id_mismatch",
			"unsupported_request", "invalid_scope", "invalid_store_root", "instance_mismatch",
			"invalid_verb", "unexpected_stop_fence":
			code = *controller.ErrorCode
		}
		return "controller_rejected", code
	}
	var cli struct {
		Schema    int    `json:"schema"`
		Outcome   string `json:"outcome"`
		ErrorCode string `json:"error_code"`
	}
	if strictDecode(output, &cli, 4096) == nil && cli.Schema == 1 && cli.Outcome == "rejected" && cli.ErrorCode == "invalid_host_request" {
		return "cli_rejected", "invalid_host_request"
	}
	return "unrecognized", "none"
}

func (h nativeHost) Start(ctx context.Context, ref RuntimeRef) (HostObservation, error) {
	return h.request(ctx, "start", ref)
}
func (h nativeHost) Inspect(ctx context.Context, ref RuntimeRef) (HostObservation, error) {
	return h.request(ctx, "inspect", ref)
}

func equalJSON(a, b any) bool { return reflect.DeepEqual(a, b) }

// ReadStart is observational. It never repairs missing state or consults native
// execution/default selection to reconstruct the original request.
func (m *Manager) ReadStart(ctx context.Context, ref agentbackend.SessionRef) (StartRequest, error) {
	record, err := m.readSavedRuntimeRecord(ctx, ref)
	if err != nil {
		return StartRequest{}, err
	}
	return record.Start, nil
}

func diagnosticUUID(value string) string {
	if len(value) == 36 && uuidPattern.MatchString(value) {
		return value
	}
	return "invalid"
}

func hostInspectUnavailableLine(ref RuntimeRef, contextErr, commandErr error, status *syscall.WaitStatus) string {
	contextClass := "none"
	if errors.Is(contextErr, context.Canceled) {
		contextClass = "canceled"
	} else if errors.Is(contextErr, context.DeadlineExceeded) {
		contextClass = "deadline"
	}
	processClass, detail := "start_or_io", ""
	switch {
	case status != nil && status.Signaled():
		processClass, detail = "signal", fmt.Sprintf(" signal=%d", status.Signal())
	case status != nil && status.Exited():
		processClass, detail = "exit", fmt.Sprintf(" exit=%d", status.ExitStatus())
	case errors.Is(commandErr, context.Canceled) || errors.Is(commandErr, context.DeadlineExceeded):
		processClass = "context"
	}
	return fmt.Sprintf("pi_runtime_unavailable stage=host_inspect_command instance=%s request=%s context=%s process=%s%s", diagnosticUUID(ref.InstanceID), diagnosticUUID(ref.RequestID), contextClass, processClass, detail)
}

func emitRuntimeUnavailable(line string) {
	// Diagnostics are best effort; even a failing writer must preserve refusal.
	defer func() { _ = recover() }()
	_ = log.Output(2, line)
}
