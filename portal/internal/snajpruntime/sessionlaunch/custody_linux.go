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
}

// OpenLead reopens the original proved lead for an admitted reader. Supply
// the current retained binding and keep the transition and destination locks
// held throughout. It reads only the original continuation and binding.
func (c *Controller) OpenLead(ctx context.Context, accepted CreationRef, expected session.BackendBinding, admit ReadAdmission) (LeadCustody, error) {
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
	if record.Phase != LeadProved && record.Phase != InputProved {
		return LeadCustody{}, ErrHeld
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
	proof := LeadCustody{Spec: spec, Phase: record.Phase, Binding: binding, Host: *record.Host,
		Running: *record.Running, Supervisor: *record.Supervisor, Worker: *record.Worker, Owner: *record.Owner}
	if record.Input != nil {
		proof.Input = *record.Input
	}
	return proof, nil
}
