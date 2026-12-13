//go:build linux

package sessionlaunch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// ManagedResumeSpec is one archived lifecycle operation's exact successor.
// Spec retains the original creation identity while replacing only the host
// request and worker launch. The archive caller owns stopped-file admission.
type ManagedResumeSpec struct {
	OperationID string               `json:"operation_id"`
	Spec        Spec                 `json:"spec"`
	Cohort      *ManagedResumeCohort `json:"cohort,omitempty"`
}

type managedResumeContinuation struct {
	Request    ManagedResumeSpec               `json:"request"`
	Phase      Phase                           `json:"phase"`
	Host       *hostcontroller.RequestRef      `json:"host,omitempty"`
	Running    *hostcontroller.HostObservation `json:"running,omitempty"`
	Supervisor *supervisor.Observation         `json:"supervisor,omitempty"`
	Worker     *supervisor.WorkerRequestRef    `json:"worker,omitempty"`
	Owner      *ownerlaunch.Owner              `json:"owner,omitempty"`
	Members    []managedResumeMember           `json:"members,omitempty"`
}

// ManagedResumeProgress is the durable successor request and its last
// checkpoint. It grants no host, worker or stopped-journal operation.
type ManagedResumeProgress struct {
	Request    ManagedResumeSpec
	Phase      Phase
	Supervisor supervisor.Observation
	Worker     supervisor.WorkerRequestRef
	Owner      ownerlaunch.Owner
	Members    []supervisor.WorkerRequestRef
}

func (r ManagedResumeSpec) validateIdentity(original Spec, predecessor LeadCustody) error {
	next, old := r.Spec, original
	d, prior := next.Descriptor, old.Descriptor
	w, oldWorker := next.Worker, old.Worker
	projection := w.ManagedResume
	if !hex64.MatchString(r.OperationID) || predecessor.Spec != old || predecessor.Phase != InputProved ||
		predecessor.Input.RequestID != old.InitialOperationID ||
		d.Schema != 1 || d.Workspace != prior.Workspace || d.Slug != prior.Slug || d.Incarnation != prior.Incarnation ||
		d.BindingRevision != prior.BindingRevision || d.InstanceID != prior.InstanceID || d.RequestID == prior.RequestID ||
		d.ReplacesRequestID != prior.RequestID || d.AppStorePath != prior.AppStorePath ||
		next.ReceiptID != old.ReceiptID || next.LeadIncarnation != old.LeadIncarnation ||
		next.InitialOperationID != old.InitialOperationID || next.InstanceDirectory != old.InstanceDirectory ||
		next.PackageRoot != filepath.Join(next.InstanceDirectory, "requests", d.RequestID, "package-root") ||
		next.WorkspaceUID != old.WorkspaceUID || w.Member != "lead" || !uuid.MatchString(w.ID) ||
		w.Action != supervisor.WorkerResume || w.Name != "" || w.SessionID != predecessor.Owner.SessionID ||
		w.PreviousRequestID != oldWorker.ID || w.WorkingDirectory != oldWorker.WorkingDirectory ||
		w.ConfigDigest != oldWorker.ConfigDigest || w.ManagedNewV1 == "" || w.ManagedNewV1 != oldWorker.ManagedNewV1 ||
		w.IRCControl != oldWorker.IRCControl ||
		w.AllowPrimarySelection != oldWorker.AllowPrimarySelection ||
		w.GoalPolicyV1 != oldWorker.GoalPolicyV1 || projection.IsZero() ||
		projection.Predecessor.Host != predecessor.Supervisor || projection.Predecessor.Worker != predecessor.Worker ||
		projection.Owner != predecessor.Owner {
		return ErrConflict
	}
	return nil
}

func (r ManagedResumeSpec) validate(original Spec, predecessor LeadCustody) error {
	if err := r.validateIdentity(original, predecessor); err != nil {
		return err
	}
	ready, err := json.Marshal(predecessor)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(ready)
	if r.Spec.Worker.ManagedResume.ReadySHA256 != hex.EncodeToString(digest[:]) {
		return ErrConflict
	}
	return r.verifyCohortBinding(predecessor.Binding)
}

func (r managedResumeContinuation) validate(original continuation) error {
	if err := r.Request.validateIdentity(original.Spec, original.custody()); err != nil {
		return err
	}
	var host, running, ready, worker, owner bool
	switch r.Phase {
	case Ready:
		if r.Request.Cohort == nil || len(r.Members) != len(r.Request.Cohort.Members) {
			return ErrConflict
		}
		fallthrough
	case LeadProved:
		owner = true
		fallthrough
	case WorkerIssued:
		worker = true
		fallthrough
	case HostReady:
		ready = true
		fallthrough
	case HostRunning:
		running = true
		fallthrough
	case HostIssued:
		host = true
	case Accepted:
	default:
		return ErrConflict
	}
	if (r.Host != nil) != host || (r.Running != nil) != running || (r.Supervisor != nil) != ready ||
		(r.Worker != nil) != worker || (r.Owner != nil) != owner {
		return ErrConflict
	}
	spec := r.Request.Spec
	if host && !hostRefMatches(*r.Host, spec.Descriptor) ||
		running && !runningMatches(*r.Running, *r.Host) ||
		ready && (!supervisorMatches(*r.Supervisor, *r.Host, spec.Descriptor) ||
			r.Supervisor.BootID != r.Running.BootID || r.Supervisor.InvocationID != r.Running.InvocationID ||
			r.Supervisor.PID != r.Running.MainPID) ||
		owner && (!ownerMatches(*r.Owner, *r.Supervisor) || r.Owner.SessionID != original.Owner.SessionID ||
			r.Owner.InstanceID == original.Owner.InstanceID) {
		return ErrConflict
	}
	if worker {
		expected, err := supervisor.LeadStageRef(*r.Supervisor, spec.Worker)
		if err != nil || *r.Worker != expected {
			return ErrConflict
		}
	}
	return r.validateMembers(original)
}

// InspectManagedResume passively reads an already reserved successor. The
// caller keeps the original creation admission and lifecycle locks held.
func (c *Controller) InspectManagedResume(ctx context.Context, predecessor LeadCustody,
	operationID string,
) (ManagedResumeProgress, bool, error) {
	var zero ManagedResumeProgress
	if predecessor.Phase != InputProved || !hex64.MatchString(operationID) {
		return zero, false, ErrConflict
	}
	if err := c.admission(ctx, predecessor.Spec); err != nil {
		return zero, false, err
	}
	record, err := c.load(predecessor.Spec)
	if err != nil {
		return zero, false, err
	}
	binding, err := c.managedResumeBinding(ctx, record, len(predecessor.Binding.Conversations) > 1)
	if err != nil || !reflect.DeepEqual(record.custodyWithBinding(binding), predecessor) {
		return zero, false, ErrConflict
	}
	if record.Resume == nil {
		return zero, false, nil
	}
	request := record.Resume.Request
	if request.OperationID != operationID || request.validate(predecessor.Spec, predecessor) != nil {
		return zero, false, ErrConflict
	}
	progress := ManagedResumeProgress{Request: request, Phase: record.Resume.Phase}
	if record.Resume.Worker != nil {
		progress.Supervisor, progress.Worker = *record.Resume.Supervisor, *record.Resume.Worker
	}
	if record.Resume.Owner != nil {
		progress.Owner = *record.Resume.Owner
	}
	for _, issued := range record.Resume.Members {
		progress.Members = append(progress.Members, issued.Worker)
	}
	return progress, true, nil
}

// ResumeManaged stages or passively reconciles one exact archived successor.
// releaseStopped closes the caller's stopped-journal OFD immediately before
// the worker exchange. After either issue checkpoint, recovery only inspects.
func (c *Controller) ResumeManaged(ctx context.Context, predecessor LeadCustody, request ManagedResumeSpec,
	releaseStopped func() error,
) (LeadCustody, error) {
	if c.Host == nil || c.Worker == nil || releaseStopped == nil || predecessor.Phase != InputProved ||
		request.Cohort != nil && !c.teamResumeConfigured() {
		return LeadCustody{}, ErrHeld
	}
	if request.Cohort != nil {
		if c.Admit == nil {
			return LeadCustody{}, ErrHeld
		}
		attempt := *c
		attempt.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
			if err := c.Admit(ctx, ref, id); err != nil {
				return err
			}
			return c.ResumeTeam.Check(ctx, request)
		}
		return attempt.resumeManaged(ctx, predecessor, request, releaseStopped)
	}
	return c.resumeManaged(ctx, predecessor, request, releaseStopped)
}

func (c *Controller) resumeManaged(ctx context.Context, predecessor LeadCustody, request ManagedResumeSpec,
	releaseStopped func() error,
) (LeadCustody, error) {
	original := predecessor.Spec
	if err := c.admission(ctx, original); err != nil {
		return LeadCustody{}, err
	}
	record, err := c.load(original)
	if err != nil {
		return LeadCustody{}, err
	}
	binding, err := c.managedResumeBinding(ctx, record, request.Cohort != nil)
	if err != nil || !reflect.DeepEqual(record.custodyWithBinding(binding), predecessor) {
		return LeadCustody{}, ErrConflict
	}
	if err := request.validate(original, predecessor); err != nil {
		return LeadCustody{}, err
	}
	if record.Resume == nil {
		if err := c.checkpoint(record, func(next *continuation) {
			next.Schema = 2
			if request.Cohort != nil {
				next.Schema = 3
			}
			next.Resume = &managedResumeContinuation{Request: request, Phase: Accepted}
		}); err != nil {
			return LeadCustody{}, err
		}
	} else if !reflect.DeepEqual(record.Resume.Request, request) {
		return LeadCustody{}, ErrConflict
	}
	if record.Resume.Phase == Ready || record.Resume.Phase == LeadProved && request.Cohort == nil {
		if err := c.admission(ctx, original); err != nil {
			return LeadCustody{}, err
		}
		return record.currentCustody(binding)
	}
	if c.RequireInstalledStartAdmission {
		bound, err := c.bindInstalledStartAdmission(original)
		if err != nil {
			return LeadCustody{}, err
		}
		c = bound
	}
	resume := record.Resume
	running, ready, err := c.continueManagedResumeHost(ctx, record, predecessor)
	if err != nil {
		return LeadCustody{}, err
	}
	owner, err := c.continueManagedResumeWorker(ctx, record, predecessor, running, ready, releaseStopped)
	if err != nil {
		return LeadCustody{}, err
	}
	resume = record.Resume
	if resume.Phase != LeadProved || resume.Owner == nil || *resume.Owner != owner {
		return LeadCustody{}, ErrHeld
	}
	if request.Cohort != nil {
		if err := c.continueResumeMembers(ctx, record, binding); err != nil {
			return LeadCustody{}, err
		}
	}
	return record.currentCustody(binding)
}

func (c *Controller) managedResumeBinding(ctx context.Context, r *continuation, cohort bool) (session.BackendBinding, error) {
	if !cohort {
		return c.retainedBinding(r.Spec, r)
	}
	if c.ResumeTeam == nil {
		return session.BackendBinding{}, ErrHeld
	}
	binding, err := c.Bindings.LoadRetained(r.Spec.Descriptor.Slug)
	if err != nil {
		return session.BackendBinding{}, err
	}
	return binding, r.verifyTeamBinding(ctx, binding, c.ResumeTeam.Binding)
}

func (c *Controller) continueManagedResumeHost(ctx context.Context, record *continuation,
	predecessor LeadCustody,
) (hostcontroller.HostObservation, supervisor.Observation, error) {
	r := record.Resume
	spec := r.Request.Spec
	var running hostcontroller.HostObservation
	var err error
	if r.Phase == Accepted {
		if err := c.admission(ctx, record.Spec); err != nil {
			return running, supervisor.Observation{}, err
		}
		ref, err := c.Host.Prepare(spec.Descriptor, spec.PackageRoot)
		if err != nil || !hostRefMatches(ref, spec.Descriptor) {
			return running, supervisor.Observation{}, ErrConflict
		}
		if err := c.checkpoint(record, func(next *continuation) {
			next.Resume.Phase, next.Resume.Host = HostIssued, &ref
		}); err != nil {
			return running, supervisor.Observation{}, err
		}
		r = record.Resume
		if err := c.admission(ctx, record.Spec); err != nil {
			return running, supervisor.Observation{}, err
		}
		startCtx, cancel := context.WithTimeout(ctx, hostcontroller.HelperTimeout)
		defer cancel()
		running, err = c.Host.Start(startCtx, spec.Descriptor, ref, &predecessor.Running.InvocationRef)
		if err == nil && startingMatches(running, ref) {
			if err := c.admission(startCtx, record.Spec); err != nil {
				return running, supervisor.Observation{}, err
			}
			observed, inspectErr := c.Host.Inspect(startCtx, ref)
			if inspectErr != nil || !runningFollowsStarting(running, observed) {
				return observed, supervisor.Observation{}, fmt.Errorf("%w: successor host inspection", ErrHeld)
			}
			running = observed
		}
	} else {
		if r.Host == nil || c.Host.ValidateRequest(spec.Descriptor, *r.Host) != nil {
			return running, supervisor.Observation{}, ErrConflict
		}
		running, err = c.Host.Inspect(ctx, *r.Host)
	}
	if err != nil || r.Host == nil || running.RequestRef != *r.Host || !runningMatches(running, *r.Host) {
		return running, supervisor.Observation{}, fmt.Errorf("%w: successor host unavailable", ErrHeld)
	}
	if r.Phase == HostIssued {
		if err := c.admission(ctx, record.Spec); err != nil {
			return running, supervisor.Observation{}, err
		}
		if err := c.checkpoint(record, func(next *continuation) {
			next.Resume.Phase, next.Resume.Running = HostRunning, &running
		}); err != nil {
			return running, supervisor.Observation{}, err
		}
		r = record.Resume
	} else if r.Running == nil || *r.Running != running {
		return running, supervisor.Observation{}, ErrConflict
	}
	ready, err := c.Host.ObserveReady(ctx, spec.Descriptor, running,
		filepath.Join(spec.InstanceDirectory, "control.sock"), spec.WorkspaceUID)
	if err != nil || !supervisorMatches(ready, *r.Host, spec.Descriptor) || ready.BootID != running.BootID ||
		ready.InvocationID != running.InvocationID || ready.ControlGroup != running.ControlGroup || ready.PID != running.MainPID {
		return running, ready, fmt.Errorf("%w: successor supervisor unavailable", ErrHeld)
	}
	if r.Phase == HostRunning {
		if err := c.admission(ctx, record.Spec); err != nil {
			return running, ready, err
		}
		if err := c.checkpoint(record, func(next *continuation) {
			next.Resume.Phase, next.Resume.Supervisor = HostReady, &ready
		}); err != nil {
			return running, ready, err
		}
	} else if r.Supervisor == nil || *r.Supervisor != ready {
		return running, ready, ErrConflict
	}
	return running, ready, nil
}

func (c *Controller) continueManagedResumeWorker(ctx context.Context, record *continuation,
	predecessor LeadCustody, running hostcontroller.HostObservation, ready supervisor.Observation,
	releaseStopped func() error,
) (ownerlaunch.Owner, error) {
	r := record.Resume
	op := supervisor.WorkerWireInspect
	if r.Phase == HostReady {
		if err := c.admission(ctx, record.Spec); err != nil {
			return ownerlaunch.Owner{}, err
		}
		ref, err := c.Worker.StageWorker(ready, r.Request.Spec.Worker)
		expected, expectedErr := supervisor.LeadStageRef(ready, r.Request.Spec.Worker)
		if err != nil || expectedErr != nil || ref != expected {
			return ownerlaunch.Owner{}, ErrConflict
		}
		if err := c.checkpoint(record, func(next *continuation) {
			next.Resume.Phase, next.Resume.Worker = WorkerIssued, &ref
		}); err != nil {
			return ownerlaunch.Owner{}, err
		}
		r = record.Resume
		op = supervisor.WorkerWireResume
	}
	if (r.Phase != WorkerIssued && r.Phase != LeadProved) || r.Worker == nil {
		return ownerlaunch.Owner{}, ErrHeld
	}
	if err := c.admission(ctx, record.Spec); err != nil {
		return ownerlaunch.Owner{}, err
	}
	if op == supervisor.WorkerWireResume {
		if err := releaseStopped(); err != nil {
			return ownerlaunch.Owner{}, fmt.Errorf("%w: release stopped journal: %w", ErrHeld, err)
		}
		if err := c.admission(ctx, record.Spec); err != nil {
			return ownerlaunch.Owner{}, err
		}
	}
	reply, err := c.Worker.ExchangeWorker(ctx, running, ready, r.Request.Spec.WorkspaceUID, op, *r.Worker)
	if err != nil {
		return ownerlaunch.Owner{}, fmt.Errorf("%w: managed resume worker: %w", ErrHeld, err)
	}
	if reply.Request != (supervisor.WorkerWireRequest{Version: supervisor.WorkerWireVersion, Operation: op,
		Host: ready.WorkerHost(), Worker: *r.Worker}) || reply.Outcome != supervisor.WorkerFound ||
		reply.Receipt == nil || reply.Receipt.State != supervisor.WorkerReady ||
		reply.Receipt.RequestID != r.Worker.RequestID || reply.Receipt.PreviousOwner != predecessor.Owner ||
		!ownerMatches(reply.Receipt.Owner, ready) || reply.Receipt.Owner.SessionID != predecessor.Owner.SessionID ||
		reply.Receipt.Owner.InstanceID == predecessor.Owner.InstanceID {
		return ownerlaunch.Owner{}, ErrConflict
	}
	owner := reply.Receipt.Owner
	if err := c.admission(ctx, record.Spec); err != nil {
		return ownerlaunch.Owner{}, err
	}
	if r.Phase == LeadProved {
		if r.Owner == nil || *r.Owner != owner {
			return ownerlaunch.Owner{}, ErrConflict
		}
		return owner, nil
	}
	if err := c.checkpoint(record, func(next *continuation) {
		next.Resume.Phase, next.Resume.Owner = LeadProved, &owner
	}); err != nil {
		return ownerlaunch.Owner{}, err
	}
	return owner, nil
}
