package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// Host requests own the runtime and team locks. In particular, never dispatch a
// provider request while holding the ordinary conversation mutation admission.
func (s *Server) resolveWorkerProvider(request conversation.ResolveRequest, slug, address string) (conversation.Target, error) {
	summary, err := session.Find(s.config.Workspace, slug)
	if err != nil || summary.Archived || summary.Codex.ThreadID == "" {
		return conversation.Target{}, errors.New("worker provider session is unavailable")
	}
	if address == "" {
		address = "lead"
	}
	if address != "lead" {
		store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return conversation.Target{}, err
		}
		if _, err := readyConversationMember(store, slug, summary.Codex.ThreadID, address); err != nil {
			return conversation.Target{}, err
		}
	}
	provider := codexWorkerProvider{server: s, slug: slug, address: address, identity: request.ID}
	return conversation.Target{Client: workerProviderConversationClient{Client: s.config.Codex, provider: provider, root: summary.Codex.ThreadID}, ThreadID: request.ID,
		Directory: filepath.Join(s.config.Workspace, "work", slug), MutationLock: s.messageLock(request.ID),
		Capabilities: conversation.Capabilities{WorkerProvider: true}, WorkerProvider: provider}, nil
}

type workerProviderConversationClient struct {
	conversation.Client
	provider codexWorkerProvider
	root     string
}

// The provider group addresses a logical worker, including while its native
// binding is reserved. It verifies retained ownership without loading or sending
// to an opaque ID as though that ID were a native thread.
func (c workerProviderConversationClient) VerifyThread(ctx context.Context, thread, directory string) error {
	p := c.provider
	if thread != p.identity || directory != filepath.Join(p.server.config.Workspace, "work", p.slug) {
		return errors.New("worker provider scope changed")
	}
	summary, err := session.Find(p.server.config.Workspace, p.slug)
	if err != nil || summary.Archived || summary.Codex.ThreadID != c.root {
		return errors.New("worker provider origin changed")
	}
	if p.address != "lead" {
		store, err := teamruntime.NewStore(p.server.config.UserStateRoot, p.server.config.Workspace)
		if err != nil {
			return err
		}
		_, err = readyConversationMember(store, p.slug, c.root, p.address)
		return err
	}
	return nil
}

type codexWorkerProvider struct {
	server                  *Server
	slug, address, identity string
}

type workerProviderSnapshot struct {
	state   codexproviders.State
	catalog codexproviders.Catalog
	key     codexproviders.BindingKey
	current codexproviders.ResolvedBinding
	view    backend.WorkerProviderState
}

// A digest makes the revision opaque and binds it to the full retained identity,
// selection revision and authoritative settings. Source settings always come
// from a fresh server read, never from decoding browser-supplied fields.
func workerProviderRevision(key codexproviders.BindingKey, revision uint64, model, effort string) string {
	data, _ := json.Marshal(struct {
		Key      codexproviders.BindingKey
		Revision uint64
		Model    string
		Effort   string
	}{key, revision, model, effort})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func providerDisposition(code string, err error) error {
	return &backend.WorkerProviderError{Code: code, Err: err}
}

func (p codexWorkerProvider) snapshot(ctx context.Context, id backend.Identity) (workerProviderSnapshot, error) {
	var result workerProviderSnapshot
	if id.ConversationID != p.identity {
		return result, providerDisposition("stale_revision", errors.New("worker identity changed"))
	}
	s := p.server
	selected, err := readHostProfileIdentity(s.config.HostProfile)
	if err != nil || selected != s.hostProfile {
		return result, providerDisposition("provider_unavailable", err)
	}
	result.catalog, result.state, err = s.providerState()
	if err != nil {
		return result, providerDisposition("provider_unavailable", err)
	}
	summary, err := session.Find(s.config.Workspace, p.slug)
	if err != nil || summary.Archived {
		return result, providerDisposition("stale_revision", err)
	}
	original := summary.Codex.ThreadID
	var saved *teamruntime.Member
	if p.address != "lead" {
		store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return result, err
		}
		member, err := readyConversationMember(store, p.slug, original, p.address)
		if err != nil {
			return result, providerDisposition("stale_revision", err)
		}
		original, saved = member.Thread, &member
	}
	authority, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, p.slug, s.config.Workspace)
	if err != nil {
		return result, providerDisposition("provider_unavailable", err)
	}
	result.current, err = authority.ResolveCodexBinding(summary, result.state, p.address, original, true)
	if err != nil {
		return result, providerDisposition("provider_unavailable", err)
	}
	result.key = result.current.Key
	reader, ok := s.config.Codex.(interface {
		ReadThreadSettings(context.Context, string) (codex.ThreadSettings, error)
	})
	if !ok {
		return result, providerDisposition("provider_unavailable", errors.New("authoritative worker settings are unavailable"))
	}
	settings, err := reader.ReadThreadSettings(ctx, result.current.ThreadID)
	if err != nil {
		return result, providerDisposition("provider_unavailable", err)
	}
	// Retained member settings govern the next assignment, including after a
	// fallback. An incomplete native/roster projection cannot be called confirmed.
	if saved != nil && (saved.Model != settings.Model || saved.Effort != settings.ReasoningEffort) {
		return result, providerDisposition("provider_unavailable", errors.New("worker settings projection is incomplete"))
	}
	_, explicit := result.state.WorkerOverride(result.key)
	result.view = backend.WorkerProviderState{
		Revision:   workerProviderRevision(result.key, result.state.BindingRevision, settings.Model, settings.ReasoningEffort),
		ProviderID: result.state.WorkerProvider(result.key), Inherited: !explicit,
		DefaultProviderID: result.state.Provider(p.slug, summary.Codex.ThreadID),
		Model:             settings.Model, ReasoningEffort: settings.ReasoningEffort, Daybreak: settings.Daybreak,
		Choices: []backend.ProviderChoice{},
	}
	for _, provider := range result.catalog.Providers {
		result.view.Choices = append(result.view.Choices, backend.ProviderChoice{ID: provider.ID, Label: provider.Label})
	}
	return result, nil
}

func (p codexWorkerProvider) ReadWorkerProvider(ctx context.Context, id backend.Identity) (backend.WorkerProviderState, error) {
	snapshot, err := p.snapshot(ctx, id)
	return snapshot.view, err
}

func (p codexWorkerProvider) WorkerProviderModels(ctx context.Context, id backend.Identity, provider string) ([]backend.Model, error) {
	snapshot, err := p.snapshot(ctx, id)
	if err != nil {
		return nil, err
	}
	if _, err := snapshot.catalog.Find(provider); err != nil {
		return nil, providerDisposition("invalid_target", err)
	}
	models, err := p.server.modelsForProvider(ctx, snapshot.catalog, provider)
	if err != nil {
		return nil, providerDisposition("provider_unavailable", err)
	}
	// The presentation structs intentionally have the same model wire contract.
	data, err := json.Marshal(models)
	var result []backend.Model
	if err == nil {
		err = json.Unmarshal(data, &result)
	}
	return result, err
}

func workerProviderIntent(operationID string, receipt codexproviders.RequestReceipt) backend.WorkerProviderChange {
	change := backend.WorkerProviderChange{OperationID: operationID, Inherit: receipt.Inherit,
		ExpectedRevision: workerProviderRevision(*receipt.Worker, receipt.ExpectedRevision, receipt.SourceModel, receipt.SourceReasoningEffort)}
	if !receipt.Inherit {
		provider := receipt.Target
		change.ProviderID = &provider
	}
	if receipt.Model != "" {
		model := receipt.Model
		change.Model = &model
	}
	if receipt.ReasoningEffort != "" {
		effort := receipt.ReasoningEffort
		change.ReasoningEffort = &effort
	}
	return change
}

func (p codexWorkerProvider) operation(ctx context.Context, id backend.Identity, operationID string, snapshot workerProviderSnapshot) (backend.WorkerProviderOperation, error) {
	receipt, ok := snapshot.state.Receipts[operationID]
	if !ok || receipt.Worker == nil || *receipt.Worker != snapshot.key {
		return backend.WorkerProviderOperation{}, providerDisposition("operation_not_found", nil)
	}
	result := backend.WorkerProviderOperation{OperationID: operationID, Requested: workerProviderIntent(operationID, receipt)}
	o := snapshot.state.Operation
	if o == nil || o.ID != operationID {
		// Intent receipts outlive progress. They do not prove an old operation's
		// result after another switch, and must never manufacture completion.
		result.State, result.Reason = "failed", "operation_superseded"
		return result, nil
	}
	result.State = map[string]string{"waiting": "waiting", "applying": "running", "applied": "completed", "failed": "failed", "canceled": "cancelled", "recovery-required": "recovery_required"}[o.Phase]
	if result.State == "" {
		return result, providerDisposition("provider_unavailable", nil)
	}
	if result.State == "completed" {
		model, effort := receipt.Model, receipt.ReasoningEffort
		if model == "" {
			model = receipt.SourceModel
		}
		if effort == "" {
			effort = receipt.SourceReasoningEffort
		}
		if snapshot.view.ProviderID != receipt.Target || snapshot.view.Inherited != receipt.Inherit ||
			snapshot.view.Model != model || snapshot.view.ReasoningEffort != effort {
			result.State, result.Reason = "failed", "operation_result_unavailable"
			return result, nil
		}
		result.Applied = &snapshot.view
	}
	return result, nil
}

func (p codexWorkerProvider) ReadWorkerProviderOperation(ctx context.Context, id backend.Identity, operationID string) (backend.WorkerProviderOperation, error) {
	snapshot, err := p.snapshot(ctx, id)
	if err != nil {
		return backend.WorkerProviderOperation{}, err
	}
	return p.operation(ctx, id, operationID, snapshot)
}

func (p codexWorkerProvider) ChangeWorkerProvider(ctx context.Context, id backend.Identity, change backend.WorkerProviderChange) (backend.WorkerProviderOperation, error) {
	snapshot, err := p.snapshot(ctx, id)
	if err != nil {
		return backend.WorkerProviderOperation{}, err
	}
	if _, accepted := snapshot.state.Receipts[change.OperationID]; accepted {
		result, err := p.operation(ctx, id, change.OperationID, snapshot)
		if err != nil || !reflect.DeepEqual(result.Requested, change) {
			return result, providerDisposition("operation_conflict", err)
		}
		return result, nil
	}
	if change.ExpectedRevision != snapshot.view.Revision {
		return backend.WorkerProviderOperation{}, providerDisposition("stale_revision", nil)
	}
	if snapshot.view.Model == "" || snapshot.view.ReasoningEffort == "" {
		return backend.WorkerProviderOperation{}, providerDisposition("provider_unavailable", errors.New("current worker settings are unproved"))
	}
	target := snapshot.view.DefaultProviderID
	if change.ProviderID != nil {
		target = *change.ProviderID
	}
	if _, err := snapshot.catalog.Find(target); err != nil {
		return backend.WorkerProviderOperation{}, providerDisposition("invalid_target", err)
	}
	arguments := []string{"provider", "request", p.server.config.WorkspaceName, target, change.OperationID,
		"--session", p.slug, "--worker", p.address, "--worker-identity", codexproviders.WorkerSelectionID(snapshot.key),
		"--expected-revision", strconv.FormatUint(snapshot.state.BindingRevision, 10),
		"--source-model", snapshot.view.Model, "--source-reasoning-effort", snapshot.view.ReasoningEffort}
	if change.Inherit {
		arguments = append(arguments, "--inherit")
	}
	if change.Model != nil {
		arguments = append(arguments, "--model", *change.Model)
	}
	if change.ReasoningEffort != nil {
		arguments = append(arguments, "--reasoning-effort", *change.ReasoningEffort)
	}
	commandCtx, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	command := exec.CommandContext(commandCtx, filepath.Join(p.server.config.HostProfile, "bin", "workspace-host"), arguments...)
	diagnostic := boundedCoordinationBuffer{limit: 4096, truncate: true}
	command.Stderr = &diagnostic
	err = command.Run()
	// The host refuses a busy request under the lock after checking for
	// replay. Recheck the receipt independently because the competing
	// switch can temporarily make the worker's settings unavailable.
	if err != nil && strings.Contains(diagnostic.String(), "workspace-host: provider_request stage=rejected_busy\n") {
		_, fresh, stateErr := p.server.providerState()
		if _, accepted := fresh.Receipts[change.OperationID]; stateErr == nil && !accepted {
			return backend.WorkerProviderOperation{OperationID: change.OperationID, Requested: change, State: "failed", Reason: "switch_in_progress"}, nil
		}
	}
	// A lost host acknowledgement is reconciled by the same ID before erroring.
	result, readErr := p.ReadWorkerProviderOperation(ctx, id, change.OperationID)
	if readErr == nil {
		if !reflect.DeepEqual(result.Requested, change) {
			return result, providerDisposition("operation_conflict", nil)
		}
		return result, nil
	}
	if err != nil {
		stderr := diagnostic.String()
		if len(stderr) > 4096 {
			stderr = stderr[:4096]
		}
		p.server.config.Logger.Printf("worker provider request host failure operation=%s error=%q stderr_prefix=%q", change.OperationID, fmt.Sprint(err), stderr)
		if strings.Contains(diagnostic.String(), "worker selection revision changed") || strings.Contains(diagnostic.String(), "worker original identity changed") {
			return backend.WorkerProviderOperation{}, providerDisposition("stale_revision", err)
		}
	}
	return backend.WorkerProviderOperation{}, providerDisposition("provider_unavailable", readErr)
}

var _ backend.WorkerProviderClient = codexWorkerProvider{}
