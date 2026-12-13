package workspacecodex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/providerfallback"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
)

// ErrProviderFallbackStopped identifies a saved Stop or policy disablement.
// Only the host can prove the request has no native intent or snapshot.
var ErrProviderFallbackStopped = errors.New("automatic provider retry was stopped")

var ErrProviderFallbackPending = errors.New("provider switch is pending; retry the same input after completion")

// RequireProviderFallbackInput is a read-only hint for callers that can wait
// outside their runtime and team locks. Managed admission repeats this check
// under the retry lock before any native input or settings mutation.
func (c *Client) RequireProviderFallbackInput(ctx context.Context, thread string) error {
	if !c.RetryAvailable() {
		return nil
	}
	scope, err := c.RetryScope(ctx, thread)
	if err != nil {
		return err
	}
	state, err := c.RetryStore().Load(scope)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return c.requireProviderFallbackInput(ctx, thread, state)
}

func (c *Client) requireProviderFallbackInput(ctx context.Context, thread string, state turnretry.State) error {
	if state.Fallback != nil && state.Fallback.Direction == "source" && !state.Cancelled {
		return ErrProviderFallbackPending
	}
	source, err := c.ProviderFallbackSource(ctx, thread)
	if err != nil || source == nil || source.Cancelled {
		return err
	}
	if state.Fallback == nil || state.Fallback.Direction != "destination" || state.Fallback.ID != source.Fallback.ID {
		return ErrProviderFallbackPending
	}
	return nil
}

// Rebase an unaccepted intent after an unrelated binding writer advances the
// workspace CAS. The exact source proof remains required; an accepted request
// keeps its original revision and recovery identity.
func (c *Client) RefreshProviderFallbackRevision(ctx context.Context, scope turnretry.Scope, id string, current codexproviders.ResolvedBinding, revision uint64) error {
	tx, err := c.RetryStore().Lock(ctx, scope)
	if err != nil {
		return err
	}
	defer tx.Close()
	f := tx.State.Fallback
	if f == nil || f.ID != id || tx.State.ValidateFallbackSource(tx.State.FallbackGuard()) != nil || f.Key != current.Key || scope.Thread != current.ThreadID || f.SourceProof.Provider != current.Provider {
		return errors.New("fallback revision source changed")
	}
	state, err := c.providerState()
	if err != nil || state == nil || state.BindingRevision != revision {
		return errors.New("fallback revision changed")
	}
	if _, accepted := state.Receipts[id]; accepted || state.Operation != nil && state.Operation.ID == id {
		return errors.New("accepted fallback revision cannot change")
	}
	if err := c.checkProviderFallbackSource(ctx, tx.State); err != nil {
		return err
	}
	f.Revision = revision
	return tx.Save()
}

func (c *Client) ProviderFallbackConfig() (providerfallback.Config, error) {
	if c.PackageRoot == "" {
		return providerfallback.Config{}, nil
	}
	return providerfallback.Read(filepath.Join(c.PackageRoot, "share/dev-workspace/provider-fallback.json"))
}

// ProviderFallbackSource is a read-only exact lineage lookup for the short
// commit-to-admission window. Missing state is not reconstructed or adopted.
func (c *Client) ProviderFallbackSource(ctx context.Context, thread string) (*turnretry.State, error) {
	lineage, err := c.bindingReceiptTargets(thread)
	if err != nil || lineage == nil {
		return nil, err
	}
	if len(lineage.Targets) < 2 {
		return nil, nil
	}
	scope, err := c.RetryScope(ctx, thread)
	if err != nil {
		return nil, err
	}
	scope.Thread = lineage.Targets[1].ThreadID
	source, err := c.RetryStore().Load(scope)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f := source.Fallback
	if f == nil || f.Direction != "source" || f.Source != scope || f.Key != lineage.Current.Key || f.ID != lineage.Targets[0].OperationID {
		return nil, nil
	}
	if f.Destination != nil && (f.Destination.Thread != thread || f.EvidenceDigest != lineage.Targets[0].EvidenceDigest) {
		return nil, errors.New("fallback lineage changed")
	}
	return &source, nil
}

func (c *Client) cancelProviderFallbackSource(ctx context.Context, thread, reason string) error {
	source, err := c.ProviderFallbackSource(ctx, thread)
	if err != nil || source == nil {
		return err
	}
	tx, err := c.RetryStore().Lock(ctx, source.Scope)
	if err != nil {
		return err
	}
	defer tx.Close()
	if tx.State.Fallback == nil || tx.State.Fallback.ID != source.Fallback.ID {
		return errors.New("fallback cancellation identity changed")
	}
	tx.State.Cancel(reason)
	return tx.Save()
}

// RequireProviderFallbackSource is exclusively the owning fork-v2 source guard.
// The provider owner holds outer runtime/team locks and supplies a policy
// resolver restricted to this exact operation/key/source. Ordinary retry proof
// checks keep their unchanged provider/epoch/execution admission.
func (c *Client) RequireProviderFallbackSource(ctx context.Context, current codexproviders.CurrentBinding, thread string, guard codexproviders.AutomaticGuard) error {
	return c.WithProviderFallbackSource(ctx, current, thread, guard, func() error { return nil })
}

// WithProviderFallbackSource orders a saved Stop against the existing durable
// first-intent callback under the source admission lock. The callback may only
// persist that exact provider intent; it must not fork, send, acquire outer
// locks, or reenter this admission fence. Native effect dispatch follows only
// after its acknowledged success and release of this lock.
func (c *Client) WithProviderFallbackSource(ctx context.Context, current codexproviders.CurrentBinding, thread string, guard codexproviders.AutomaticGuard, acceptIntent func() error) error {
	if acceptIntent == nil {
		return errors.New("provider first-intent callback is unavailable")
	}
	if err := c.maintenanceAdmission(); err != nil {
		return err
	}
	if !c.RetryAvailable() || !current.Eligible || current.Socket != c.socket {
		return errors.New("automatic provider source authority is unavailable")
	}
	scope, err := c.RetryScope(ctx, thread)
	if err != nil {
		return err
	}
	tx, err := c.RetryStore().Lock(ctx, scope)
	if err != nil {
		return err
	}
	defer tx.Close()
	s := &tx.State
	if err := s.ValidateFallbackSource(guard); err != nil {
		if s.Cancelled && s.Phase == "cancelled" && (s.Reason == "cancelled" || s.Reason == "disabled") &&
			s.ValidateFallbackRecovery(guard) == nil && s.Fallback.Key == current.Key &&
			s.Fallback.SourceProof.Provider == current.Provider && s.Scope.Thread == thread {
			return ErrProviderFallbackStopped
		}
		return err
	}
	f := s.Fallback
	if current.Key != f.Key || current.Provider != f.SourceProof.Provider {
		return errors.New("automatic provider source identity changed")
	}
	state, err := c.providerState()
	if err != nil || state == nil {
		return errors.New("automatic provider operation is unavailable")
	}
	o := state.Operation
	if o == nil || o.ID != f.ID || o.ExpectedRevision != f.Revision || o.Strategy != "fork-v2" || (o.Phase != "waiting" && o.Phase != "applying" && o.Phase != "recovery-required") || o.Automatic == nil || *o.Automatic != guard || o.Worker == nil || *o.Worker != f.Key || o.Target != f.Selection.Target.Provider || o.Model != f.Selection.Target.Model || o.ReasoningEffort != f.Selection.ReasoningEffort || o.SourceModel != f.SourceProof.Options.Model || o.SourceReasoningEffort != f.Selection.ReasoningEffort {
		return errors.New("automatic provider intent changed")
	}
	if binding, bound := state.Bindings[f.Key.Slug]; bound {
		row, exists := binding.Conversations[f.Key.OriginalThreadID]
		if !exists || row.ThreadID != thread || row.Provider != f.SourceProof.Provider || row.Member != f.Key.Member {
			return errors.New("automatic provider current source changed")
		}
	} else if thread != f.Key.OriginalThreadID {
		return errors.New("automatic provider original source changed")
	}
	boundary, err := session.ObservationIdentity(scope.Workspace, scope.Slug, filepath.Join(scope.Workspace, "work", scope.Slug), scope.Root)
	if err != nil || boundary != s.Boundary {
		return errors.New("automatic provider session changed")
	}
	config, err := c.ProviderFallbackConfig()
	if err != nil || config.Digest != f.Selection.PolicyDigest {
		return errors.New("automatic provider policy changed")
	}
	decision, err := (turnretry.SessionPolicy{Store: turnretry.PolicyStore{Root: c.RecoveryRoot, Workspace: c.workspace}, Scope: turnretry.PolicyScope{Workspace: scope.Workspace, Slug: scope.Slug, Root: scope.Root, Incarnation: s.Boundary}}).Decide(ctx, s)
	if err != nil || decision.Revision != f.SessionPolicyRevision || !decision.Allows(s) {
		return errors.New("automatic provider retry policy changed")
	}
	if err := c.checkProviderFallbackSource(ctx, *s); err != nil {
		return err
	}
	return acceptIntent()
}

// WithProviderFallbackCommittedPublication orders Stop against publication of
// execution permission for an already committed child. The provider owner must
// continuously hold its outer locks after proving this exact source/child map,
// committed operation, sealed history and current native settings. This method
// performs no native requests and does not authorize a fork or continuation.
// publish may only perform the one atomic recovery-record update; it must not
// acquire outer locks, enter retry admission or make native requests.
func (c *Client) WithProviderFallbackCommittedPublication(ctx context.Context, source, destination codexproviders.ResolvedBinding, guard codexproviders.AutomaticGuard, publish func() error) error {
	if publish == nil {
		return errors.New("fallback permission publication is unavailable")
	}
	if err := c.maintenanceAdmission(); err != nil {
		return err
	}
	if !c.RetryAvailable() || source.Key.Workspace != c.workspace || source.Socket != c.socket || destination.Socket != source.Socket || destination.Key != source.Key || source.ThreadID == "" || destination.ThreadID == "" || destination.ThreadID == source.ThreadID {
		return errors.New("fallback publication identity changed")
	}
	// B owns the frozen per-session revisions and global operation CAS. The
	// source proof does not contain a per-session revision; never substitute
	// Fallback.Revision, which is the separate global selection revision.
	scope := turnretry.Scope{Workspace: source.Key.Workspace, Slug: source.Key.Slug, Root: source.Key.RootThreadID, Thread: source.ThreadID, Socket: source.Socket}
	tx, err := c.RetryStore().Inspect(ctx, scope)
	if err != nil {
		return err
	}
	defer tx.Close()
	s := &tx.State
	if err := s.ValidateFallbackSource(guard); err != nil {
		return err
	}
	f := s.Fallback
	p := f.SourceProof
	if f.Key != source.Key || p.Provider != source.Provider || destination.Provider != f.Selection.Target.Provider || s.Binding == nil || s.Binding.Epoch != s.Epoch || s.Binding.Digest != p.BindingDigest || p.CommonInstructions != c.retryCommonInstructions {
		return errors.New("fallback publication source proof changed")
	}
	epoch, err := session.SocketIdentity(scope.Socket)
	if err != nil || epoch != p.SocketIdentity {
		return errors.New("fallback publication socket changed")
	}
	boundary, err := session.ObservationIdentity(scope.Workspace, scope.Slug, filepath.Join(scope.Workspace, "work", scope.Slug), scope.Root)
	if err != nil || boundary != s.Boundary {
		return errors.New("fallback publication session changed")
	}
	config, err := c.ProviderFallbackConfig()
	if err != nil || config.Digest != f.Selection.PolicyDigest {
		return errors.New("fallback publication policy changed")
	}
	decision, err := (turnretry.SessionPolicy{Store: turnretry.PolicyStore{Root: c.RecoveryRoot, Workspace: c.workspace}, Scope: turnretry.PolicyScope{Workspace: scope.Workspace, Slug: scope.Slug, Root: scope.Root, Incarnation: s.Boundary}}).Decide(ctx, s)
	if err != nil || decision.Revision != f.SessionPolicyRevision || !decision.Allows(s) {
		return errors.New("fallback publication retry policy changed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return publish()
}

func (c *Client) checkProviderFallbackSource(ctx context.Context, s turnretry.State) error {
	f := s.Fallback
	p := f.SourceProof
	epoch, err := session.SocketIdentity(s.Scope.Socket)
	if err != nil || epoch != p.SocketIdentity || s.Binding == nil || s.Binding.Digest != p.BindingDigest || s.Binding.Epoch != s.Epoch || !((session.RecoveryStore{Root: c.RecoveryRoot, Workspace: c.workspace}).AllowsImplicitResume(c.socket, s.Scope.Thread)) {
		return errors.New("automatic provider source execution is held")
	}
	policy, err := c.RetryPolicyResolver(ctx, s.Scope.Thread)
	if err != nil || !reflect.DeepEqual(policy, p.Options.ThreadPolicy) || p.CommonInstructions != c.retryCommonInstructions {
		return errors.New("automatic provider source access or instructions changed")
	}
	state, err := c.Client.ReadTurnState(ctx, s.Scope.Thread)
	if err != nil || !state.IsLoadedFailedTurn(f.Failure.Turn) || state.TerminalFailure == nil || state.TerminalFailure.Code != f.Failure.Code {
		return errors.New("automatic provider source is no longer the exact terminal failure")
	}
	settings, err := c.Client.ReadThreadSettings(ctx, s.Scope.Thread)
	if err != nil || settings.Model != p.Options.Model || settings.ReasoningEffort != p.Options.ReasoningEffort {
		return errors.New("automatic provider source settings changed")
	}
	provider, err := c.retryProvider(ctx, s.Scope)
	if err != nil || provider != p.Provider {
		return errors.New("automatic provider native source changed")
	}
	native, err := c.Client.ReadTurnContext(ctx, s.Scope.Thread, f.Failure.Turn)
	if err != nil {
		return err
	}
	data, err := json.Marshal(native)
	if err != nil || !reflect.DeepEqual(json.RawMessage(data), p.NativeContext) {
		return turnretry.ErrMissingProof
	}
	return authorizedNativePolicy(native, policy)
}

// AdmitProviderFallback runs after the provider locks have been released and
// ordinary destination runtime/roster/conversation admission is reacquired.
// Source release is saved first, then reread. Partial writes always retain the
// original destination/continuation identity and cannot revive source dispatch.
func (c *Client) AdmitProviderFallback(ctx context.Context, sourceScope turnretry.Scope, current codexproviders.ResolvedBinding, evidence string) error {
	destination, err := c.RetryScope(ctx, current.ThreadID)
	if err != nil {
		return err
	}
	source, err := c.RetryStore().Load(sourceScope)
	if err != nil {
		return err
	}
	f := source.Fallback
	if f == nil || f.Direction != "source" || f.Key != current.Key || source.Cancelled || current.Provider != f.Selection.Target.Provider {
		return errors.New("fallback lineage changed")
	}
	lineage, err := c.bindingReceiptTargets(current.ThreadID)
	if err != nil || lineage == nil || lineage.Current != current || len(lineage.Targets) < 2 {
		return errors.New("fallback committed lineage is unavailable")
	}
	child := lineage.Targets[0]
	if child.ThreadID != current.ThreadID || child.OperationID != f.ID || child.EvidenceDigest != evidence || lineage.Targets[1].ThreadID != sourceScope.Thread || lineage.Targets[1].Provider != f.SourceProof.Provider {
		return errors.New("fallback source-to-child evidence changed")
	}
	dst, err := c.RetryStore().Load(destination)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && dst.Fallback != nil && dst.Fallback.Direction == "destination" && dst.Fallback.ID == f.ID {
		return nil
	}
	policy, err := c.RetryPolicyResolver(ctx, destination.Thread)
	if err != nil {
		return err
	}
	binding, proof, err := c.freshFallbackDestination(ctx, source, destination, current, evidence, policy)
	if err != nil {
		return err
	}
	tx, err := c.RetryStore().Lock(ctx, sourceScope)
	if err != nil {
		return err
	}
	if tx.State.Fallback == nil || tx.State.Fallback.ID != f.ID || tx.State.Cancelled {
		tx.Close()
		return errors.New("fallback source was cancelled")
	}
	err = tx.State.ReleaseFallback(destination, evidence)
	if err == nil {
		err = tx.Save()
	}
	tx.Close()
	if err != nil {
		return err
	}
	// Do not use possibly uncommitted in-memory handoff state after Save.
	source, err = c.RetryStore().Load(sourceScope)
	if err != nil {
		return err
	}
	tx, err = c.RetryStore().Lock(ctx, destination)
	if err != nil {
		return err
	}
	defer tx.Close()
	binding.Epoch, proof.Epoch = tx.State.Epoch, tx.State.Epoch
	binding.Digest, _ = binding.Hash()
	proof.BindingDigest = binding.Digest
	proof.Digest, _ = proof.Hash()
	if err := tx.State.AdoptFallback(source, binding, proof); err != nil {
		return err
	}
	return tx.Save()
}

// This proof is deliberately distinct from an executed-turn retry proof. The
// inherited context describes the source execution; current destination settings
// and sealed fork lineage authorize only the new bounded continuation.
func (c *Client) freshFallbackDestination(ctx context.Context, source turnretry.State, scope turnretry.Scope, current codexproviders.ResolvedBinding, evidence string, policy codex.ThreadPolicy) (turnretry.Binding, turnretry.Snapshot, error) {
	f := source.Fallback
	p := f.SourceProof
	fail := func() (turnretry.Binding, turnretry.Snapshot, error) {
		return turnretry.Binding{}, turnretry.Snapshot{}, turnretry.ErrMissingProof
	}
	if p == nil || p.CommonInstructions != c.retryCommonInstructions || !reflect.DeepEqual(p.Options.ThreadPolicy, policy) || !c.allowImplicitResume(scope.Thread) {
		return fail()
	}
	config, err := c.ProviderFallbackConfig()
	if err != nil || config.Digest != f.Selection.PolicyDigest {
		return fail()
	}
	state, err := c.Client.ReadTurnState(ctx, scope.Thread)
	if err != nil || !state.IsLoadedFailedTurn(f.Failure.Turn) || state.TerminalFailure == nil || state.TerminalFailure.Code != f.Failure.Code {
		return fail()
	}
	if err := c.Client.RequireThreadIdle(ctx, scope.Thread, filepath.Join(scope.Workspace, "work", scope.Slug)); err != nil {
		return turnretry.Binding{}, turnretry.Snapshot{}, err
	}
	goal, err := c.HasActiveGoal(ctx, scope.Thread)
	if err != nil || goal {
		return fail()
	}
	settings, err := c.Client.ReadThreadSettings(ctx, scope.Thread)
	if err != nil || settings.Model != f.Selection.Target.Model || settings.ReasoningEffort != f.Selection.ReasoningEffort {
		return fail()
	}
	provider, err := c.retryProvider(ctx, scope)
	if err != nil || provider != f.Selection.Target.Provider || provider != current.Provider {
		return fail()
	}
	// Paginated fork children can reference the parent's history without a
	// local inherited turn_context. Recheck that exact historical source;
	// sealed lineage plus fresh child state/settings supplies destination
	// authority, independently of this historical execution evidence.
	native, err := c.Client.ReadTurnContext(ctx, source.Scope.Thread, f.Failure.Turn)
	if err != nil {
		return fail()
	}
	var expected codex.TurnContext
	if json.Unmarshal(p.NativeContext, &expected) != nil {
		return fail()
	}
	if !reflect.DeepEqual(native, expected) || authorizedNativePolicy(native, policy) != nil {
		return fail()
	}
	epoch, err := session.SocketIdentity(scope.Socket)
	if err != nil || epoch != p.SocketIdentity {
		return fail()
	}
	b := turnretry.Binding{Epoch: 1, SocketIdentity: epoch, Provider: current.Provider, Policy: policy, CommonInstructions: c.retryCommonInstructions}
	b.Digest, _ = b.Hash()
	proof := turnretry.Snapshot{Epoch: 1, Version: 1, ID: "provider-fallback:" + f.ID, Turn: f.Failure.Turn, Origin: "provider-fallback", Provider: current.Provider, Mode: p.Mode, CommonInstructions: c.retryCommonInstructions, SocketIdentity: epoch, BindingDigest: b.Digest, TextDigest: p.TextDigest, Proven: true, Options: p.Options}
	proof.Options.Model, proof.Options.ReasoningEffort = f.Selection.Target.Model, f.Selection.ReasoningEffort
	proof.NativeContext, _ = json.Marshal(struct {
		Current   codexproviders.ResolvedBinding `json:"current"`
		Source    turnretry.Scope                `json:"source"`
		Operation string                         `json:"operation"`
		Evidence  string                         `json:"evidence"`
		Native    codex.TurnContext              `json:"native"`
	}{current, source.Scope, f.ID, evidence, native})
	proof.Digest, _ = proof.Hash()
	return b, proof, nil
}

func (c *Client) checkFallbackDestination(ctx context.Context, scope turnretry.Scope, proof turnretry.Snapshot, state turnretry.State) error {
	f := state.Fallback
	if f == nil || f.Direction != "destination" || f.Destination == nil || *f.Destination != scope || state.Cancelled || proof.ID != "provider-fallback:"+f.ID || proof.Turn != f.Failure.Turn {
		return turnretry.ErrMissingProof
	}
	source, err := c.RetryStore().Load(f.Source)
	if err != nil || source.Fallback == nil || source.Fallback.ID != f.ID || source.Fallback.Phase != "released" || source.Cancelled {
		return turnretry.ErrMissingProof
	}
	lineage, err := c.bindingReceiptTargets(scope.Thread)
	if err != nil || lineage == nil {
		return turnretry.ErrMissingProof
	}
	policy, err := c.RetryPolicyResolver(ctx, scope.Thread)
	if err != nil {
		return err
	}
	_, fresh, err := c.freshFallbackDestination(ctx, source, scope, lineage.Current, f.EvidenceDigest, policy)
	if err != nil {
		return err
	}
	fresh.Epoch, fresh.BindingDigest = proof.Epoch, proof.BindingDigest
	fresh.Digest, _ = fresh.Hash()
	if fresh.Digest != proof.Digest || !reflect.DeepEqual(fresh.NativeContext, proof.NativeContext) {
		return turnretry.ErrMissingProof
	}
	return nil
}
