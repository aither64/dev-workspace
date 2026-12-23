package sessionlaunch

import (
	"context"
	"errors"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

// InspectRetained reads the frozen launch checkpoint, including prefixes that
// precede proved lead custody. The caller must fence concurrent writers and
// compare the Spec against the original accepted receipt.
func InspectRetained(ctx context.Context, bindings session.BackendBindingStore, slug string, verifyTeam TeamBindingRead) (LeadCustody, error) {
	if err := ctx.Err(); err != nil {
		return LeadCustody{}, err
	}
	controller := Controller{Bindings: bindings}
	path, err := controller.continuationPathForSlug(slug)
	if err != nil {
		return LeadCustody{}, err
	}
	record, err := readContinuation(path)
	if err != nil {
		return LeadCustody{}, err
	}
	spec := record.Spec
	if spec.Descriptor.Slug != slug || spec.validate(bindings.Workspace) != nil || record.validate(spec) != nil {
		return LeadCustody{}, ErrConflict
	}
	binding, err := controller.retainedBinding(spec, record)
	if err != nil {
		if !errors.Is(err, ErrConflict) || binding.Revision <= 3 || verifyTeam == nil {
			return LeadCustody{}, err
		}
		if err := record.verifyTeamBinding(ctx, binding, verifyTeam); err != nil {
			return LeadCustody{}, err
		}
	}
	return record.custodyWithBinding(binding), ctx.Err()
}

// CurrentRetainedLead resolves the writer from already admitted original
// custody. An incomplete update never supplies a published writer.
func (c *Controller) CurrentRetainedLead(ctx context.Context, original LeadCustody) (LeadCustody, error) {
	if original.Phase != InputProved && original.Phase != ForkProved {
		return original, ctx.Err()
	}
	record, err := c.loadOriginalForCustody(original)
	if err != nil {
		return LeadCustody{}, err
	}
	if !reflect.DeepEqual(record.custodyWithBinding(original.Binding), original) {
		return LeadCustody{}, ErrConflict
	}
	if record.Resume == nil {
		return original, ctx.Err()
	}
	last := record.Resume
	if !last.Complete() {
		if last.Request.Update != nil {
			return LeadCustody{}, ErrHeld
		}
		source, err := c.loadResumeSource(ctx, last.Request.Archive, last.Request.Cold, nil, last.Request.Recovery)
		if err != nil {
			return LeadCustody{}, err
		}
		last = source.completed()
	}
	lead, _, _, err := c.resolveResumeChain(ctx, *record, original.Binding, last)
	return lead, err
}
