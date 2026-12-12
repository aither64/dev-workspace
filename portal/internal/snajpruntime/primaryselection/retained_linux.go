package primaryselection

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

// RetainedDirectory identifies the workspace's private selection namespace.
func (s Store) RetainedDirectory(workspace string) string {
	return userstate.WorkspaceDirectory(s.Root, namespace, workspace)
}

// InspectRetained projects scope and the disposition of an exact retained
// entry. The caller inventories the directory independently of ready bindings.
func (s Store) InspectRetained(ctx context.Context, workspace, name string) (Scope, Origin, bool, error) {
	id, ok := strings.CutSuffix(name, ".json")
	if !ok || filepath.Base(name) != name || ctx.Err() != nil {
		return Scope{}, Origin{}, false, errEvidence
	}
	record, err := s.load(workspace, id)
	if err != nil {
		return Scope{}, Origin{}, false, err
	}
	return record.Scope, record.Origin, record.Terminal != nil, ctx.Err()
}

// MatchesRetained compares the originally admitted operation with historical
// launch evidence. It does not derive an origin from any live owner.
func (o Origin) MatchesRetained(scope Scope, lead sessionlaunch.LeadCustody) bool {
	binding := lead.Binding
	return lead.Phase == sessionlaunch.InputProved && lead.Spec.Descriptor.AppStorePath == o.Package &&
		lead.Running.InvocationRef == o.Invocation && lead.Running.MainPID == o.MainPID &&
		lead.Supervisor.WorkerHost() == o.Supervisor && lead.Worker == o.Worker && lead.Owner == o.Owner &&
		binding.Workspace == scope.Session.Workspace && binding.Slug == scope.Session.Slug &&
		binding.SessionIncarnation == scope.Session.Incarnation && binding.CreationReceiptID == scope.ReceiptID &&
		binding.Revision == scope.BindingRevision && binding.State == "ready" && len(binding.Conversations) == 1 &&
		binding.Conversations[0] == (session.BackendConversation{
			Address: "lead", State: "ready", Incarnation: scope.LeadIncarnation, NativeID: scope.NativeSessionID,
		})
}
