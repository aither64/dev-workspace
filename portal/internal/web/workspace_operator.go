package web

import (
	"context"
	"errors"
)

type workspaceOperatorKey struct{}

var errWorkspaceOperator = errors.New("workspace operator admission is unavailable")

// WithWorkspaceOperator is called by the serving transport after proving
// its Unix peer. Neither request headers nor session identity supply it.
func WithWorkspaceOperator(ctx context.Context, verify func(context.Context) error) context.Context {
	return context.WithValue(ctx, workspaceOperatorKey{}, verify)
}

// RequireWorkspaceOperator revalidates the original transport proof at use.
func RequireWorkspaceOperator(ctx context.Context) error {
	verify, _ := ctx.Value(workspaceOperatorKey{}).(func(context.Context) error)
	if verify == nil || ctx.Err() != nil || verify(ctx) != nil {
		return errWorkspaceOperator
	}
	return ctx.Err()
}

// The installed peer supplies this proof on the serving Unix connection.
// Only managed New and its receipt status may use it.
type managedNewCLIKey struct{}

type managedNewCLIPeer struct {
	packageRoot string
	verify      func(context.Context) error
}

func WithManagedNewCLI(ctx context.Context, packageRoot string, verify func(context.Context) error) context.Context {
	return context.WithValue(ctx, managedNewCLIKey{}, managedNewCLIPeer{packageRoot, verify})
}

func managedNewCLI(ctx context.Context) (managedNewCLIPeer, bool) {
	peer, ok := ctx.Value(managedNewCLIKey{}).(managedNewCLIPeer)
	return peer, ok
}

func (peer managedNewCLIPeer) check(ctx context.Context, app string) error {
	if app == "" || peer.packageRoot != app || peer.verify == nil || ctx.Err() != nil || peer.verify(ctx) != nil {
		return errWorkspaceOperator
	}
	return ctx.Err()
}

type communicationLeadPeerKey struct{}
type communicationSettingsKey struct{}

// CommunicationLeadOrigin comes from admitted Team custody. The transport
// verifier compares it with the original connected peer and its ancestors.
type CommunicationLeadOrigin struct {
	PID        int
	StartTicks uint64
	BootID     string
	Cgroup     string
}

type communicationLeadProof func(context.Context, CommunicationLeadOrigin) error

func WithCommunicationLeadPeer(ctx context.Context, verify func(context.Context, CommunicationLeadOrigin) error) context.Context {
	return context.WithValue(ctx, communicationLeadPeerKey{}, communicationLeadProof(verify))
}

func communicationLeadPeer(ctx context.Context) communicationLeadProof {
	verify, _ := ctx.Value(communicationLeadPeerKey{}).(communicationLeadProof)
	return verify
}

type managedTeamRosterPeerKey struct{}

// WithManagedTeamRosterPeer binds proof from the selected runtime helper.
// Only the saved roster and same-team worker settings can use it.
func WithManagedTeamRosterPeer(ctx context.Context, verify func(context.Context, CommunicationLeadOrigin) error) context.Context {
	return context.WithValue(ctx, managedTeamRosterPeerKey{}, communicationLeadProof(verify))
}

func managedTeamRosterPeer(ctx context.Context) communicationLeadProof {
	verify, _ := ctx.Value(managedTeamRosterPeerKey{}).(communicationLeadProof)
	return verify
}

// Only the authenticated HTTP router supplies Settings intent. The direct
// operator and native CLI connections must carry explicit approval evidence.
func WithCommunicationSettings(ctx context.Context) context.Context {
	return context.WithValue(ctx, communicationSettingsKey{}, true)
}

func communicationSettings(ctx context.Context) bool {
	settings, _ := ctx.Value(communicationSettingsKey{}).(bool)
	return settings
}

// The primary helper has no general operator privileges on a paired viewer.
type teamConfigureOperatorKey struct{}

func WithTeamConfigureOperator(ctx context.Context, verify func(context.Context) error) context.Context {
	return context.WithValue(ctx, teamConfigureOperatorKey{}, verify)
}

func teamConfigureOperator(ctx context.Context) func(context.Context) error {
	verify, _ := ctx.Value(teamConfigureOperatorKey{}).(func(context.Context) error)
	return verify
}
