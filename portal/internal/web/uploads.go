package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
	"golang.org/x/sys/unix"
)

func (s *Server) initUploads(ctx context.Context) error {
	store, err := uploads.New(filepath.Join(s.operationStore.directory, "uploads"), s.config.Workspace)
	if err != nil {
		return err
	}
	s.uploadStore = store
	handler, err := conversation.NewUploadHandler(conversation.UploadOptions{
		BasePath: "/uploads", AllowedOrigins: s.trustedOrigins, Resolve: s.resolveUploads,
	})
	if err != nil {
		return err
	}
	s.uploadHandler = handler
	if !s.creationColdAuthority {
		return nil
	}
	unlock, err := s.lockCreationUploads(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	err = s.retainCreationUploads(ctx)
	var unavailable *uploads.InitialUploadPayloadError
	if errors.As(err, &unavailable) {
		// Startup can expose retained status, but only a fresh strict
		// check can authorize a retry, binding, deletion or collection.
		s.config.Logger.Printf("cold creation upload retention held: %v", err)
		return nil
	}
	return err
}

func (s *Server) sessionUploads(ctx context.Context, slug, thread string, readOnly bool) (*uploads.Backend, error) {
	epoch, err := session.CompletedRemovalHistory(s.config.Workspace, slug, s.config.UserStateRoot)
	if err != nil {
		return nil, err
	}
	if summary, err := session.Find(s.config.Workspace, slug); err == nil && summary.Codex.ThreadID == thread && summary.Creation.GoalSHA256 != "" {
		slot, err := s.readCreationSlot(slug)
		if err != nil {
			return nil, err
		}
		if receipt := slot.ordinary; receipt != nil && receipt.Request.Kind == "new" &&
			(creationGoalDigest(receipt.Goal) == summary.Creation.GoalSHA256 ||
				creationGoalDigest(receipt.Request.Goal) == summary.Creation.GoalSHA256) {
			// A ready portal receipt already completed binding before it
			// could compact the preparation. Reopen that existing scope.
			if receipt.State != "ready" {
				if err := s.confirmCreationWorkUploads(ctx, *receipt); err != nil {
					return nil, err
				}
				if err := s.uploadStore.BindCreation(ctx, receipt.Request.Goal, slug, thread, epoch); err != nil {
					return nil, err
				}
			}
		} else if err := s.uploadStore.AdoptInitial(ctx, summary.Creation.GoalSHA256, slug, thread, epoch); err != nil {
			return nil, err
		}
	}
	scope, err := s.uploadStore.SessionScope(ctx, slug, thread, epoch)
	if err != nil {
		return nil, err
	}
	return &uploads.Backend{Store: s.uploadStore, ScopeID: scope.ID, BaseURL: "/uploads/s-" + slug, ReadOnly: readOnly,
		CheckIdle: s.uploadReferencesIdle, LockReferences: s.lockUploadReferences, CheckPreparedDelete: s.confirmPreparedUploadDeletion}, nil
}

// The final catalog transaction retains the exact original selection while
// this verifies its durable settlement. The session resolver already owns
// runtime admission; this check only reads and syncs the existing evidence.
func (s *Server) confirmPreparedUploadDeletion(ctx context.Context, owner uploads.Scope, requestID, wire string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	held := &conversation.UploadError{Status: http.StatusConflict, Message: "Initial files belong to an accepted session request"}
	completed := s.preparationPath(requestID, true)
	record, path, err := s.readPreparationUUID(requestID)
	if err != nil || path != completed || record.managedNew() || record.State != "terminal" || record.Terminal != "ready" ||
		record.Slug != owner.Slug || record.Epoch != owner.Epoch {
		return held
	}
	epoch, err := session.CompletedRemovalHistory(s.config.Workspace, owner.Slug, s.config.UserStateRoot)
	if err != nil || epoch != owner.Epoch {
		return held
	}
	summary, err := session.Find(s.config.Workspace, owner.Slug)
	if err != nil || summary.Codex.ThreadID != owner.Thread || summary.Creation.GoalSHA256 != creationGoalDigest(wire) {
		return held
	}
	slot, err := s.readCreationSlot(owner.Slug)
	if err != nil || slot.managed != nil {
		return held
	}
	if receipt := slot.ordinary; receipt != nil && (receipt.Request.Kind != "new" || receipt.State != "ready" ||
		receipt.ReceiptID != record.ReceiptID || receipt.DeletionHistorySHA256 != owner.Epoch || receipt.Request.Goal != wire || receipt.Goal != wire) {
		return held
	}
	if err := s.confirmObservedPreparation(filepath.Dir(completed)); err != nil {
		return held
	}
	current, path, err := s.readPreparationUUID(requestID)
	if err != nil || path != completed || !samePreparationVersion(current, record) {
		return held
	}
	return ctx.Err()
}

func (s *Server) resolveUploads(ctx context.Context, id string, mutation bool) (conversation.UploadTarget, error) {
	unavailable := func() (conversation.UploadTarget, error) {
		return conversation.UploadTarget{}, &conversation.UploadError{Status: 404, Message: "Upload scope is unavailable"}
	}
	if strings.HasPrefix(id, "s-") {
		conversationID := strings.TrimPrefix(id, "s-")
		slug, _, valid := parseTeamConversationID(conversationID)
		if !valid {
			return unavailable()
		}
		binding, err := (session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).LoadRetained(slug)
		if err == nil && binding.Backend == snajpagentNewBackend {
			if conversationID != slug {
				return unavailable()
			}
			return s.resolveSnajpagentUploads(ctx, slug, mutation)
		}
		summary, err := session.Find(s.config.Workspace, slug)
		if err != nil {
			return unavailable()
		}
		kind, _, err := s.workflowPageBackend(summary)
		if err != nil {
			return unavailable()
		}
		if kind == agentbackend.Pi {
			target, err := s.resolvePiBackend(ctx, conversation.ResolveRequest{ID: conversationID, Operation: "uploads", Mutation: mutation})
			if err != nil {
				return unavailable()
			}
			store, ok := target.Attachments.(*uploads.Backend)
			if !ok {
				if target.Release != nil {
					target.Release()
				}
				return unavailable()
			}
			return conversation.UploadTarget{Store: store, Writable: target.Capabilities.Send, Release: target.Release}, nil
		}
		target, err := s.resolveConversation(ctx, conversation.ResolveRequest{ID: conversationID, Operation: "uploads", Mutation: mutation})
		if err != nil {
			return unavailable()
		}
		backend, err := s.sessionUploads(ctx, slug, target.ThreadID, !target.Capabilities.Send)
		if err != nil {
			if target.Release != nil {
				target.Release()
			}
			return conversation.UploadTarget{}, err
		}
		backend.BaseURL = "/uploads/s-" + conversationID
		return conversation.UploadTarget{Store: backend, Writable: target.Capabilities.Send, Release: target.Release}, nil
	}
	if !strings.HasPrefix(id, "d-") {
		return unavailable()
	}
	var release func()
	if mutation {
		var err error
		release, err = s.lockTransitionContext(ctx)
		if err != nil {
			return conversation.UploadTarget{}, err
		}
		if err = s.requireCurrentHostProfile(); err != nil {
			release()
			return conversation.UploadTarget{}, err
		}
	}
	scope, err := s.uploadStore.Scope(ctx, strings.TrimPrefix(id, "d-"))
	if err != nil || !scope.Draft || scope.Deleted {
		if release != nil {
			release()
		}
		return unavailable()
	}
	backend := &uploads.Backend{Store: s.uploadStore, ScopeID: scope.ID, BaseURL: "/uploads/" + id, CheckIdle: s.uploadReferencesIdle, LockReferences: s.lockUploadReferences}
	return conversation.UploadTarget{Store: backend, Writable: true, Release: release}, nil
}

func (s *Server) newUploadDraft(w http.ResponseWriter, r *http.Request) {
	scope, err := s.uploadStore.NewDraft(r.Context())
	if err != nil {
		s.writeError(w, r, 500, "Unable to create an upload draft")
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]string{"id": scope.ID, "url": "/uploads/d-" + scope.ID})
}

func (s *Server) prepareCreationAttachments(ctx context.Context, scopeID, text string, ids []string) (string, error) {
	if len(ids) == 0 {
		return text, s.uploadStore.ValidateInitialText(text)
	}
	scope, err := s.uploadStore.Scope(ctx, scopeID)
	if err != nil {
		return "", err
	}
	if !scope.Draft || scope.Slug != "" || scope.Epoch != "" {
		return "", errors.New("attachment draft belongs to an accepted session")
	}
	backend := &uploads.Backend{Store: s.uploadStore, ScopeID: scopeID}
	return backend.Prepare(ctx, "initial", uploads.DirectCreationAttempt(text, ids), text, ids)
}

func (s *Server) readDirectCreationAttachments(ctx context.Context, receipt creationReceipt, scopeID, text string, ids []string) (string, error) {
	if len(ids) == 0 {
		if err := s.uploadStore.ValidateInitialText(receipt.Request.Goal); err != nil {
			return "", err
		}
		return text, s.uploadStore.ValidateInitialText(text)
	}
	goals, err := s.readCreationUploadOwners(ctx)
	if err != nil {
		return "", err
	}
	owner := creationUploadOwner(receipt)
	found := false
	for _, candidate := range goals[receipt.Request.Goal] {
		if candidate.Deleted {
			continue
		}
		if candidate != owner {
			return "", creationIdentityHeld
		}
		found = true
	}
	if !found {
		return "", creationIdentityHeld
	}
	return s.uploadStore.ReadDirectCreationUpload(ctx, scopeID, receipt.Request.Slug, receipt.DeletionHistorySHA256,
		uploads.DirectCreationAttempt(text, ids), text, receipt.Request.Goal, ids)
}

// A retained preparation has its own file selection. The frozen wire alone
// cannot supply missing IDs, even if it matches somebody else's submission.
func (s *Server) requirePreparationUploads(record sessionPreparation) error {
	if record.Snapshot == nil || len(record.Snapshot.Input.Attachments) != 0 {
		return nil
	}
	for _, text := range []string{record.Snapshot.Input.RawPrompt, record.Snapshot.Goal} {
		if err := s.uploadStore.ValidateInitialText(text); err != nil {
			return err
		}
	}
	if record.Handoff != nil {
		return s.uploadStore.ValidateInitialText(record.Handoff.Goal)
	}
	return nil
}

func (s *Server) confirmPreparationAdmission(ctx context.Context, record sessionPreparation, requireBound bool) error {
	if err := s.requirePreparationUploads(record); err != nil {
		return err
	}
	if record.Snapshot == nil || len(record.Snapshot.Input.Attachments) == 0 {
		return nil
	}
	if record.Snapshot.Goal == "" {
		if requireBound {
			return creationIdentityHeld
		}
		return errPreparationPersistenceUnconfirmed
	}
	claim, err := observedPreparationClaim(record)
	if err != nil {
		return err
	}
	claim.RequireBound = claim.RequireBound || requireBound
	return s.confirmPreparationClaims(ctx, []uploads.PreparationClaim{claim})
}

func (s *Server) creationUploadClaim(ctx context.Context, receipt creationReceipt) (string, *uploads.PreparationClaim, error) {
	if receipt.Request.Kind != "new" {
		return "", nil, nil
	}
	wire := normalizedCreationGoal(receipt.Request.Goal)
	saved := normalizedCreationGoal(receipt.Goal)
	if !s.uploadStore.ReferencesInitialUploads(wire) && !s.uploadStore.ReferencesInitialUploads(saved) {
		return "", nil, nil
	}
	if saved != "" && saved != wire {
		return "", nil, creationIdentityHeld
	}
	record, err := s.readCreationReservation(ctx, receipt.Request.Slug, nil, nil)
	if err != nil || record == nil {
		return wire, nil, err
	}
	if !preparationReceiptMatches(*record, receipt) {
		return "", nil, creationIdentityHeld
	}
	if err := s.requirePreparationUploads(*record); err != nil {
		return "", nil, err
	}
	claim, err := observedPreparationClaim(*record)
	if err != nil {
		return "", nil, err
	}
	if claim.RequestID == "" {
		return "", nil, creationIdentityHeld
	}
	return wire, &claim, nil
}

// The retry already owns upload coordination. Only a direct owner can
// recover a still-prepared upload; the preparation must already be bound.
func (s *Server) confirmDirectCreationRetryUploads(ctx context.Context, receipt creationReceipt) error {
	if receipt.Schema > 3 {
		return nil
	}
	wire, claim, err := s.creationUploadClaim(ctx, receipt)
	if err != nil || wire == "" {
		return err
	}
	if err := s.creationReceiptAdmission(receipt); err != nil {
		return err
	}
	if claim == nil {
		if err := s.retainCreationUploads(ctx); err != nil {
			return err
		}
	}
	return s.uploadStore.ConfirmCreationUploads(ctx, wire, receipt.Request.Slug, receipt.DeletionHistorySHA256, claim)
}

// Recheck a bound claim before CLI and Web binding without holding the
// upload coordination lock across the CLI. This path cannot adopt a draft.
func (s *Server) confirmCreationWorkUploads(ctx context.Context, receipt creationReceipt) error {
	wire, claim, err := s.creationUploadClaim(ctx, receipt)
	if err != nil || wire == "" {
		return err
	}
	return s.uploadStore.ConfirmCreationUploads(ctx, wire, receipt.Request.Slug, receipt.DeletionHistorySHA256, claim)
}

func (s *Server) bindCreationUploads(ctx context.Context, receipt creationReceipt) error {
	if receipt.Request.SourceFork != nil {
		if _, err := s.admitAcceptedForkExecution(ctx, receipt); err != nil {
			return err
		}
		if err := s.proveCreation(receipt); err != nil {
			return err
		}
	}
	if err := s.confirmCreationWorkUploads(ctx, receipt); err != nil {
		return err
	}
	if err := s.bindCreationNotificationPreference(receipt); err != nil {
		return err
	}
	summary, err := session.Find(s.config.Workspace, receipt.Request.Slug)
	if err != nil {
		return err
	}
	epoch, err := session.CompletedRemovalHistory(s.config.Workspace, summary.Slug, s.config.UserStateRoot)
	if err != nil {
		return err
	}
	if receipt.Request.Backend == "pi" {
		binding, err := (session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).Load(summary.Slug)
		if err != nil {
			return err
		}
		ref, err := binding.Resolve("lead")
		if err != nil || receipt.Pi == nil || ref.Session.Incarnation != receipt.Pi.SessionIncarnation {
			return agentbackend.ErrBindingConflict
		}
		return s.uploadStore.BindCreation(ctx, receipt.Goal, summary.Slug, piUploadThread(ref), epoch)
	}
	if receipt.Request.Kind != "fork" {
		return s.uploadStore.BindCreation(ctx, receipt.Goal, summary.Slug, summary.Codex.ThreadID, epoch)
	}
	sourceThread := receipt.Request.SourceThreadID
	if receipt.Request.SourceFork != nil {
		sourceThread = receipt.Request.SourceFork.ThreadID
	}
	hasFiles, err := s.uploadStore.HasThread(ctx, sourceThread)
	if err != nil || !hasFiles {
		return err
	}
	backend, err := s.sessionUploads(ctx, summary.Slug, summary.Codex.ThreadID, false)
	if err != nil {
		return err
	}
	target, err := s.uploadStore.Scope(ctx, backend.ScopeID)
	if err != nil {
		return err
	}
	transcript, err := s.config.Codex.ReadThread(ctx, summary.Codex.ThreadID)
	if err != nil {
		return err
	}
	return s.uploadStore.Fork(ctx, sourceThread, target, transcript.Entries)
}

func (s *Server) uploadReferencesIdle(ctx context.Context, scopes []uploads.Scope) error {
	for _, scope := range scopes {
		if strings.HasPrefix(scope.Thread, "pi:") {
			summary, err := session.Find(s.config.Workspace, scope.Slug)
			if err != nil {
				return &conversation.UploadError{Status: 409, Message: "A referencing session could not be verified"}
			}
			_, binding, err := s.workflowPageBackend(summary)
			if err != nil || binding == nil {
				return &conversation.UploadError{Status: 409, Message: "A referencing session changed"}
			}
			matched := false
			// Current Pi scopes are derived from trusted member incarnations.
			for _, member := range binding.Conversations {
				ref, e := binding.Resolve(member.Address)
				if e != nil || piUploadThread(ref) != scope.Thread {
					continue
				}
				matched = true
				err = s.withPiSessionRead(ctx, ref.Session, func(current piSessionAdmission) error {
					handle := agentbackend.ExecutionHandle{Conversation: ref, Generation: current.Authority.Generation}
					ops, e := s.config.PiCreation.Runtime.Bind(ctx, handle)
					if e != nil || ops.Read == nil {
						return &conversation.UploadError{Status: 409, Message: "Pi file use is unavailable"}
					}
					transcript, e := ops.Read.Read(ctx, piruntime.BackendIdentity(handle))
					if e != nil || transcript.Status != "idle" {
						return &conversation.UploadError{Status: 409, Message: "Wait until Pi is idle before deleting this file"}
					}
					return nil
				})
				if err != nil {
					return err
				}
			}
			if !matched {
				return &conversation.UploadError{Status: 409, Message: "A referencing Pi member changed"}
			}
			continue
		}
		if s.config.Codex == nil {
			return &conversation.UploadError{Status: 409, Message: "File use is unavailable"}
		}
		if scope.Thread == "" {
			return &conversation.UploadError{Status: 409, Message: "Session creation has not finished"}
		}
		summary, err := session.Find(s.config.Workspace, scope.Slug)
		if err != nil || summary.Codex.ThreadID != scope.Thread {
			return &conversation.UploadError{Status: 409, Message: "A referencing session could not be verified"}
		}
		pending, err := session.PendingLifecycle(s.config.Workspace, scope.Slug)
		if err != nil || pending != "" {
			return &conversation.UploadError{Status: 409, Message: "A referencing session is changing"}
		}
		transcript, err := s.config.Codex.ReadThread(ctx, scope.Thread)
		if err != nil || transcript.Status == "active" {
			return &conversation.UploadError{Status: 409, Message: fmt.Sprintf("Wait until %s is idle before deleting this file", scope.Slug)}
		}
		if !summary.Archived {
			queued, err := s.config.Codex.ListQueue(ctx, scope.Thread)
			if err != nil || len(queued) > 0 {
				return &conversation.UploadError{Status: 409, Message: fmt.Sprintf("Resolve queued input in %s before deleting this file", scope.Slug)}
			}
		}
	}
	return nil
}

// Keep draft deletion and collection outside another process's
// prepare-to-claim/retention interval. This is separate from the catalog lock,
// which protects only one catalog transaction.
func (s *Server) lockCreationUploads(ctx context.Context) (func(), error) {
	if err := s.requireCreationWriter(); err != nil {
		return nil, err
	}
	if err := s.uploadCreationMu.Lock(ctx); err != nil {
		return nil, err
	}
	file, err := s.openCreationUploads(ctx)
	if err != nil {
		s.uploadCreationMu.Unlock()
		return nil, err
	}
	return func() {
		file.Close()
		s.uploadCreationMu.Unlock()
	}, nil
}

func (s *Server) openCreationUploads(ctx context.Context) (*os.File, error) {
	directory := s.uploadStore.Directory
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	file, err := openCreationDirectory(directory)
	if err != nil {
		return nil, err
	}
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := flockCreationDirectory(wait, file, unix.LOCK_EX); err != nil {
		file.Close()
		return nil, err
	}
	opened, statErr := file.Stat()
	current, pathErr := os.Lstat(directory)
	if statErr != nil || pathErr != nil || current.Mode() != os.ModeDir|0700 || !os.SameFile(opened, current) {
		file.Close()
		return nil, creationFilesHeld
	}
	return file, nil
}

func creationUploadOwner(receipt creationReceipt) uploads.CreationUploadOwner {
	return uploads.CreationUploadOwner{
		ReceiptID: receipt.ReceiptID, Slug: receipt.Request.Slug, Epoch: receipt.DeletionHistorySHA256,
		Deleted: receipt.State == "conflict" || receipt.State == "cancelled", Unfinished: receipt.State != "ready",
	}
}

func (s *Server) readCreationUploadOwners(ctx context.Context) (map[string][]uploads.CreationUploadOwner, error) {
	var receipts map[string]creationReceipt
	var preparations map[string]sessionPreparation
	if err := s.withExistingCreationMetadataContext(ctx, func() error {
		var err error
		receipts, err = s.readCreationReceipts()
		if err != nil || len(receipts) == 0 {
			return err
		}
		if err := s.confirmCreationDirectories(); err != nil {
			return err
		}
		for _, receipt := range receipts {
			if receipt.Request.Kind == "new" && (s.uploadStore.ReferencesInitialUploads(receipt.Request.Goal) ||
				s.uploadStore.ReferencesInitialUploads(receipt.Goal)) {
				preparations, err = s.scanCreationReservations(ctx)
				return err
			}
		}
		return nil
	}); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	reservations := make(map[string]sessionPreparation)
	for _, record := range preparations {
		if record.Slug == "" || record.State == "terminal" {
			continue
		}
		if _, exists := reservations[record.Slug]; exists {
			return nil, creationIdentityHeld
		}
		reservations[record.Slug] = record
	}
	goals := map[string][]uploads.CreationUploadOwner{}
	for _, receipt := range receipts {
		if receipt.Request.Kind != "new" {
			continue
		}
		original := s.uploadStore.ReferencesInitialUploads(receipt.Request.Goal)
		resolved := receipt.Goal != receipt.Request.Goal && s.uploadStore.ReferencesInitialUploads(receipt.Goal)
		if !original && !resolved {
			continue
		}
		owner := creationUploadOwner(receipt)
		if record, exists := reservations[owner.Slug]; exists {
			if !preparationReceiptMatches(record, receipt) {
				return nil, creationIdentityHeld
			}
			// Count every live receipt, including an old invalid
			// preparation. It cannot confer direct retention authority.
			owner.PreparationID = record.RequestID
		}
		epoch, err := session.CompletedRemovalHistory(s.config.Workspace, owner.Slug, s.config.UserStateRoot)
		if err != nil {
			return nil, err
		}
		owner.Deleted = owner.Deleted || owner.Epoch != epoch
		if original {
			goals[receipt.Request.Goal] = append(goals[receipt.Request.Goal], owner)
		}
		if resolved {
			goals[receipt.Goal] = append(goals[receipt.Goal], owner)
		}

	}
	return goals, nil
}

func (s *Server) retainCreationUploads(ctx context.Context) error {
	goals, err := s.readCreationUploadOwners(ctx)
	if err != nil {
		return err
	}
	return s.uploadStore.RetainCreations(ctx, goals)
}

func observedPreparationClaim(record sessionPreparation) (uploads.PreparationClaim, error) {
	if record.Snapshot == nil || len(record.Snapshot.Input.Attachments) == 0 {
		return uploads.PreparationClaim{}, nil
	}
	if record.State == "accepting" || record.Snapshot.Goal == "" {
		return uploads.PreparationClaim{}, errPreparationPersistenceUnconfirmed
	}
	input := record.Snapshot.Input
	return uploads.PreparationClaim{
		RequestID: record.RequestID, ScopeID: input.UploadScope, Slug: record.Slug, Epoch: record.Epoch,
		OriginalText: input.RawPrompt, Wire: record.Snapshot.Goal, FileIDs: input.Attachments, RequireBound: record.State == "handed_off",
	}, nil
}

func (s *Server) confirmObservedPreparationClaim(ctx context.Context, record sessionPreparation) error {
	claim, err := observedPreparationClaim(record)
	if err != nil || claim.RequestID == "" {
		return err
	}
	if err := s.uploadStore.ObservePreparationAcceptance(ctx, []uploads.PreparationClaim{claim}); err != nil {
		return fmt.Errorf("%w: %w", errPreparationPersistenceUnconfirmed, err)
	}
	return nil
}

func (s *Server) confirmPreparationClaims(ctx context.Context, claims []uploads.PreparationClaim) error {
	if err := s.uploadStore.ConfirmPreparationAcceptance(ctx, claims); err != nil {
		return fmt.Errorf("%w: %w", errPreparationPersistenceUnconfirmed, err)
	}
	return nil
}

func (s *Server) requireConfirmedUploadAcceptance(ctx context.Context) error {
	records, err := s.scanCreationReservations(ctx)
	if err != nil {
		return err
	}
	var claims []uploads.PreparationClaim
	for _, record := range records {
		claim, err := observedPreparationClaim(record)
		if err != nil {
			return err
		}
		if claim.RequestID != "" {
			claims = append(claims, claim)
		}
	}
	return s.confirmPreparationClaims(ctx, claims)
}

func (s *Server) collectUploads(ctx context.Context) error {
	_, unlockTransition, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer unlockTransition()
	if err := s.requireCurrentHostProfile(); err != nil {
		return err
	}
	unlockUploads, err := s.lockCreationUploads(ctx)
	if err != nil {
		return err
	}
	defer unlockUploads()
	s.operationMu.Lock()
	err = s.reconcilePreparationsLocked(ctx)
	s.operationMu.Unlock()
	if err != nil {
		return err
	}
	if err := s.requireConfirmedUploadAcceptance(ctx); err != nil {
		return err
	}
	if err := s.retainCreationUploads(ctx); err != nil {
		return err
	}
	scopes, err := s.uploadStore.Scopes(ctx)
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		if scope.Deleted || scope.Slug == "" {
			continue
		}
		lock, err := session.LockRuntimeShared(s.config.AuthorityDir, scope.Slug)
		if err != nil {
			continue
		}
		epoch, err := session.CompletedRemovalHistory(s.config.Workspace, scope.Slug, s.config.UserStateRoot)
		if err == nil && epoch != scope.Epoch {
			err = s.uploadStore.RemoveSession(ctx, scope.Slug, scope.Thread, scope.Epoch)
		}
		lock.Close()
		if err != nil {
			return err
		}
	}
	return s.uploadStore.Collect(ctx)
}

func (s *Server) startUploadCollector() {
	if !s.config.CollectUploads || s.creationWriter == nil {
		return
	}
	s.operationWG.Add(1)
	go func() {
		defer s.operationWG.Done()
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			ctx, cancel := context.WithTimeout(s.operationContext, 30*time.Second)
			if err := s.collectUploads(ctx); err != nil && !errors.Is(err, context.Canceled) {
				s.config.Logger.Printf("collect uploads: %v", err)
			}
			cancel()
			select {
			case <-s.operationContext.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *Server) lockUploadReferences(ctx context.Context, scopes []uploads.Scope) (func(), error) {
	slugs := map[string]bool{}
	for _, scope := range scopes {
		if scope.Slug == "" {
			continue
		}
		if strings.HasPrefix(scope.Thread, "pi:") {
			binding, err := (session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).Load(scope.Slug)
			if err != nil {
				return nil, err
			}
			matched := false
			for _, member := range binding.Conversations {
				ref, err := binding.Resolve(member.Address)
				if err == nil && piUploadThread(ref) == scope.Thread {
					id := scope.Slug
					if member.Address != "lead" {
						id += "~" + member.Address
					}
					slugs[id] = true
					matched = true
				}
			}
			if !matched {
				return nil, agentbackend.ErrBindingConflict
			}
		} else {
			slugs[scope.Slug] = true
		}
	}
	ordered := []string{}
	for slug := range slugs {
		ordered = append(ordered, slug)
	}
	sort.Strings(ordered)
	var locks []func()
	release := func() {
		for i := len(locks) - 1; i >= 0; i-- {
			locks[i]()
		}
	}
	for _, scope := range scopes {
		if scope.Draft {
			unlock, err := s.lockCreationUploads(ctx)
			if err != nil {
				return nil, err
			}
			locks = append(locks, unlock)
			if err := s.requireConfirmedUploadAcceptance(ctx); err != nil {
				release()
				return nil, err
			}
			// Acceptance may have persisted before a failed catalog update.
			// Reconcile it under the same lock before allowing draft deletion.
			if err := s.retainCreationUploads(ctx); err != nil {
				release()
				return nil, err
			}
			break
		}
	}
	for _, slug := range ordered {
		lock := s.messageLock(slug)
		if err := lock.Lock(ctx); err != nil {
			release()
			return nil, err
		}
		locks = append(locks, lock.Unlock)
	}
	return release, nil
}

// File downloads cannot set custom headers. Reuse the existing opaque scope
// query transport for that GET only; all mutations retain the header contract.
func (s *Server) serveUploads(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/uploads/s-") {
		id := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/uploads/s-"), "/", 2)[0]
		slug, _, valid := parseTeamConversationID(id)
		if valid {
			binding, err := (session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).LoadRetained(slug)
			if err == nil && binding.Backend == snajpagentNewBackend {
				if scoped, ok := s.scopeSnajpagentUpload(r, id); ok && id == slug {
					s.uploadHandler.ServeHTTP(w, scoped)
				} else {
					http.NotFound(w, r)
				}
				return
			}
			summary, err := session.Find(s.config.Workspace, slug)
			if err == nil {
				kind, _, err := s.workflowPageBackend(summary)
				if err == nil && kind == agentbackend.Pi {
					scoped, err := scopedPiConversationRequest(r, r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/content"))
					if err != nil {
						http.Error(w, "File scope changed", http.StatusConflict)
						return
					}
					r = scoped
				}
			}
		}
	}
	s.uploadHandler.ServeHTTP(w, r)
}
