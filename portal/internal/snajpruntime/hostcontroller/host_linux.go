package hostcontroller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

const (
	replyLimit = 4096
	// HelperTimeout bounds one installed helper exchange. Callers that join a
	// start and its immediate passive observation use the same outer budget.
	HelperTimeout = 25 * time.Second
	defaultStore  = "/nix/store"
)

var (
	helperPathPattern = regexp.MustCompile(`^/nix/store/[a-z0-9]{32}-[^/]+/bin/workspace-snajpagent-host$`)
	invocationPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	codePattern       = regexp.MustCompile(`^[a-z][a-z0-9_]{0,80}$`)
)

type Outcome string

const (
	Starting Outcome = "starting"
	Running  Outcome = "running"
	Stopped  Outcome = "stopped"
	Unknown  Outcome = "unknown"
	Rejected Outcome = "rejected"
)

// InvocationRef names an exact observed host invocation. It does not grant
// permission to stop it.
type InvocationRef struct {
	RequestRef
	BootID       string
	InvocationID string
	ControlGroup string
}

func (r InvocationRef) valid() bool {
	return r.RequestRef.valid() && uuidPattern.MatchString(r.BootID) &&
		invocationPattern.MatchString(r.InvocationID) && r.InvocationID != "00000000000000000000000000000000" &&
		r.ControlGroup == "/system.slice/workspace-snajpagent-session@"+r.InstanceID+".service"
}

// HostObservation describes systemd's disclosed state for the request.
// Running is a host observation. It conveys no application readiness.
type HostObservation struct {
	InvocationRef
	Outcome   Outcome
	MainPID   int
	ErrorCode string
}

// ColdObservation proves the current host request is from an earlier boot and
// its unit is now empty. Predecessor comes from the caller's saved Ready
// custody. InvocationRecorded says whether the host ledger also proved that
// invocation and cgroup. ColdObservation carries no drain or worker proof.
type ColdObservation struct {
	Predecessor        InvocationRef
	CurrentBootID      string
	InvocationRecorded bool
}

type helperRunner func(context.Context, string, []string) ([]byte, int, error)

type Controller struct {
	stateRoot      string
	storeDir       string
	helper         string
	recoveryHelper string
	recoveryRun    helperRunner
	run            helperRunner

	admitStart func(context.Context) error
}

// New uses a trusted configured layout and exact installed helper path. No
// command or filesystem mutation occurs until an explicit operation.
func New(stateRoot, helperPath string) (*Controller, error) {
	if !cleanAbsolute(stateRoot) || stateRoot == "/" || !cleanAbsolute(helperPath) || !helperPathPattern.MatchString(helperPath) {
		return nil, fmt.Errorf("%w: invalid host controller configuration", ErrIdentity)
	}
	return &Controller{stateRoot: stateRoot, storeDir: defaultStore, helper: helperPath, run: runInstalledHelper}, nil
}

// WithStartAdmission returns an attempt-local copy for the caller's locked
// New operation. The callback runs immediately before the host Start runner
// and the v1 worker Start write. The caller retains its locks through each
// reply.
func (c *Controller) WithStartAdmission(check func(context.Context) error) (*Controller, error) {
	if c == nil || check == nil {
		return nil, ErrIdentity
	}
	bound := *c
	bound.admitStart = check
	return &bound, nil
}

func (c *Controller) checkStartAdmission(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.admitStart != nil {
		if err := c.admitStart(ctx); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Start requests the same already-staged host request. A successor needs a
// fresh exact stopped-predecessor observation. Host-side admission remains
// authoritative. Errors after invoking the helper leave the effect unknown.
func (c *Controller) Start(ctx context.Context, d supervisor.Descriptor, ref RequestRef, predecessor *InvocationRef) (HostObservation, error) {
	if err := ctx.Err(); err != nil {
		return HostObservation{}, err
	}
	if err := c.ValidateRequest(d, ref); err != nil {
		return HostObservation{}, err
	}
	if d.ReplacesRequestID != "" {
		if predecessor == nil || !predecessor.valid() || predecessor.InstanceID != ref.InstanceID ||
			predecessor.RequestID != d.ReplacesRequestID {
			return HostObservation{}, fmt.Errorf("%w: invalid predecessor reference", ErrIdentity)
		}
		old, err := c.Inspect(ctx, predecessor.RequestRef)
		if err != nil {
			return HostObservation{}, err
		}
		if old.Outcome != Stopped || old.InvocationRef != *predecessor {
			return HostObservation{}, fmt.Errorf("%w: predecessor drain unproved", ErrUnavailable)
		}
	} else if predecessor != nil {
		return HostObservation{}, fmt.Errorf("%w: unexpected predecessor reference", ErrIdentity)
	}
	return c.request(ctx, "start", ref, nil)
}

// Inspect reads only the installed helper's observation. It never writes
// local launch state or follows an absent request with Start.
func (c *Controller) Inspect(ctx context.Context, ref RequestRef) (HostObservation, error) {
	return c.request(ctx, "inspect", ref, nil)
}

// InspectCurrent verifies the exact current host invocation without creating
// a drain receipt. A historical Inspect result cannot substitute for this check.
func (c *Controller) InspectCurrent(ctx context.Context, ref InvocationRef) (HostObservation, error) {
	if !ref.valid() {
		return HostObservation{}, fmt.Errorf("%w: invalid current inspection reference", ErrIdentity)
	}
	result, err := c.request(ctx, "inspect-current", ref.RequestRef, &ref)
	if err != nil {
		return HostObservation{}, err
	}
	if result.Outcome != Running && result.Outcome != Stopped {
		return result, fmt.Errorf("%w: current host invocation unproved", ErrUnavailable)
	}
	if result.InvocationRef != ref {
		return HostObservation{}, fmt.Errorf("%w: current inspection result differs from the requested invocation", ErrUnavailable)
	}
	return result, nil
}

// InspectCold checks for a boot change and absence of the current request's
// systemd invocation. The caller must independently verify its saved Ready.
func (c *Controller) InspectCold(ctx context.Context, old InvocationRef) (ColdObservation, error) {
	if !old.valid() {
		return ColdObservation{}, fmt.Errorf("%w: invalid cold predecessor reference", ErrIdentity)
	}
	output, exitCode, err := c.exchange(ctx, hostArgs("inspect-cold", old.RequestRef, &old))
	if err != nil {
		return ColdObservation{}, err
	}
	var ref InvocationRef
	var currentBoot, outcome string
	var schema int
	fields := map[string]any{
		"schema": &schema, "instance_id": &ref.InstanceID, "request_id": &ref.RequestID,
		"digest": &ref.Digest, "outcome": &outcome, "boot_id": &ref.BootID,
		"invocation_id": &ref.InvocationID, "control_group": &ref.ControlGroup, "current_boot_id": &currentBoot,
	}
	if exitCode != 0 || len(output) > replyLimit || !utf8.Valid(output) ||
		decodeExactFields(output, fields) != nil || schema != 1 || outcome != "cold" ||
		ref.RequestRef != old.RequestRef || ref.BootID != old.BootID ||
		!uuidPattern.MatchString(currentBoot) || currentBoot == old.BootID {
		return ColdObservation{}, ErrUnavailable
	}
	_, invocationOmitted := fields["invocation_id"]
	_, groupOmitted := fields["control_group"]
	if invocationOmitted != groupOmitted || (!invocationOmitted && ref != old) {
		return ColdObservation{}, ErrUnavailable
	}
	return ColdObservation{Predecessor: old, CurrentBootID: currentBoot, InvocationRecorded: !invocationOmitted}, nil
}

// StartCold requests the staged same-package successor. The caller must
// durably record HostIssued before calling and reconcile uncertainty through
// Inspect of the same request. The helper rechecks the cold boundary under its
// exclusive lock before issue.
func (c *Controller) StartCold(ctx context.Context, d supervisor.Descriptor, ref RequestRef, cold ColdObservation) (HostObservation, error) {
	if err := ctx.Err(); err != nil {
		return HostObservation{}, err
	}
	old := cold.Predecessor
	if !old.valid() || old.InstanceID != ref.InstanceID || old.RequestID != d.ReplacesRequestID ||
		!uuidPattern.MatchString(cold.CurrentBootID) || cold.CurrentBootID == old.BootID {
		return HostObservation{}, fmt.Errorf("%w: invalid cold predecessor reference", ErrIdentity)
	}
	if err := c.ValidateRequest(d, ref); err != nil {
		return HostObservation{}, err
	}
	args := append(hostArgs("start-cold", ref, &old),
		"--predecessor-request", old.RequestID, "--predecessor-digest", old.Digest, "--current-boot-id", cold.CurrentBootID)
	attempt := *c
	attempt.admitStart = func(ctx context.Context) error {
		return c.prepareColdStart(ctx, cold)
	}
	output, exitCode, err := attempt.exchange(ctx, args)
	if err != nil {
		return HostObservation{}, err
	}
	reply, err := decodeHostReply(output, exitCode, ref)
	if err != nil {
		return HostObservation{}, err
	}
	if (reply.BootID != "" && reply.BootID != cold.CurrentBootID) || reply.InvocationID == old.InvocationID {
		return HostObservation{}, ErrUnavailable
	}
	return reply, nil
}

// Stop first compares the exact invocation against a fresh host observation,
// then submits the helper's conditional stop. Even a stopped observation can
// need the exact stop replay to persist the host drain receipt.
func (c *Controller) Stop(ctx context.Context, ref InvocationRef) (HostObservation, error) {
	if !ref.valid() {
		return HostObservation{}, fmt.Errorf("%w: invalid stop reference", ErrIdentity)
	}
	current, err := c.Inspect(ctx, ref.RequestRef)
	if err != nil {
		return HostObservation{}, err
	}
	if current.Outcome == Unknown || current.Outcome == Rejected {
		return current, fmt.Errorf("%w: exact stop target unproved", ErrUnavailable)
	}
	if current.InvocationRef != ref {
		return HostObservation{}, fmt.Errorf("%w: stop reference differs from observed invocation", ErrIdentity)
	}
	result, err := c.request(ctx, "stop", ref.RequestRef, &ref)
	if err == nil && result.Outcome != Rejected && result.InvocationRef != ref {
		return HostObservation{}, fmt.Errorf("%w: stop result has no matching invocation", ErrUnavailable)
	}
	return result, err
}

func (c *Controller) request(ctx context.Context, verb string, ref RequestRef, exact *InvocationRef) (HostObservation, error) {
	if !ref.valid() {
		return HostObservation{}, fmt.Errorf("%w: invalid host request reference", ErrIdentity)
	}
	output, exitCode, err := c.exchange(ctx, hostArgs(verb, ref, exact))
	if err != nil {
		return HostObservation{}, err
	}
	return decodeHostReply(output, exitCode, ref)
}

func hostArgs(verb string, ref RequestRef, exact *InvocationRef) []string {
	args := []string{verb, "--instance", ref.InstanceID, "--request", ref.RequestID, "--digest", ref.Digest}
	if exact != nil {
		args = append(args, "--boot-id", exact.BootID, "--invocation-id", exact.InvocationID)
	}
	return args
}

func (c *Controller) exchange(ctx context.Context, args []string) ([]byte, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, HelperTimeout)
	defer cancel()
	if args[0] == "start" || args[0] == "start-cold" || args[0] == "start-update" {
		if err := c.checkStartAdmission(ctx); err != nil {
			return nil, 0, err
		}
	}
	var output []byte
	var exitCode int
	var err error
	if args[0] == "start-update" {
		output, exitCode, err = c.runRecoveryHelper(ctx, args)
	} else {
		output, exitCode, err = c.run(ctx, c.helper, args)
	}
	if ctx.Err() != nil {
		return nil, 0, errors.Join(ErrUnavailable, ctx.Err())
	}
	if err != nil {
		return nil, 0, ErrUnavailable
	}
	return output, exitCode, nil
}

func decodeHostReply(data []byte, exitCode int, expected RequestRef) (HostObservation, error) {
	var reply HostObservation
	var schema int
	fields := map[string]any{
		"schema": &schema, "instance_id": &reply.InstanceID, "request_id": &reply.RequestID,
		"digest": &reply.Digest, "outcome": &reply.Outcome, "boot_id": &reply.BootID,
		"invocation_id": &reply.InvocationID, "control_group": &reply.ControlGroup,
		"main_pid": &reply.MainPID, "error_code": &reply.ErrorCode,
	}
	if len(data) > replyLimit || !utf8.Valid(data) || decodeExactFields(data, fields) != nil ||
		schema != 1 || reply.RequestRef != expected {
		return HostObservation{}, ErrUnavailable
	}
	hasBoot := reply.BootID != ""
	hasInvocation := reply.InvocationID != "" || reply.ControlGroup != ""
	if (hasBoot && !uuidPattern.MatchString(reply.BootID)) || (hasInvocation && !reply.InvocationRef.valid()) ||
		(reply.ErrorCode != "" && !codePattern.MatchString(reply.ErrorCode)) || reply.MainPID < 0 {
		return HostObservation{}, ErrUnavailable
	}
	switch reply.Outcome {
	case Rejected:
		if exitCode != 1 || reply.ErrorCode == "" || hasBoot || hasInvocation || reply.MainPID != 0 {
			return HostObservation{}, ErrUnavailable
		}
	case Running, Stopped:
		if exitCode != 0 || !reply.InvocationRef.valid() || reply.ErrorCode != "" ||
			(reply.Outcome == Running) != (reply.MainPID > 0) {
			return HostObservation{}, ErrUnavailable
		}
	case Starting, Unknown:
		if exitCode != 0 || reply.MainPID != 0 || (reply.Outcome == Starting && (!hasBoot || reply.ErrorCode != "")) {
			return HostObservation{}, ErrUnavailable
		}
	default:
		return HostObservation{}, ErrUnavailable
	}
	return reply, nil
}

func decodeExactFields(data []byte, fields map[string]any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return ErrUnavailable
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, isString := token.(string)
		field, found := fields[key]
		if err != nil || !isString || !found {
			return ErrUnavailable
		}
		delete(fields, key)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil || bytes.Equal(value, []byte("null")) || json.Unmarshal(value, field) != nil {
			return ErrUnavailable
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return ErrUnavailable
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ErrUnavailable
	}
	return nil
}

type boundedOutput struct {
	buffer   bytes.Buffer
	overflow bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	n := min(len(p), replyLimit-b.buffer.Len())
	_, _ = b.buffer.Write(p[:n])
	b.overflow = b.overflow || n != len(p)
	return len(p), nil
}

func runInstalledHelper(ctx context.Context, helper string, args []string) ([]byte, int, error) {
	cmd := exec.CommandContext(ctx, "/run/wrappers/bin/sudo", append([]string{"-n", "--", helper}, args...)...)
	cmd.WaitDelay = time.Second
	output := &boundedOutput{}
	cmd.Stdout = output
	err := cmd.Run()
	if output.overflow {
		return nil, -1, ErrUnavailable
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return output.buffer.Bytes(), 0, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return output.buffer.Bytes(), 1, nil
	default:
		return nil, -1, ErrUnavailable
	}
}

// AuthenticatedPeer is the handshake caller's independently obtained kernel
// credentials and live process-start tick. No self-reported peer data belongs
// here.
type AuthenticatedPeer struct {
	UID      uint32
	PID      int
	PIDStart string
}

// VerifyReady compares an authenticated passive supervisor reply with a
// freshly inspected invocation and the admitted launch descriptor. The caller
// owns socket authentication, process observation, and effect admission.
func (c *Controller) VerifyReady(d supervisor.Descriptor, fresh HostObservation, reply supervisor.Observation, peer AuthenticatedPeer, workspaceUID uint32) error {
	_, ref, err := c.descriptorBytes(d)
	if err != nil {
		return err
	}
	start, err := strconv.ParseUint(peer.PIDStart, 10, 64)
	if err != nil || start == 0 || strconv.FormatUint(start, 10) != peer.PIDStart ||
		workspaceUID == 0 || peer.UID != workspaceUID || peer.PID <= 0 ||
		fresh.Outcome != Running || !fresh.InvocationRef.valid() || fresh.RequestRef != ref ||
		reply.Version != 1 || reply.Descriptor != d || reply.Digest != ref.Digest ||
		reply.BootID != fresh.BootID || reply.InvocationID != fresh.InvocationID || reply.ControlGroup != fresh.ControlGroup ||
		reply.PID != peer.PID || reply.PID != fresh.MainPID || reply.PIDStart != peer.PIDStart {
		return fmt.Errorf("%w: supervisor readiness evidence", ErrIdentity)
	}
	return nil
}
