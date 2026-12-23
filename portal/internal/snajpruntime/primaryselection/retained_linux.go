package primaryselection

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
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

// AppliedSelection is the latest exact committed native settings change for a
// retained lead. A zero sequence leaves the original launch choice in effect.
type AppliedSelection struct {
	Sequence    uint64
	OperationID string
	Choice      string
	Settings    sessionview.PrimarySettings
}

// ReadAppliedSelection selects by native journal sequence, independent of
// insertion order and unrelated journal changes to the SettingsRevision.
func ReadAppliedSelection(ctx context.Context, store *inputdelivery.ManagedStore,
	scope Scope, lead sessionlaunch.LeadCustody,
) (AppliedSelection, error) {
	var latest AppliedSelection
	sequences := make(map[uint64]bool)
	err := store.VisitSelections(ctx, scope.Session, scope.LeadIncarnation, func(value inputdelivery.ManagedSelectionRecord) error {
		saved, err := decodeManagedSelection(value)
		if err != nil {
			return err
		}
		if saved.Scope != scope || !saved.Origin.MatchesRetained(scope, lead) || saved.Terminal == nil {
			return errEvidence
		}
		if saved.Terminal.State != "completed" || !saved.Terminal.Proof.Changed {
			return nil
		}
		proof := saved.Terminal.Proof
		if sequences[proof.Sequence] {
			return errEvidence
		}
		sequences[proof.Sequence] = true
		if proof.Sequence > latest.Sequence {
			latest = AppliedSelection{Sequence: proof.Sequence, OperationID: saved.Requested.OperationID,
				Choice: *saved.Requested.ProviderID, Settings: proof.Applied}
		}
		return nil
	})
	if err != nil {
		return AppliedSelection{}, err
	}
	return latest, nil
}
