package sessionlaunch

import (
	"context"
	"reflect"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// ManagedUpdateResumeLink binds a replacement to its immutable drained
// update source. The digest covers the canonical source bytes including LF.
type ManagedUpdateResumeLink struct {
	OperationID  string `json:"operation_id"`
	SourceSHA256 string `json:"source_sha256"`
}

func (l ManagedUpdateResumeLink) Valid() bool {
	return hex64.MatchString(l.OperationID) && hex64.MatchString(l.SourceSHA256)
}

// ResumeUpdateReader verifies the exact source under the caller's admission.
// Later custody reads need this proof after the old host stops serving.
type ResumeUpdateReader func(context.Context, ManagedUpdateResumeLink) (ManagedUpdateResumeSource, error)

type ManagedUpdateResumeSource struct {
	Predecessor hostcontroller.InvocationRef
	Cut         ManagedResumeCutProof
	SourceApp   string
	TargetApp   string
}

func (s ManagedUpdateResumeSource) valid() bool {
	return absolute(s.SourceApp) && absolute(s.TargetApp) && s.SourceApp != s.TargetApp &&
		s.Cut.Lead.Worker.Host.Descriptor.AppStorePath == s.SourceApp &&
		s.Cut.Lead.Worker.Host.Descriptor.InstanceID == s.Predecessor.InstanceID &&
		s.Cut.Lead.Worker.Host.Descriptor.RequestID == s.Predecessor.RequestID &&
		s.Cut.Lead.Worker.Host.Digest == s.Predecessor.Digest &&
		s.Cut.Lead.Worker.Host.ControlGroup == s.Predecessor.ControlGroup &&
		s.Cut.Lead.Worker.Host.BootID == s.Predecessor.BootID &&
		s.Cut.Lead.Worker.Host.InvocationID == s.Predecessor.InvocationID
}

type updateResumeHost interface {
	ObserveUpdateReady(context.Context, supervisor.Descriptor, hostcontroller.HostObservation, string, uint32) (supervisor.Observation, error)
	StartUpdate(context.Context, supervisor.Descriptor, hostcontroller.RequestRef, hostcontroller.InvocationRef) (hostcontroller.HostObservation, error)
}

type updateRepairHost interface {
	RepairUpdate(context.Context, supervisor.Descriptor, hostcontroller.RequestRef, hostcontroller.InvocationRef) (hostcontroller.HostObservation, error)
}

func (s managedResumeSource) matchesRequest(request ManagedResumeSpec) bool {
	if s.update == nil {
		return request.Update == nil
	}
	return request.Update != nil && request.Spec.Descriptor.AppStorePath == s.update.TargetApp
}

// CurrentUpdateLink reports only the exact current update arm's selector.
func (c *Controller) CurrentUpdateLink(ctx context.Context, original LeadCustody) (ManagedUpdateResumeLink, Phase, bool, error) {
	record, binding, err := c.loadColdOriginal(ctx, original)
	if err != nil {
		return ManagedUpdateResumeLink{}, "", false, err
	}
	if record.Resume == nil || record.Resume.Request.Update == nil {
		return ManagedUpdateResumeLink{}, "", false, nil
	}
	if !record.Resume.Complete() && record.Resume.Request.verifyCohortBinding(binding) != nil {
		return ManagedUpdateResumeLink{}, "", false, ErrConflict
	}
	return *record.Resume.Request.Update, record.Resume.Phase, true, nil
}

// UpdateSupervisorLink binds an installed launch credential to the staged
// host before the supervisor can publish Ready. The caller still admits
// the exact worker or Room operation under its own lifecycle exclusions.
func (c *Controller) UpdateSupervisorLink(ctx context.Context, original LeadCustody, current supervisor.Descriptor,
	digest string,
) (ManagedUpdateResumeLink, bool, error) {
	var zero ManagedUpdateResumeLink
	record, binding, err := c.loadColdOriginal(ctx, original)
	if err != nil {
		return zero, false, err
	}
	arm := record.Resume
	if record.Phase != InputProved || arm == nil || arm.Host == nil ||
		arm.Request.Spec.Descriptor != current || arm.Host.Digest != digest || arm.Request.Recovery != nil ||
		arm.Request.Update == nil && arm.Request.Cold == nil && arm.Request.Archive == nil {
		return zero, false, ErrHeld
	}
	request := arm.Request
	source, err := c.loadResumeSource(ctx, request.Archive, request.Cold, request.Update, nil)
	if err != nil {
		return zero, false, err
	}
	prior, _, _, err := c.resolveResumeChain(ctx, *record, binding, source.completed())
	if err != nil || !source.matchesPredecessor(prior) || !source.matchesSuccessor(arm.Running) ||
		checkResumeRequest(request, record.Spec, prior, source) != nil {
		return zero, false, ErrHeld
	}
	if request.Update != nil {
		return *request.Update, true, ctx.Err()
	}
	adopted, ok := prior.AdoptedUpdate()
	if !ok || adopted.TargetApp != current.AppStorePath {
		return zero, false, ErrHeld
	}
	return adopted.Link, false, ctx.Err()
}

// UpdateLead verifies the drained predecessor even if its successor has
// crossed an issue checkpoint. It does not contact the previous host.
func (c *Controller) UpdateLead(ctx context.Context, original LeadCustody, link ManagedUpdateResumeLink) (LeadCustody, error) {
	lead, _, _, err := c.resolveUpdatePredecessor(ctx, original, link)
	return lead, err
}

// ReadUpdateWriterContinuity reopens the stopped cut for the exact in-progress
// update, even after the target host has replaced the predecessor.
func (c *Controller) ReadUpdateWriterContinuity(ctx context.Context, original LeadCustody, link ManagedUpdateResumeLink) (WriterContinuity, error) {
	_, proof, cut, err := c.resolveUpdatePredecessor(ctx, original, link)
	if err != nil {
		return WriterContinuity{}, err
	}
	return proof.Seal(cut.Lead.Journal)
}

func (c *Controller) resolveUpdatePredecessor(ctx context.Context, original LeadCustody, link ManagedUpdateResumeLink) (
	LeadCustody, WriterContinuity, *ManagedResumeCutProof, error,
) {
	record, binding, err := c.loadColdOriginal(ctx, original)
	if err != nil {
		return LeadCustody{}, WriterContinuity{}, nil, err
	}
	source, err := c.loadResumeSource(ctx, nil, nil, &link, nil)
	if err != nil {
		return LeadCustody{}, WriterContinuity{}, nil, err
	}
	if !reflect.DeepEqual(record.Resume, source.completed()) &&
		(record.Resume == nil || record.Resume.Request.Update == nil || *record.Resume.Request.Update != link) {
		return LeadCustody{}, WriterContinuity{}, nil, ErrConflict
	}
	lead, proof, _, err := c.resolveResumeChain(ctx, *record, binding, source.completed())
	if err != nil || !source.matchesPredecessor(lead) || !source.cut.matchesLead(lead, proof) {
		return LeadCustody{}, WriterContinuity{}, nil, ErrHeld
	}
	return lead, proof, source.cut, ctx.Err()
}

func (c *Controller) InspectManagedUpdateResume(ctx context.Context, predecessor LeadCustody,
	link ManagedUpdateResumeLink,
) (ManagedResumeProgress, bool, error) {
	return c.inspectManagedResume(ctx, predecessor, link.OperationID, nil, nil, &link, nil)
}

// heldUpdateRequest derives every worker's inert launch flag from the sealed
// continuation selector before capacity reservation or staging.
func heldUpdateRequest(request ManagedResumeSpec) (ManagedResumeSpec, error) {
	if request.Update == nil || request.Archive != nil || request.Cold != nil || request.Recovery != nil ||
		!request.Update.Valid() || request.OperationID != request.Update.OperationID {
		return ManagedResumeSpec{}, ErrConflict
	}
	bind := func(worker *supervisor.WorkerRequest) bool {
		projection := &worker.ManagedResume
		if projection.IsZero() || projection.UpdateOperationID != "" && projection.UpdateOperationID != request.OperationID {
			return false
		}
		projection.UpdateOperationID = request.OperationID
		return true
	}
	if !bind(&request.Spec.Worker) {
		return ManagedResumeSpec{}, ErrConflict
	}
	if request.Cohort != nil {
		cohort := *request.Cohort
		cohort.Members = slices.Clone(cohort.Members)
		for i := range cohort.Members {
			if !bind(&cohort.Members[i].Request) {
				return ManagedResumeSpec{}, ErrConflict
			}
		}
		request.Cohort = &cohort
	}
	return request, nil
}

// ResumeManagedUpdate uses the normal frozen host and worker checkpoints.
// The operation owner holds admission and the stopped files through issue.
func (c *Controller) ResumeManagedUpdate(ctx context.Context, predecessor LeadCustody, request ManagedResumeSpec,
	releaseStopped func() error,
) (LeadCustody, error) {
	if predecessor.Phase == ForkProved {
		return LeadCustody{}, ErrConflict
	}
	request, err := heldUpdateRequest(request)
	if err != nil {
		return LeadCustody{}, err
	}
	return c.beginManagedResume(ctx, predecessor, request, releaseStopped, nil)
}

// CheckManagedUpdateCapacity reserves space for the completed arm before
// the caller interrupts the owner. It neither writes nor admits an update.
func (c *Controller) CheckManagedUpdateCapacity(ctx context.Context, predecessor LeadCustody, request ManagedResumeSpec) error {
	request, err := heldUpdateRequest(request)
	if err != nil {
		return err
	}
	record, err := c.loadOriginalForCustody(predecessor)
	if err != nil {
		return err
	}
	if err := c.admission(ctx, record.Spec); err != nil {
		return err
	}
	binding, err := c.managedResumeBinding(ctx, record, request.Cohort != nil)
	if err != nil {
		return err
	}
	lead, err := c.currentCustody(ctx, record, binding)
	planned := ManagedResumeRecord{Phase: Accepted, Request: request}
	if err != nil || !reflect.DeepEqual(lead, predecessor) || request.validate(record.Spec, predecessor) != nil ||
		planned.validateMembers() != nil {
		return ErrConflict
	}
	return reserveResumeCapacity(record, request)
}
