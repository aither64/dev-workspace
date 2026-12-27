package primaryselection

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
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
	return matchesLeadScope(scope, lead) && lead.Spec.Descriptor.AppStorePath == o.Package &&
		lead.Running.InvocationRef == o.Invocation && lead.Running.MainPID == o.MainPID &&
		lead.Supervisor.WorkerHost() == o.Supervisor && lead.Worker == o.Worker && lead.Owner == o.Owner
}

func matchesLeadScope(scope Scope, lead sessionlaunch.LeadCustody) bool {
	binding := lead.Binding
	return lead.Phase == sessionlaunch.InputProved &&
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

// A terminal receipt survives replacement, but its issuer never changes.
// The caller authenticates the chain against the full current team binding.
// Compare the saved selection's original lead prefix and exact staged worker.
func (r record) matchesPredecessor(lead sessionlaunch.LeadCustody, writers sessionlaunch.WriterContinuity) bool {
	o := r.Origin
	issuer, ok := writers.Issuer(o.Owner)
	if !ok || !matchesLeadScope(r.Scope, lead) || writers.Owner != lead.Owner || o.Owner == lead.Owner || issuer.Outgoing == nil ||
		issuer.Outgoing.Owner != o.Owner || issuer.Worker != o.Worker ||
		issuer.Supervisor.WorkerHost() != o.Supervisor || issuer.ControlGroup != o.Invocation.ControlGroup ||
		issuer.Supervisor.Descriptor.AppStorePath != o.Package ||
		issuer.Binding.Revision < lead.Binding.Revision || len(issuer.Binding.Conversations) == 0 ||
		issuer.Binding.Conversations[0] != lead.Binding.Conversations[0] ||
		issuer.Binding.Backend != lead.Binding.Backend || issuer.Binding.State != lead.Binding.State ||
		issuer.Binding.Workspace != lead.Binding.Workspace || issuer.Binding.Slug != lead.Binding.Slug ||
		issuer.Binding.SessionIncarnation != lead.Binding.SessionIncarnation ||
		issuer.Binding.CreationReceiptID != lead.Binding.CreationReceiptID {
		return false
	}
	if r.Terminal.State != "completed" {
		return true
	}
	proof := r.Terminal.Proof
	return issuer.ContainsFrontier(sessionview.DirectWatermark(proof.Boundary)) &&
		(!proof.Changed || issuer.Contains(proof.Sequence, 0))
}

var errNeedWriters = errors.New("selection requires the previous writer")

// ReadAppliedSelection selects by native journal sequence, independent of
// insertion order and unrelated journal changes to the SettingsRevision.
// Load the verified chain at most once, only for a predecessor's receipts.
func ReadAppliedSelection(ctx context.Context, store *inputdelivery.ManagedStore,
	scope Scope, lead sessionlaunch.LeadCustody, readWriters func() (sessionlaunch.WriterContinuity, error),
) (AppliedSelection, error) {
	applied, err := readAppliedSelection(ctx, store, scope, lead, nil)
	if !errors.Is(err, errNeedWriters) {
		return applied, err
	}
	if readWriters == nil || lead.Spec.Worker.ManagedResume.IsZero() {
		return AppliedSelection{}, errEvidence
	}
	// VisitSelections holds the store gate. Read files outside that gate,
	// then project the entire set again from a single fresh database view.
	writers, err := readWriters()
	if err != nil {
		return AppliedSelection{}, err
	}
	return readAppliedSelection(ctx, store, scope, lead, &writers)
}

func readAppliedSelection(ctx context.Context, store *inputdelivery.ManagedStore,
	scope Scope, lead sessionlaunch.LeadCustody, writers *sessionlaunch.WriterContinuity,
) (AppliedSelection, error) {
	var latest AppliedSelection
	sequences := make(map[uint64]bool)
	err := store.VisitSelections(ctx, scope.Session, scope.LeadIncarnation, func(value inputdelivery.ManagedSelectionRecord) error {
		saved, err := decodeManagedSelection(value)
		if err != nil {
			return err
		}
		if saved.Scope != scope || saved.Terminal == nil {
			return errEvidence
		}
		if saved.Origin.Owner != lead.Owner {
			if writers == nil {
				return errNeedWriters
			}
			if !saved.matchesPredecessor(lead, *writers) {
				return errEvidence
			}
		} else if !saved.Origin.MatchesRetained(scope, lead) {
			return errEvidence
		}
		if saved.Terminal.State != "completed" || !saved.Terminal.Proof.Changed {
			return nil
		}
		proof := saved.Terminal.Proof
		if sequences[proof.Sequence] || saved.Origin.Owner == lead.Owner &&
			proof.Sequence <= ownerlaunch.ResumeCutSequence(lead.Spec.Worker.ManagedResume.Cut) {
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
