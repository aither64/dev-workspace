package sessionlaunch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// ManagedRecoveryResumeLink binds the distinct same-boot continuation to
// both its canonical source and the original stopped-cohort handoff.
type ManagedRecoveryResumeLink struct {
	OperationID   string `json:"operation_id"`
	SourceSHA256  string `json:"source_sha256"`
	StoppedSHA256 string `json:"stopped_sha256"`
}

func (l ManagedRecoveryResumeLink) Valid() bool {
	return hex64.MatchString(l.OperationID) && hex64.MatchString(l.SourceSHA256) && hex64.MatchString(l.StoppedSHA256)
}

func RecoveryOperationID(operation, target string) string {
	sum := sha256.Sum256([]byte("p43-full-v1\x00" + operation + "\x00" + target))
	return hex.EncodeToString(sum[:])
}

// ResumeRecoveryReader verifies the private selection, stopped handoff,
// current custody and exclusion independently of the link's digests. On
// passive reconciliation it must reopen the same saved predecessor.
type ResumeRecoveryReader func(context.Context, ManagedRecoveryResumeLink) (ManagedRecoveryResumeSource, error)

type ManagedRecoveryResumeSource struct {
	Operation, TargetSHA256 string
	StoppedSHA256           string
	Predecessor             hostcontroller.InvocationRef
	Cut                     ManagedResumeCutProof
	SourceApp, TargetApp    string
}

// ValidRecoveryMemberCount accepts the two Full presets in this operation.
// The independently frozen ordered binding still selects the exact members.
func ValidRecoveryMemberCount(members int) bool { return members == 7 || members == 8 }

func (s ManagedRecoveryResumeSource) valid(link ManagedRecoveryResumeLink) bool {
	host := s.Cut.Lead.Worker.Host
	return hex32.MatchString(s.Operation) && hex64.MatchString(s.TargetSHA256) &&
		link.OperationID == RecoveryOperationID(s.Operation, s.TargetSHA256) &&
		s.StoppedSHA256 == link.StoppedSHA256 && ValidRecoveryMemberCount(len(s.Cut.Members)) && s.Cut.Lead.Worker.Valid() &&
		absolute(s.SourceApp) && absolute(s.TargetApp) && s.SourceApp != s.TargetApp &&
		host.Descriptor.AppStorePath == s.SourceApp &&
		host.Descriptor.InstanceID == s.Predecessor.InstanceID &&
		host.Descriptor.RequestID == s.Predecessor.RequestID && host.Digest == s.Predecessor.Digest &&
		host.ControlGroup == s.Predecessor.ControlGroup && host.BootID == s.Predecessor.BootID &&
		host.InvocationID == s.Predecessor.InvocationID
}

type recoveryResumeHost interface {
	CheckRecoveryHelper(context.Context) error
	StartRecovery(context.Context, supervisor.Descriptor, hostcontroller.RequestRef, hostcontroller.InvocationRef) (hostcontroller.HostObservation, error)
}

func (s managedResumeSource) matchesRecoveryRequest(request ManagedResumeSpec) bool {
	if s.recovery == nil {
		return request.Recovery == nil
	}
	return request.Recovery != nil && request.Spec.Descriptor.AppStorePath == s.recovery.TargetApp &&
		request.memberCount() == len(s.recovery.Cut.Members) &&
		request.Spec.Worker.ManagedResume.RecoveryOperation == s.recovery.Operation
}

// CurrentRecoveryLink reads the saved selector and phase under exact original
// custody. It does not authenticate the stopped proofs or authorize a read
// of the recovered interval.
func (c *Controller) CurrentRecoveryLink(ctx context.Context, original LeadCustody) (ManagedRecoveryResumeLink, Phase, bool, error) {
	var zero ManagedRecoveryResumeLink
	record, binding, err := c.loadColdOriginal(ctx, original)
	if err != nil {
		return zero, "", false, err
	}
	if record.Resume == nil || record.Resume.Request.Recovery == nil {
		return zero, "", false, nil
	}
	if !record.Resume.Complete() && record.Resume.Request.verifyCohortBinding(binding) != nil {
		return zero, "", false, ErrConflict
	}
	return *record.Resume.Request.Recovery, record.Resume.Phase, true, nil
}

func (c *Controller) InspectManagedRecoveryResume(ctx context.Context, predecessor LeadCustody,
	link ManagedRecoveryResumeLink,
) (ManagedResumeProgress, bool, error) {
	return c.inspectManagedResume(ctx, predecessor, link.OperationID, nil, nil, nil, &link)
}

// ResumeManagedRecovery stages or observes one exact held replacement. The
// independently admitted caller supplies the original stopped pins and
// keeps ingress closed through verified Room, protection and explicit release.
func (c *Controller) ResumeManagedRecovery(ctx context.Context, predecessor LeadCustody, request ManagedResumeSpec,
	releaseStopped func() error,
) (LeadCustody, error) {
	if request.Recovery == nil || request.Archive != nil || request.Cold != nil {
		return LeadCustody{}, ErrConflict
	}
	if c.BindRecoveryObservation == nil {
		return LeadCustody{}, ErrHeld
	}
	return c.beginManagedResume(ctx, predecessor, request, releaseStopped, nil)
}

// InspectIssuedManagedRecovery observes only the host reference already issued
// for this request. The loaded arm itself must still be at HostIssued before
// dispatch, even if the caller previously read that phase under admission.
func (c *Controller) InspectIssuedManagedRecovery(ctx context.Context, predecessor LeadCustody, request ManagedResumeSpec,
	host hostcontroller.RequestRef, releaseStopped func() error,
) (LeadCustody, error) {
	if request.Recovery == nil || request.Archive != nil || request.Cold != nil {
		return LeadCustody{}, ErrConflict
	}
	if c.BindRecoveryObservation == nil || !hostRefMatches(host, request.Spec.Descriptor) {
		return LeadCustody{}, ErrHeld
	}
	return c.beginManagedResume(ctx, predecessor, request, releaseStopped, &host)
}

// Keep the incumbent observation methods available to linked Resume while
// removing all host staging and start operations from this dispatch.
type issuedRecoveryHost struct {
	Host
	initialSupervisorObserver
}

func (issuedRecoveryHost) Prepare(supervisor.Descriptor, string) (hostcontroller.RequestRef, error) {
	return hostcontroller.RequestRef{}, ErrHeld
}

func (issuedRecoveryHost) Start(context.Context, supervisor.Descriptor, hostcontroller.RequestRef,
	*hostcontroller.InvocationRef,
) (hostcontroller.HostObservation, error) {
	return hostcontroller.HostObservation{}, ErrHeld
}

func checkIssuedManagedRecovery(record *continuation, request ManagedResumeSpec, host hostcontroller.RequestRef) error {
	arm := record.Resume
	if record.Schema != 7 || arm == nil || arm.Phase != HostIssued || arm.Host == nil ||
		*arm.Host != host || !reflect.DeepEqual(arm.Request, request) {
		return ErrHeld
	}
	return nil
}

// CheckManagedRecoveryCapacity checks the exact proposed Full shape before
// retirement. It neither creates a continuation nor grants a Stop.
func (c *Controller) CheckManagedRecoveryCapacity(ctx context.Context, predecessor LeadCustody, request ManagedResumeSpec) error {
	host, ok := c.Host.(recoveryResumeHost)
	if !ok || !c.teamResumeConfigured() || request.Recovery == nil {
		return ErrHeld
	}
	record, err := c.loadOriginalForCustody(predecessor)
	if err != nil {
		return err
	}
	if err := c.admission(ctx, record.Spec); err != nil {
		return err
	}
	binding, err := c.managedResumeBinding(ctx, record, true)
	if err != nil {
		return err
	}
	lead, err := c.currentCustody(ctx, record, binding)
	if err != nil || !reflect.DeepEqual(lead, predecessor) || request.validate(record.Spec, predecessor) != nil {
		return ErrConflict
	}
	if err := reserveResumeCapacity(record, request); err != nil {
		return err
	}
	return host.CheckRecoveryHelper(ctx)
}
