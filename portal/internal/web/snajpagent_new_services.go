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
}
