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
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// ManagedResumeSpec selects one exact successor for a managed writer transfer.
// Spec retains the original creation identity while replacing only the host
// request and worker launch. The caller owns stopped-file admission.
type ManagedResumeSpec struct {
	OperationID string                     `json:"operation_id"`
	Spec        Spec                       `json:"spec"`
	Cohort      *ManagedResumeCohort       `json:"cohort,omitempty"`
	Archive     *ManagedResumeLink         `json:"archive,omitempty"`
	Cold        *ManagedColdResumeLink     `json:"cold,omitempty"`
	Recovery    *ManagedRecoveryResumeLink `json:"recovery,omitempty"`
	Update      *ManagedUpdateResumeLink   `json:"update,omitempty"`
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
	Request     ManagedResumeSpec
	Phase       Phase
	Host        hostcontroller.RequestRef
	Supervisor  supervisor.Observation
	Worker      supervisor.WorkerRequestRef
	Owner       ownerlaunch.Owner
	Members     []supervisor.WorkerRequestRef
	MemberReady []supervisor.WorkerReceipt
}

func (r ManagedResumeSpec) continuationSchema() int {
	switch {
	case r.Recovery != nil:
		return 7
	case r.Update != nil:
		return 6
	case r.Cold != nil:
		return 5
	case r.Archive != nil:
		return 4
	case r.Cohort != nil:
		return 3
	default:
		return 2
	}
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
	recovering, updating := r.Recovery != nil, r.Update != nil
	if !hex64.MatchString(r.OperationID) || r.Archive != nil &&
		(!r.Archive.Valid() || r.Archive.ArchiveOperation == r.OperationID) ||
		r.Cold != nil && (r.Archive != nil || !r.Cold.Valid() || r.Cold.OperationID != r.OperationID) ||
		recovering && (r.Archive != nil || r.Cold != nil || updating || !r.Recovery.Valid() ||
			r.Recovery.OperationID != r.OperationID || !hex32.MatchString(projection.RecoveryOperation) ||
			!ValidRecoveryMemberCount(r.memberCount()) || !old.Worker.FixedPrimarySelection || !absolute(d.AppStorePath)) ||
		!recovering && projection.RecoveryOperation != "" ||
		updating && (original.isFork() || r.Archive != nil || r.Cold != nil || !r.Update.Valid() ||
			r.Update.OperationID != r.OperationID || projection.UpdateOperationID != r.OperationID || !absolute(d.AppStorePath)) ||
		!updating && projection.UpdateOperationID != "" ||
		(recovering || updating) != (d.AppStorePath != projection.Predecessor.Host.Descriptor.AppStorePath) ||
		!uuid.MatchString(d.RequestID) || d.RequestID == d.ReplacesRequestID ||
		d.ReplacesRequestID != projection.Predecessor.Host.Descriptor.RequestID ||
		next.PackageRoot != filepath.Join(next.InstanceDirectory, "requests", d.RequestID, "package-root") ||
		w.Member != "lead" || !uuid.MatchString(w.ID) || w.ID == w.PreviousRequestID ||
		w.Action != supervisor.WorkerResume || w.Name != "" || w.SessionID != projection.Owner.SessionID ||
		w.PreviousRequestID != projection.Predecessor.Worker.RequestID || w.ManagedNewV1 == "" || !w.Fork.IsZero() ||
		!w.ForkRole.IsZero() ||
		!projection.Predecessor.Valid() || !ownerlaunch.ValidResumeCut(projection.Cut) ||
		!hex64.MatchString(projection.ReadySHA256) {
		return ErrConflict
	}
	if original.isFork() {
		full := original.isWholeTeamFork()
		if (r.Cohort != nil) != full ||
			r.Archive == nil && (r.Cold == nil && !recovering || !old.Worker.ValidForkRole() || full && !old.Worker.FixedPrimarySelection) {
			return ErrConflict
		}
	}
	if recovering {
		for _, member := range r.Cohort.Members {
			if member.Startup == nil || member.Request.ManagedResume.RecoveryOperation != projection.RecoveryOperation {
				return ErrConflict
			}
		}
	}
	// A later linked lifecycle arm stays on its actual predecessor's
	// effective package. The ordered source resolver still has to prove
	// that predecessor, including the earlier recovery transfer.
	if recovering || updating || r.Archive != nil || r.Cold != nil {
		next.Descriptor.AppStorePath = old.Descriptor.AppStorePath
	}
	if original.isWholeTeamFork() {
		for _, member := range r.Cohort.Members {
			if member.Startup == nil {
				return ErrConflict
			}
		}
	}
	next.Descriptor.RequestID, next.Descriptor.ReplacesRequestID = old.Descriptor.RequestID, old.Descriptor.ReplacesRequestID
	next.PackageRoot = old.PackageRoot
	next.Worker.ID, next.Worker.Action, next.Worker.Name = old.Worker.ID, old.Worker.Action, old.Worker.Name
	next.Worker.SessionID, next.Worker.PreviousRequestID = old.Worker.SessionID, old.Worker.PreviousRequestID
	next.Worker.ManagedResume = old.Worker.ManagedResume
	next.Worker.Fork = old.Worker.Fork
	next.Worker.ForkRole = old.Worker.ForkRole
	if next != old {
		return ErrConflict
	}
	return nil
}

func (r ManagedResumeSpec) validateIdentity(original Spec, predecessor LeadCustody) error {
	if err := r.validateShape(original); err != nil {
		return err
	}
	// A later update must follow a proved ordinary transition. Never mix
	// assisted recovery with ordinary updates in either direction.
	_, adopted := predecessor.AdoptedUpdate()
	if r.Update != nil && (predecessor.OriginalApp() != original.Descriptor.AppStorePath ||
		predecessor.originalApp != "" && !adopted || r.Spec.Descriptor.AppStorePath == predecessor.OriginalApp()) ||
		r.Recovery != nil && predecessor.adoptedUpdate.Link != (ManagedUpdateResumeLink{}) {
		return ErrConflict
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
		r.Request.Archive == nil && r.Request.Cold == nil && r.Request.Recovery == nil && r.Request.Update == nil &&
			r.Request.validateIdentity(original.Spec, original.custody()) != nil {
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
		running && r.Request.Recovery != nil && (r.Running.BootID != prior.Predecessor.Host.BootID ||
			r.Running.InvocationID == prior.Predecessor.Host.InvocationID) ||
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
	if len(links) > 1 {
		return ManagedResumeProgress{}, false, ErrConflict
	}
	var link *ManagedResumeLink
	if len(links) == 1 {
		link = &links[0]
	}
	return c.inspectManagedResume(ctx, predecessor, operationID, link, nil, nil, nil)
}

func (c *Controller) inspectManagedResume(ctx context.Context, predecessor LeadCustody, operationID string,
	archive *ManagedResumeLink, cold *ManagedColdResumeLink, update *ManagedUpdateResumeLink, recovery *ManagedRecoveryResumeLink,
) (ManagedResumeProgress, bool, error) {
	var zero ManagedResumeProgress
	if _, _, err := predecessor.Origin(); err != nil || !hex64.MatchString(operationID) {
		return zero, false, ErrConflict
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
	source, err := c.resumeSource(ctx, record, binding, predecessor, archive, cold, update, recovery)
	if err != nil {
		return zero, false, err
	}
	if reflect.DeepEqual(record.Resume, source.completed()) {
		return zero, false, nil
	}
	if record.Resume == nil {
		return zero, false, ErrConflict
	}
	request := record.Resume.Request
	if request.OperationID != operationID ||
		!reflect.DeepEqual(request.Cold, cold) || !reflect.DeepEqual(request.Recovery, recovery) || !reflect.DeepEqual(request.Update, update) ||
		request.Archive != nil && !reflect.DeepEqual(request.Archive, archive) ||
		request.Archive == nil && request.Cold == nil && request.Recovery == nil && request.Update == nil && source.completed() != nil ||
		!source.matchesSuccessor(record.Resume.Running) ||
		checkResumeRequest(request, record.Spec, predecessor, source) != nil {
		return zero, false, ErrConflict
	}
	return record.Resume.Progress(), true, nil
}

// Progress projects the persisted arm without granting any native authority.
func (r ManagedResumeRecord) Progress() ManagedResumeProgress {
	progress := ManagedResumeProgress{Request: r.Request, Phase: r.Phase}
	if r.Host != nil {
		progress.Host = *r.Host
	}
	if r.Worker != nil && r.Supervisor != nil {
		progress.Supervisor, progress.Worker = *r.Supervisor, *r.Worker
	}
	if r.Owner != nil {
		progress.Owner = *r.Owner
	}
	for _, issued := range r.Members {
		progress.Members = append(progress.Members, issued.Worker)
		if issued.Ready != nil {
			progress.MemberReady = append(progress.MemberReady, *issued.Ready)
		}
	}
	return progress
}

// ResumeManaged stages or passively reconciles one exact archived successor.
// releaseStopped closes the caller's stopped-journal OFD immediately before
// the worker exchange. After either issue checkpoint, recovery only inspects.
func (c *Controller) ResumeManaged(ctx context.Context, predecessor LeadCustody, request ManagedResumeSpec,
	releaseStopped func() error,
) (LeadCustody, error) {
	if request.Cold != nil || request.Recovery != nil || request.Update != nil {
		return LeadCustody{}, ErrConflict
	}
	return c.beginManagedResume(ctx, predecessor, request, releaseStopped, nil)
}

func (c *Controller) beginManagedResume(ctx context.Context, predecessor LeadCustody, request ManagedResumeSpec,
	releaseStopped func() error, issuedHost *hostcontroller.RequestRef,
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
		return attempt.resumeManaged(ctx, predecessor, request, releaseStopped, issuedHost)
	}
	return c.resumeManaged(ctx, predecessor, request, releaseStopped, issuedHost)
}

func (c *Controller) resumeManaged(ctx context.Context, predecessor LeadCustody, request ManagedResumeSpec,
	releaseStopped func() error, issuedHost *hostcontroller.RequestRef,
) (LeadCustody, error) {
	record, err := c.loadOriginalForCustody(predecessor)
	if err != nil {
		return LeadCustody{}, err
	}
	// An existing issued recovery has a separate, observation-only entry.
	// Opening an assistance socket does not authenticate a passive resume.
	if request.Recovery != nil && issuedHost == nil && record.Resume != nil &&
		record.Resume.Request.Recovery != nil && record.Resume.Phase == HostIssued {
		return LeadCustody{}, ErrHeld
	}
	original := record.Spec
	if err := c.admission(ctx, original); err != nil {
		return LeadCustody{}, err
	}
	binding, err := c.managedResumeBinding(ctx, record, request.Cohort != nil)
	if err != nil {
		return LeadCustody{}, err
	}
	source, err := c.resumeSource(ctx, record, binding, predecessor, request.Archive, request.Cold, request.Update, request.Recovery)
	if err != nil {
		return LeadCustody{}, err
	}
	if err := checkResumeRequest(request, original, predecessor, source); err != nil {
		return LeadCustody{}, err
	}
	if issuedHost != nil {
		if err := checkIssuedManagedRecovery(record, request, *issuedHost); err != nil {
			return LeadCustody{}, err
		}
	} else if reflect.DeepEqual(record.Resume, source.completed()) {
		if record.Resume != nil && record.Resume.Request.OperationID == request.OperationID {
			return LeadCustody{}, ErrConflict
		}
		if request.Cold != nil {
			if _, ok := c.Host.(coldResumeHost); !ok {
				return LeadCustody{}, ErrHeld
			}
		}
		if request.Recovery != nil {
			host, ok := c.Host.(recoveryResumeHost)
			if !ok || host.CheckRecoveryHelper(ctx) != nil {
				return LeadCustody{}, ErrHeld
			}
		}
		if source.update != nil {
			if _, ok := c.Host.(updateResumeHost); !ok {
				return LeadCustody{}, ErrHeld
			}
		}
		if err := reserveResumeCapacity(record, request); err != nil {
			return LeadCustody{}, err
		}
		if err := c.checkpoint(record, func(next *continuation) {
			next.Schema = request.continuationSchema()
			next.Resume = &ManagedResumeRecord{Request: request, Phase: Accepted}
		}); err != nil {
			return LeadCustody{}, err
		}
	} else if record.Resume == nil || !reflect.DeepEqual(record.Resume.Request, request) ||
		!source.matchesSuccessor(record.Resume.Running) {
		return LeadCustody{}, ErrConflict
	}
	if record.Resume.Phase == Ready || record.Resume.Phase == LeadProved && request.Cohort == nil {
		if err := c.admission(ctx, original); err != nil {
			return LeadCustody{}, err
		}
		if request.Recovery != nil {
			if record.Resume.Supervisor == nil || c.BindRecoveryObservation(ctx, *record.Resume.Supervisor) != nil {
				return LeadCustody{}, ErrHeld
			}
		}
		return c.currentCustody(ctx, record, binding)
	}
	if c.RequireInstalledStartAdmission || request.Recovery != nil {
		bound, err := c.bindInstalledStartAdmission(original)
		if err != nil {
			return LeadCustody{}, err
		}
		c = bound
	}
	if issuedHost != nil {
		initial, ok := c.Host.(initialSupervisorObserver)
		if !ok {
			return LeadCustody{}, ErrHeld
		}
		c.Host = issuedRecoveryHost{Host: c.Host, initialSupervisorObserver: initial}
	}
	resume := record.Resume
	running, ready, err := c.continueManagedResumeHost(ctx, record, predecessor, source)
	if err != nil {
		return LeadCustody{}, err
	}
	if request.Recovery != nil {
		if err := c.BindRecoveryObservation(ctx, ready); err != nil {
			return LeadCustody{}, err
		}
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
	predecessor LeadCustody, archive *ManagedResumeLink, cold *ManagedColdResumeLink, update *ManagedUpdateResumeLink, recovery *ManagedRecoveryResumeLink,
) (managedResumeSource, error) {
	source, err := c.loadResumeSource(ctx, archive, cold, update, recovery)
	if err != nil {
		return managedResumeSource{}, err
	}
	prior, _, _, err := c.resolveResumeChain(ctx, *record, binding, source.completed())
	if err != nil || !reflect.DeepEqual(prior, predecessor) || !source.matchesPredecessor(prior) {
		return managedResumeSource{}, ErrConflict
	}
	return source, nil
}

func checkResumeRequest(request ManagedResumeSpec, original Spec, predecessor LeadCustody, source managedResumeSource) error {
	if err := request.validate(original, predecessor); err != nil {
		return err
	}
	if !source.matchesRecoveryRequest(request) || !source.matchesRequest(request) {
		return ErrConflict
	}
	sequence, operation, err := predecessor.Origin()
	if err != nil {
		return err
	}
	cut, err := managedCut(request.Spec.Worker.ManagedResume, original, sequence, operation, nil, "")
	if err != nil || (request.Archive != nil || request.Cold != nil || request.Recovery != nil || request.Update != nil) &&
		(source.cut == nil || !source.cut.matches(request, predecessor.Binding, cut, sequence, operation)) {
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
	shape.Schema = request.continuationSchema()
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
	predecessor LeadCustody, source managedResumeSource,
) (hostcontroller.HostObservation, supervisor.Observation, error) {
	r := record.Resume
	spec := r.Request.Spec
	firstInstalledObservation := c.RequireInstalledStartAdmission && r.Phase == Accepted &&
		(r.Request.Archive != nil || source.update != nil)
	var boot, earlierInvocation string
	if source.cold != nil {
		boot, earlierInvocation = source.cold.CurrentBootID, source.cold.Predecessor.InvocationID
	}
	if source.recovery != nil {
		boot, earlierInvocation = source.recovery.Predecessor.BootID, source.recovery.Predecessor.InvocationID
	}
	linkedPending := boot != "" && (r.Phase == Accepted || r.Phase == HostIssued || r.Phase == HostRunning)
	if linkedPending {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, hostcontroller.HelperTimeout)
		defer cancel()
	}
	observeCtx, observe := ctx, c.Host.ObserveReady
	var running hostcontroller.HostObservation
	var err error
	if r.Phase == Accepted {
		if err := c.admission(ctx, record.Spec); err != nil {
			return running, supervisor.Observation{}, err
		}
		ref, prepareErr := c.Host.Prepare(spec.Descriptor, spec.PackageRoot)
		if prepareErr != nil || !hostRefMatches(ref, spec.Descriptor) {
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
		switch {
		case source.recovery != nil:
			host, ok := c.Host.(recoveryResumeHost)
			if !ok {
				return running, supervisor.Observation{}, ErrHeld
			}
			running, err = host.StartRecovery(ctx, spec.Descriptor, ref, source.recovery.Predecessor)
		case source.cold != nil:
			host, ok := c.Host.(coldResumeHost)
			if !ok {
				return running, supervisor.Observation{}, ErrHeld
			}
			running, err = host.StartCold(ctx, spec.Descriptor, ref, *source.cold)
		default:
			startCtx, cancel := context.WithTimeout(ctx, hostcontroller.HelperTimeout)
			defer cancel()
			if source.update != nil {
				host, ok := c.Host.(updateResumeHost)
				if !ok {
					return running, supervisor.Observation{}, ErrHeld
				}
				if firstInstalledObservation {
					observeCtx, observe = startCtx, host.ObserveUpdateReady
				}
				running, err = host.StartUpdate(startCtx, spec.Descriptor, ref, source.update.Predecessor)
			} else {
				running, err = c.Host.Start(startCtx, spec.Descriptor, ref, &predecessor.Running.InvocationRef)
			}
			if err == nil && startingMatches(running, ref) {
				running, err = c.inspectManagedResumeStarting(startCtx, record.Spec, ref, running)
				if err != nil {
					return running, supervisor.Observation{}, err
				}
			}
		}
	} else {
		if r.Host == nil || c.Host.ValidateRequest(spec.Descriptor, *r.Host) != nil {
			return running, supervisor.Observation{}, ErrConflict
		}
		if linkedPending && r.Phase == HostIssued {
			if err := c.admission(ctx, record.Spec); err != nil {
				return running, supervisor.Observation{}, fmt.Errorf("%w: successor host admission: %w", ErrHeld, err)
			}
		}
		running, err = c.Host.Inspect(ctx, *r.Host)
		// An exact missing ledger entry permits the add-on to check for
		// the split. Only the add-on can prove that it is safe to issue.
		absent := hostcontroller.HostObservation{
			InvocationRef: hostcontroller.InvocationRef{RequestRef: *r.Host},
			Outcome:       hostcontroller.Rejected,
			ErrorCode:     "unknown_request",
		}
		if source.update != nil && r.Phase == HostIssued && err == nil && running == absent {
			repair, ok := c.Host.(updateRepairHost)
			if !ok {
				return running, supervisor.Observation{}, ErrHeld
			}
			repairCtx, cancel := context.WithTimeout(ctx, hostcontroller.HelperTimeout)
			defer cancel()
			if err := c.admission(repairCtx, record.Spec); err != nil {
				return running, supervisor.Observation{}, err
			}
			running, err = repair.RepairUpdate(repairCtx, spec.Descriptor, *r.Host, source.update.Predecessor)
			if err == nil && startingMatches(running, *r.Host) {
				running, err = c.inspectManagedResumeStarting(repairCtx, record.Spec, *r.Host, running)
				if err != nil {
					return running, supervisor.Observation{}, err
				}
			}
		}
	}
	if linkedPending {
		if err == nil && r.Phase == HostIssued && startingMatches(running, *r.Host) {
			running, err = c.waitLinkedStartingHost(ctx, record, boot, earlierInvocation, running)
		}
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			return running, supervisor.Observation{}, fmt.Errorf("%w: successor host unavailable: %w", ErrHeld, err)
		}
	}
	if err != nil || r.Host == nil || running.RequestRef != *r.Host || !runningMatches(running, *r.Host) ||
		!source.matchesSuccessor(&running) || boot != "" && running.BootID != boot || linkedPending && running.InvocationID == earlierInvocation {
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
	if firstInstalledObservation && source.update == nil && r.Phase == HostRunning {
		first, ok := c.Host.(newSupervisorObserver)
		if !ok {
			return running, supervisor.Observation{}, ErrHeld
		}
		observe = first.ObserveNewReady
	} else if linkedPending && r.Phase == HostRunning {
		initial, ok := c.Host.(initialSupervisorObserver)
		if !ok {
			return running, supervisor.Observation{}, ErrHeld
		}
		observe = initial.ObserveInitialReady
	}
	ready, err := observe(observeCtx, spec.Descriptor, running,
		filepath.Join(spec.InstanceDirectory, "control.sock"), spec.WorkspaceUID)
	if linkedPending {
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			return running, ready, fmt.Errorf("%w: successor supervisor unavailable: %w", ErrHeld, err)
		}
	}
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

func (c *Controller) inspectManagedResumeStarting(ctx context.Context, original Spec, ref hostcontroller.RequestRef,
	starting hostcontroller.HostObservation,
) (hostcontroller.HostObservation, error) {
	if err := c.admission(ctx, original); err != nil {
		return starting, err
	}
	observed, err := c.Host.Inspect(ctx, ref)
	if err != nil || !runningFollowsStarting(starting, observed) {
		return observed, fmt.Errorf("%w: successor host inspection", ErrHeld)
	}
	return observed, nil
}

// waitLinkedStartingHost observes only the staged successor under the existing
// start budget. Once systemd reports an invocation, later samples must keep it.
func (c *Controller) waitLinkedStartingHost(ctx context.Context, record *continuation,
	boot, earlierInvocation string, observed hostcontroller.HostObservation,
) (hostcontroller.HostObservation, error) {
	ref := *record.Resume.Host
	if err := c.Host.ValidateRequest(record.Resume.Request.Spec.Descriptor, ref); err != nil {
		return observed, err
	}
	known := observed
	const interval = 100 * time.Millisecond
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		if observed.BootID != boot || observed.InvocationID == earlierInvocation ||
			!runningFollowsStarting(known, observed) {
			return observed, ErrConflict
		}
		if runningMatches(observed, ref) {
			return observed, ctx.Err()
		}
		if !startingMatches(observed, ref) {
			return observed, ErrHeld
		}
		if known.InvocationID == "" {
			known = observed
		}
		select {
		case <-ctx.Done():
			return observed, ctx.Err()
		case <-timer.C:
		}
		if err := c.admission(ctx, record.Spec); err != nil {
			return observed, err
		}
		var err error
		observed, err = c.Host.Inspect(ctx, ref)
		if err != nil {
			return observed, err
		}
		timer.Reset(interval)
	}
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
