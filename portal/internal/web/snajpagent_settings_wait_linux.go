//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/google/uuid"
)

const waitingSettings = "snajpagent-settings-wait"
const finishedSettings = "snajpagent-settings-result"

// The original native refusal is immutable. Keep the public operation ID
// across retries and persist each child ID before entering native dispatch.
type waitingSelection struct {
	Lead        agentbackend.ExecutionHandle
	Requested   backend.WorkerProviderChange
	Attempt     *backend.WorkerProviderChange
	BusyRequest string
}

type selectionResult struct {
	Lead   agentbackend.ExecutionHandle
	Result backend.WorkerProviderOperation
	Child  string
}

func (w waitingSelection) result() backend.WorkerProviderOperation {
	return backend.WorkerProviderOperation{OperationID: w.Requested.OperationID, Requested: w.Requested, State: "waiting", Reason: "worker_busy"}
}

func (r *snajpagentHistoryRuntime) settingsLock(slug string) *sync.Mutex {
	lock, _ := r.providerLocks.LoadOrStore(slug, new(sync.Mutex))
	return lock.(*sync.Mutex)
}

func (c snajpagentProviderClient) savedChange(ctx context.Context, operation string) (backend.WorkerProviderOperation, bool, error) {
	s, lead := c.access.server, c.access.grant.audience.handle
	var w waitingSelection
	if err := s.loadThreadRecord(waitingSettings, lead.Conversation.Session.Slug, &w); err == nil {
		if w.Lead == lead && w.Requested.OperationID == operation {
			return w.result(), true, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return backend.WorkerProviderOperation{}, false, err
	}
	var done selectionResult
	if err := s.loadThreadRecord(finishedSettings, operation, &done); err == nil {
		if done.Lead == lead && done.Result.OperationID == operation {
			if done.Child != "" {
				child, err := c.client.ReadWorkerProviderOperation(ctx, c.access.identity, done.Child)
				if err != nil {
					return done.Result, true, err
				}
				child.OperationID, child.Requested = operation, done.Result.Requested
				return child, true, nil
			}
			return done.Result, true, nil
		}
		return backend.WorkerProviderOperation{}, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return backend.WorkerProviderOperation{}, false, err
	}

	return backend.WorkerProviderOperation{}, false, nil
}

func (c snajpagentProviderClient) changeOrWait(ctx context.Context, id backend.Identity, change backend.WorkerProviderChange) (backend.WorkerProviderOperation, error) {
	s, lead := c.access.server, c.access.grant.audience.handle
	slug := lead.Conversation.Session.Slug
	lock := c.access.runtime.settingsLock(slug)
	lock.Lock()
	defer lock.Unlock()
	if saved, ok, err := c.savedChange(ctx, change.OperationID); err != nil || ok {
		if ok && !reflect.DeepEqual(saved.Requested, change) {
			return backend.WorkerProviderOperation{}, &backend.WorkerProviderError{Code: "operation_conflict"}
		}
		return saved, err
	}
	var pending waitingSelection
	if err := s.loadThreadRecord(waitingSettings, slug, &pending); err != nil && !errors.Is(err, os.ErrNotExist) {
		return backend.WorkerProviderOperation{}, err
	} else if err == nil && pending.Lead == lead {
		return backend.WorkerProviderOperation{}, &backend.WorkerProviderError{Code: "operation_conflict"}
	}
	w := waitingSelection{Lead: lead, Requested: change, Attempt: &change}
	result, err := c.client.ChangeWithBusy(ctx, id, change, "", func(request string) error {
		w.BusyRequest = request
		if err := s.saveThreadRecord(waitingSettings, slug, w); err != nil {
			return err
		}
		s.watchSnajpagentSettings(w)
		return nil
	})
	if err != nil || result.State != "failed" || result.Reason != "worker_busy" {
		return result, err
	}
	return w.result(), nil
}

func (s *Server) resumeSnajpagentSettings() {
	if s.snajpagentHistory == nil || s.snajpagentHistory.provider == nil {
		return
	}
	s.resumeMemberSettings()
	paths, err := filepath.Glob(filepath.Join(s.operationStore.directory, waitingSettings+"-*.json"))
	if err != nil {
		s.config.Logger.Printf("find waiting settings: %v", err)
		return
	}
	for _, path := range paths {
		var w waitingSelection
		data, err := os.ReadFile(path)
		if err != nil || len(data) > 16384 || json.Unmarshal(data, &w) != nil {
			continue
		}
		slug := w.Lead.Conversation.Session.Slug
		if session.ValidSlug(slug) && path == s.threadRecordPath(waitingSettings, slug) {
			s.watchSnajpagentSettings(w)
		}
	}
}

func (s *Server) watchSnajpagentSettings(w waitingSelection) {
	s.watchSettings(func(ctx context.Context) bool {
		lock := s.snajpagentHistory.settingsLock(w.Lead.Conversation.Session.Slug)
		lock.Lock()
		defer lock.Unlock()
		return s.advanceSnajpagentSettings(ctx, w)
	})
}

func (s *Server) watchSettings(advance func(context.Context) bool) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.closing {
		return
	}
	s.operationWG.Add(1)
	go func() {
		defer s.operationWG.Done()
		for {
			select {
			case <-s.operationContext.Done():
				return
			case <-time.After(2 * time.Second):
			}
			ctx, cancel := context.WithTimeout(s.operationContext, snajpagentProviderBudget)
			done := advance(ctx)
			cancel()
			if done {
				return
			}
		}
	}()
}

func (s *Server) advanceSnajpagentSettings(ctx context.Context, original waitingSelection) bool {
	slug := original.Lead.Conversation.Session.Slug
	var w waitingSelection
	if err := s.loadThreadRecord(waitingSettings, slug, &w); err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	if w.Lead != original.Lead || !reflect.DeepEqual(w.Requested, original.Requested) {
		return true
	}
	finish := func(result backend.WorkerProviderOperation) bool {
		var child string
		if result.State == "recovery_required" {
			child = result.OperationID
		}
		result.OperationID = w.Requested.OperationID
		result.Requested = w.Requested
		if err := s.saveThreadRecord(finishedSettings, result.OperationID, selectionResult{w.Lead, result, child}); err != nil {
			return false
		}
		return os.Remove(s.threadRecordPath(waitingSettings, slug)) == nil
	}
	var done selectionResult
	if s.loadThreadRecord(finishedSettings, w.Requested.OperationID, &done) == nil && done.Lead == w.Lead {
		return os.Remove(s.threadRecordPath(waitingSettings, slug)) == nil
	}
	// Reopen the same managed lead after a portal restart. Never retain a
	// browser request or bypass the ordinary provider and dispatch checks.
	scope := s.snajpagentHistoryScope(slug)
	lead, err := s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		if tracking, lookupErr := session.FindSnajpagentTracking(scope.Workspace, slug); errors.Is(lookupErr, os.ErrNotExist) || lookupErr == nil && tracking.Archived {
			return finish(backend.WorkerProviderOperation{State: "cancelled"})
		}
		return false
	}
	if lead.audience.handle != w.Lead {
		lead.release()
		return finish(backend.WorkerProviderOperation{State: "cancelled"})
	}
	// A background retry must never reserve or evict a browser history slot.
	grant := &snajpagentHistoryGrant{ctx: ctx, audience: lead.audience, scope: w.Requested.OperationID}
	access, err := s.bindProviderRequest(ctx, lead, grant, http.MethodPost, "worker-provider", true)
	lead.release()
	if err != nil {
		return false
	}
	defer access.release()
	return s.applyWaitingSettings(ctx, s.primaryClient(access), access.identity, w, finish)
}

type waitingSettingsClient interface {
	RetryRevision(context.Context, backend.Identity, backend.WorkerProviderChange) (string, error)
	ChangeWithBusy(context.Context, backend.Identity, backend.WorkerProviderChange, string, func(string) error) (backend.WorkerProviderOperation, error)
}

func (s *Server) applyWaitingSettings(ctx context.Context, client waitingSettingsClient, id backend.Identity, w waitingSelection, finish func(backend.WorkerProviderOperation) bool) bool {
	slug := w.Lead.Conversation.Session.Slug
	var failure *backend.WorkerProviderError
	recovering := w.Attempt != nil
	if w.Attempt == nil {
		revision, err := client.RetryRevision(ctx, id, w.Requested)
		if errors.As(err, &failure) && failure.Code == "stale_revision" {
			return finish(backend.WorkerProviderOperation{State: "cancelled"})
		}
		if err != nil || revision == "" {
			return false
		}
		next := w.Requested
		next.OperationID = uuid.NewString()
		next.ExpectedRevision = revision
		w.Attempt = &next
		if s.saveThreadRecord(waitingSettings, slug, w) != nil {
			return false
		}
	}
	result, err := client.ChangeWithBusy(ctx, id, *w.Attempt, w.BusyRequest, func(request string) error {
		w.BusyRequest = request
		return s.saveThreadRecord(waitingSettings, slug, w)
	})
	if errors.As(err, &failure) && failure.Code == "invalid_target" {
		return finish(backend.WorkerProviderOperation{State: "failed", Reason: failure.Code})
	}
	if errors.As(err, &failure) && failure.Code == "stale_revision" || err == nil && result.State == "failed" && result.Reason == "worker_busy" {
		w.Attempt, w.BusyRequest = nil, ""
		if err := s.saveThreadRecord(waitingSettings, slug, w); err != nil {
			s.config.Logger.Printf("retain waiting settings for %s: %v", slug, err)
		}
		return false
	}
	// One same-ID recovery pass follows a lost reply. If it still cannot
	// establish a receipt, let the operator inspect and choose again. Further
	// reads may resolve the child, but no new operation is issued.
	if recovering && err == nil && result.State == "recovery_required" && result.OperationID == w.Attempt.OperationID {
		return finish(result)
	}
	if err != nil || result.State != "completed" && result.State != "failed" && result.State != "cancelled" {
		return false
	}
	return finish(result)
}
