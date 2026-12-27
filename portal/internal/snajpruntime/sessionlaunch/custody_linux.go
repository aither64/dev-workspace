package sessionlaunch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// CreationRef is the immutable selection from the caller's accepted New
// receipt. The continuation owns the additional frozen launch settings.
type CreationRef struct {
	Session            agentbackend.SessionRef
	ReceiptID          string
	LeadIncarnation    string
	HostInstanceID     string
	HostRequestID      string
	WorkerRequestID    string
	ConfigDigest       string
	InitialOperationID string
}

func (s Spec) creationRef() CreationRef {
	return CreationRef{
		Session: s.sessionRef(), ReceiptID: s.ReceiptID, LeadIncarnation: s.LeadIncarnation,
		HostInstanceID: s.Descriptor.InstanceID, HostRequestID: s.Descriptor.RequestID,
		WorkerRequestID: s.Worker.ID, ConfigDigest: s.Worker.ConfigDigest, InitialOperationID: s.InitialOperationID,
	}
}

// ReadAdmission rechecks access to the exact accepted receipt while the caller
// holds transition and destination ownership. It only grants a retained read.
type ReadAdmission func(context.Context, CreationRef) error

// TeamBindingRead verifies the separately admitted roster against the original
// ready binding and every member in the current binding. The reader retains
// the runtime and Team locks through any use of the resulting custody.
type TeamBindingRead func(ctx context.Context, original, current session.BackendBinding) error

// LeadCustody records the original creation or one fully published successor.
// The first-input receipt stays with creation. Observations identify the
// selected invocation and require fresh proof before any live effect.
type LeadCustody struct {
	Spec       Spec
	Phase      Phase
	Binding    session.BackendBinding
	Host       hostcontroller.RequestRef
	Running    hostcontroller.HostObservation
	Supervisor supervisor.Observation
	Worker     supervisor.WorkerRequestRef
	Owner      ownerlaunch.Owner
	Input      sessionview.Receipt
	Members    []ManagedResumeMemberCustody `json:",omitempty"`

	forkOrigin    ForkWriterOrigin
	originalApp   string
	adoptedUpdate UpdateLaunchPackages
}

// OriginalApp is the app that produced the immutable launch receipt and seed.
func (lead LeadCustody) OriginalApp() string {
	if lead.originalApp != "" {
		return lead.originalApp
	}
	return lead.Spec.Descriptor.AppStorePath
}

// UpdateLaunchPackages identifies the source and destination of the latest
// completed ordinary Update on the verified custody chain.
type UpdateLaunchPackages struct {
	Link                 ManagedUpdateResumeLink
	SourceApp, TargetApp string
}

// AdoptedUpdate returns the checked package transition even after a later
// same-app Cold or Revive. A worker's immediate resume marker is not a proof.
func (lead LeadCustody) AdoptedUpdate() (UpdateLaunchPackages, bool) {
	update := lead.adoptedUpdate
	if update.Link.Valid() && absolute(update.SourceApp) && update.SourceApp != update.TargetApp &&
		update.TargetApp == lead.Spec.Descriptor.AppStorePath && update.TargetApp == lead.Supervisor.Descriptor.AppStorePath {
		return update, true
	}
	return UpdateLaunchPackages{}, false
}

// ForkWriterOrigin identifies the original seed without carrying its payload.
type ForkWriterOrigin struct {
	Child, Operation, SeedSHA256 string
	Role                         ownerlaunch.ForkRoleRef `json:",omitzero"`
}

// Origin returns the shutdown and replacement anchor of admitted custody.
// Fork anchors its inherited seed without acquiring an initial input receipt.
func (lead LeadCustody) Origin() (sequence uint64, operation string, err error) {
	if lead.Phase == InputProved && !lead.Spec.isFork() && inputMatches(lead.Input, lead.Spec.InitialOperationID) {
		return lead.Input.Sequence, lead.Input.RequestID, nil
	}
	if lead.Phase != ForkProved || lead.Input != (sessionview.Receipt{}) {
		return 0, "", ErrHeld
	}
	origin := lead.forkOrigin
	if seed := lead.Spec.Worker.Fork; !seed.IsZero() {
		digest, err := seed.SHA256()
		if err != nil || !lead.Spec.Worker.ManagedResume.IsZero() {
			return 0, "", ErrConflict
		}
		origin = ForkWriterOrigin{Child: seed.Child, Operation: seed.Operation, SeedSHA256: digest}
	}
	if role := lead.Spec.Worker.ForkRole; !role.IsZero() {
		if !lead.Spec.Worker.ValidForkRole() {
			return 0, "", ErrConflict
		}
		origin = ForkWriterOrigin{Child: role.Child, Operation: role.Operation, SeedSHA256: role.SHA256, Role: role}
	}
	if !origin.Role.IsZero() && (!origin.Role.Valid() || origin.Role.Address != "lead" ||
		origin.Role.Child != origin.Child || origin.Role.Operation != origin.Operation || origin.Role.SHA256 != origin.SeedSHA256) {
		return 0, "", ErrConflict
	}
	if !hex32.MatchString(origin.Child) || !hex32.MatchString(origin.Operation) || !hex64.MatchString(origin.SeedSHA256) ||
		origin.Child != lead.Owner.SessionID || origin.Operation != lead.Spec.InitialOperationID ||
		origin.SeedSHA256 != lead.Spec.Worker.ManagedNewV1 || lead.Spec.Worker.AllowPrimarySelection ||
		len(lead.Members) != 0 && (origin.Role.IsZero() || lead.Spec.Worker.HostContextSHA256 == "") {
		return 0, "", ErrConflict
	}
	return 2, origin.Operation, nil
}

// ForkRole returns the original comparable role from opened v3 custody,
// including linked Resume. The caller still verifies the accepted receipt.
func (lead LeadCustody) ForkRole() (ownerlaunch.ForkRoleRef, error) {
	role := lead.forkOrigin.Role
	if role.IsZero() {
		return ownerlaunch.ForkRoleRef{}, ErrHeld
	}
	if current := lead.Spec.Worker.ForkRole; !current.IsZero() && current != role {
		return ownerlaunch.ForkRoleRef{}, ErrConflict
	}
	if _, _, err := lead.Origin(); err != nil {
		return ownerlaunch.ForkRoleRef{}, err
	}
	return role, nil
}

// OpenLead reopens the proved current lead for an admitted reader. The caller
// keeps the transition and destination locks through use. The original New
// receipt selects the continuation and any exact linked archive records.
func (c *Controller) OpenLead(ctx context.Context, accepted CreationRef, expected session.BackendBinding, admit ReadAdmission) (LeadCustody, error) {
	lead, _, err := c.openLead(ctx, accepted, expected, admit, false, nil)
	return lead, err
}

// OpenTeamLead retains the immutable lead proof and requires the Team reader
// to verify the ordered binding. It returns only published custody.
func (c *Controller) OpenTeamLead(ctx context.Context, accepted CreationRef, expected session.BackendBinding,
	admit ReadAdmission, verify TeamBindingRead,
) (LeadCustody, error) {
	lead, _, err := c.OpenTeamLeadWithResume(ctx, accepted, expected, admit, verify)
	return lead, err
}

// OpenTeamLeadWithResume returns the completed arm used in the same custody
// proof. The caller retains the original read exclusion through use, and
// original custody has no completed arm.
func (c *Controller) OpenTeamLeadWithResume(ctx context.Context, accepted CreationRef, expected session.BackendBinding,
	admit ReadAdmission, verify TeamBindingRead,
) (LeadCustody, *ManagedResumeRecord, error) {
	if verify == nil {
		return LeadCustody{}, nil, ErrHeld
	}
	return c.openLead(ctx, accepted, expected, admit, false, verify)
}

// OpenOriginalLead reopens the immutable predecessor after a managed resume
// has been reserved. Lifecycle recovery uses it only to compare terminal
// archive evidence and the stored successor request. Ordinary readers use
// OpenLead and receive the proved current owner.
func (c *Controller) OpenOriginalLead(ctx context.Context, accepted CreationRef, expected session.BackendBinding,
	admit ReadAdmission,
) (LeadCustody, error) {
	lead, _, err := c.openLead(ctx, accepted, expected, admit, true, nil)
	return lead, err
}

func (c *Controller) OpenOriginalTeamLead(ctx context.Context, accepted CreationRef, expected session.BackendBinding,
	admit ReadAdmission, verify TeamBindingRead,
) (LeadCustody, error) {
	if verify == nil {
		return LeadCustody{}, ErrHeld
	}
	lead, _, err := c.openLead(ctx, accepted, expected, admit, true, verify)
	return lead, err
}

func (c *Controller) openLead(ctx context.Context, accepted CreationRef, expected session.BackendBinding,
	admit ReadAdmission, original bool, verifyTeam TeamBindingRead,
) (LeadCustody, *ManagedResumeRecord, error) {
	if err := ctx.Err(); err != nil {
		return LeadCustody{}, nil, err
	}
	if admit == nil {
		return LeadCustody{}, nil, ErrHeld
	}
	if accepted.Session.Workspace != c.Bindings.Workspace || !hex64.MatchString(accepted.Session.Incarnation) ||
		!hex64.MatchString(accepted.LeadIncarnation) || !hex64.MatchString(accepted.ReceiptID) {
		return LeadCustody{}, nil, ErrConflict
	}
	path, err := c.continuationPathForSlug(accepted.Session.Slug)
	if err != nil {
		return LeadCustody{}, nil, err
	}
	if err := admit(ctx, accepted); err != nil {
		return LeadCustody{}, nil, fmt.Errorf("%w: read admission: %w", ErrHeld, err)
	}
	if err := ctx.Err(); err != nil {
		return LeadCustody{}, nil, err
	}

	record, err := readContinuation(path)
	if errors.Is(err, os.ErrNotExist) {
		return LeadCustody{}, nil, fmt.Errorf("%w: original creation evidence absent: %w", ErrHeld, err)
	}
	if err != nil {
		return LeadCustody{}, nil, err
	}
	spec := record.Spec
	if spec.creationRef() != accepted {
		return LeadCustody{}, nil, ErrConflict
	}
	if err := spec.validate(c.Bindings.Workspace); err != nil {
		return LeadCustody{}, nil, err
	}
	if err := record.validate(spec); err != nil {
		return LeadCustody{}, nil, err
	}
	if record.Phase != LeadProved && record.Phase != InputProved && record.Phase != ForkProved {
		return LeadCustody{}, nil, ErrHeld
	}
	if verifyTeam != nil {
		if !record.provedTeamLead() {
			return LeadCustody{}, nil, ErrHeld
		}
		binding, err := c.Bindings.LoadRetained(spec.Descriptor.Slug)
		if err != nil {
			return LeadCustody{}, nil, err
		}
		if !reflect.DeepEqual(binding, expected) {
			return LeadCustody{}, nil, ErrConflict
		}
		if err := record.verifyTeamBinding(ctx, binding, verifyTeam); err != nil {
			return LeadCustody{}, nil, err
		}
		if err := admit(ctx, accepted); err != nil {
			return LeadCustody{}, nil, fmt.Errorf("%w: read admission: %w", ErrHeld, err)
		}
		if err := ctx.Err(); err != nil {
			return LeadCustody{}, nil, err
		}
		if original {
			return record.custodyWithBinding(binding), nil, nil
		}
		lead, err := c.currentCustody(ctx, record, binding)
		if err != nil {
			return LeadCustody{}, nil, err
		}
		return lead, record.Resume, nil
	}
	binding, err := c.retainedBinding(spec, record)
	if errors.Is(err, agentbackend.ErrNotBound) {
		return LeadCustody{}, nil, fmt.Errorf("%w: retained lead binding absent: %w", ErrHeld, err)
	}
	if err != nil {
		return LeadCustody{}, nil, err
	}
	if !reflect.DeepEqual(binding, expected) {
		return LeadCustody{}, nil, ErrConflict
	}
	// The owner checkpoint precedes the CAS that pins its exact native ID.
	if binding.Revision < 2 {
		return LeadCustody{}, nil, ErrHeld
	}
	if err := ctx.Err(); err != nil {
		return LeadCustody{}, nil, err
	}
	proof := record.custodyWithBinding(binding)
	if !original {
		proof, err = c.currentCustody(ctx, record, binding)
	}
	if err != nil {
		return LeadCustody{}, nil, err
	}
	return proof, nil, nil
}

func (r continuation) provedTeamLead() bool {
	return r.Owner != nil && (r.Phase == InputProved || r.Phase == ForkProved && r.Spec.isWholeTeamFork())
}

func (r continuation) verifyTeamBinding(ctx context.Context, binding session.BackendBinding, verify TeamBindingRead) error {
	if !r.provedTeamLead() || verify == nil || len(binding.Conversations) == 0 {
		return ErrHeld
	}
	ready := readyBinding(r.Spec, *r.Owner)
	prefix := binding
	prefix.Revision, prefix.Conversations = ready.Revision, binding.Conversations[:1]
	if !reflect.DeepEqual(prefix, ready) || binding.Revision < ready.Revision ||
		(len(binding.Conversations) == 1) != (binding.Revision == ready.Revision) {
		return ErrConflict
	}
	return verify(ctx, ready, binding)
}
