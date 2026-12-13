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

// LeadCustody is evidence frozen during the original creation. The running
// and supervisor observations describe that creation's invocation. Fresh
// liveness, successor ownership and lifecycle effects require other proof.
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
}

// OpenLead reopens the original proved lead for an admitted reader. Supply
// the current retained binding and keep the transition and destination locks
// held throughout. It reads only the original continuation and binding.
func (c *Controller) OpenLead(ctx context.Context, accepted CreationRef, expected session.BackendBinding, admit ReadAdmission) (LeadCustody, error) {
	return c.openLead(ctx, accepted, expected, admit, false, nil)
}

// OpenTeamLead retains the immutable InputProved lead and requires the Team
// reader to verify the ordered binding. It returns only published custody.
func (c *Controller) OpenTeamLead(ctx context.Context, accepted CreationRef, expected session.BackendBinding,
	admit ReadAdmission, verify TeamBindingRead,
) (LeadCustody, error) {
	if verify == nil {
		return LeadCustody{}, ErrHeld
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
	return c.openLead(ctx, accepted, expected, admit, true, nil)
}

func (c *Controller) OpenOriginalTeamLead(ctx context.Context, accepted CreationRef, expected session.BackendBinding,
	admit ReadAdmission, verify TeamBindingRead,
) (LeadCustody, error) {
	if verify == nil {
		return LeadCustody{}, ErrHeld
	}
	return c.openLead(ctx, accepted, expected, admit, true, verify)
}

func (c *Controller) openLead(ctx context.Context, accepted CreationRef, expected session.BackendBinding,
	admit ReadAdmission, original bool, verifyTeam TeamBindingRead,
) (LeadCustody, error) {
	if err := ctx.Err(); err != nil {
		return LeadCustody{}, err
	}
	if admit == nil {
		return LeadCustody{}, ErrHeld
	}
	if accepted.Session.Workspace != c.Bindings.Workspace || !hex64.MatchString(accepted.Session.Incarnation) ||
		!hex64.MatchString(accepted.LeadIncarnation) || !hex64.MatchString(accepted.ReceiptID) {
		return LeadCustody{}, ErrConflict
	}
	path, err := c.continuationPathForSlug(accepted.Session.Slug)
	if err != nil {
		return LeadCustody{}, err
	}
	if err := admit(ctx, accepted); err != nil {
		return LeadCustody{}, fmt.Errorf("%w: read admission: %w", ErrHeld, err)
	}
	if err := ctx.Err(); err != nil {
		return LeadCustody{}, err
	}

	record, err := readContinuation(path)
	if errors.Is(err, os.ErrNotExist) {
		return LeadCustody{}, fmt.Errorf("%w: original creation evidence absent: %w", ErrHeld, err)
	}
	if err != nil {
		return LeadCustody{}, err
	}
	spec := record.Spec
	if spec.creationRef() != accepted {
		return LeadCustody{}, ErrConflict
	}
	if err := spec.validate(c.Bindings.Workspace); err != nil {
		return LeadCustody{}, err
	}
	if err := record.validate(spec); err != nil {
		return LeadCustody{}, err
	}
	if record.Phase != LeadProved && record.Phase != InputProved && record.Phase != ForkProved {
		return LeadCustody{}, ErrHeld
	}
	if verifyTeam != nil {
		if record.Phase != InputProved || record.Owner == nil {
			return LeadCustody{}, ErrHeld
		}
		binding, err := c.Bindings.LoadRetained(spec.Descriptor.Slug)
		if err != nil {
			return LeadCustody{}, err
		}
		if !reflect.DeepEqual(binding, expected) {
			return LeadCustody{}, ErrConflict
		}
		if err := record.verifyTeamBinding(ctx, binding, verifyTeam); err != nil {
			return LeadCustody{}, err
		}
		if err := admit(ctx, accepted); err != nil {
			return LeadCustody{}, fmt.Errorf("%w: read admission: %w", ErrHeld, err)
		}
		if err := ctx.Err(); err != nil {
			return LeadCustody{}, err
		}
		if original {
			return record.custodyWithBinding(binding), nil
		}
		return c.currentCustody(ctx, record, binding)
	}
	binding, err := c.retainedBinding(spec, record)
	if errors.Is(err, agentbackend.ErrNotBound) {
		return LeadCustody{}, fmt.Errorf("%w: retained lead binding absent: %w", ErrHeld, err)
	}
	if err != nil {
		return LeadCustody{}, err
	}
	if !reflect.DeepEqual(binding, expected) {
		return LeadCustody{}, ErrConflict
	}
	// The owner checkpoint precedes the CAS that pins its exact native ID.
	if binding.Revision < 2 {
		return LeadCustody{}, ErrHeld
	}
	if err := ctx.Err(); err != nil {
		return LeadCustody{}, err
	}
	proof := record.custodyWithBinding(binding)
	if !original {
		proof, err = c.currentCustody(ctx, record, binding)
	}
	if err != nil {
		return LeadCustody{}, err
	}
	return proof, nil
}

func (r continuation) verifyTeamBinding(ctx context.Context, binding session.BackendBinding, verify TeamBindingRead) error {
	if r.Phase != InputProved || r.Owner == nil || verify == nil || len(binding.Conversations) == 0 {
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
