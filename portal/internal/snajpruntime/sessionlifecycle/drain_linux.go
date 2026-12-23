//go:build linux

// Package sessionlifecycle binds whole-unit drain evidence to an admitted
// retained snajpagent session and its exact issued host invocation.
package sessionlifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

var ErrHeld = errors.New("snajpagent whole-session drain is held")

// Host is the existing exact host controller contract. Stop owns the fresh
// invocation check and conditional effect, including replay of its receipt.
type Host interface {
	ValidateRequest(supervisor.Descriptor, hostcontroller.RequestRef) error
	Inspect(context.Context, hostcontroller.RequestRef) (hostcontroller.HostObservation, error)
	Stop(context.Context, hostcontroller.InvocationRef) (hostcontroller.HostObservation, error)
}

var _ Host = (*hostcontroller.Controller)(nil)

type Controller struct{ Host Host }

// Retained is the fresh authoritative view supplied by the already fenced
// caller. The caller must load the binding through the retained binding reader
// and establish which descriptor and invocation currently own the instance.
// A historical host reply cannot establish that ownership.
type Retained struct {
	Binding    session.BackendBinding
	Descriptor supervisor.Descriptor
	Invocation hostcontroller.InvocationRef
}

// StopTarget is the exact projection the caller journals before issuing a
// stop. BindingDigest covers the typed retained binding, including its roster.
// Invocation.Digest covers the exact staged host descriptor bytes.
type StopTarget struct {
	Session         agentbackend.SessionRef      `json:"session"`
	BindingRevision uint64                       `json:"binding_revision"`
	BindingDigest   string                       `json:"binding_digest"`
	Invocation      hostcontroller.InvocationRef `json:"invocation"`
}

// Target projects the already authorized scope for the caller's journal. It
// makes no host call and grants no effect authority.
func (r Retained) Target() (StopTarget, error) {
	b, d, i := r.Binding, r.Descriptor, r.Invocation
	if b.Schema != 1 || b.Backend != "snajpagent" || b.BackendContract != 1 || b.CreationReceiptID == "" ||
		(b.State != "creating" && b.State != "ready") || d.Schema != 1 ||
		b.Workspace == "" || b.Slug == "" || b.SessionIncarnation == "" || d.Workspace != b.Workspace ||
		d.Slug != b.Slug || d.Incarnation != b.SessionIncarnation || d.BindingRevision == 0 || d.BindingRevision > b.Revision ||
		d.InstanceID == "" || d.InstanceID != i.InstanceID || d.RequestID == "" || d.RequestID != i.RequestID ||
		i.Digest == "" || i.BootID == "" || i.InvocationID == "" || i.ControlGroup == "" {
		return StopTarget{}, fmt.Errorf("%w: retained binding, descriptor or invocation differs", ErrHeld)
	}
	data, err := json.Marshal(b)
	if err != nil {
		return StopTarget{}, fmt.Errorf("%w: encode retained binding: %w", ErrHeld, err)
	}
	digest := sha256.Sum256(data)
	return StopTarget{
		Session:         agentbackend.SessionRef{Workspace: b.Workspace, Slug: b.Slug, Incarnation: b.SessionIncarnation},
		BindingRevision: b.Revision,
		BindingDigest:   hex.EncodeToString(digest[:]),
		Invocation:      i,
	}, nil
}

// DrainProof records an acknowledged host stop for the exact target. It
// carries no native history watermark or authority to remove files.
type DrainProof struct{ target StopTarget }

func (p DrainProof) Target() StopTarget { return p.target }

// Observe passively inspects the exact target for an issued stop. A stopped
// observation can precede the durable host stop receipt.
func (c Controller) Observe(ctx context.Context, current Retained, issued StopTarget) (hostcontroller.HostObservation, error) {
	if err := c.verify(ctx, current, issued); err != nil {
		return hostcontroller.HostObservation{}, err
	}
	observed, err := c.Host.Inspect(ctx, issued.Invocation.RequestRef)
	if err != nil {
		return hostcontroller.HostObservation{}, fmt.Errorf("%w: inspect exact invocation: %w", ErrHeld, err)
	}
	if err := ctx.Err(); err != nil {
		return hostcontroller.HostObservation{}, fmt.Errorf("%w: %w", ErrHeld, err)
	}
	if !exactObservation(observed, issued) ||
		!((observed.Outcome == hostcontroller.Running && observed.MainPID > 0) || drained(observed)) {
		return hostcontroller.HostObservation{}, fmt.Errorf("%w: exact host status unproved", ErrHeld)
	}
	return observed, nil
}

// Stop invokes only the caller's exact issued stop through the host
// controller. The caller holds its ownership lock and retains the admission
// fence through this call and journal update, including on ErrHeld.
func (c Controller) Stop(ctx context.Context, current Retained, issued StopTarget) (DrainProof, error) {
	if err := c.verify(ctx, current, issued); err != nil {
		return DrainProof{}, err
	}
	observed, err := c.Host.Stop(ctx, issued.Invocation)
	if err != nil {
		return DrainProof{}, fmt.Errorf("%w: stop exact invocation: %w", ErrHeld, err)
	}
	if err := ctx.Err(); err != nil {
		return DrainProof{}, fmt.Errorf("%w: %w", ErrHeld, err)
	}
	if !exactObservation(observed, issued) || !drained(observed) {
		return DrainProof{}, fmt.Errorf("%w: exact host drain unproved", ErrHeld)
	}
	return DrainProof{target: issued}, nil
}

func exactObservation(observed hostcontroller.HostObservation, issued StopTarget) bool {
	return observed.InvocationRef == issued.Invocation && observed.ErrorCode == ""
}

func drained(observed hostcontroller.HostObservation) bool {
	return observed.Outcome == hostcontroller.Stopped && observed.MainPID == 0
}

func (c Controller) verify(ctx context.Context, current Retained, issued StopTarget) error {
	if c.Host == nil {
		return ErrHeld
	}
	target, err := current.Target()
	if err != nil {
		return err
	}
	if target != issued {
		return fmt.Errorf("%w: issued stop differs from current ownership", ErrHeld)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrHeld, err)
	}
	if err := c.Host.ValidateRequest(current.Descriptor, issued.Invocation.RequestRef); err != nil {
		return fmt.Errorf("%w: verify retained host descriptor: %w", ErrHeld, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrHeld, err)
	}
	return nil
}
