// Package sessionlaunch continues the portal's admitted lead-only creation.
// The caller owns authorization and holds transition SH, creation EX, and
// runtime EX across each explicit continuation or publication.
package sessionlaunch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

var (
	ErrConflict = errors.New("snajpagent creation identity differs")
	ErrHeld     = errors.New("snajpagent creation is held")
	uuid        = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	hex32       = regexp.MustCompile(`^[0-9a-f]{32}$`)
	hex64       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

const snajpagent agentbackend.Kind = "snajpagent"

// Spec is the immutable projection of the caller's verified accepted receipt.
// The caller provisions the exact private layout and verifies the registered
// package root before continuing. This projection carries no input contents.
type Spec struct {
	Descriptor         supervisor.Descriptor    `json:"descriptor"`
	Worker             supervisor.WorkerRequest `json:"worker"`
	ReceiptID          string                   `json:"receipt_id"`
	LeadIncarnation    string                   `json:"lead_incarnation"`
	InitialOperationID string                   `json:"initial_operation_id"`
	InstanceDirectory  string                   `json:"instance_directory"`
	PackageRoot        string                   `json:"package_root"`
	WorkspaceUID       uint32                   `json:"workspace_uid"`
}

// Host is implemented by the committed hostcontroller.
type Host interface {
	Prepare(supervisor.Descriptor, string) (hostcontroller.RequestRef, error)
	ValidateRequest(supervisor.Descriptor, hostcontroller.RequestRef) error
	Start(context.Context, supervisor.Descriptor, hostcontroller.RequestRef, *hostcontroller.InvocationRef) (hostcontroller.HostObservation, error)
	Inspect(context.Context, hostcontroller.RequestRef) (hostcontroller.HostObservation, error)
	ObserveReady(context.Context, supervisor.Descriptor, hostcontroller.HostObservation, string, uint32) (supervisor.Observation, error)
}

type initialSupervisorObserver interface {
	ObserveInitialReady(context.Context, supervisor.Descriptor, hostcontroller.HostObservation, string, uint32) (supervisor.Observation, error)
}

type newSupervisorObserver interface {
	ObserveNewReady(context.Context, supervisor.Descriptor, hostcontroller.HostObservation, string, uint32) (supervisor.Observation, error)
}

// Worker is the composed supervisor client. Its implementation stages the
// approved record and authenticates exchanges at the connected Unix peer.
type Worker interface {
	StageWorker(supervisor.Observation, supervisor.WorkerRequest) (supervisor.WorkerRequestRef, error)
	ExchangeWorker(context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32, supervisor.WorkerOperation, supervisor.WorkerRequestRef) (supervisor.WorkerWireReply, error)
}

type Controller struct {
	Bindings       session.BackendBindingStore
	Admit          session.SnajpagentBindingAdmission
	Host           Host
	Worker         Worker
	ResumeTeam     *ManagedResumeTeamAdmission
	ResumeArchive  ResumeArchiveReader
	ResumeCold     ResumeColdReader
	ResumeRecovery ResumeRecoveryReader
	// VerifyRecovery joins a resolved recovery arm to independently retained
	// handback evidence. Held transfer callers prove their separate custody.
	VerifyRecovery func(context.Context, ManagedRecoveryResumeSource, ManagedResumeRecord) error
	// BindRecoveryObservation checks and binds the inspected same-boot host
	// to the current synchronous borrower before any native worker exchange.
	BindRecoveryObservation func(context.Context, supervisor.Observation) error
	ResumeUpdate            ResumeUpdateReader

	retiredContinuation string

	// Installed managed New sets this from trusted composition. Continue
	// then requires one installed host controller for both ports.
	RequireInstalledStartAdmission bool
	WholeTeamForkHost              *WholeTeamForkHostAdmission
}

// WholeTeamForkHostAdmission preserves the locked source through original
// host dispatch. The live proof runs before the issue checkpoint. The final
// installed admission releases the source dependency for subsequent effects.
type WholeTeamForkHostAdmission struct {
	CheckSource   func(context.Context) error
	StartAdmitted func()
}

const wholeTeamForkSourceIssueTimeout = 60 * time.Second

type Phase string

const (
	Accepted     Phase = "accepted"
	HostIssued   Phase = "host-issued"
	HostRunning  Phase = "host-running"
	HostReady    Phase = "host-ready"
	WorkerIssued Phase = "worker-issued"
	LeadProved   Phase = "lead-proved"
	InputProved  Phase = "input-proved"
	ForkProved   Phase = "fork-proved"
	Ready        Phase = "ready"
)

// Progress is retained creation evidence. Runtime liveness and effect
// authority require their own verification.
type Progress struct {
	Phase    Phase
	Binding  session.BackendBinding
	Host     hostcontroller.RequestRef
	Worker   supervisor.WorkerRequestRef
	Lead     ownerlaunch.Owner
	Observed supervisor.Observation
	Input    sessionview.Receipt
}

// OriginalWorkerPreflight identifies a retained phase and, when issued, the
// exact inspected worker. It supplies the target for a separate live owner
// connection and does not authorize an effect.
type OriginalWorkerPreflight struct {
	Phase      Phase
	Running    hostcontroller.HostObservation
	Supervisor supervisor.Observation
	Worker     supervisor.WorkerRequestRef
	Owner      ownerlaunch.Owner
}

// InitialInputRef is the exact proof request for the admitted initial input.
// Owner.InstanceID is the native owner generation.
type InitialInputRef struct {
	OperationID  string
	Conversation agentbackend.ConversationRef
	Owner        ownerlaunch.Owner
}

// VerifyInitialInput reads the verified native receipt for the exact accepted
// input, payload and owner. It must not submit or retry the input.
type VerifyInitialInput func(context.Context, InitialInputRef) (sessionview.Receipt, error)

// ForkRef is the exact child and immutable inherited seed that a passive
// protected read must prove after launch. Verification never resends creation.
type ForkRef struct {
	OperationID  string
	Conversation agentbackend.ConversationRef
	Owner        ownerlaunch.Owner
	Seed         ownerlaunch.ForkSeed
	ForkRole     ownerlaunch.ForkRoleRef
}

type VerifyFork func(context.Context, ForkRef) error

func (s Spec) sessionRef() agentbackend.SessionRef {
	d := s.Descriptor
	return agentbackend.SessionRef{Workspace: d.Workspace, Slug: d.Slug, Incarnation: d.Incarnation}
}

func (s Spec) reservation() session.BackendBinding {
	d := s.Descriptor
	return session.BackendBinding{
		Schema: 1, Backend: snajpagent, BackendContract: 1, Workspace: d.Workspace, Slug: d.Slug,
		SessionIncarnation: d.Incarnation, CreationReceiptID: s.ReceiptID, Revision: 1, State: "creating",
		Conversations: []session.BackendConversation{{Address: "lead", Incarnation: s.LeadIncarnation, State: "creating"}},
	}
}

func (s Spec) validate(workspace string) error {
	d, w := s.Descriptor, s.Worker
	relative, err := filepath.Rel(workspace, w.WorkingDirectory)
	if d.Schema != 1 || d.Workspace != workspace || !absolute(workspace) || !session.ValidSlug(d.Slug) ||
		!hex64.MatchString(d.Incarnation) || d.BindingRevision != 1 || !uuid.MatchString(d.InstanceID) ||
		!uuid.MatchString(d.RequestID) || d.ReplacesRequestID != "" || !absolute(d.AppStorePath) ||
		!hex64.MatchString(s.ReceiptID) || !hex64.MatchString(s.LeadIncarnation) ||
		!hex32.MatchString(s.InitialOperationID) || s.WorkspaceUID == 0 ||
		!absolute(s.InstanceDirectory) || filepath.Base(s.InstanceDirectory) != d.InstanceID ||
		filepath.Base(filepath.Dir(s.InstanceDirectory)) != "instances" ||
		s.PackageRoot != filepath.Join(s.InstanceDirectory, "requests", d.RequestID, "package-root") ||
		w.Member != "lead" || !uuid.MatchString(w.ID) || w.Action != supervisor.WorkerStart ||
		!absolute(w.WorkingDirectory) || err != nil || relative == ".." || strings.HasPrefix(relative, "../") ||
		!hex64.MatchString(w.ConfigDigest) || w.Name == "" || len(w.Name) > 16384 ||
		!utf8.ValidString(w.Name) || strings.ContainsFunc(w.Name, unicode.IsControl) ||
		w.SessionID != "" || w.PreviousRequestID != "" ||
		(w.AllowPrimarySelection && w.ManagedNewV1 == "") ||
		(w.FixedPrimarySelection && (w.ManagedNewV1 == "" || w.AllowPrimarySelection ||
			w.HostContextSHA256 == "" || !w.IRCControl || w.IRCStartupPeer || !w.Fork.IsZero() ||
			!(w.NativeTeamFallback || w.NativeDirect))) ||
		(w.PrimaryDaybreak && !w.NativeDirect) ||
		(w.NativeDirect && (w.ManagedNewV1 == "" || w.NativeTeamFallback || w.AllowPrimarySelection || w.HostToolSHA256 != "" || !w.Fork.IsZero())) ||
		(w.GoalPolicyV1 && (w.Member != "lead" || w.ManagedNewV1 == "")) ||
		(w.ManagedNewV1 != "" && (!hex64.MatchString(w.ManagedNewV1) || w.AddID != "" || w.MemberIncarnation != "")) {
		return ErrConflict
	}
	if !w.ForkRole.IsZero() {
		if !w.ValidForkRole() || w.ForkRole.Operation != s.InitialOperationID {
			return ErrConflict
		}
	} else if !w.Fork.IsZero() {
		digest, err := w.Fork.SHA256()
		if err != nil || digest != w.ManagedNewV1 || s.InitialOperationID != w.Fork.Operation ||
			w.AllowPrimarySelection || w.Fork.Child == w.Fork.Source || w.Fork.Goals != "" && !w.GoalPolicyV1 {
			return ErrConflict
		}
	}
	return nil
}

func (s Spec) isFork() bool { return !s.Worker.Fork.IsZero() || !s.Worker.ForkRole.IsZero() }

func (s Spec) isWholeTeamFork() bool {
	return !s.Worker.ForkRole.IsZero() && s.Worker.HostContextSHA256 != ""
}

func absolute(path string) bool {
	return len(path) <= 4096 && filepath.IsAbs(path) && filepath.Clean(path) == path &&
		utf8.ValidString(path) && !strings.ContainsFunc(path, unicode.IsControl)
}

func (c *Controller) admission(ctx context.Context, spec Spec) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := spec.validate(c.Bindings.Workspace); err != nil {
		return err
	}
	if c.Admit == nil {
		return ErrHeld
	}
	return c.Admit(ctx, spec.sessionRef(), spec.ReceiptID)
}

// Inspect reads only the stored continuation and retained binding. It does not
// reserve a session, call an effect, or infer readiness from a pending phase.
func (c *Controller) Inspect(spec Spec) (Progress, error) {
	record, err := c.load(spec)
	if err != nil {
		return Progress{}, err
	}
	binding, err := c.retainedBinding(spec, record)
	if err != nil {
		return Progress{}, err
	}
	return record.progress(binding), nil
}

// InspectWholeTeamForkHost observes a possibly issued host under the caller's
// destination locks. It cannot checkpoint the observation or start a lead.
func (c *Controller) InspectWholeTeamForkHost(ctx context.Context, spec Spec) error {
	if c.Host == nil || !spec.isWholeTeamFork() {
		return ErrHeld
	}
	if err := c.admission(ctx, spec); err != nil {
		return err
	}
	record, err := c.load(spec)
	if err != nil {
		return err
	}
	if record.Phase != HostIssued && record.Phase != HostRunning && record.Phase != HostReady {
		return ErrHeld
	}
	if _, err := c.retainedBinding(spec, record); err != nil {
		return err
	}
	if _, err := c.inspectOriginalHost(ctx, record); err != nil {
		return err
	}
	return c.admission(ctx, spec)
}

// PreflightOriginalWorker reads an admitted, unissued-input continuation
// while the caller retains transition and destination locks. A zero result
// with nil error means both continuation and binding are absent. An earlier
// phase returns only its name. A possible worker requires the original
// managed launch and its exact, freshly inspected Ready receipt.
func (c *Controller) PreflightOriginalWorker(ctx context.Context, spec Spec, admit ReadAdmission) (OriginalWorkerPreflight, error) {
	var zero OriginalWorkerPreflight
	if admit == nil {
		return zero, ErrHeld
	}
	path, err := c.continuationPath(spec)
	if err != nil {
		return zero, err
	}
	accepted := spec.creationRef()
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := admit(ctx, accepted); err != nil {
			return fmt.Errorf("%w: read admission: %w", ErrHeld, err)
		}
		return ctx.Err()
	}
	if err := check(); err != nil {
		return zero, err
	}

	record, err := readContinuation(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := c.checkContinuationAbsence(spec, path); err != nil {
			return zero, err
		}
		return zero, check()
	}
	if err != nil {
		return zero, fmt.Errorf("%w: prior continuation: %w", ErrHeld, err)
	}
	if err := record.validate(spec); err != nil {
		return zero, err
	}
	if _, err := c.retainedBinding(spec, record); err != nil {
		return zero, fmt.Errorf("%w: prior continuation binding: %w", ErrHeld, err)
	}
	if err := check(); err != nil {
		return zero, err
	}
	if record.Worker == nil {
		return OriginalWorkerPreflight{Phase: record.Phase}, nil
	}
	if record.Phase == InputProved || record.Phase == ForkProved || spec.Worker.ManagedNewV1 == "" || c.Host == nil || c.Worker == nil {
		return zero, ErrHeld
	}

	fresh, err := c.inspectOriginalHost(ctx, record)
	if err != nil {
		return zero, fmt.Errorf("%w: original host inspection: %w", ErrHeld, err)
	}
	if err := check(); err != nil {
		return zero, err
	}
	ready, err := c.observeOriginalSupervisor(ctx, record, fresh, false)
	if err != nil {
		return zero, err
	}
	if err := check(); err != nil {
		return zero, err
	}
	owner, err := c.exchangeOriginalLead(ctx, record, fresh, ready, supervisor.WorkerWireInspect)
	if err != nil {
		return zero, err
	}
	if err := check(); err != nil {
		return zero, err
	}
	return OriginalWorkerPreflight{Phase: record.Phase, Running: fresh, Supervisor: ready, Worker: *record.Worker, Owner: owner}, nil
}

// Continue stages or reconciles one host launch and one lead launch. After an
// issued checkpoint, only exact observation can advance that attempt. The
// native ID is pinned while the session binding remains creating.
func (c *Controller) Continue(ctx context.Context, spec Spec) (result Progress, err error) {
	if c.Host == nil || c.Worker == nil {
		return Progress{}, ErrHeld
	}
	if gate := c.WholeTeamForkHost; gate != nil && (!c.RequireInstalledStartAdmission ||
		!spec.isWholeTeamFork() || gate.CheckSource == nil || gate.StartAdmitted == nil) {
		return Progress{}, ErrHeld
	}
	if err := c.admission(ctx, spec); err != nil {
		return Progress{}, err
	}
	if c.RequireInstalledStartAdmission {
		bound, err := c.bindInstalledStartAdmission(spec)
		if err != nil {
			return Progress{}, err
		}
		c = bound
	}
	record, err := c.load(spec)
	if errors.Is(err, os.ErrNotExist) {
		record, err = c.begin(spec)
	}
	if err != nil {
		return Progress{}, err
	}
	snapshot, err := c.bindingSnapshot(ctx, spec, record)
	if err != nil {
		return Progress{}, err
	}
	binding := snapshot.Binding()
	defer func() { result = record.progress(binding) }()

	fresh, ready, err := c.continueHost(ctx, record)
	if err != nil {
		return Progress{}, err
	}
	owner, err := c.continueLead(ctx, record, fresh, ready)
	if err != nil {
		return Progress{}, err
	}
	if binding.Revision == 1 {
		next := boundLead(spec, owner)
		updated, err := c.Bindings.CompareAndSwapSnajpagent(ctx, snapshot, next, c.Admit)
		if err != nil {
			return Progress{}, err
		}
		binding = updated.Binding()
	}
	return Progress{}, nil
}

func (c *Controller) bindInstalledStartAdmission(spec Spec) (*Controller, error) {
	host, hostOK := c.Host.(*hostcontroller.Controller)
	worker, workerOK := c.Worker.(*hostcontroller.Controller)
	if !hostOK || !workerOK || host == nil || host != worker {
		return nil, ErrHeld
	}
	admit := func(ctx context.Context) error { return c.admission(ctx, spec) }
	bound, err := host.WithStartAdmission(admit)
	if err != nil {
		return nil, err
	}
	attempt := *c
	attempt.Host, attempt.Worker = bound, bound
	if gate := c.WholeTeamForkHost; gate != nil {
		attempt.Host, err = host.WithStartAdmission(func(ctx context.Context) error {
			if err := admit(ctx); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			gate.StartAdmitted()
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return &attempt, nil
}

// PublishReady is the explicit ready boundary. It accepts a verifier for the
// original operation and exact bound owner, and never sends input itself.
func (c *Controller) PublishReady(ctx context.Context, spec Spec, verify VerifyInitialInput) (result Progress, err error) {
	if verify == nil || spec.isFork() {
		return Progress{}, ErrHeld
	}
	return c.publishReady(ctx, spec, InputProved, func(ctx context.Context, ref ForkRef) (*sessionview.Receipt, error) {
		proof, err := verify(ctx, InitialInputRef{OperationID: ref.OperationID, Conversation: ref.Conversation, Owner: ref.Owner})
		if err != nil {
			return nil, fmt.Errorf("%w: initial input admission: %w", ErrHeld, err)
		}
		if !inputMatches(proof, spec.InitialOperationID) {
			return nil, fmt.Errorf("%w: exact committed initial input unproved", ErrHeld)
		}
		return &proof, nil
	})
}

// PublishForkReady proves the inert inherited seed after the one durable child
// launch. It never submits input and is safe to repeat after a lost reply.
func (c *Controller) PublishForkReady(ctx context.Context, spec Spec, verify VerifyFork) (Progress, error) {
	if verify == nil || !spec.isFork() {
		return Progress{}, ErrHeld
	}
	return c.publishReady(ctx, spec, ForkProved, func(ctx context.Context, ref ForkRef) (*sessionview.Receipt, error) {
		if err := verify(ctx, ref); err != nil {
			return nil, fmt.Errorf("%w: inherited Fork admission: %w", ErrHeld, err)
		}
		return nil, nil
	})
}

func (c *Controller) publishReady(ctx context.Context, spec Spec, proved Phase,
	verify func(context.Context, ForkRef) (*sessionview.Receipt, error),
) (result Progress, err error) {
	if c.Host == nil || c.Worker == nil || verify == nil || proved != InputProved && proved != ForkProved {
		return Progress{}, ErrHeld
	}
	if err := c.admission(ctx, spec); err != nil {
		return Progress{}, err
	}
	record, err := c.load(spec)
	if err != nil {
		return Progress{}, err
	}
	if record.Phase != LeadProved && record.Phase != proved {
		return Progress{}, ErrHeld
	}
	snapshot, err := c.bindingSnapshot(ctx, spec, record)
	if err != nil {
		return Progress{}, err
	}
	binding := snapshot.Binding()
	defer func() { result = record.progress(binding) }()
	if binding.Revision < 2 {
		return Progress{}, ErrHeld
	}

	fresh, ready, err := c.continueHost(ctx, record)
	if err != nil {
		return Progress{}, err
	}
	owner, err := c.continueLead(ctx, record, fresh, ready)
	if err != nil {
		return Progress{}, err
	}
	if record.Phase == LeadProved {
		if err := c.admission(ctx, spec); err != nil {
			return Progress{}, err
		}
		ref := ForkRef{OperationID: spec.InitialOperationID, Owner: owner, Seed: spec.Worker.Fork,
			ForkRole: spec.Worker.ForkRole, Conversation: agentbackend.ConversationRef{
				Session: spec.sessionRef(), Backend: snajpagent, Member: "lead", Incarnation: spec.LeadIncarnation, NativeID: owner.SessionID,
			}}
		proof, err := verify(ctx, ref)
		if err != nil {
			return Progress{}, err
		}
		if !ref.ForkRole.IsZero() {
			if err := c.admission(ctx, spec); err != nil {
				return Progress{}, err
			}
		}
		if err := c.checkpoint(record, func(next *continuation) {
			next.Phase, next.Input = proved, proof
		}); err != nil {
			return Progress{}, err
		}
	}
	if binding.Revision == 2 {
		updated, err := c.Bindings.CompareAndSwapSnajpagent(ctx, snapshot, readyBinding(spec, owner), c.Admit)
		if err != nil {
			return Progress{}, err
		}
		binding = updated.Binding()
	}
	return Progress{}, nil
}

func (c *Controller) continueHost(ctx context.Context, record *continuation) (hostcontroller.HostObservation, supervisor.Observation, error) {
	s := record.Spec
	var fresh hostcontroller.HostObservation
	var err error
	checkpointCtx := ctx
	inspectedStarting := false
	freshInstalled := record.Phase == Accepted && c.RequireInstalledStartAdmission && s.Worker.ManagedNewV1 != ""
	if record.Phase == Accepted {
		if err := c.admission(ctx, s); err != nil {
			return fresh, supervisor.Observation{}, err
		}
		var ref hostcontroller.RequestRef
		ref, err = c.Host.Prepare(s.Descriptor, s.PackageRoot)
		if err != nil {
			return fresh, supervisor.Observation{}, err
		}
		if !hostRefMatches(ref, s.Descriptor) {
			return fresh, supervisor.Observation{}, ErrConflict
		}
		if gate := c.WholeTeamForkHost; gate != nil {
			if err := c.Host.ValidateRequest(s.Descriptor, ref); err != nil {
				return fresh, supervisor.Observation{}, err
			}
			checkCtx, cancel := context.WithTimeout(ctx, wholeTeamForkSourceIssueTimeout)
			err := errors.Join(gate.CheckSource(checkCtx), checkCtx.Err())
			cancel()
			if err != nil {
				return fresh, supervisor.Observation{}, err
			}
		}
		if err := c.admission(ctx, s); err != nil {
			return fresh, supervisor.Observation{}, err
		}
		if err := c.checkpoint(record, func(next *continuation) {
			next.Phase, next.Host = HostIssued, &ref
		}); err != nil {
			return fresh, supervisor.Observation{}, err
		}
		if err := c.admission(ctx, s); err != nil {
			return fresh, supervisor.Observation{}, err
		}
		startCtx := ctx
		if freshInstalled {
			var cancel context.CancelFunc
			startCtx, cancel = context.WithTimeout(ctx, hostcontroller.HelperTimeout)
			defer cancel()
		}
		fresh, err = c.Host.Start(startCtx, s.Descriptor, ref, nil)
		if err == nil && freshInstalled && startingMatches(fresh, ref) {
			inspectedStarting = true
			checkpointCtx = startCtx
			fresh, err = c.inspectStartingHost(startCtx, record, fresh)
		}
		err = checkOriginalHost(record, fresh, err)
		if err == nil && inspectedStarting {
			if err = startCtx.Err(); err != nil {
				return fresh, supervisor.Observation{}, err
			}
		}
	} else {
		fresh, err = c.inspectOriginalHost(ctx, record)
	}
	if err != nil {
		return fresh, supervisor.Observation{}, err
	}
	if record.Phase == HostIssued {
		if inspectedStarting {
			if err := checkpointCtx.Err(); err != nil {
				return fresh, supervisor.Observation{}, err
			}
		}
		if err := c.admission(checkpointCtx, s); err != nil {
			return fresh, supervisor.Observation{}, err
		}
		if inspectedStarting {
			if err := checkpointCtx.Err(); err != nil {
				return fresh, supervisor.Observation{}, err
			}
		}
		if err := c.checkpoint(record, func(next *continuation) {
			next.Phase, next.Running = HostRunning, &fresh
		}); err != nil {
			return fresh, supervisor.Observation{}, err
		}
	}
	ready, err := c.observeOriginalSupervisor(ctx, record, fresh, freshInstalled)
	if err != nil {
		return fresh, ready, err
	}
	if record.Phase == HostRunning {
		if err := c.admission(ctx, s); err != nil {
			return fresh, ready, err
		}
		if freshInstalled {
			if err := ctx.Err(); err != nil {
				return fresh, ready, err
			}
		}
		err = c.checkpoint(record, func(next *continuation) {
			next.Phase, next.Supervisor = HostReady, &ready
		})
	}
	return fresh, ready, err
}

func (c *Controller) inspectOriginalHost(ctx context.Context, record *continuation) (hostcontroller.HostObservation, error) {
	if err := c.Host.ValidateRequest(record.Spec.Descriptor, *record.Host); err != nil {
		return hostcontroller.HostObservation{}, err
	}
	fresh, err := c.Host.Inspect(ctx, *record.Host)
	return fresh, checkOriginalHost(record, fresh, err)
}

func (c *Controller) inspectStartingHost(ctx context.Context, record *continuation, starting hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
	if err := ctx.Err(); err != nil {
		return starting, err
	}
	if err := c.Host.ValidateRequest(record.Spec.Descriptor, *record.Host); err != nil {
		return starting, err
	}
	if err := c.admission(ctx, record.Spec); err != nil {
		return starting, err
	}
	if err := ctx.Err(); err != nil {
		return starting, err
	}
	fresh, err := c.Host.Inspect(ctx, *record.Host)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fresh, ctxErr
	}
	if err == nil && fresh.Outcome == hostcontroller.Running && !runningFollowsStarting(starting, fresh) {
		return fresh, ErrConflict
	}
	return fresh, err
}

func checkOriginalHost(record *continuation, fresh hostcontroller.HostObservation, err error) error {
	if err != nil {
		return fmt.Errorf("%w: host invocation: %w", ErrHeld, err)
	}
	if fresh.RequestRef != *record.Host {
		return ErrConflict
	}
	if fresh.Outcome != hostcontroller.Running {
		return fmt.Errorf("%w: host invocation not running", ErrHeld)
	}
	if !runningMatches(fresh, *record.Host) || (record.Running != nil && *record.Running != fresh) {
		return ErrConflict
	}
	return nil
}

func (c *Controller) observeOriginalSupervisor(ctx context.Context, record *continuation, fresh hostcontroller.HostObservation, freshInstalled bool) (supervisor.Observation, error) {
	s := record.Spec
	observe := c.Host.ObserveReady
	switch {
	case freshInstalled && !s.isFork():
		initial, ok := c.Host.(newSupervisorObserver)
		if !ok {
			return supervisor.Observation{}, ErrHeld
		}
		observe = initial.ObserveNewReady
	case freshInstalled:
		initial, ok := c.Host.(initialSupervisorObserver)
		if !ok {
			return supervisor.Observation{}, ErrHeld
		}
		observe = initial.ObserveInitialReady
	}
	ready, err := observe(ctx, s.Descriptor, fresh, filepath.Join(s.InstanceDirectory, "control.sock"), s.WorkspaceUID)
	if err != nil {
		return ready, fmt.Errorf("%w: supervisor readiness: %w", ErrHeld, err)
	}
	if !supervisorMatches(ready, *record.Host, s.Descriptor) || ready.BootID != fresh.BootID ||
		ready.InvocationID != fresh.InvocationID || ready.ControlGroup != fresh.ControlGroup || ready.PID != fresh.MainPID ||
		(record.Supervisor != nil && ready != *record.Supervisor) {
		return ready, ErrConflict
	}
	return ready, nil
}

func (c *Controller) continueLead(ctx context.Context, record *continuation, fresh hostcontroller.HostObservation, ready supervisor.Observation) (ownerlaunch.Owner, error) {
	s := record.Spec
	op := supervisor.WorkerWireInspect
	if record.Phase == HostReady {
		if err := c.admission(ctx, s); err != nil {
			return ownerlaunch.Owner{}, err
		}
		ref, err := c.Worker.StageWorker(ready, s.Worker)
		if err != nil {
			return ownerlaunch.Owner{}, err
		}
		expected, err := supervisor.LeadStageRef(ready, s.Worker)
		if err != nil || ref != expected {
			return ownerlaunch.Owner{}, ErrConflict
		}
		if err := c.admission(ctx, s); err != nil {
			return ownerlaunch.Owner{}, err
		}
		if err := c.checkpoint(record, func(next *continuation) {
			next.Phase, next.Worker = WorkerIssued, &ref
		}); err != nil {
			return ownerlaunch.Owner{}, err
		}
		if err := c.admission(ctx, s); err != nil {
			return ownerlaunch.Owner{}, err
		}
		op = supervisor.WorkerWireStart
	}
	owner, err := c.exchangeOriginalLead(ctx, record, fresh, ready, op)
	if err != nil {
		return owner, err
	}
	if record.Phase == WorkerIssued {
		if err := c.admission(ctx, s); err != nil {
			return ownerlaunch.Owner{}, err
		}
		err = c.checkpoint(record, func(next *continuation) {
			next.Phase, next.Owner = LeadProved, &owner
		})
	}
	return owner, err
}

func (c *Controller) exchangeOriginalLead(ctx context.Context, record *continuation, fresh hostcontroller.HostObservation, ready supervisor.Observation, op supervisor.WorkerOperation) (ownerlaunch.Owner, error) {
	reply, err := c.Worker.ExchangeWorker(ctx, fresh, ready, record.Spec.WorkspaceUID, op, *record.Worker)
	if err != nil {
		return ownerlaunch.Owner{}, fmt.Errorf("%w: lead operation: %w", ErrHeld, err)
	}
	if reply.Request != (supervisor.WorkerWireRequest{
		Version: supervisor.WorkerWireVersion, Operation: op, Host: ready.WorkerHost(), Worker: *record.Worker,
	}) {
		return ownerlaunch.Owner{}, ErrConflict
	}
	if reply.Outcome != supervisor.WorkerFound || reply.Receipt == nil || reply.Receipt.State != supervisor.WorkerReady {
		return ownerlaunch.Owner{}, fmt.Errorf("%w: exact lead receipt not ready", ErrHeld)
	}
	owner := reply.Receipt.Owner
	if reply.Receipt.RequestID != record.Worker.RequestID || reply.Receipt.PreviousOwner != (ownerlaunch.Owner{}) ||
		(!record.Spec.Worker.ForkRole.IsZero() && owner.SessionID != record.Spec.Worker.ForkRole.Child) ||
		!ownerMatches(owner, ready) || (record.Owner != nil && *record.Owner != owner) {
		return ownerlaunch.Owner{}, ErrConflict
	}
	return owner, nil
}

func (c *Controller) retainedBinding(spec Spec, record *continuation) (session.BackendBinding, error) {
	binding, err := c.Bindings.LoadRetained(spec.Descriptor.Slug)
	if errors.Is(err, agentbackend.ErrNotBound) && record.Phase == Accepted {
		return session.BackendBinding{}, nil
	}
	if err != nil {
		return session.BackendBinding{}, err
	}
	return binding, record.checkBinding(binding)
}

func (c *Controller) bindingSnapshot(ctx context.Context, spec Spec, record *continuation) (session.SnajpagentBindingSnapshot, error) {
	if _, err := c.retainedBinding(spec, record); err != nil {
		return session.SnajpagentBindingSnapshot{}, err
	}
	snapshot, err := c.Bindings.ReserveSnajpagent(ctx, spec.reservation(), c.Admit)
	if err != nil {
		return snapshot, err
	}
	return snapshot, record.checkBinding(snapshot.Binding())
}

func boundLead(spec Spec, owner ownerlaunch.Owner) session.BackendBinding {
	binding := spec.reservation()
	binding.Revision = 2
	binding.Conversations[0].NativeID = owner.SessionID
	return binding
}

func readyBinding(spec Spec, owner ownerlaunch.Owner) session.BackendBinding {
	binding := boundLead(spec, owner)
	binding.Revision, binding.State, binding.Conversations[0].State = 3, "ready", "ready"
	return binding
}

func (r continuation) checkBinding(binding session.BackendBinding) error {
	if r.Phase != InputProved && r.Phase != ForkProved && reflect.DeepEqual(binding, r.Spec.reservation()) {
		return nil
	}
	if r.Owner != nil && reflect.DeepEqual(binding, boundLead(r.Spec, *r.Owner)) {
		return nil
	}
	if (r.Phase == InputProved || r.Phase == ForkProved) && reflect.DeepEqual(binding, readyBinding(r.Spec, *r.Owner)) {
		return nil
	}
	return ErrConflict
}

func hostRefMatches(ref hostcontroller.RequestRef, d supervisor.Descriptor) bool {
	return ref.InstanceID == d.InstanceID && ref.RequestID == d.RequestID && hex64.MatchString(ref.Digest)
}

func runningMatches(fresh hostcontroller.HostObservation, ref hostcontroller.RequestRef) bool {
	return fresh.Outcome == hostcontroller.Running && fresh.ErrorCode == "" && fresh.RequestRef == ref &&
		uuid.MatchString(fresh.BootID) && hex32.MatchString(fresh.InvocationID) &&
		strings.Trim(fresh.InvocationID, "0") != "" && fresh.MainPID > 0 &&
		fresh.ControlGroup == "/system.slice/workspace-snajpagent-session@"+ref.InstanceID+".service"
}

func startingMatches(fresh hostcontroller.HostObservation, ref hostcontroller.RequestRef) bool {
	if fresh.Outcome != hostcontroller.Starting || fresh.RequestRef != ref || fresh.ErrorCode != "" ||
		fresh.MainPID != 0 || !uuid.MatchString(fresh.BootID) {
		return false
	}
	hasInvocation := fresh.InvocationID != "" || fresh.ControlGroup != ""
	return !hasInvocation || (hex32.MatchString(fresh.InvocationID) && strings.Trim(fresh.InvocationID, "0") != "" &&
		fresh.ControlGroup == "/system.slice/workspace-snajpagent-session@"+ref.InstanceID+".service")
}

func runningFollowsStarting(starting, running hostcontroller.HostObservation) bool {
	if starting.BootID != running.BootID {
		return false
	}
	return starting.InvocationID == "" ||
		(starting.InvocationID == running.InvocationID && starting.ControlGroup == running.ControlGroup)
}

func supervisorMatches(o supervisor.Observation, ref hostcontroller.RequestRef, d supervisor.Descriptor) bool {
	ticks, err := strconv.ParseUint(o.PIDStart, 10, 64)
	return o.Version == 1 && o.Descriptor == d && o.Digest == ref.Digest && uuid.MatchString(o.BootID) &&
		hex32.MatchString(o.InvocationID) && strings.Trim(o.InvocationID, "0") != "" && o.PID > 0 &&
		o.ControlGroup == "/system.slice/workspace-snajpagent-session@"+d.InstanceID+".service" &&
		err == nil && ticks > 0 && strconv.FormatUint(ticks, 10) == o.PIDStart
}

func ownerMatches(owner ownerlaunch.Owner, ready supervisor.Observation) bool {
	return hex32.MatchString(owner.SessionID) && hex32.MatchString(owner.InstanceID) &&
		owner.BootID == ready.BootID && owner.PID > 0 && owner.StartTicks > 0
}

func inputMatches(receipt sessionview.Receipt, operationID string) bool {
	return receipt.RequestID == operationID && receipt.Status == sessionview.Committed && receipt.Sequence > 0 &&
		receipt.Event == "input_received"
}
