package sessionlaunch

import (
	"context"
	"errors"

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
		if !errors.Is(err, ErrConflict) || record.Phase != InputProved || record.Owner == nil ||
			binding.Revision <= 3 || verifyTeam == nil {
			return LeadCustody{}, err
		}
		if err := verifyTeam(ctx, readyBinding(spec, *record.Owner), binding); err != nil {
			return LeadCustody{}, err
		}
	}
	return record.custodyWithBinding(binding), ctx.Err()
}
