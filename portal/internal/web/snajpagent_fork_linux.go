//go:build linux

package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/google/uuid"
)

const (
	snajpagentForkRequestTimeout    = 90 * time.Second
	snajpagentForkAcceptanceTimeout = 15 * time.Second
	snajpagentWholeSoloForkTimeout  = 180 * time.Second
	snajpagentWholeTeamForkTimeout  = 360 * time.Second
)

type snajpagentForkForm struct {
	Name                        string `json:"name"`
	CreationDate                string `json:"creationDate"`
	Sensitive                   bool   `json:"sensitive,omitempty"`
	BrowserNotificationsEnabled *bool  `json:"browserNotificationsEnabled,omitempty"`
	WholeSession                bool   `json:"wholeSession,omitempty"`
	Provider                    string `json:"provider,omitempty"`
	Model                       string `json:"model,omitempty"`
	Effort                      string `json:"reasoningEffort,omitempty"`
	AutomaticGoals              *bool  `json:"automaticGoals,omitempty"`
}

type snajpagentForkSource struct {
	scope        SnajpagentReceiptScope
	audience     snajpagentHistoryAudience
	custody      sessionlaunch.LeadCustody
	selection    snajpagentFrontierSelection
	receipt      snajpagentCreationReceipt
	snapshot     history.ForkSnapshot
	goalRevision uint64
	goals        ownerlaunch.ForkGoals
}

func (s *Server) snajpagentForkRequest(w http.ResponseWriter, r *http.Request, slug string) bool {
	store := session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
	binding, err := store.LoadRetained(slug)
	if err != nil || binding.Backend != snajpagentNewBackend || binding.State != "ready" {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	runtime := s.snajpagentHistoryIssuer()
	if runtime == nil {
		http.NotFound(w, r)
		return true
	}
	if !s.snajpagentWebIngress(r) {
		http.NotFound(w, r)
		return true
	}
	values := r.Header.Values(snajpagentConversationScopeHeader)
	scope := s.snajpagentHistoryScope(slug)
	runtime.publication.RLock()
	grant := runtime.grants[scope]
	runtime.publication.RUnlock()
	if len(values) != 1 || grant == nil || values[0] != grant.scope || grant.audience.archived {
		http.NotFound(w, r)
		return true
	}
	var form snajpagentForkForm
	if !s.decodeJSON(w, r, &form) {
		return true
	}
	if !form.WholeSession && runtime.services.protected.admitForkTransfer == nil {
		http.NotFound(w, r)
		return true
	}
	if !form.WholeSession && (form.Provider != "" || form.Model != "" || form.Effort != "" || form.AutomaticGoals != nil) {
		s.writeError(w, r, http.StatusBadRequest, "Invalid session request.")
		return true
	}
	started := time.Now()
	timeout := s.snajpagentForkTimeout(binding, grant, form.WholeSession)
	ctx, cancel := context.WithDeadline(r.Context(), started.Add(timeout))
	defer cancel()
	stopServer := context.AfterFunc(s.operationContext, cancel)
	defer stopServer()
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	defer stopGrant()
	if form.WholeSession {
		s.serveSnajpagentWholeFork(ctx, w, r, grant, form, started.Add(snajpagentForkRequestTimeout))
		return true
	}

	source, releaseSource, err := s.captureSnajpagentFork(ctx, grant, nil, false)
	if err != nil {
		s.writeError(w, r, http.StatusConflict, "Conversation backend is unavailable.")
		return true
	}
	if err := releaseSource(ctx); err != nil {
		s.writeError(w, r, http.StatusConflict, "Conversation backend is unavailable.")
		return true
	}
	receipt, config, err := s.newSnajpagentForkReceipt(ctx, source, form)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid session request")
		return true
	}
	accepted, provision, err := s.acceptSnajpagentFork(ctx, grant, source, receipt)
	if err != nil {
		s.writeError(w, r, http.StatusConflict, "Fork could not be accepted.")
		return true
	}
	run := s.snajpagentWebRuntime()
	run.Provider = config
	run.provision = provision
	run.managedPolicy = func(ctx context.Context, got snajpagentCreationReceipt) error {
		if !got.sameRequest(accepted) || s.checkSnajpagentForkGrant(ctx, grant, source) != nil {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	run.withDestinationLocks = func(ctx context.Context, transition *os.File, got snajpagentCreationReceipt,
		operation func(*session.RuntimeLock, *session.RuntimeLock) error,
	) error {
		if !got.sameRequest(accepted) {
			return sessionlaunch.ErrConflict
		}
		return s.withSnajpagentForkDestinationLocks(ctx, transition, grant, source, got, operation)
	}
	_, runErr := s.runTrackedSnajpagentNew(ctx, accepted, run)
	if s.checkSnajpagentForkGrant(ctx, grant, source) != nil {
		s.writeError(w, r, http.StatusConflict, "Fork authority changed before publication.")
		return true
	}
	if runErr != nil {
		// The immutable receipt owns any possible issue. A later exact request
		// only reopens this slot and never starts a second child.
		s.writeJSON(w, http.StatusAccepted, map[string]string{
			"slug": accepted.Request.Slug, "receiptId": accepted.ReceiptID,
			"state": "held", "url": "/" + accepted.Request.Slug + "/",
		})
		return true
	}
	s.writeJSON(w, http.StatusAccepted, map[string]string{
		"slug": accepted.Request.Slug, "receiptId": accepted.ReceiptID,
		"state": "ready", "url": "/" + accepted.Request.Slug + "/",
	})
	return true
}

func (s *Server) snajpagentForkTimeout(binding session.BackendBinding, grant *snajpagentHistoryGrant, whole bool) time.Duration {
	if !whole || binding.Backend != snajpagentNewBackend || binding.State != "ready" {
		return snajpagentForkRequestTimeout
	}
	source, raw, err := s.readSnajpagentCreationReceipt(binding.Slug)
	if err != nil || source.Request.Kind != "new" ||
		source.ReceiptID != binding.CreationReceiptID || source.Snajpagent.SessionIncarnation != binding.SessionIncarnation ||
		grant.audience.receiptSHA256 != planDigest(string(raw)) {
		return snajpagentForkRequestTimeout
	}
	if source.Request.Team == nil {
		if binding.Revision == 3 && len(binding.Conversations) == 1 &&
			binding.Conversations[0].Address == "lead" && binding.Conversations[0].State == "ready" {
			return snajpagentWholeSoloForkTimeout
		}
		return snajpagentForkRequestTimeout
	}
	addresses := source.Request.Team.addresses()
	if len(binding.Conversations) != len(addresses) {
		return snajpagentForkRequestTimeout
	}
	for i, conversation := range binding.Conversations {
		if conversation.Address != addresses[i] || conversation.State != "ready" {
			return snajpagentForkRequestTimeout
		}
	}
	return snajpagentWholeTeamForkTimeout
}

func (s *Server) checkSnajpagentForkGrant(ctx context.Context, grant *snajpagentHistoryGrant, source snajpagentForkSource) error {
	runtime := s.snajpagentHistoryIssuer()
	if runtime == nil || ctx.Err() != nil || grant == nil || grant.ctx.Err() != nil {
		return sessionlaunch.ErrHeld
	}
	runtime.publication.RLock()
	current := runtime.grants[source.scope] == grant && grant.audience == source.audience
	runtime.publication.RUnlock()
	if !current || runtime.services.protected.admitForkTransfer == nil {
		return sessionlaunch.ErrHeld
	}
	return runtime.services.protected.admitForkTransfer(ctx, source.scope, source.custody, source.selection)
}

// Only an original fixed gateway owner can supply the native snapshot. The
// read itself still proves the complete plain exchange at the current cut.
func (lead *snajpagentHistoryLead) forkSourceExecutable() string {
	worker, request := lead.custody.Spec.Worker, lead.receipt.Request
	app := lead.custody.Spec.Descriptor.AppStorePath
	if app == "" || request.Fork != nil || !worker.ManagedResume.IsZero() ||
		worker.NativeDirect || worker.NativeTeamFallback || snajpagentCanSelectPrimary(worker) ||
		request.InitialInput.PrivateInputSHA256 != "" ||
		(lead.automaticGoal && !worker.GoalPolicyV1) ||
		lead.selection.Selectable || lead.selection.Provider != string(providerconfig.Gateway) ||
		lead.selection.ConfigDigest != worker.ConfigDigest {
		return ""
	}
	return filepath.Join(app, "bin", "snajpagent")
}

// captureSnajpagentFork reads the source under its retained runtime, Team and
// conversation locks. supplied is used by the acceptance phase after it has
// acquired the source runtime in global slug order with the destination.
func (s *Server) captureSnajpagentFork(ctx context.Context, grant *snajpagentHistoryGrant, supplied *snajpagentHistoryLead,
	deliveryHeld bool,
) (result snajpagentForkSource, release func(context.Context) error, err error) {
	scope := grant.audience.receipt
	lead := supplied
	if lead == nil {
		lead, err = s.openProtectedHistoryLead(ctx, scope)
		if err != nil {
			return result, nil, err
		}
		defer lead.release()
	}
	executable := lead.forkSourceExecutable()
	if lead.audience != grant.audience || executable == "" {
		return result, nil, sessionlaunch.ErrHeld
	}
	if err := s.checkSnajpagentForkGrant(ctx, grant, snajpagentForkSource{
		scope: scope, audience: lead.audience, custody: lead.custody, selection: lead.selection,
	}); err != nil {
		return result, nil, err
	}
	if !deliveryHeld {
		releaseDelivery, err := lead.lockDeliveryDestination(ctx, s, lead.audience.handle.Conversation)
		if err != nil {
			return result, nil, err
		}
		defer releaseDelivery()
	}
	group, err := verifySnajpagentHistoryOwner(ctx, s.snajpagentHistory.services.protected.host, lead.custody)
	if err != nil {
		return result, nil, err
	}
	dotdir := filepath.Join(lead.custody.Spec.InstanceDirectory, "members", "lead", "dotdir")
	pin, err := ownerlaunch.PinJournal(ctx, dotdir, executable, lead.custody.Owner, group)
	if err != nil {
		return result, nil, err
	}
	keepPin := false
	defer func() {
		if !keepPin {
			pin.Close()
		}
	}()
	bound, err := pin.Snapshot()
	if err != nil {
		return result, nil, err
	}
	client, check, err := ownerlaunch.ConnectView(ctx, dotdir, executable, lead.custody.Owner, group)
	if err != nil {
		return result, nil, err
	}
	defer client.Close()
	watermark := sessionview.DirectWatermark{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256}
	protected := grant.helpers.ProtectedSnapshotSource
	var goals ownerlaunch.ForkGoals
	var revision uint64
	if lead.custody.Spec.Worker.GoalPolicyV1 {
		gate := func(ctx context.Context) error {
			installed := s.config.SnajpagentNew
			if s.verifySnajpagentGoalOperator(ctx) != nil || installed.CheckGoalField == nil ||
				installed.CheckGoalField(ctx) != nil || check(ctx) != nil || pin.Recheck(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			return s.checkSnajpagentForkGrant(ctx, grant, snajpagentForkSource{
				scope: scope, audience: lead.audience, custody: lead.custody, selection: lead.selection,
			})
		}
		goals, revision, err = captureSnajpagentForkGoals(ctx, client, watermark, gate)
		if err != nil {
			return result, nil, err
		}
		if goals != "" {
			protected = grant.helpers.ProtectedGoalSnapshotSource
		}
	}
	source, err := protected(history.ProtectedAdmission{
		Conversation: lead.audience.handle.Conversation, Pin: pin, PolicyRevision: "protected-fork-snapshot-v1",
		InitialSequence: lead.custody.Input.Sequence, InitialID: lead.custody.Input.RequestID,
	})
	if err != nil {
		return result, nil, err
	}
	snapshot, err := source.ReadForkSnapshot(ctx, history.PageRequest{
		Target:    lead.audience.handle.Conversation,
		Watermark: history.Watermark{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256},
		Before:    bound.Sequence + 1,
	})
	if err != nil {
		return result, nil, err
	}
	// A single-pair seed cannot transfer local file authority.
	if s.uploadStore != nil && s.uploadStore.ReferencesInitialUploads(snapshot.User) {
		return result, nil, sessionlaunch.ErrHeld
	}
	if goals != "" {
		err = client.GoalSnapshotReady(ctx, watermark, revision)
	} else {
		err = client.SnapshotReady(ctx, watermark)
	}
	if err != nil {
		return result, nil, err
	}
	if err := check(ctx); err != nil || pin.Recheck(ctx) != nil || s.checkSnajpagentForkGrant(ctx, grant, snajpagentForkSource{
		scope: scope, audience: lead.audience, custody: lead.custody, selection: lead.selection,
	}) != nil {
		return result, nil, sessionlaunch.ErrHeld
	}
	result = snajpagentForkSource{scope: scope, audience: lead.audience, custody: lead.custody,
		selection: lead.selection, receipt: lead.receipt, snapshot: snapshot, goals: goals, goalRevision: revision}
	keepPin = true
	release = func(ctx context.Context) error {
		defer pin.Close()
		if pin.Recheck(ctx) != nil || check(ctx) != nil || s.checkSnajpagentForkGrant(ctx, grant, result) != nil {
			return sessionlaunch.ErrHeld
		}
		if result.goals != "" {
			installed := s.config.SnajpagentNew
			if s.verifySnajpagentGoalOperator(ctx) != nil || installed.CheckGoalField == nil ||
				installed.CheckGoalField(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
		}
		return nil
	}
	return result, release, nil
}

func (s *Server) newSnajpagentForkReceipt(ctx context.Context, source snajpagentForkSource, form snajpagentForkForm) (snajpagentCreationReceipt, providerconfig.Config, error) {
	var zero snajpagentCreationReceipt
	slug, err := creationDestination(form.Name, form.CreationDate)
	if err != nil || slug == source.scope.Slug || source.receipt.Request.Sensitive && !form.Sensitive {
		return zero, providerconfig.Config{}, sessionlaunch.ErrConflict
	}
	request := source.receipt.Request
	config, err := s.installedSnajpagentSelection(request)
	if err != nil || config.Primary.Profile != providerconfig.Gateway || config.Fallback != nil {
		return zero, providerconfig.Config{}, sessionlaunch.ErrHeld
	}
	if _, err := snajpagentAcceptedProvider(config, source.receipt, nil); err != nil ||
		source.receipt.Snajpagent.ConfigDigest != source.custody.Spec.Worker.ConfigDigest {
		return zero, providerconfig.Config{}, sessionlaunch.ErrHeld
	}
	prepared, err := providerconfig.Prepare(config)
	if err != nil {
		return zero, providerconfig.Config{}, sessionlaunch.ErrHeld
	}
	epoch, err := session.CompletedRemovalHistory(s.config.Workspace, slug, s.config.UserStateRoot)
	if err != nil {
		return zero, providerconfig.Config{}, err
	}
	var random [160]byte
	if _, err := rand.Read(random[:]); err != nil {
		return zero, providerconfig.Config{}, err
	}
	var native [3]string
	for i := range native {
		id, err := uuid.NewRandom()
		if err != nil {
			return zero, providerconfig.Config{}, err
		}
		native[i] = id.String()
	}
	seed := ownerlaunch.ForkSeed{
		Child: hex.EncodeToString(random[128:144]), Source: source.custody.Owner.SessionID,
		Watermark: ownerlaunch.ForkWatermark{Sequence: source.snapshot.Watermark.Sequence, End: source.snapshot.Watermark.End,
			SHA256: source.snapshot.Watermark.SHA256},
		Operation: hex.EncodeToString(random[144:160]), User: source.snapshot.User, Assistant: source.snapshot.Assistant,
		GoalSetRevision: source.goalRevision, Goals: source.goals,
	}
	receipt := snajpagentCreationReceipt{
		Schema: snajpagentForkReceiptSchema, WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace,
		ReceiptID: hex.EncodeToString(random[:32]), DeletionHistorySHA256: epoch, AcceptedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Request: snajpagentNewRequest{
			Kind: "fork", Backend: snajpagentNewBackend, Slug: slug, Sensitive: form.Sensitive,
			BrowserNotificationsEnabled: form.BrowserNotificationsEnabled,
			HostProvider:                request.HostProvider, Profile: request.Profile, Model: request.Model, Effort: request.Effort,
			Fork: &snajpagentForkRequest{
				SourceSlug: source.scope.Slug, SourceReceiptID: source.receipt.ReceiptID,
				SourceDeletionHistorySHA256: source.receipt.DeletionHistorySHA256,
				SourceSessionIncarnation:    source.receipt.Snajpagent.SessionIncarnation,
				SourceLeadIncarnation:       source.receipt.Snajpagent.LeadIncarnation,
				SourceConfigDigest:          source.custody.Spec.Worker.ConfigDigest, SourceOwner: source.custody.Owner,
				SnapshotSHA256: source.snapshot.SHA256, Seed: seed,
			},
		},
		Snajpagent: snajpagentCreationIdentity{
			BackendContract: 1, SessionIncarnation: hex.EncodeToString(random[32:64]), LeadIncarnation: hex.EncodeToString(random[64:96]),
			HostInstanceID: native[0], HostRequestID: native[1], WorkerRequestID: native[2], ConfigDigest: planDigest(string(prepared.INI)),
			GoalPolicyV1: s.snajpagentGoalLaunchQualified(),
		},
	}
	return receipt, config, receipt.validate(s.config.WorkspaceName, s.config.Workspace, slug)
}

func (s *Server) acceptSnajpagentFork(ctx context.Context, grant *snajpagentHistoryGrant, frozen snajpagentForkSource,
	receipt snajpagentCreationReceipt,
) (accepted snajpagentCreationReceipt, provision *snajpagentProvisionGrant, err error) {
	// Acceptance holds operationMu, which also gates server shutdown.
	ctx, cancel := context.WithTimeout(ctx, snajpagentForkAcceptanceTimeout)
	defer cancel()
	transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
	if err != nil {
		return accepted, nil, err
	}
	defer unlock()
	if err := s.uploadCreationMu.Lock(ctx); err != nil {
		return accepted, nil, err
	}
	defer s.uploadCreationMu.Unlock()
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if err := ctx.Err(); err != nil {
		return accepted, nil, err
	}
	if s.closing {
		return accepted, nil, sessionlaunch.ErrHeld
	}
	err = s.withSnajpagentForkDestinationLocks(ctx, transition, grant, frozen, receipt, func(_, _ *session.RuntimeLock) error {
		current := frozen
		if prior, _, readErr := s.readSnajpagentCreationReceipt(receipt.Request.Slug); readErr == nil {
			if !sameSnajpagentForkIntent(prior, receipt, current) || syncPreparationDirectory(s.creationDirectory()) != nil {
				return sessionlaunch.ErrConflict
			}
			if err := s.requireSnajpagentCreationAdmission(ctx, transition, prior); err != nil ||
				s.checkSnajpagentForkGrant(ctx, grant, current) != nil {
				return sessionlaunch.ErrHeld
			}
			accepted = prior
			return nil
		} else if !errors.Is(readErr, os.ErrNotExist) && !errors.Is(readErr, errSnajpagentReceiptSlotMissing) {
			return readErr
		}
		policy := func(ctx context.Context, got snajpagentCreationReceipt) error {
			if !got.sameRequest(receipt) {
				return sessionlaunch.ErrConflict
			}
			return s.checkSnajpagentForkGrant(ctx, grant, current)
		}
		var acceptErr error
		accepted, provision, acceptErr = s.acceptSnajpagentReceiptLockedPolicy(ctx, transition, receipt, nil, policy)
		return acceptErr
	})
	if err == nil {
		err = ctx.Err()
	}
	return accepted, provision, err
}

func (s *Server) withSnajpagentForkDestinationLocks(ctx context.Context, transition *os.File, grant *snajpagentHistoryGrant,
	frozen snajpagentForkSource, receipt snajpagentCreationReceipt,
	operation func(*session.RuntimeLock, *session.RuntimeLock) error,
) error {
	return s.withSnajpagentForkRuntimeLocks(ctx, frozen.scope.Slug, receipt.Request.Slug, func(creation, sourceLock, destinationLock *session.RuntimeLock) error {
		lead, err := s.openProtectedHistoryLeadLocked(ctx, frozen.scope, sourceLock, func(ctx context.Context) error {
			return s.checkSnajpagentHistoryAuthority(ctx, transition, false)
		})
		if err != nil {
			return err
		}
		defer lead.release()
		releaseDelivery, err := lead.lockDeliveryDestination(ctx, s, lead.audience.handle.Conversation)
		if err != nil {
			return err
		}
		defer releaseDelivery()
		current, releaseSource, err := s.captureSnajpagentFork(ctx, grant, lead, true)
		if err != nil || !reflect.DeepEqual(current, frozen) {
			if releaseSource != nil {
				_ = releaseSource(context.WithoutCancel(ctx))
			}
			return sessionlaunch.ErrHeld
		}
		if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
			_ = releaseSource(context.WithoutCancel(ctx))
			return err
		}
		operationErr := operation(creation, destinationLock)
		if releaseErr := releaseSource(ctx); operationErr == nil {
			operationErr = releaseErr
		}
		return operationErr
	})
}

func (s *Server) withSnajpagentForkRuntimeLocks(ctx context.Context, source, destination string,
	operation func(creation, source, destination *session.RuntimeLock) error,
) error {
	if source == destination {
		return sessionlaunch.ErrConflict
	}
	creation, err := session.LockCreation(s.config.AuthorityDir, destination)
	if err != nil {
		return err
	}
	defer creation.Close()

	var sourceLock, destinationLock *session.RuntimeLock
	lockSource := func() error {
		sourceLock, err = session.LockExistingRuntimeSharedContext(ctx, s.config.AuthorityDir, source)
		return err
	}
	lockDestination := func() error {
		destinationLock, err = session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, destination)
		return err
	}
	if source < destination {
		if err = lockSource(); err == nil {
			err = lockDestination()
		}
	} else {
		if err = lockDestination(); err == nil {
			err = lockSource()
		}
	}
	if err != nil {
		if sourceLock != nil {
			_ = sourceLock.Close()
		}
		if destinationLock != nil {
			_ = destinationLock.Close()
		}
		return err
	}
	defer destinationLock.Close()
	// The admitted lead opener takes ownership of the source lock.
	return operation(creation, sourceLock, destinationLock)
}

func sameSnajpagentForkIntent(prior, candidate snajpagentCreationReceipt, source snajpagentForkSource) bool {
	left, right := prior.Request, candidate.Request
	fork := left.Fork
	return prior.Schema == snajpagentForkReceiptSchema && fork != nil &&
		left.Kind == "fork" && left.Backend == snajpagentNewBackend && left.Slug == right.Slug &&
		left.Sensitive == right.Sensitive && reflect.DeepEqual(left.BrowserNotificationsEnabled, right.BrowserNotificationsEnabled) &&
		left.HostProvider == right.HostProvider && left.Profile == right.Profile && left.Model == right.Model && left.Effort == right.Effort &&
		fork.SourceSlug == source.scope.Slug && fork.SourceReceiptID == source.receipt.ReceiptID &&
		fork.SourceDeletionHistorySHA256 == source.receipt.DeletionHistorySHA256 &&
		fork.SourceSessionIncarnation == source.receipt.Snajpagent.SessionIncarnation &&
		fork.SourceLeadIncarnation == source.receipt.Snajpagent.LeadIncarnation &&
		fork.SourceConfigDigest == source.custody.Spec.Worker.ConfigDigest && fork.SourceOwner == source.custody.Owner &&
		fork.SnapshotSHA256 == source.snapshot.SHA256 && fork.Seed.Source == source.snapshot.Conversation.NativeID &&
		fork.Seed.Watermark == (ownerlaunch.ForkWatermark{Sequence: source.snapshot.Watermark.Sequence,
			End: source.snapshot.Watermark.End, SHA256: source.snapshot.Watermark.SHA256}) &&
		fork.Seed.User == source.snapshot.User && fork.Seed.Assistant == source.snapshot.Assistant &&
		fork.Seed.GoalSetRevision == source.goalRevision && fork.Seed.Goals == source.goals &&
		prior.validate(candidate.WorkspaceName, candidate.Workspace, candidate.Request.Slug) == nil
}
