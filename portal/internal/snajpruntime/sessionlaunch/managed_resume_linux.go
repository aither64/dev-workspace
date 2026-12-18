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
	Archive     *ManagedResumeLink   `json:"archive,omitempty"`
}

// ManagedResumeLink selects one immutable drained archive in the admitted
// session. Older, first-transfer requests have no link.
type ManagedResumeLink struct {
	ArchiveOperation string `json:"archive_operation"`
	ArchiveSHA256    string `json:"archive_sha256"`
}

func (l ManagedResumeLink) Valid() bool {
	return hex64.MatchString(l.ArchiveOperation) && hex64.MatchString(l.ArchiveSHA256)
}

// ManagedResumeRecord freezes one invocation. An archive can carry a completed
// record and its source link without embedding any earlier record.
type ManagedResumeRecord struct {
	Request    ManagedResumeSpec               `json:"request"`
	Phase      Phase                           `json:"phase"`
	Host       *hostcontroller.RequestRef      `json:"host,omitempty"`
	Running    *hostcontroller.HostObservation `json:"running,omitempty"`
	Supervisor *supervisor.Observation         `json:"supervisor,omitempty"`
	Worker     *supervisor.WorkerRequestRef    `json:"worker,omitempty"`
	Owner      *ownerlaunch.Owner              `json:"owner,omitempty"`
	Members    []ManagedResumeMemberProgress   `json:"members,omitempty"`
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

func (r ManagedResumeSpec) memberCount() int {
	if r.Cohort == nil {
		return 0
	}
	return len(r.Cohort.Members)
}

func (r ManagedResumeSpec) validateShape(original Spec) error {
	next, old := r.Spec, original
	d, w := next.Descriptor, next.Worker
	projection := w.ManagedResume
	if !hex64.MatchString(r.OperationID) || r.Archive != nil &&
		(!r.Archive.Valid() || r.Archive.ArchiveOperation == r.OperationID) ||
		!uuid.MatchString(d.RequestID) || d.RequestID == d.ReplacesRequestID ||
		d.ReplacesRequestID != projection.Predecessor.Host.Descriptor.RequestID ||
		next.PackageRoot != filepath.Join(next.InstanceDirectory, "requests", d.RequestID, "package-root") ||
		w.Member != "lead" || !uuid.MatchString(w.ID) || w.ID == w.PreviousRequestID ||
		w.Action != supervisor.WorkerResume || w.Name != "" || w.SessionID != projection.Owner.SessionID ||
		w.PreviousRequestID != projection.Predecessor.Worker.RequestID || w.ManagedNewV1 == "" || !w.Fork.IsZero() ||
		original.isFork() && (r.Cohort != nil || r.Archive == nil) ||
		!projection.Predecessor.Valid() || !ownerlaunch.ValidResumeCut(projection.Cut) ||
		!hex64.MatchString(projection.ReadySHA256) {
		return ErrConflict
	}
	next.Descriptor.RequestID, next.Descriptor.ReplacesRequestID = old.Descriptor.RequestID, old.Descriptor.ReplacesRequestID
	next.PackageRoot = old.PackageRoot
	next.Worker.ID, next.Worker.Action, next.Worker.Name = old.Worker.ID, old.Worker.Action, old.Worker.Name
	next.Worker.SessionID, next.Worker.PreviousRequestID = old.Worker.SessionID, old.Worker.PreviousRequestID
	next.Worker.ManagedResume = old.Worker.ManagedResume
	next.Worker.Fork = old.Worker.Fork
	if next != old {
		return ErrConflict
	}
	return nil
}

func (r ManagedResumeSpec) validateIdentity(original Spec, predecessor LeadCustody) error {
	if err := r.validateShape(original); err != nil {
		return err
	}
	w := r.Spec.Worker
	prior := w.ManagedResume
	_, operation, err := predecessor.Origin()
	if err != nil || operation != original.InitialOperationID || original.isFork() != (predecessor.Phase == ForkProved) ||
		r.Spec.Descriptor.ReplacesRequestID != predecessor.Spec.Descriptor.RequestID ||
		w.PreviousRequestID != predecessor.Spec.Worker.ID ||
		prior.Predecessor.Host != predecessor.Supervisor || prior.Predecessor.Worker != predecessor.Worker ||
		prior.Owner != predecessor.Owner {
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

func (r ManagedResumeRecord) validate(original continuation) error {
	if err := r.Request.validateShape(original.Spec); err != nil {
		return err
	}
	prior := r.Request.Spec.Worker.ManagedResume
	if original.Owner == nil || prior.Owner.SessionID != original.Owner.SessionID ||
		!ownerMatches(prior.Owner, prior.Predecessor.Host) ||
		r.Request.Archive == nil && r.Request.validateIdentity(original.Spec, original.custody()) != nil {
		return ErrConflict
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
			r.Owner.InstanceID == prior.Owner.InstanceID || r.Owner.InstanceID == original.Owner.InstanceID) {
		return ErrConflict
	}
	if worker {
		expected, err := supervisor.LeadStageRef(*r.Supervisor, spec.Worker)
		if err != nil || *r.Worker != expected {
			return ErrConflict
		}
	}
	return r.validateMembers()
}

// InspectManagedResume passively reads an already reserved successor. The
// caller keeps the original creation admission and lifecycle locks held.
func (c *Controller) InspectManagedResume(ctx context.Context, predecessor LeadCustody,
	operationID string, links ...ManagedResumeLink,
) (ManagedResumeProgress, bool, error) {
	var zero ManagedResumeProgress
	if _, _, err := predecessor.Origin(); err != nil || !hex64.MatchString(operationID) || len(links) > 1 {
		return zero, false, ErrConflict
	}
	var link *ManagedResumeLink
	if len(links) == 1 {
		link = &links[0]
	}
	record, err := c.loadOriginalForCustody(predecessor)
	if err != nil {
		return zero, false, err
	}
	if err := c.admission(ctx, record.Spec); err != nil {
		return zero, false, err
	}
	binding, err := c.managedResumeBinding(ctx, record, len(predecessor.Binding.Conversations) > 1)
	if err != nil {
		return zero, false, err
	}
	source, err := c.resumeSource(ctx, record, binding, predecessor, link)
	if err != nil {
		return zero, false, err
	}
	if reflect.DeepEqual(record.Resume, source.Completed) {
		return zero, false, nil
	}
	if record.Resume == nil {
		return zero, false, ErrConflict
	}
	request := record.Resume.Request
	if request.OperationID != operationID ||
		request.Archive != nil && !reflect.DeepEqual(request.Archive, link) ||
		request.Archive == nil && source.Completed != nil ||
		checkResumeRequest(request, record.Spec, predecessor, source) != nil {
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
	if c.Host == nil || c.Worker == nil || releaseStopped == nil ||
		request.Cohort != nil && !c.teamResumeConfigured() {
		return LeadCustody{}, ErrHeld
	}
	if _, _, err := predecessor.Origin(); err != nil {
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
	record, err := c.loadOriginalForCustody(predecessor)
	if err != nil {
		return LeadCustody{}, err
	}
	original := record.Spec
	if err := c.admission(ctx, original); err != nil {
		return LeadCustody{}, err
	}
	binding, err := c.managedResumeBinding(ctx, record, request.Cohort != nil)
	if err != nil {
		return LeadCustody{}, err
	}
	source, err := c.resumeSource(ctx, record, binding, predecessor, request.Archive)
	if err != nil {
		return LeadCustody{}, err
	}
	if err := checkResumeRequest(request, original, predecessor, source); err != nil {
		return LeadCustody{}, err
	}
	if reflect.DeepEqual(record.Resume, source.Completed) {
		if record.Resume != nil && record.Resume.Request.OperationID == request.OperationID {
			return LeadCustody{}, ErrConflict
		}
		if err := reserveResumeCapacity(record, request); err != nil {
			return LeadCustody{}, err
		}
		if err := c.checkpoint(record, func(next *continuation) {
			next.Schema = 2
			if request.Cohort != nil {
				next.Schema = 3
			}
			if request.Archive != nil {
				next.Schema = 4
			}
			next.Resume = &ManagedResumeRecord{Request: request, Phase: Accepted}
		}); err != nil {
			return LeadCustody{}, err
		}
	} else if record.Resume == nil || !reflect.DeepEqual(record.Resume.Request, request) {
		return LeadCustody{}, ErrConflict
	}
	if record.Resume.Phase == Ready || record.Resume.Phase == LeadProved && request.Cohort == nil {
		if err := c.admission(ctx, original); err != nil {
			return LeadCustody{}, err
		}
		return c.currentCustody(ctx, record, binding)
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
	return c.currentCustody(ctx, record, binding)
}

func (c *Controller) resumeSource(ctx context.Context, record *continuation, binding session.BackendBinding,
	predecessor LeadCustody, link *ManagedResumeLink,
) (ManagedResumeArchive, error) {
	var source ManagedResumeArchive
	if link != nil {
		if !link.Valid() || c.ResumeArchive == nil {
			return source, ErrHeld
		}
		archive, err := c.ResumeArchive(ctx, *link)
		if err != nil {
			return source, err
		}
		source = archive
	}
	prior, _, _, err := c.resolveResumeChain(ctx, *record, binding, source.Completed)
	if err != nil || !reflect.DeepEqual(prior, predecessor) {
		return ManagedResumeArchive{}, ErrConflict
	}
	return source, nil
}

func checkResumeRequest(request ManagedResumeSpec, original Spec, predecessor LeadCustody, source ManagedResumeArchive) error {
	if err := request.validate(original, predecessor); err != nil {
		return err
	}
	sequence, operation, err := predecessor.Origin()
	if err != nil {
		return err
	}
	cut, err := managedCut(request.Spec.Worker.ManagedResume, original, sequence, operation, nil, "")
	if err != nil || request.Archive != nil && !source.matches(request, predecessor.Binding, cut, sequence, operation) {
		return ErrConflict
	}
	return nil
}

// Reserve room for the immutable completed arm before any host issue.
func reserveResumeCapacity(record *continuation, request ManagedResumeSpec) error {
	// The original launch data is already in shape. Size the additional
	// lead witnesses using their validated original widths and the new
	// descriptor. The allowance covers phase and numeric growth plus each
	// completed member reference and receipt.
	shape := *record
	if request.Archive != nil {
		shape.Schema = 4
	}
	supervisor := *record.Supervisor
	supervisor.Descriptor = request.Spec.Descriptor
	shape.Resume = &ManagedResumeRecord{
		Request: request, Phase: Ready, Host: record.Host, Running: record.Running,
		Supervisor: &supervisor, Worker: record.Worker, Owner: record.Owner,
	}
	encoded, err := encode(shape)
	if err != nil || len(encoded)+4096+2048*request.memberCount() > shape.sizeLimit() {
		return ErrHeld
	}
	return nil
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
