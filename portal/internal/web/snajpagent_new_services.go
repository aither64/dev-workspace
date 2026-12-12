package web

import "context"

// SnajpagentNewServices is supplied only by trusted installed portal startup.
// CheckAuthority reopens the root-managed declaration and checks the selected
// package. The creation owner independently checks registration and generation
// with its transition and destination locks held.
type SnajpagentNewServices struct {
	HostStateRoot, HostHelper, NixStore string
	AuthDirectory, GatewayProvider      string
	CheckAuthority                      func(context.Context) error
	// CheckHistoryPair rechecks the declaration and exact qualified app/native
	// pair. It admits no action. The Web caller independently checks ingress
	// and the installed audience under its transition lock.
	CheckHistoryPair func(context.Context) error
	// GatewayTextV1 carries the installed declaration's text-only mode for
	// the qualified audience and pair. Mutations require fresh admission.
	GatewayTextV1 bool
}
