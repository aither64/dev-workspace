package web

import (
	"context"
	"errors"
	"os"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

// Under destination exclusion the original launch supplies the immutable
// selectable bit. The caller still proves the exact receipt and issuance.
func inspectSnajpagentNewLaunchSpec(ctx context.Context, controller *sessionlaunch.Controller, spec sessionlaunch.Spec) (sessionlaunch.Spec, error) {
	retained, err := sessionlaunch.InspectRetained(ctx, controller.Bindings, spec.Descriptor.Slug, nil)
	if err == nil {
		spec.Worker.AllowPrimarySelection = retained.Spec.Worker.AllowPrimarySelection
		if !reflect.DeepEqual(spec, retained.Spec) {
			return sessionlaunch.Spec{}, sessionlaunch.ErrConflict
		}
		return spec, nil
	}
	if errors.Is(err, agentbackend.ErrNotBound) || !errors.Is(err, os.ErrNotExist) {
		return sessionlaunch.Spec{}, errors.Join(sessionlaunch.ErrHeld, err)
	}
	if _, err := controller.Bindings.LoadRetained(spec.Descriptor.Slug); !errors.Is(err, agentbackend.ErrNotBound) {
		return sessionlaunch.Spec{}, sessionlaunch.ErrConflict
	}
	return spec, nil
}
