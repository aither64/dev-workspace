package sessionlaunch

import (
	"context"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// ManagedColdResumeLink selects the exact immutable source of one reboot
// recovery. The digest includes the canonical source file's final newline.
type ManagedColdResumeLink struct {
	OperationID  string `json:"operation_id"`
	SourceSHA256 string `json:"source_sha256"`
}

func (l ManagedColdResumeLink) Valid() bool {
	return hex64.MatchString(l.OperationID) && hex64.MatchString(l.SourceSHA256)
}

// ResumeColdReader opens and authenticates a saved cold source under the
// caller's admission. It must remain passive after the predecessor is replaced.
type ResumeColdReader func(context.Context, ManagedColdResumeLink) (ManagedColdResumeSource, error)

type ManagedColdResumeSource struct {
	Host hostcontroller.ColdObservation
	Cut  ManagedResumeCutProof
}

type coldResumeHost interface {
	StartCold(context.Context, supervisor.Descriptor, hostcontroller.RequestRef, hostcontroller.ColdObservation) (hostcontroller.HostObservation, error)
}

type managedResumeSource struct {
	cut      *ManagedResumeCutProof
	cold     *hostcontroller.ColdObservation
	recovery *ManagedRecoveryResumeSource
	update   *ManagedUpdateResumeSource
}

func (s managedResumeSource) completed() *ManagedResumeRecord {
	if s.cut == nil {
		return nil
	}
	return s.cut.Completed
}

func (s managedResumeSource) matchesPredecessor(prior LeadCustody) bool {
	if s.recovery != nil {
		return prior.Running.InvocationRef == s.recovery.Predecessor
	}
	if s.update != nil {
		return s.update.Predecessor == prior.Running.InvocationRef &&
			s.update.SourceApp == prior.Spec.Descriptor.AppStorePath
	}
	return s.cold == nil || s.cold.Predecessor == prior.Running.InvocationRef &&
		uuid.MatchString(s.cold.CurrentBootID) && s.cold.CurrentBootID != prior.Running.BootID
}

func (s managedResumeSource) matchesSuccessor(running *hostcontroller.HostObservation) bool {
	if running == nil {
		return true
	}
	if s.recovery != nil {
		return running.BootID == s.recovery.Predecessor.BootID && running.InvocationID != s.recovery.Predecessor.InvocationID
	}
	if s.update != nil {
		return running.InstanceID == s.update.Predecessor.InstanceID &&
			running.RequestID != s.update.Predecessor.RequestID && running.InvocationID != s.update.Predecessor.InvocationID
	}
	return s.cold == nil || running.BootID == s.cold.CurrentBootID
}

func (c *Controller) loadResumeSource(ctx context.Context, archive *ManagedResumeLink, cold *ManagedColdResumeLink,
	update *ManagedUpdateResumeLink, recovery *ManagedRecoveryResumeLink,
) (managedResumeSource, error) {
	if err := ctx.Err(); err != nil {
		return managedResumeSource{}, err
	}
	if recovery != nil {
		if update != nil || archive != nil || cold != nil || !recovery.Valid() || c.ResumeRecovery == nil {
			return managedResumeSource{}, ErrHeld
		}
		source, err := c.ResumeRecovery(ctx, *recovery)
		if err != nil {
			return managedResumeSource{}, err
		}
		if !source.valid(*recovery) {
			return managedResumeSource{}, ErrConflict
		}
		return managedResumeSource{cut: &source.Cut, recovery: &source}, ctx.Err()
	}
	if update != nil {
		if archive != nil || cold != nil || !update.Valid() || c.ResumeUpdate == nil {
			return managedResumeSource{}, ErrHeld
		}
		source, err := c.ResumeUpdate(ctx, *update)
		if err != nil {
			return managedResumeSource{}, err
		}
		if !source.valid() {
			return managedResumeSource{}, ErrConflict
		}
		return managedResumeSource{cut: &source.Cut, update: &source}, ctx.Err()
	}
	if cold != nil {
		if archive != nil || !cold.Valid() || c.ResumeCold == nil {
			return managedResumeSource{}, ErrHeld
		}
		source, err := c.ResumeCold(ctx, *cold)
		if err != nil {
			return managedResumeSource{}, err
		}
		return managedResumeSource{cut: &source.Cut, cold: &source.Host}, ctx.Err()
	}
	if archive != nil {
		if !archive.Valid() || c.ResumeArchive == nil {
			return managedResumeSource{}, ErrHeld
		}
		source, err := c.ResumeArchive(ctx, *archive)
		if err != nil {
			return managedResumeSource{}, err
		}
		proof := ManagedResumeCutProof(source)
		return managedResumeSource{cut: &proof}, ctx.Err()
	}
	return managedResumeSource{}, nil
}

// CurrentColdLink reads only the current arm's selector and phase from exact
// original custody. The selector alone grants no host or worker operation.
func (c *Controller) CurrentColdLink(ctx context.Context, original LeadCustody) (ManagedColdResumeLink, Phase, bool, error) {
	return c.currentColdLink(ctx, original, nil)
}

// CurrentColdTarget is only structural routing for a supervisor. Ordinary
// admission must still reopen the source, terminal handback, and worker
// phase under its own locks before issuing anything.
func (c *Controller) CurrentColdTarget(ctx context.Context, original LeadCustody, current supervisor.Descriptor,
) (ManagedColdResumeLink, Phase, bool, error) {
	return c.currentColdLink(ctx, original, &current)
}

func (c *Controller) currentColdLink(ctx context.Context, original LeadCustody, current *supervisor.Descriptor,
) (ManagedColdResumeLink, Phase, bool, error) {
	var zero ManagedColdResumeLink
	record, binding, err := c.loadColdOriginal(ctx, original)
	if err != nil {
		return zero, "", false, err
	}
	if record.Resume == nil || record.Resume.Request.Cold == nil {
		return zero, "", false, nil
	}
	if !record.Resume.Complete() && record.Resume.Request.verifyCohortBinding(binding) != nil {
		return zero, "", current != nil, ErrConflict
	}
	if current != nil && *current != record.Resume.Request.Spec.Descriptor {
		return zero, "", true, ErrConflict
	}
	return *record.Resume.Request.Cold, record.Resume.Phase, true, nil
}

// ColdLead selects the prior published writer from the exact source even if the
// successor is only partially issued. It does not inspect the old host.
func (c *Controller) ColdLead(ctx context.Context, original LeadCustody, link ManagedColdResumeLink) (LeadCustody, error) {
	lead, _, _, err := c.resolveColdPredecessor(ctx, original, link)
	return lead, err
}

// ReadColdWriterContinuity ends the predecessor's writer intervals at the exact
// saved cold cut. It can reprove earlier claims while the successor is partial
// and never includes the successor's own deliveries.
func (c *Controller) ReadColdWriterContinuity(ctx context.Context, original LeadCustody, link ManagedColdResumeLink) (WriterContinuity, error) {
	_, proof, cut, err := c.resolveColdPredecessor(ctx, original, link)
	if err != nil {
		return WriterContinuity{}, err
	}
	return proof.Seal(cut.Lead.Journal)
}

func (c *Controller) resolveColdPredecessor(ctx context.Context, original LeadCustody, link ManagedColdResumeLink) (
	LeadCustody, WriterContinuity, *ManagedResumeCutProof, error,
) {
	var zero LeadCustody
	var empty WriterContinuity
	record, binding, err := c.loadColdOriginal(ctx, original)
	if err != nil {
		return zero, empty, nil, err
	}
	source, err := c.loadResumeSource(ctx, nil, &link, nil, nil)
	if err != nil {
		return zero, empty, nil, err
	}
	if !reflect.DeepEqual(record.Resume, source.completed()) &&
		(record.Resume == nil || record.Resume.Request.Cold == nil || *record.Resume.Request.Cold != link) {
		return zero, empty, nil, ErrConflict
	}
	lead, proof, _, err := c.resolveResumeChain(ctx, *record, binding, source.completed())
	if err != nil || !source.matchesPredecessor(lead) || !source.cut.matchesLead(lead, proof) {
		return zero, empty, nil, ErrHeld
	}
	return lead, proof, source.cut, ctx.Err()
}

func (c *Controller) loadColdOriginal(ctx context.Context, original LeadCustody) (*continuation, session.BackendBinding, error) {
	record, err := c.loadOriginalForCustody(original)
	if err != nil {
		return nil, session.BackendBinding{}, err
	}
	if record.Phase != InputProved && (record.Phase != ForkProved || !record.Spec.Worker.ValidForkRole()) ||
		!reflect.DeepEqual(record.custodyWithBinding(original.Binding), original) {
		return nil, session.BackendBinding{}, ErrConflict
	}
	if err := c.admission(ctx, record.Spec); err != nil {
		return nil, session.BackendBinding{}, err
	}
	binding, err := c.managedResumeBinding(ctx, record, len(original.Binding.Conversations) > 1)
	if err != nil {
		return nil, session.BackendBinding{}, err
	}
	if !reflect.DeepEqual(binding, original.Binding) {
		return nil, session.BackendBinding{}, ErrConflict
	}
	return record, binding, ctx.Err()
}

// InspectManagedColdResume reads the exact saved operation without invoking the
// host helper or worker, including after an uncertain issue.
func (c *Controller) InspectManagedColdResume(ctx context.Context, predecessor LeadCustody, link ManagedColdResumeLink) (ManagedResumeProgress, bool, error) {
	return c.inspectManagedResume(ctx, predecessor, link.OperationID, nil, &link, nil, nil)
}

// ResumeManagedCold advances an explicitly admitted cold transfer. The caller
// keeps its usual exclusion and releases the checked cut only at worker issue.
func (c *Controller) ResumeManagedCold(ctx context.Context, predecessor LeadCustody, request ManagedResumeSpec,
	releaseStopped func() error,
) (LeadCustody, error) {
	if request.Cold == nil || request.Archive != nil || request.Recovery != nil || request.Update != nil {
		return LeadCustody{}, ErrConflict
	}
	return c.beginManagedResume(ctx, predecessor, request, releaseStopped, nil)
}
