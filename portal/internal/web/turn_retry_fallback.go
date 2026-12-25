package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/providerfallback"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type retryFallbackPlanner struct {
	server *Server
	client *workspacecodex.Client
	id     string
}

func fallbackInputRequest(request conversation.ResolveRequest) bool {
	if request.Method != http.MethodPost && request.Method != http.MethodPatch {
		return false
	}
	switch request.Operation {
	case "message", "queue", "queue/start", "settings":
		return true
	}
	return false
}

// This is only a wait hint. Ordinary resolution and managed admission still
// validate package, runtime, current binding and retry state before dispatch.
func (s *Server) pendingConversationFallback(ctx context.Context, id string) error {
	client, ok := s.config.Codex.(interface {
		RequireProviderFallbackInput(context.Context, string) error
	})
	if !ok {
		return nil
	}
	slug, address, valid := parseTeamConversationID(id)
	if !valid {
		return errors.New("invalid session identity")
	}
	summary, err := session.Find(s.config.Workspace, slug)
	if err != nil {
		return err
	}
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		return err
	}
	thread := summary.Codex.ThreadID
	if address == "" {
		address = "lead"
	} else {
		member, err := readyConversationMember(store, slug, summary.Codex.ThreadID, address)
		if err != nil {
			return err
		}
		thread = member.Thread
	}
	if summary.Codex.BindingSchema >= 3 {
		current, err := store.ResolveHistoryConversation(slug, summary.Codex.ThreadID, address, thread)
		if err != nil {
			return err
		}
		thread = current.ThreadID
	}
	return client.RequireProviderFallbackInput(ctx, thread)
}

// resolveProviderFallbackControl preserves exact-token cancellation while the
// provider owner holds runtime EX. It returns only reads and Stop for the exact
// accepted original worker/source ledger. It cannot load, send, retry now,
// recover a provider operation, or authorize an ordinary conversation mutation.
func (s *Server) resolveProviderFallbackControl(ctx context.Context, request conversation.ResolveRequest, slug, address string) (conversation.Target, bool, error) {
	if request.Operation != "retry/stop" && request.Operation != "retry/activity" && request.Operation != "retry" {
		return conversation.Target{}, false, nil
	}
	client, ok := s.config.Codex.(turnRetryClient)
	if !ok || !client.RetryAvailable() {
		return conversation.Target{}, false, nil
	}
	_, state, err := s.providerState()
	if errors.Is(err, os.ErrNotExist) {
		return conversation.Target{}, false, nil
	}
	if err != nil {
		return conversation.Target{}, true, err
	}
	o := state.Operation
	if o == nil || o.Automatic == nil || o.Worker == nil || o.Worker.Slug != slug || (o.Phase != "waiting" && o.Phase != "applying" && o.Phase != "recovery-required") {
		return conversation.Target{}, false, nil
	}
	if address == "" {
		address = "lead"
	}
	if o.Worker.Member != address {
		return conversation.Target{}, false, nil
	}
	selected, err := readHostProfileIdentity(s.config.HostProfile)
	if err != nil || selected != s.hostProfile {
		return conversation.Target{}, true, errors.New("fallback control package changed")
	}
	summary, err := session.Find(s.config.Workspace, slug)
	if err != nil || summary.Archived || summary.Lifecycle != "active" || summary.Codex.ThreadID != o.Worker.RootThreadID || summary.Codex.SocketPath != state.Socket {
		return conversation.Target{}, true, errors.New("fallback control session changed")
	}
	original := summary.Codex.ThreadID
	if address != "lead" {
		store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return conversation.Target{}, true, err
		}
		member, err := readyConversationMember(store, slug, summary.Codex.ThreadID, address)
		if err != nil {
			return conversation.Target{}, true, err
		}
		original = member.Thread
	}
	authority, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, slug, s.config.Workspace)
	if err != nil || authority.State != "ready" || authority.TmuxIdentity != o.Worker.Incarnation || authority.CodexThreadID != summary.Codex.ThreadID || authority.CodexSocketPath != state.Socket || o.Worker.Workspace != s.config.Workspace || o.Worker.OriginalThreadID != original {
		return conversation.Target{}, true, errors.New("fallback control original worker changed")
	}
	thread := original
	if binding, bound := state.Bindings[slug]; bound {
		row, exists := binding.Conversations[original]
		if !exists || row.Member != address {
			return conversation.Target{}, true, errors.New("fallback control binding changed")
		}
		thread = row.ThreadID
		if row.OperationID == o.ID {
			targets, err := state.ReceiptTargets(*o.Worker, true, func(op string) ([]byte, error) {
				return codexproviders.ReadBindingEvidence(s.config.UserStateRoot, s.config.WorkspaceName, op)
			})
			if err != nil || len(targets) < 2 {
				return conversation.Target{}, true, errors.New("fallback control source lineage is unavailable")
			}
			thread = targets[1].ThreadID
		}
	}
	scope := turnretry.Scope{Workspace: s.config.Workspace, Slug: slug, Root: summary.Codex.ThreadID, Thread: thread, Socket: state.Socket}
	source, err := client.RetryStore().Load(scope)
	if err != nil || source.Fallback == nil || source.Fallback.Direction != "source" || source.Fallback.Key != *o.Worker || source.FallbackGuard() != *o.Automatic || source.Fallback.ID != o.ID {
		return conversation.Target{}, true, errors.New("fallback control intent changed")
	}
	identity, err := policyScope(summary)
	if err != nil || source.Boundary != identity.Incarnation {
		return conversation.Target{}, true, errors.New("fallback control incarnation changed")
	}
	provider := retryProvider{server: s, client: client, scope: scope}
	return conversation.Target{Client: s.config.Codex, ThreadID: thread, Directory: filepath.Join(s.config.Workspace, "work", slug), Capabilities: conversation.Capabilities{Read: true, Retry: true, RetryActivity: true}, Retry: provider, RetryActivity: provider, MutationLock: s.messageLock(request.ID)}, true, nil
}

func (p retryProvider) fallbackOwner(ctx context.Context) (retryProvider, error) {
	managed, ok := p.client.(*workspacecodex.Client)
	if !ok {
		return p, nil
	}
	state, err := p.client.RetryStore().Load(p.scope)
	if err == nil && state.Fallback != nil {
		return p, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return p, err
	}
	// Retained source status remains visible during the commit-to-admission
	// window, even if package configuration was disabled in the meantime.
	lineage, err := managed.ProviderFallbackSource(ctx, p.scope.Thread)
	if err != nil {
		return p, err
	}
	if lineage != nil {
		p.scope = lineage.Scope
	}
	return p, nil
}

func (p retryFallbackPlanner) worker(ctx context.Context) (workerProviderSnapshot, error) {
	slug, address, valid := parseTeamConversationID(p.id)
	if !valid {
		return workerProviderSnapshot{}, errors.New("fallback worker is unavailable")
	}
	if address == "" {
		address = "lead"
	}
	return (codexWorkerProvider{server: p.server, slug: slug, address: address, identity: p.id}).snapshot(ctx, backend.Identity{ConversationID: p.id})
}

func (p retryFallbackPlanner) PlanFallback(ctx context.Context, scope turnretry.Scope, state *turnretry.State, o turnretry.Observation) (*turnretry.FallbackPlan, error) {
	// A verified viewer can withdraw new automatic routing while the
	// original runtime retains the policy needed for pending operations.
	if p.server != nil && p.server.config.CodexDaybreakPolicyRoot != "" {
		viewer, err := providerfallback.Read(filepath.Join(p.server.config.CodexDaybreakPolicyRoot, "share/dev-workspace/provider-fallback.json"))
		if err != nil || viewer.Schema != 0 && len(viewer.Rules) == 0 {
			return nil, err
		}
	}
	config, err := p.client.ProviderFallbackConfig()
	if err != nil {
		return nil, err
	}
	if config.Schema == 0 || len(config.Rules) == 0 {
		return nil, nil
	}
	proof := state.Proof(o.Turn)
	if proof == nil {
		return nil, turnretry.ErrMissingProof
	}
	worker, err := p.worker(ctx)
	if err != nil {
		return nil, err
	}
	e := providerfallback.FailureEvent{Backend: "codex", WorkerIdentity: codexproviders.WorkerSelectionID(worker.key), BindingRevision: worker.state.BindingRevision, Thread: scope.Thread, Turn: o.Turn, Provider: proof.Provider, Model: proof.Options.Model, ReasoningEffort: proof.Options.ReasoningEffort, Category: providerfallback.CodexCategory(o.Status, o.Code), ProofDigest: proof.Digest}
	selection := config.Match(e, int(state.Transitions))
	if selection == nil {
		return nil, nil
	}
	if worker.current.ThreadID != scope.Thread || worker.current.Provider != proof.Provider || worker.view.Model != proof.Options.Model || worker.view.ReasoningEffort != proof.Options.ReasoningEffort || proof.Options.ReasoningEffort == "" {
		return nil, turnretry.ErrMissingProof
	}
	if _, err := worker.catalog.Find(selection.Target.Provider); err != nil {
		return nil, err
	}
	models, err := codexproviders.ReadModelsWithOptions(ctx, p.server.config.HostProfile, scope.Workspace, p.server.config.WorkspaceName, selection.Target.Provider, codex.ModelListOptions{IncludeHidden: true})
	if err != nil {
		return nil, err
	}
	_, err = codex.ResolveForkThreadSettings(models, codex.ThreadSettings{Model: proof.Options.Model, ReasoningEffort: proof.Options.ReasoningEffort}, codex.ThreadSettings{Model: selection.Target.Model})
	if err != nil {
		return nil, err
	}
	if err := p.client.Client.RequireThreadIdle(ctx, scope.Thread, filepath.Join(scope.Workspace, "work", scope.Slug)); err != nil {
		return nil, err
	}
	if goal, err := p.client.HasActiveGoal(ctx, scope.Thread); err != nil || goal {
		return nil, errors.New("fallback source has active or unproved goal work")
	}
	return &turnretry.FallbackPlan{Key: worker.key, Revision: worker.state.BindingRevision, Selection: *selection}, nil
}

// fallbackSource finds only the exact current source or the immediate sealed
// predecessor of this worker's current binding. It never searches guessed native
// children or adopts an unrelated old retry record.
func (p retryFallbackPlanner) fallbackSource(ctx context.Context) (workerProviderSnapshot, *turnretry.State, error) {
	worker, err := p.worker(ctx)
	if err != nil {
		return worker, nil, err
	}
	scope, err := p.client.RetryScope(ctx, worker.current.ThreadID)
	if err != nil {
		return worker, nil, err
	}
	current, err := p.client.RetryStore().Load(scope)
	if err == nil && current.Fallback != nil {
		if current.Fallback.Direction == "source" && current.Fallback.Key == worker.key {
			return worker, &current, nil
		}
		if current.Fallback.Direction == "destination" {
			return worker, nil, nil
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return worker, nil, err
	}
	source, err := p.client.ProviderFallbackSource(ctx, worker.current.ThreadID)
	return worker, source, err
}

// advanceProviderFallback is invoked outside Step's admission and runtime locks.
// The existing host provider worker owns switch execution/recovery. Destination
// admission reacquires the ordinary conversation locks before any continuation.
func (s *Server) advanceProviderFallback(ctx context.Context, client turnRetryClient, id string) error {
	managed, ok := client.(*workspacecodex.Client)
	if !ok {
		return nil
	}
	config, err := managed.ProviderFallbackConfig()
	if err != nil {
		return err
	}
	if config.Schema == 0 {
		return nil
	}
	p := retryFallbackPlanner{server: s, client: managed, id: id}
	worker, source, err := p.fallbackSource(ctx)
	if err != nil {
		return err
	}
	if source == nil {
		return nil
	}
	f := source.Fallback
	if source.Cancelled {
		return nil
	}
	decision, err := (turnretry.SessionPolicy{Store: policyStore(client), Scope: turnretry.PolicyScope{Workspace: source.Scope.Workspace, Slug: source.Scope.Slug, Root: source.Scope.Root, Incarnation: source.Boundary}}).Decide(ctx, source)
	if err != nil {
		return err
	}
	if !decision.Allows(source) {
		return s.cancelProviderFallback(ctx, client, source.Scope, f.ID, "disabled")
	}
	if worker.current.ThreadID == source.Scope.Thread {
		if config.Digest != f.Selection.PolicyDigest {
			return s.holdProviderFallback(ctx, client, source.Scope, f.ID, "fallback_policy_changed")
		}
		if worker.state.Operation != nil && worker.state.Operation.ID != f.ID && (worker.state.Operation.Phase == "waiting" || worker.state.Operation.Reserved()) {
			return s.holdProviderFallback(ctx, client, source.Scope, f.ID, "fallback_switch_waiting")
		}
		if worker.state.Operation != nil && worker.state.Operation.ID == f.ID && worker.state.Operation.Phase != "waiting" {
			return s.holdProviderFallback(ctx, client, source.Scope, f.ID, "fallback_switch_recovery")
		}
		if _, accepted := worker.state.Receipts[f.ID]; !accepted && (worker.state.Operation == nil || worker.state.Operation.ID != f.ID) && worker.state.BindingRevision != f.Revision {
			return managed.RefreshProviderFallbackRevision(ctx, source.Scope, f.ID, worker.current, worker.state.BindingRevision)
		}
		tx, err := client.RetryStore().Lock(ctx, source.Scope)
		if err != nil {
			return err
		}
		if err = tx.State.ValidateFallbackSource(source.FallbackGuard()); err == nil {
			tx.State.Fallback.Phase = "switching"
			tx.State.Reason = "fallback_switch_waiting"
			err = tx.Save()
		}
		tx.Close()
		if err != nil {
			return err
		}
		args := []string{"provider", "request", s.config.WorkspaceName, f.Selection.Target.Provider, f.ID, "--session", f.Key.Slug, "--worker", f.Key.Member, "--worker-identity", codexproviders.WorkerSelectionID(f.Key), "--expected-revision", strconv.FormatUint(f.Revision, 10), "--model", f.Selection.Target.Model, "--reasoning-effort", f.Selection.ReasoningEffort, "--source-model", f.SourceProof.Options.Model, "--source-reasoning-effort", f.Selection.ReasoningEffort, "--retry-transition", f.ID, "--source-failed-turn", f.Failure.Turn, "--source-proof-digest", f.ProofDigest, "--retry-epoch", strconv.FormatUint(f.SourceEpoch, 10)}
		command := exec.CommandContext(ctx, filepath.Join(s.config.HostProfile, "bin/workspace-host"), args...)
		command.Dir = s.config.Workspace
		// Host stderr can contain private native diagnostics. The existing
		// provider status owns user-visible progress and recovery details.
		if err := command.Run(); err != nil {
			return s.holdProviderFallback(ctx, client, source.Scope, f.ID, "fallback_switch_recovery")
		}
		return nil
	}
	targets, err := worker.state.ReceiptTargets(worker.key, true, func(op string) ([]byte, error) {
		return codexproviders.ReadBindingEvidence(s.config.UserStateRoot, s.config.WorkspaceName, op)
	})
	if err != nil || len(targets) < 2 || targets[0].OperationID != f.ID || targets[1].ThreadID != source.Scope.Thread {
		return errors.New("fallback committed destination changed")
	}
	target, err := s.resolveConversation(ctx, conversation.ResolveRequest{ID: id, Operation: "automatic-retry", Method: http.MethodPost, Mutation: true})
	if err != nil {
		return err
	}
	defer target.Release()
	if err := target.MutationLock.Lock(ctx); err != nil {
		return err
	}
	defer target.MutationLock.Unlock()
	if target.ThreadID != worker.current.ThreadID {
		return errors.New("fallback current worker changed")
	}
	if err := managed.AdmitProviderFallback(ctx, source.Scope, worker.current, targets[0].EvidenceDigest); err != nil {
		_ = s.holdProviderFallback(ctx, client, source.Scope, f.ID, "fallback_continuation_held")
		return err
	}
	return nil
}

func (s *Server) holdProviderFallback(ctx context.Context, client turnRetryClient, scope turnretry.Scope, id, reason string) error {
	tx, err := client.RetryStore().Lock(ctx, scope)
	if err != nil {
		return err
	}
	defer tx.Close()
	if tx.State.Fallback == nil || tx.State.Fallback.ID != id {
		return errors.New("fallback identity changed")
	}
	if tx.State.Cancelled {
		return nil
	}
	tx.State.Reason = reason
	return tx.Save()
}

func (s *Server) cancelProviderFallback(ctx context.Context, client turnRetryClient, scope turnretry.Scope, id, reason string) error {
	tx, err := client.RetryStore().Lock(ctx, scope)
	if err != nil {
		return err
	}
	defer tx.Close()
	if tx.State.Fallback == nil || tx.State.Fallback.ID != id {
		return errors.New("fallback identity changed")
	}
	if tx.State.Cancelled {
		return nil
	}
	tx.State.Cancel(reason)
	return tx.Save()
}
