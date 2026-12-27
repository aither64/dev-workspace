package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"golang.org/x/sys/unix"
)

type delayedArchiveSendLock struct {
	underlying conversation.MutationLocker
	first      atomic.Bool
	entered    chan struct{}
	release    chan struct{}
}

func TestBoundArchivePreparationKeepsNativeRepairAndOriginalMonitorRoots(t *testing.T) {
	for _, fault := range []string{"none", "revision", "ancestor", "legacy-ancestor", "accepted-target-mismatch"} {
		t.Run(fault, func(t *testing.T) {
			server, _, summary, _ := lifecycleBoundCaptureFixture(t)
			targets, release, err := server.captureLifecycleTargets(summary, "archive")
			if err != nil {
				t.Fatal(err)
			}
			release()
			target, err := lifecycleTargetIdentity(summary)
			if err != nil {
				t.Fatal(err)
			}
			if fault == "revision" {
				targets.Revision--
			}
			if fault == "ancestor" {
				targets.ThreadID = "thread-1"
			}
			if fault == "legacy-ancestor" {
				targets = nil
			}
			now := time.Now().UTC().Format(time.RFC3339Nano)
			op := lifecycleOperation{Slug: "example", Kind: "archive", State: "running", Phase: "starting", StartedAt: now, UpdatedAt: now,
				ReceiptID: strings.Repeat("d", 64), Attempt: 1, TargetIdentityVersion: lifecycleTargetIdentityVersion, Redirect: "/",
				Options: lifecycleOperationOptions{Mode: "archived", TargetID: target, TargetLocation: "work", JournalID: strings.Repeat("e", 64), CodexTargets: targets}}
			server.operationMu.Lock()
			err = server.replaceLifecycleOperationLocked("example", op)
			if err == nil {
				err = server.beginArchivePreparation(op)
			}
			server.operationMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			p, ok := server.archivePreparationFor("example")
			if !ok {
				t.Fatal("missing accepted preparation")
			}
			if fault == "accepted-target-mismatch" {
				before, err := os.ReadFile(server.archivePreparationPath("example"))
				if err != nil {
					t.Fatal(err)
				}
				op.Options.CodexTargets = targets.Clone()
				op.Options.CodexTargets.ThreadID = "changed-target"
				if err := server.beginArchivePreparation(op); err == nil {
					t.Fatal("accepted repair was retargeted")
				}
				after, err := os.ReadFile(server.archivePreparationPath("example"))
				if err != nil || string(before) != string(after) {
					t.Fatal("refused repair changed accepted bytes", err)
				}
				return
			}
			called := false
			err = server.tryArchivePreparationAdmission(context.Background(), op, p, func(ctx context.Context) error {
				called = true
				if p.Thread != "root-child" {
					t.Fatal("native repair received an original or later target", p.Thread)
				}
				check := archiveCheckResult{}
				_, err := server.quiescePreparationMonitors(ctx, op, p, &check)
				if err == nil && (check.MonitorLocal == nil || check.MonitorLocal.State != "quiescent") {
					t.Fatal("monitor original-root readiness unavailable", check.MonitorLocal)
				}
				return err
			})
			if fault == "none" {
				if err != nil || !called {
					t.Fatal("current captured repair admission refused", err)
				}
			} else if err == nil || called {
				t.Fatal("ancestor or stale repair reached settings/effect admission", fault, err)
			}
		})
	}
}

func (lock *delayedArchiveSendLock) Lock(ctx context.Context) error {
	if !lock.first.Swap(true) {
		close(lock.entered)
		select {
		case <-lock.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return lock.underlying.Lock(ctx)
}
func (lock *delayedArchiveSendLock) Unlock() { lock.underlying.Unlock() }

func TestArchivePreparationCancellationWhileWaitingForSendLock(t *testing.T) {
	s, op, c, _ := archivePreparationFixture(t)
	lock := &delayedArchiveSendLock{underlying: s.messageLock(op.Slug), entered: make(chan struct{}), release: make(chan struct{})}
	s.messageMu.Lock()
	s.messageLocks[op.Slug] = lock
	s.messageMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- s.runArchivePreparation(ctx, op) }()
	select {
	case <-lock.entered:
	case <-ctx.Done():
		t.Fatal("worker never reached send boundary")
	}
	response := postArchiveCancellation(s, op)
	if response.Code != http.StatusOK {
		t.Fatal(response.Code, response.Body.String())
	}
	close(lock.release)
	if err := <-ended; err == nil {
		t.Fatal("canceled worker continued")
	}
	if c.sends != 0 {
		t.Fatalf("sent %d repair messages after cancellation succeeded", c.sends)
	}
}

type archiveRepairFixture struct {
	*browserContractCodex
	workspace  string
	sends      int
	accepted   map[string]codex.SendReceipt
	options    codex.TurnOptions
	onSend     func(int)
	unknown    bool
	transient  bool
	needsInput bool
	turnState  func(context.Context, string) (codex.TurnState, error)
	metadata   func(context.Context, string, bool) (codex.ThreadMetadata, error)
	request    func(context.Context, string, any, any) error
}

func (c *archiveRepairFixture) ReadThreadSettings(context.Context, string) (codex.ThreadSettings, error) {
	return codex.ThreadSettings{Model: "retained-model", ReasoningEffort: "xhigh"}, nil
}
func (c *archiveRepairFixture) ReadThreadMetadata(ctx context.Context, id string, exclude bool) (codex.ThreadMetadata, error) {
	if c.metadata != nil {
		return c.metadata(ctx, id, exclude)
	}
	return codex.ThreadMetadata{ID: id, Cwd: filepath.Join(c.workspace, "work", "example"), Status: map[string]any{"type": "idle"}}, nil
}
func (c *archiveRepairFixture) ReconcileSendWithOptions(_ context.Context, _ string, _ string, id string, _ string, _ codex.TurnOptions) (codex.SendReceipt, bool, error) {
	r, ok := c.accepted[id]
	return r, ok, nil
}
func (c *archiveRepairFixture) SendWithOptions(_ context.Context, _ string, _ string, id string, _ string, options codex.TurnOptions) (codex.SendReceipt, error) {
	if _, ok := c.accepted[id]; ok {
		return codex.SendReceipt{}, errors.New("duplicate repair delivery")
	}
	c.sends++
	c.options = options
	r := codex.SendReceipt{TurnID: fmt.Sprintf("repair-%d", c.sends), ClientUserMessageID: id}
	c.accepted[id] = r
	if c.onSend != nil {
		c.onSend(c.sends)
	}
	if c.unknown {
		c.unknown = false
		if c.transient {
			return codex.SendReceipt{}, &codex.UnknownSendOutcomeError{Err: errors.New("lost native response")}
		}
		return codex.SendReceipt{}, errors.New("lost native response")
	}
	return r, nil
}
func (c *archiveRepairFixture) ReadTurnState(ctx context.Context, id string) (codex.TurnState, error) {
	if c.turnState != nil {
		return c.turnState(ctx, id)
	}
	return codex.TurnState{ThreadID: id, LatestTurnID: fmt.Sprintf("repair-%d", c.sends), LatestTurnStatus: "completed", Status: "idle"}, nil
}
func (c *archiveRepairFixture) Request(ctx context.Context, method string, params, result any) error {
	if c.request == nil {
		return errors.New("turn metadata unavailable")
	}
	return c.request(ctx, method, params, result)
}
func (c *archiveRepairFixture) PromptsWithItems(context.Context, string) ([]codex.Prompt, error) {
	if c.needsInput {
		return []codex.Prompt{{IsBlocking: true}}, nil
	}
	return nil, nil
}

func archivePreparationFixture(t *testing.T) (*Server, lifecycleOperation, *archiveRepairFixture, string) {
	t.Helper()
	s := newTestServer(t)
	summary := browserTargetFixture(t, s, "work", "active", "root-a")
	manifest := fmt.Sprintf("schema: 1\nslug: example\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: root-a\n  socket_path: %s\n  client_version: %s\n", s.config.CodexSocket, s.config.CodexVersion)
	if err := os.WriteFile(filepath.Join(s.config.Workspace, "work", "example", "portal.yml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	summary, err := session.Find(s.config.Workspace, "example")
	if err != nil {
		t.Fatal(err)
	}

	op := failedBrowserOperation(t, summary, "archive")
	op.Options.Mode = "archived"
	op.State = "running"
	saveBrowserOperation(t, s, op)
	if err := s.beginArchivePreparation(op); err != nil {
		t.Fatal(err)
	}
	c := &archiveRepairFixture{browserContractCodex: &browserContractCodex{}, workspace: s.config.Workspace, accepted: map[string]codex.SendReceipt{}}
	s.config.Codex = c
	marker := filepath.Join(t.TempDir(), "fixed")
	s.config.DevSession = filepath.Join(t.TempDir(), "dev-session")
	archiveReadinessFixture(t, s, marker, archiveCheckResult{Schema: 1, Workspace: s.config.Workspace, Slug: "example", Total: 6, Passed: 5, Stage: 1, Count: 1, Blockers: []archiveBlocker{{Code: "unmanaged_entry", Message: "Relocate the hook cache."}}})
	return s, op, c, marker
}

func archiveReadinessFixture(t *testing.T, s *Server, marker string, check archiveCheckResult) {
	t.Helper()
	blocked, _ := json.Marshal(check)
	ready, _ := json.Marshal(archiveCheckResult{Schema: 1, Workspace: s.config.Workspace, Slug: "example", Ready: true, Total: 6, Passed: 6, Stage: 6, Blockers: []archiveBlocker{}})
	script := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = archive-check ] || exit 23\nif [ -f '%s' ]; then\ncat <<'READY'\n%s\nREADY\nelse\ncat <<'BLOCKED'\n%s\nBLOCKED\nfi\n", marker, ready, blocked)
	if err := os.WriteFile(s.config.DevSession, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestArchivePreparationRepairsBeforeHandoffWithoutLifecycleJournal(t *testing.T) {
	s, op, c, marker := archivePreparationFixture(t)
	c.onSend = func(_ int) {
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			t.Error(err)
		}
	}
	if err := s.runArchivePreparation(context.Background(), op); err != nil {
		t.Fatal(err)
	}
	p, _ := s.archivePreparationFor("example")
	if p.State != "archiving" || c.sends != 1 || c.options.Model != "retained-model" || c.options.ReasoningEffort != "xhigh" {
		t.Fatalf("preparation %#v, sends %d, options %#v", p, c.sends, c.options)
	}
	if _, err := os.Stat(filepath.Join(s.config.Workspace, "worktrees", ".locks", "example.archive.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preparation published a lifecycle journal: %v", err)
	}
	if late := postArchiveCancellation(s, op); late.Code != http.StatusConflict {
		t.Fatalf("cancellation after handoff returned %d: %s", late.Code, late.Body.String())
	}
}

func TestArchivePreparationStopsAfterThreeUnchangedRepairRounds(t *testing.T) {
	s, op, c, _ := archivePreparationFixture(t)
	err := s.runArchivePreparation(context.Background(), op)
	if err == nil || !strings.Contains(err.Error(), "three repair cycles") || c.sends != 3 {
		t.Fatalf("error %v, sends %d", err, c.sends)
	}
	p, _ := s.archivePreparationFor("example")
	if p.active() {
		t.Fatal("failed preparation remains active")
	}
}

func TestArchivePreparationReconcilesLostResponseOnRetry(t *testing.T) {
	s, op, c, marker := archivePreparationFixture(t)
	c.unknown = true
	c.onSend = func(_ int) { _ = os.WriteFile(marker, nil, 0600) }
	if err := s.runArchivePreparation(context.Background(), op); err == nil {
		t.Fatal("expected lost response")
	}
	previous, _ := s.archivePreparationFor(op.Slug)
	c.turnState = func(context.Context, string) (codex.TurnState, error) {
		return codex.TurnState{ThreadID: "root-a", LatestTurnID: "newer-user-turn", LatestTurnStatus: "completed", Status: "idle"}, nil
	}
	historyReads := 0
	c.request = func(_ context.Context, method string, _ any, result any) error {
		historyReads++
		current, _ := s.archivePreparationFor(op.Slug)
		if method != "thread/turns/list" || current.MessageID != previous.MessageID || current.Message != previous.Message || !reflect.DeepEqual(current.Options, previous.Options) || current.Delivery == nil || current.Delivery.TurnID != "repair-1" {
			t.Fatal("original repair identity/options/receipt changed during reconciliation")
		}
		return json.Unmarshal([]byte(`{"data":[{"id":"newer-user-turn","status":"completed"},{"id":"repair-1","status":"completed"}],"nextCursor":null}`), result)
	}
	op.Attempt++
	saveBrowserOperation(t, s, op)
	if err := s.beginArchivePreparation(op); err != nil {
		t.Fatal(err)
	}
	if err := s.runArchivePreparation(context.Background(), op); err != nil {
		t.Fatal(err)
	}
	p, _ := s.archivePreparationFor(op.Slug)
	if c.sends != 1 || historyReads != 1 || p.State != "archiving" || p.Check == nil || !p.Check.Ready {
		t.Fatalf("repair sends=%d history reads=%d preparation=%#v", c.sends, historyReads, p)
	}
}

func postArchiveCancellation(s *Server, op lifecycleOperation) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+op.Slug+"/operation/cancel",
		strings.NewReader(fmt.Sprintf(`{"receiptId":%q,"attempt":%d}`, op.ReceiptID, op.Attempt)))
	request.Header.Set("Origin", s.config.BaseURL)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, request)
	return response
}

func TestArchivePreparationCancellationRejectsEarlierAttempt(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	retry := op
	retry.Attempt++
	saveBrowserOperation(t, s, retry)
	if err := s.beginArchivePreparation(retry); err != nil {
		t.Fatal(err)
	}
	for _, attempt := range []int{op.Attempt, 0} {
		op.Attempt = attempt
		if stale := postArchiveCancellation(s, op); stale.Code != http.StatusConflict {
			t.Fatalf("attempt %d returned %d: %s", attempt, stale.Code, stale.Body.String())
		}
	}
	if p, ok := s.archivePreparationFor(op.Slug); !ok || !p.matches(retry) || !p.active() {
		t.Fatal("stale cancellation changed the retry")
	}
	if response := postArchiveCancellation(s, retry); response.Code != http.StatusOK {
		t.Fatal(response.Code, response.Body.String())
	}
}

func TestArchivePreparationCancellationRecoversReceipt(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	// Fail the receipt rename after the preparation file has been saved.
	path := s.operationStore.path
	s.operationStore.path = t.TempDir()
	response := postArchiveCancellation(s, op)
	s.operationStore.path = path
	if response.Code != http.StatusInternalServerError {
		t.Fatal(response.Code, response.Body.String())
	}
	p, ok := s.archivePreparationFor(op.Slug)
	if !ok || p.State != "canceled" || !p.matches(op) {
		t.Fatal("missing durable cancellation")
	}
	recovered, ok, err := s.lifecycleOperationForSlug(op.Slug)
	if err != nil || !ok || recovered.State != "failed" || recovered.Phase != "canceled" || recovered.Error != p.Error {
		t.Fatalf("reconciled cancellation = %#v, %v", recovered, err)
	}
	stored, err := s.operationStore.loadArchivePreparation()
	if err != nil || !sameLifecycleOperation(stored[op.Slug], recovered) {
		t.Fatal("cancellation was not persisted", err)
	}
}

func TestArchivePreparationCancellationRevokesContinuation(t *testing.T) {
	s, op, c, _ := archivePreparationFixture(t)
	wrong := op
	wrong.ReceiptID = "obsolete"
	if stale := postArchiveCancellation(s, wrong); stale.Code != http.StatusConflict {
		t.Fatalf("stale cancellation returned %d: %s", stale.Code, stale.Body.String())
	}
	response := postArchiveCancellation(s, op)
	if response.Code != http.StatusOK {
		t.Fatal(response.Code, response.Body.String())
	}
	var result struct {
		lifecycleOperation
		Preparation archivePreparationStatus `json:"archivePreparation"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.ReceiptID != op.ReceiptID ||
		result.Preparation.State != "canceled" || result.State != "failed" || !strings.Contains(result.Error, "will not start") {
		t.Fatalf("cancellation response = %s (%v)", response.Body.String(), err)
	}
	if err := s.runArchivePreparation(context.Background(), op); err == nil {
		t.Fatal("canceled preparation continued")
	}
	if c.sends != 0 {
		t.Fatal("canceled preparation delivered a repair")
	}
}

func TestArchivePreparationRejectsReplacementBeforeLeadDelivery(t *testing.T) {
	s, op, c, _ := archivePreparationFixture(t)
	path := filepath.Join(s.config.Workspace, "work", "example")
	if err := os.Rename(path, path+"-retained"); err != nil {
		t.Fatal(err)
	}
	_ = browserTargetFixture(t, s, "work", "active", "root-b")
	if err := s.runArchivePreparation(context.Background(), op); err == nil {
		t.Fatal("replaced target accepted")
	}
	if c.sends != 0 {
		t.Fatal("sent to replaced target")
	}
}

func TestArchivePreparationStopsForBlockingLeadInput(t *testing.T) {
	for _, activity := range []string{"idle", "active"} {
		t.Run(activity, func(t *testing.T) {
			s, op, c, _ := archivePreparationFixture(t)
			c.needsInput = true
			c.turnState = func(_ context.Context, id string) (codex.TurnState, error) {
				return codex.TurnState{ThreadID: id, LatestTurnID: "repair-1", LatestTurnStatus: "completed", Status: activity}, nil
			}
			if err := s.runArchivePreparation(context.Background(), op); err == nil || !strings.Contains(err.Error(), "needs your input") {
				t.Fatalf("error %v", err)
			}
			if c.sends != 1 {
				t.Fatal(c.sends)
			}
		})
	}
}

func TestArchivePreparationCancellationWhileActivityRemainsActive(t *testing.T) {
	s, op, c, _ := archivePreparationFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.turnState = func(_ context.Context, id string) (codex.TurnState, error) {
		cancel()
		return codex.TurnState{ThreadID: id, LatestTurnID: "repair-1", LatestTurnStatus: "interrupted", Status: "active"}, nil
	}
	if err := s.runArchivePreparation(ctx, op); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	p, _ := s.archivePreparationFor(op.Slug)
	if c.sends != 1 || p.State == "failed" || p.State == "archiving" {
		t.Fatalf("cancellation changed result/delivery: %d %#v", c.sends, p)
	}
}

func TestArchivePreparationFailedChecksLeaveUnrelatedSessionAvailable(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	_ = s.runArchivePreparation(context.Background(), op)
	other := filepath.Join(s.config.Workspace, "work", "other")
	if err := os.MkdirAll(other, 0755); err != nil {
		t.Fatal(err)
	}
	if owner, err := session.PendingLifecycle(s.config.Workspace, "other"); err != nil || owner != "" {
		t.Fatalf("other session blocked: %s %v", owner, err)
	}
}

func TestArchivePreparationAutomaticallyReconcilesUncertainDelivery(t *testing.T) {
	s, op, c, marker := archivePreparationFixture(t)
	c.unknown = true
	c.transient = true
	c.onSend = func(_ int) { _ = os.WriteFile(marker, nil, 0600) }
	if err := s.runArchivePreparation(context.Background(), op); err != nil {
		t.Fatal(err)
	}
	if c.sends != 1 {
		t.Fatalf("duplicate native repair: %d", c.sends)
	}
}

func TestArchivePreparationContinuesBeyondThreeTurnsWhenProgressing(t *testing.T) {
	s, op, c, _ := archivePreparationFixture(t)
	writeResult := func(count int) {
		result := archiveCheckResult{Schema: 1, Workspace: s.config.Workspace, Slug: "example", Ready: count == 0, Total: 6, Passed: 5, Stage: 1, Count: count, Blockers: []archiveBlocker{{Code: "unmanaged_entry", Message: "Relocate remaining hook caches."}}}
		if count == 0 {
			result.Passed = 6
			result.Stage = 6
			result.Blockers = []archiveBlocker{}
		}
		payload, _ := json.Marshal(result)
		script := "#!/bin/sh\ncat <<'RESULT'\n" + string(payload) + "\nRESULT\n"
		if err := os.WriteFile(s.config.DevSession, []byte(script), 0700); err != nil {
			t.Error(err)
		}
	}
	writeResult(5)
	c.onSend = func(round int) { writeResult(5 - round) }
	if err := s.runArchivePreparation(context.Background(), op); err != nil {
		t.Fatal(err)
	}
	if c.sends != 5 {
		t.Fatalf("progress stopped after %d turns", c.sends)
	}
}

func TestArchivePreparationRestartReconcilesAcceptedRepairAndParksForOldPackages(t *testing.T) {
	s, op, c, marker := archivePreparationFixture(t)
	c.unknown = true
	c.onSend = func(_ int) { _ = os.WriteFile(marker, nil, 0600) }
	if err := s.runArchivePreparation(context.Background(), op); err == nil {
		t.Fatal("expected uncertain reply")
	}
	s.archivePrepMu.Lock()
	p := s.archivePreparations[op.Slug]
	p.State = "paused"
	err := s.saveArchivePreparationLocked(p)
	s.archivePrepMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	stored, err := s.operationStore.loadReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if stored[op.Slug].State != "failed" {
		t.Fatal("older package would see a running preparation")
	}
	// The same checker now succeeds; the ordinary executor is a disposable
	// stand-in. Native submission identity must survive the portal restart.
	ready, _ := json.Marshal(archiveCheckResult{Schema: 1, Workspace: s.config.Workspace, Slug: op.Slug, Ready: true, Total: 6, Passed: 6, Stage: 6, Blockers: []archiveBlocker{}})
	script := "#!/bin/sh\nif [ \"$1\" = archive-check ]; then\ncat <<'READY'\n" + string(ready) + "\nREADY\nfi\nexit 0\n"
	if err := os.WriteFile(s.config.DevSession, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(s.config)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		reopened.operationMu.Lock()
		current := reopened.operations[op.Slug]
		reopened.operationMu.Unlock()
		if current.State == "complete" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("restart did not complete: %#v", current)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c.sends != 1 {
		t.Fatalf("restart duplicated accepted repair: %d", c.sends)
	}
}

func TestArchivePreparationCorruptRecordDoesNotPreventPortalStartup(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	s.Close()
	if err := os.WriteFile(s.archivePreparationPath(op.Slug), []byte("broken preparation"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(s.config)
	if err != nil {
		t.Fatalf("one bad preparation blocked the portal: %v", err)
	}
	defer reopened.Close()
	response := httptest.NewRecorder()
	reopened.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if response.Code != http.StatusOK {
		t.Fatal(response.Code)
	}
}

// These scripted tuples exercise the passive client contract. They do not
// reproduce the native scheduler or establish the original CI raw status.
func TestArchivePreparationRepairStatusMatrix(t *testing.T) {
	for _, raw := range []string{"inProgress", "completed", "failed", "interrupted"} {
		for _, before := range []string{"idle", "active", "systemError"} {
			for _, after := range []string{"idle", "active", "systemError"} {
				t.Run(raw+"/"+before+"/"+after, func(t *testing.T) {
					s, _, c, _ := archivePreparationFixture(t)
					c.turnState = func(context.Context, string) (codex.TurnState, error) {
						return codex.TurnState{ThreadID: "root-a", LatestTurnID: "accepted", LatestTurnStatus: raw, Status: before}, nil
					}
					reads := 0
					c.metadata = func(_ context.Context, id string, exclude bool) (codex.ThreadMetadata, error) {
						reads++
						if !exclude {
							t.Error("observation must be passive")
						}
						return codex.ThreadMetadata{ID: id, Cwd: filepath.Join(c.workspace, "work", "example"), Status: map[string]any{"type": after}}, nil
					}
					complete, err := s.archiveRepairComplete(context.Background(), c, "root-a", "accepted", filepath.Join(c.workspace, "work", "example"))
					pending := raw == "inProgress" || before == "active" || after == "active"
					wantComplete := !pending && raw == "completed" && before == "idle" && after == "idle"
					wantError := !pending && !wantComplete
					if complete != wantComplete || (err != nil) != wantError {
						t.Fatalf("complete=%v err=%v", complete, err)
					}
					wantReads := 1
					if raw == "inProgress" {
						wantReads = 0
					}
					if reads != wantReads {
						t.Fatalf("fresh metadata reads=%d, want%d", reads, wantReads)
					}
				})
			}
		}
	}
}

func TestArchivePreparationRepairObservationRefusals(t *testing.T) {
	for _, scenario := range []string{"empty-accepted", "wrong-thread", "empty-latest", "newer-turn", "cold", "unknown-activity", "empty-activity", "unknown-turn", "fresh-wrong-thread", "fresh-wrong-cwd", "fresh-cold", "fresh-unknown", "fresh-empty", "read-error", "fresh-read-error", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			s, _, c, _ := archivePreparationFixture(t)
			state := codex.TurnState{ThreadID: "root-a", LatestTurnID: "accepted", LatestTurnStatus: "interrupted", Status: "active"}
			switch scenario {
			case "wrong-thread":
				state.ThreadID = "foreign"
			case "empty-latest":
				state.LatestTurnID = ""
			case "newer-turn":
				state.LatestTurnID = "newer"
			case "cold":
				state.Status = "notLoaded"
				state.LatestTurnStatus = "inProgress"
			case "unknown-activity":
				state.Status = "unknown"
			case "empty-activity":
				state.Status = ""
			case "unknown-turn":
				state.LatestTurnStatus = "unknown"
			}
			sentinel := errors.New("passive observation failed")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if scenario == "canceled" {
				cancel()
			}
			c.turnState = func(ctx context.Context, _ string) (codex.TurnState, error) {
				if ctx.Err() != nil {
					return codex.TurnState{}, ctx.Err()
				}
				if scenario == "read-error" {
					return codex.TurnState{}, sentinel
				}
				return state, nil
			}
			c.metadata = func(_ context.Context, id string, exclude bool) (codex.ThreadMetadata, error) {
				if !exclude {
					t.Error("observation must exclude turns")
				}
				if scenario == "fresh-read-error" {
					return codex.ThreadMetadata{}, sentinel
				}
				fresh := codex.ThreadMetadata{ID: id, Cwd: filepath.Join(c.workspace, "work", "example"), Status: map[string]any{"type": "idle"}}
				switch scenario {
				case "fresh-wrong-thread":
					fresh.ID = "foreign"
				case "fresh-wrong-cwd":
					fresh.Cwd = filepath.Join(c.workspace, "work", "foreign")
				case "fresh-cold":
					fresh.Status["type"] = "notLoaded"
				case "fresh-unknown":
					fresh.Status["type"] = "unknown"
				case "fresh-empty":
					fresh.Status = nil
				}
				return fresh, nil
			}
			accepted := "accepted"
			if scenario == "empty-accepted" {
				accepted = ""
			}
			complete, err := s.archiveRepairComplete(ctx, c, "root-a", accepted, filepath.Join(c.workspace, "work", "example"))
			if err == nil || complete {
				t.Fatalf("unverified observation accepted: %v %v", complete, err)
			}
			if strings.Contains(scenario, "read-error") && !errors.Is(err, sentinel) {
				t.Fatalf("read error lost: %v", err)
			}
			if scenario == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %v", err)
			}
		})
	}
}

func TestArchivePreparationAcceptedTurnHistory(t *testing.T) {
	for _, scenario := range []string{"completed", "failed", "interrupted", "inProgress", "missing", "newer-in-progress", "before-active", "after-active", "changed-cwd", "changed-thread", "after-unloaded"} {
		t.Run(scenario, func(t *testing.T) {
			s, _, c, _ := archivePreparationFixture(t)
			c.turnState = func(context.Context, string) (codex.TurnState, error) {
				state := codex.TurnState{ThreadID: "root-a", LatestTurnID: "newer", LatestTurnStatus: "completed", Status: "idle"}
				if scenario == "newer-in-progress" {
					state.LatestTurnStatus = "inProgress"
				}
				if scenario == "before-active" {
					state.Status = "active"
				}
				return state, nil
			}
			metadataReads := 0
			c.metadata = func(_ context.Context, id string, exclude bool) (codex.ThreadMetadata, error) {
				metadataReads++
				if !exclude {
					t.Fatal("metadata read must not load turns")
				}
				m := codex.ThreadMetadata{ID: id, Cwd: filepath.Join(c.workspace, "work", "example"), Status: map[string]any{"type": "idle"}}
				switch scenario {
				case "after-active":
					m.Status["type"] = "active"
				case "changed-cwd":
					m.Cwd = filepath.Join(c.workspace, "work", "different")
				case "changed-thread":
					m.ID = "different"
				case "after-unloaded":
					m.Status["type"] = "notLoaded"
				}
				return m, nil
			}
			pages := 0
			c.request = func(_ context.Context, method string, params, result any) error {
				pages++
				p := params.(map[string]any)
				if method != "thread/turns/list" || p["threadId"] != "root-a" || p["itemsView"] != "notLoaded" || p["sortDirection"] != "desc" || p["limit"] != 100 {
					t.Fatalf("unexpected metadata request %s %#v", method, p)
				}
				if pages == 1 {
					if _, ok := p["cursor"]; ok {
						t.Fatal("unexpected initial cursor")
					}
					return json.Unmarshal([]byte(`{"data":[{"id":"newer","status":"completed"}],"nextCursor":"older"}`), result)
				}
				if pages != 2 || p["cursor"] != "older" {
					t.Fatalf("unexpected page %d %#v", pages, p)
				}
				if scenario == "missing" {
					return json.Unmarshal([]byte(`{"data":[],"nextCursor":null}`), result)
				}
				status := "completed"
				if scenario == "failed" || scenario == "interrupted" || scenario == "inProgress" {
					status = scenario
				}
				return json.Unmarshal([]byte(fmt.Sprintf(`{"data":[{"id":"accepted","status":%q}],"nextCursor":null}`, status)), result)
			}
			complete, err := s.archiveRepairComplete(context.Background(), c, "root-a", "accepted", filepath.Join(c.workspace, "work", "example"))
			pending := scenario == "inProgress" || scenario == "newer-in-progress" || scenario == "before-active" || scenario == "after-active"
			if complete != (scenario == "completed") || (err != nil) != (!pending && scenario != "completed") {
				t.Fatalf("complete=%v err=%v", complete, err)
			}
			if scenario == "newer-in-progress" && pages != 0 {
				t.Fatal("read accepted history while latest turn is in progress")
			}
			if scenario == "completed" && metadataReads != 1 {
				t.Fatal("completed without fresh identity/activity check")
			}
			if c.sends != 0 {
				t.Fatal("passive observation sent input")
			}
		})
	}
}

func TestArchivePreparationAcceptedTurnHistoryRefusals(t *testing.T) {
	for _, scenario := range []string{"no-data", "null-data", "bad-data", "empty-id", "unknown-status", "duplicate-id", "duplicate-key", "empty-cursor", "repeated-cursor", "cursor-cycle", "empty-page-with-cursor", "page-limit", "transport", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			_, _, c, _ := archivePreparationFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sentinel := errors.New("history transport unavailable")
			pages := 0
			c.request = func(_ context.Context, _ string, _ any, result any) error {
				pages++
				body := `{"data":[{"id":"other","status":"completed"}],"nextCursor":null}`
				switch scenario {
				case "no-data":
					body = `{}`
				case "null-data":
					body = `{"data":null}`
				case "bad-data":
					body = `{"data":{}}`
				case "empty-id":
					body = `{"data":[{"id":"","status":"completed"}]}`
				case "unknown-status":
					body = `{"data":[{"id":"accepted","status":"unknown"}]}`
				case "duplicate-id":
					body = `{"data":[{"id":"accepted","status":"completed"},{"id":"accepted","status":"failed"}]}`
				case "duplicate-key":
					body = `{"data":[],"data":[{"id":"accepted","status":"completed"}]}`
				case "empty-cursor":
					body = `{"data":[{"id":"other","status":"completed"}],"nextCursor":""}`
				case "repeated-cursor", "cursor-cycle", "page-limit":
					cursor := "again"
					if scenario == "page-limit" || (scenario == "cursor-cycle" && pages == 2) {
						cursor = fmt.Sprint(pages)
					}
					body = fmt.Sprintf(`{"data":[{"id":%q,"status":"completed"}],"nextCursor":%q}`, fmt.Sprint(pages), cursor)
				case "empty-page-with-cursor":
					body = `{"data":[],"nextCursor":"next"}`
				case "transport":
					return sentinel
				case "canceled":
					cancel()
				}
				return json.Unmarshal([]byte(body), result)
			}
			status, err := archiveRepairTurnStatus(ctx, c, "root-a", "accepted")
			if err == nil || status != "" {
				t.Fatalf("invalid history accepted: %q %v", status, err)
			}
			if scenario == "transport" && !errors.Is(err, sentinel) || scenario == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("error identity lost: %v", err)
			}
			if scenario == "page-limit" && pages != 64 {
				t.Fatalf("unbounded/missing page budget: %d", pages)
			}
		})
	}
}

func TestArchivePreparationActiveTerminalRemainsPending(t *testing.T) {
	for _, first := range []string{"interrupted-after-active", "completed-before-active", "failed-before-active", "interrupted-before-active"} {
		t.Run(first, func(t *testing.T) {
			s, op, c, marker := archivePreparationFixture(t)
			reads, fresh := 0, false
			c.turnState = func(_ context.Context, id string) (codex.TurnState, error) {
				reads++
				p, _ := s.archivePreparationFor(op.Slug)
				if p.State == "failed" || p.State == "archiving" {
					t.Errorf("early handoff/failure: %s", p.State)
				}
				raw, before := "completed", "idle"
				if reads == 1 {
					raw = strings.Split(first, "-")[0]
					if first != "interrupted-after-active" {
						before = "active"
					}
				}
				if first == "interrupted-after-active" && reads == 2 {
					raw, before = "inProgress", "active"
				}
				if reads > 1 && first == "failed-before-active" {
					raw = "failed"
				}
				if reads > 1 && first == "interrupted-before-active" {
					raw = "interrupted"
				}
				if raw == "completed" && before == "idle" {
					if err := os.WriteFile(marker, nil, 0600); err != nil {
						t.Error(err)
					}
				}
				fresh = raw != "inProgress"
				return codex.TurnState{ThreadID: id, LatestTurnID: "repair-1", LatestTurnStatus: raw, Status: before}, nil
			}
			c.metadata = func(_ context.Context, id string, _ bool) (codex.ThreadMetadata, error) {
				activity := "idle"
				if fresh && reads == 1 && first == "interrupted-after-active" {
					activity = "active"
				}
				fresh = false
				return codex.ThreadMetadata{ID: id, Cwd: filepath.Join(c.workspace, "work", "example"), Status: map[string]any{"type": activity}}, nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			err := s.runArchivePreparation(ctx, op)
			wantError := first == "failed-before-active" || first == "interrupted-before-active"
			if (err != nil) != wantError {
				t.Fatalf("error=%v", err)
			}
			if wantError && !strings.Contains(err.Error(), "did not complete successfully") {
				t.Fatal(err)
			}
			wantReads := 2
			if first == "interrupted-after-active" {
				wantReads = 3
			}
			if reads != wantReads || c.sends != 1 {
				t.Fatalf("reads=%d sends=%d", reads, c.sends)
			}
			p, _ := s.archivePreparationFor(op.Slug)
			if !wantError && p.State != "archiving" {
				t.Fatalf("completion did not hand off: %#v", p)
			}
		})
	}
}

func archiveCIObserverFixture(t *testing.T, s *Server, op lifecycleOperation, joined bool) (*monitoroperation.Service, string) {
	t.Helper()
	owner, err := monitoroperation.IdentityFor(s.config.Workspace, op.Slug)
	if err != nil {
		t.Fatal(err)
	}
	owner.Socket, owner.SocketEpoch, owner.RuntimeSchema, owner.OriginTurnID = s.config.CodexSocket, "epoch", 1, "origin"
	service := ciServiceFixture(t, s, owner)
	sample := ciTestClaim(strings.Repeat("3", 32))
	req := monitoroperation.StartRequest{ID: sample.ID, Brief: "Observe exact queued fixture run", Source: sample.Source}
	if _, err = service.StartManaged(context.Background(), owner.RootThreadID, req); err != nil {
		t.Fatal(err)
	}
	if joined {
		s.config.GH = ciTestExecutable(t, fmt.Sprintf("printf '%%s' '%s'", string(ciTestResponse(req.Source, "queued", ""))))
		cursor := 0
		if err = s.runCIObservations(context.Background(), service, &cursor, time.Second, time.Second); err != nil {
			t.Fatal(err)
		}
	} else if _, err = service.ClaimCIPoll(context.Background(), req.ID); err != nil {
		t.Fatal(err)
	}
	return service, req.ID
}

type archiveMonitorProofClient struct {
	*archiveRepairFixture
	native        *monitorWorkerLaunchClient
	projectReads  int
	waitForExpiry bool
	idleErr       error
}

func (c *archiveMonitorProofClient) ReadProject(ctx context.Context, id string) (codex.ProjectMetadata, error) {
	c.projectReads++
	if c.waitForExpiry {
		<-ctx.Done()
		return codex.ProjectMetadata{}, ctx.Err()
	}
	return c.native.ReadProject(ctx, id)
}
func (c *archiveMonitorProofClient) ReadThreadMetadata(ctx context.Context, id string, cold bool) (codex.ThreadMetadata, error) {
	if metadata, ok := c.native.threads[id]; ok {
		metadata.Source = "vscode"
		return metadata, nil
	}
	return c.archiveRepairFixture.ReadThreadMetadata(ctx, id, cold)
}
func (*archiveMonitorProofClient) VerifyHeadlessBootstrap(context.Context, string, string, string, string) error {
	return nil
}
func (*archiveMonitorProofClient) ProveArchivedThread(context.Context, string, string, string) (workspacecodex.ArchiveState, error) {
	return workspacecodex.ArchiveActive, nil
}
func (c *archiveMonitorProofClient) RequireArchiveThreadIdle(context.Context, string, string, workspacecodex.ArchiveState) error {
	return c.idleErr
}
func (*archiveMonitorProofClient) ArchiveThread(context.Context, string) error {
	return errors.New("archive preparation must not archive native utilities")
}

func archiveNativeMonitorFixture(t *testing.T, s *Server, op lifecycleOperation, repair *archiveRepairFixture, otherLead bool) (*monitoroperation.Service, monitoroperation.Operation, *archiveMonitorProofClient) {
	t.Helper()
	owner, err := monitoroperation.IdentityFor(s.config.Workspace, op.Slug)
	if err != nil {
		t.Fatal(err)
	}
	owner.Socket, owner.SocketEpoch, owner.RuntimeSchema, owner.OriginTurnID = s.config.CodexSocket, "epoch", 1, "origin"
	if otherLead {
		owner.RuntimeSchema, owner.LeadThreadID = 3, "other"
	}
	service := ciServiceFixture(t, s, owner)
	native := &monitorWorkerLaunchClient{projects: map[string]string{}, threads: map[string]codex.ThreadMetadata{}}
	service.Client = native
	service.StartUtility = func(ctx context.Context, op monitoroperation.Operation, environment map[string]string, settings codex.ThreadSettings) (string, error) {
		return native.StartThreadWithSettings(ctx, filepath.Join(op.Workspace, "work", op.Owner.Slug), environment, settings)
	}
	service.SendUtility = func(ctx context.Context, op monitoroperation.Operation) (codex.SendReceipt, error) {
		return native.SendWithOptions(ctx, op.Launch.ThreadID, op.Launch.Envelope, op.Launch.MessageID, "monitor-launch:"+op.ID, op.Launch.Options)
	}
	service.Policy = func(context.Context, monitoroperation.Owner) (monitoroperation.UtilityPolicy, error) {
		return monitoroperation.UtilityPolicy{PackageRoot: s.config.Workspace, CatalogDigest: strings.Repeat("a", 64), NativeName: "watcher", Model: "gpt-6-luna", Effort: "low", Instructions: "Observe only", Sandbox: "danger-full-access", ApprovalPolicy: "never", MaxConcurrent: 1}, nil
	}
	service.Activate = func(context.Context, monitoroperation.Owner, string) error { return nil }
	id := strings.Repeat("4", 32)
	utility, err := service.Start(context.Background(), owner.LeadTarget(), monitoroperation.StartRequest{ID: id, Brief: "Retained native proof fixture", Source: monitoroperation.Source{Kind: "local", Argv: []string{"fixture-check"}, Cwd: s.config.Workspace, InputIdentity: "fixture-input", Revision: "fixture-revision", InvocationID: id}})
	if err != nil {
		t.Fatal(err)
	}
	client := &archiveMonitorProofClient{archiveRepairFixture: repair, native: native}
	s.config.Codex = client
	return service, utility, client
}

type finishedArchiveWatcher struct{}

func (finishedArchiveWatcher) ObserveUtility(context.Context, monitoroperation.Operation) (string, bool, error) {
	return "completed", true, nil
}

func TestArchivePreparationMonitorBatchProgress(t *testing.T) {
	local := &monitoroperation.LocalSafety{State: "blocked", CanRequestResolution: true}
	check := archiveCheckResult{Count: 2, MonitorLocal: local} // monitors and one unrelated blocker
	for remaining := 37; remaining > 0; remaining -= 12 {
		local.OperationIDs = make([]string, remaining)
		if got := check.repairCount(); got != remaining+1 {
			t.Fatalf("%d unresolved reports counted as %d repairs", remaining, got)
		}
	}
	local.CanRequestResolution = false
	if check.repairCount() != check.Count {
		t.Fatal("unrelated blockers changed the ordinary progress count")
	}
}

func TestArchivePreparationRecoversIncompleteMonitor(t *testing.T) {
	for _, kind := range []string{"resolved", "before observation", "no evidence", "running", "missing report", "unknown delivery", "active utility", "wrong lead", "coordination", "truncated"} {
		t.Run(kind, func(t *testing.T) {
			shouldResolve := kind == "resolved" || kind == "before observation"
			ctx := context.Background()
			s, op, repair, marker := archivePreparationFixture(t)
			service, utility, client := archiveNativeMonitorFixture(t, s, op, repair, kind == "wrong lead")
			exit := 1
			report := monitoroperation.ReportRequest{Slot: "terminal", Outcome: "incomplete", ExitStatus: &exit, Detail: "Shell syntax error before tests started"}
			if kind == "running" {
				report.StillRunning = "tool session 123"
			}
			if kind != "missing report" {
				if _, err := service.Report(ctx, utility.Launch.ThreadID, report); err != nil {
					t.Fatal(err)
				}
			}
			if kind != "before observation" && kind != "active utility" {
				delivery := monitoroperation.DeliveryService{Store: service.Store, LockSession: service.LockSession, Observer: finishedArchiveWatcher{}}
				if err := delivery.Observe(ctx, utility.ID); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := service.Store.Lock(ctx, utility.ID)
			if err != nil {
				t.Fatal(err)
			}
			event := &tx.Operation.Events[0]
			event.Delivery.Status = "accepted"
			event.Delivery.Receipt = &codex.SendReceipt{ClientUserMessageID: event.ID, TurnID: "original-delivery"}
			switch kind {
			case "unknown delivery":
				event.Delivery.Status, event.Delivery.Receipt = "submitting", nil
			case "active utility":
				client.idleErr = errors.New("still active")
			}
			err = tx.Save()
			tx.Close()
			if err != nil {
				t.Fatal(err)
			}
			proof := monitoroperation.Lifecycle{Store: service.Store, Client: client}
			service.CheckResolution = proof.ProveQuiescent
			local, err := proof.AssessLocalSafety(ctx, op.Slug, utility.Owner.RootThreadID)
			if err != nil || local.State != "blocked" || client.projectReads != 0 {
				t.Fatal(local, err)
			}
			check := archiveCheckResult{Schema: 1, Workspace: s.config.Workspace, Slug: op.Slug, Total: 6, Passed: 5, Stage: 2, Count: 1, Blockers: []archiveBlocker{{Code: "monitor_local", Message: local.Reason}}, MonitorLocal: &local}
			if kind == "coordination" {
				check.Blockers = append(check.Blockers, archiveBlocker{Code: "coordination", Message: "busy"})
				check.Count++
			} else if kind == "truncated" {
				check.Count++
			}
			archiveReadinessFixture(t, s, marker, check)
			repair.onSend = func(_ int) {
				prep, _ := s.archivePreparationFor(op.Slug)
				if prep.Check.Ready || prep.Check.MonitorLocal.State != "blocked" || !strings.Contains(prep.Message, utility.ID) || !strings.Contains(prep.Message, "resolve") || !strings.Contains(prep.Message, "tool session") {
					t.Fatal("repair missed the original evidence or bypassed readiness", prep.Message)
				}
				if !shouldResolve {
					return
				}
				resolved, err := service.ResolveEffects(ctx, prep.Thread, monitoroperation.ResolutionRequest{OperationID: utility.ID, ResolutionID: strings.Repeat("b", 32), Evidence: []string{"Command exited 1, all calls joined"}, Detail: "No outstanding work"})
				if err != nil || !reflect.DeepEqual(resolved.Events[0].Report, report) || resolved.Events[0].Delivery.Status != "accepted" {
					t.Fatal("original evidence changed", err)
				}
				if err := os.WriteFile(marker, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = s.runArchivePreparation(ctx, op)
			prep, _ := s.archivePreparationFor(op.Slug)
			if shouldResolve {
				if err != nil || prep.State != "archiving" || prep.ReceiptID != op.ReceiptID || repair.sends != 1 || !prep.Check.Ready || len(prep.History) != 2 || client.projectReads != 3 {
					t.Fatalf("recheck failed: %v, state %s, sends %d, proofs %d", err, prep.State, repair.sends, client.projectReads)
				}
				return
			}
			want := 0
			if kind == "no evidence" {
				want = 3
			}
			if err == nil || prep.active() || prep.State == "archiving" || repair.sends != want {
				t.Fatalf("err %v, state %s, sends %d", err, prep.State, repair.sends)
			}
		})
	}
}

func TestArchivePreparationReusesQuiescentCheckWithinAdmission(t *testing.T) {
	for _, typed := range []bool{true, false} {
		t.Run(fmt.Sprintf("typed=%t", typed), func(t *testing.T) {
			s, op, repair, _ := archivePreparationFixture(t)
			service, utility, client := archiveNativeMonitorFixture(t, s, op, repair, false)
			owner := utility.Owner
			zero := 0
			if _, err := service.Report(context.Background(), utility.Launch.ThreadID, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}); err != nil {
				t.Fatal(err)
			}
			local, err := (monitoroperation.Lifecycle{Store: service.Store, Client: client}).AssessLocalSafety(context.Background(), op.Slug, owner.RootThreadID)
			if err != nil || local.State != "quiescent" || client.projectReads != 1 {
				t.Fatalf("fixture did not prove native safety: %+v reads%d err%v", local, client.projectReads, err)
			}
			// Model an expensive second pass over retained native history. The
			// completed CLI proof is immediate; any duplicate proof exhausts the
			// same short admission deadline instead of sleeping for 30 seconds.
			client.projectReads, client.waitForExpiry = 0, true
			check := archiveCheckResult{Schema: 1, Workspace: s.config.Workspace, Slug: op.Slug, Ready: true, Total: 6, Passed: 6, Stage: 6, Blockers: []archiveBlocker{}}
			if typed {
				check.MonitorLocal = &local
			}
			data, _ := json.Marshal(check)
			if err = os.WriteFile(s.config.DevSession, []byte("#!/bin/sh\ncat <<'RESULT'\n"+string(data)+"\nRESULT\n"), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err = s.runArchivePreparation(ctx, op)
			prep, _ := s.archivePreparationFor(op.Slug)
			if typed {
				if err != nil || prep.State != "archiving" || client.projectReads != 0 || len(prep.History) != 1 {
					t.Fatalf("repeated fresh quiescent proof: prep%+v reads%d err%v", prep, client.projectReads, err)
				}
			} else if err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) || prep.State == "archiving" || client.projectReads != 1 || len(prep.History) != 0 {
				t.Fatalf("missing monitor result skipped fallback: prep%+v reads%d err%v", prep, client.projectReads, err)
			}
			if repair.sends != 0 || prep.Round != 0 || prep.NoProgress != 0 {
				t.Fatalf("native proof spent repair progress: prep%+v sends%d", prep, repair.sends)
			}
		})
	}
}

func TestArchivePreparationQuiescentProofRespectsCancellation(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	prep, _ := s.archivePreparationFor(op.Slug)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := archiveCheckResult{MonitorLocal: &monitoroperation.LocalSafety{State: "quiescent"}}
	if waiting, err := s.quiescePreparationMonitors(ctx, op, prep, &result); waiting || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled proof proceeded: waiting%t err%v", waiting, err)
	}
}

func TestArchivePreparationDetachesQueuedCIWithoutRepairAccounting(t *testing.T) {
	s, op, client, marker := archivePreparationFixture(t)
	service, id := archiveCIObserverFixture(t, s, op, true)
	client.onSend = func(_ int) {
		record, err := service.Store.GetObserver(context.Background(), id)
		if err != nil || record.Phase != "detached" || record.Remote.Status != "queued" || len(record.Events) != 0 {
			t.Errorf("repair preceded local detach: %+v %v", record, err)
		}
		prep, _ := s.archivePreparationFor(op.Slug)
		if prep.Round != 1 || len(prep.History) != 1 {
			t.Errorf("monitor join spent repair progress: round%d history%v", prep.Round, prep.History)
		}
		if err = os.WriteFile(marker, nil, 0600); err != nil {
			t.Error(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.runArchivePreparation(ctx, op); err != nil {
		t.Fatal(err)
	}
	prep, _ := s.archivePreparationFor(op.Slug)
	if prep.State != "archiving" || client.sends != 1 || prep.Check.MonitorLocal == nil || prep.Check.MonitorLocal.State != "quiescent" {
		t.Fatalf("unexpected final preparation: %+v sends%d", prep, client.sends)
	}
}

func TestArchivePreparationMonitorRefusalsDoNotRepairOrDetach(t *testing.T) {
	for _, kind := range []string{"coordination", "truncated", "lost-owner"} {
		t.Run(kind, func(t *testing.T) {
			s, op, client, _ := archivePreparationFixture(t)
			service, id := archiveCIObserverFixture(t, s, op, kind != "lost-owner")
			if kind != "lost-owner" {
				check := archiveCheckResult{Schema: 1, Workspace: s.config.Workspace, Slug: op.Slug, Total: 6, Passed: 5, Stage: 1, Count: 1, Blockers: []archiveBlocker{{Code: "coordination", Message: "A deployment remains owned."}}, MonitorLocal: &monitoroperation.LocalSafety{State: "quiesceable"}}
				if kind == "truncated" {
					check.Count = 2
					check.Blockers[0].Code = "unmanaged_entry"
				}
				data, _ := json.Marshal(check)
				script := "#!/bin/sh\ncat <<'RESULT'\n" + string(data) + "\nRESULT\n"
				if err := os.WriteFile(s.config.DevSession, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := s.runArchivePreparation(ctx, op); err == nil {
				t.Fatal("unknown/resource monitor state passed")
			}
			record, err := service.Store.GetObserver(context.Background(), id)
			prep, _ := s.archivePreparationFor(op.Slug)
			if err != nil || record.Phase != "observing" || record.Archive != nil || client.sends != 0 || prep.Round != 0 || prep.NoProgress != 0 || len(prep.History) != 0 {
				t.Fatalf("refusal changed ownership or spent repair: record%+v prep%+v sends%d error%v", record, prep, client.sends, err)
			}
		})
	}
}

func archivePreparationReadExpectation(t *testing.T, s *Server, op lifecycleOperation) ArchivePreparationInput {
	t.Helper()
	summary, err := session.Find(s.config.Workspace, op.Slug)
	if err != nil {
		t.Fatal(err)
	}
	return ArchivePreparationInput{Workspace: s.config.Workspace, Slug: op.Slug, OriginalRoot: summary.Codex.ThreadID, ReceiptID: op.ReceiptID, Attempt: op.Attempt, JournalID: op.Options.JournalID, TargetID: op.Options.TargetID, CodexTargets: op.Options.CodexTargets.Clone()}
}

func TestArchivePreparationReadPreservesDurableRunningAndOldRestartProjection(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	before, err := os.ReadFile(s.operationStore.path)
	if err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func() (map[string]lifecycleOperation, error){"load": s.operationStore.load, "readOnly": s.operationStore.loadReadOnly, "preparation": s.operationStore.loadArchivePreparation} {
		rows, err := read()
		if err != nil {
			t.Fatal(name, err)
		}
		want := "paused"
		if name == "preparation" {
			want = "running"
		}
		if rows[op.Slug].State != want {
			t.Fatal(name, rows[op.Slug].State)
		}
	}
	after, _ := os.ReadFile(s.operationStore.path)
	if string(before) != string(after) {
		t.Fatal("observation changed durable receipt")
	}
	if err := ValidateArchivePreparationRead(s.config.Workspace, s.config.UserStateRoot, archivePreparationReadExpectation(t, s, op)); err != nil {
		t.Fatal(err)
	}
}

func TestArchivePreparationReadExactOwnerAndPhase(t *testing.T) {
	for _, fault := range []string{"equal", "rechecking", "missing", "receipt", "attempt", "journal-id", "target", "root", "workspace", "mode", "location", "version", "phase", "paused", "failed", "complete", "prep-paused", "prep-canceled", "prep-archiving", "prep-repair", "prep-attempt", "prep-thread", "message", "journal", "sidecar", "prelude", "unknown-json", "duplicate-json", "trailing-json"} {
		t.Run(fault, func(t *testing.T) {
			s, op, _, _ := archivePreparationFixture(t)
			p, _ := s.archivePreparationFor(op.Slug)
			expected := archivePreparationReadExpectation(t, s, op)
			switch fault {
			case "receipt":
				expected.ReceiptID = strings.Repeat("f", 64)
			case "attempt":
				expected.Attempt++
			case "journal-id":
				expected.JournalID = strings.Repeat("f", 64)
			case "target":
				expected.TargetID = strings.Repeat("f", 64)
			case "root":
				expected.OriginalRoot = "different-root"
			case "workspace":
				expected.Workspace += "/different"
			case "mode":
				op.Options.Mode = "complete"
			case "location":
				op.Options.TargetLocation = "archive"
			case "version":
				op.TargetIdentityVersion = 0
			case "phase":
				op.Phase = "thread_retiring"
			case "paused", "failed", "complete":
				op.State = fault
			case "prep-paused", "prep-canceled", "prep-archiving":
				p.State = strings.TrimPrefix(fault, "prep-")
			case "prep-repair":
				p.State = "lead_fixing_blockers"
			case "rechecking":
				p.State = "rechecking"
			case "prep-attempt":
				p.Attempt++
			case "prep-thread":
				p.Thread = "another-root"
			case "message":
				p.MessageID = "accepted-repair"
				p.Message = "original repair"
				p.Options = &codex.TurnOptions{}
			case "journal", "sidecar", "prelude":
				suffix := map[string]string{"journal": "archive", "sidecar": "archive-cleanup", "prelude": "services-cleanup"}[fault]
				path := filepath.Join(s.config.Workspace, "worktrees", ".locks", op.Slug+"."+suffix+".json")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			rows := map[string]lifecycleOperation{op.Slug: op}
			if fault == "missing" {
				delete(rows, op.Slug)
			}
			if err := s.operationStore.save(rows); err != nil {
				t.Fatal(err)
			}
			if err := s.saveArchivePreparationLocked(p); err != nil {
				t.Fatal(err)
			}
			path := s.archivePreparationPath(op.Slug)
			data, _ := os.ReadFile(path)
			switch fault {
			case "unknown-json":
				data = append([]byte(`{"unknown":1,`), data[1:]...)
			case "duplicate-json":
				data = append([]byte(`{"schema":1,`), data[1:]...)
			case "trailing-json":
				data = append(data, []byte(` {}`)...)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			receiptBefore, _ := os.ReadFile(s.operationStore.path)
			err := ValidateArchivePreparationRead(s.config.Workspace, s.config.UserStateRoot, expected)
			if (err == nil) != (fault == "equal" || fault == "rechecking") {
				t.Fatalf("%s: %v", fault, err)
			}
			receiptAfter, _ := os.ReadFile(s.operationStore.path)
			after, _ := os.ReadFile(path)
			if string(receiptBefore) != string(receiptAfter) || string(data) != string(after) {
				t.Fatal("read admission changed receipt/preparation")
			}
		})
	}
}

func TestArchivePreparationReadMarkedSelectionIsExact(t *testing.T) {
	for _, fault := range []string{"equal", "absent", "revision", "incarnation", "lead", "members", "member-thread", "original-root"} {
		t.Run(fault, func(t *testing.T) {
			s, store, summary, _ := lifecycleBoundCaptureFixture(t)
			targets, err := store.CaptureLifecycleTargets("example", summary.Codex.ThreadID, "archive")
			if err != nil {
				t.Fatal(err)
			}
			target, err := lifecycleTargetIdentity(summary)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Format(time.RFC3339Nano)
			op := lifecycleOperation{Slug: "example", Kind: "archive", State: "running", Phase: "starting", StartedAt: now, UpdatedAt: now, ReceiptID: strings.Repeat("d", 64), Attempt: 1, TargetIdentityVersion: 2, Redirect: "/", Options: lifecycleOperationOptions{Mode: "archived", TargetID: target, TargetLocation: "work", JournalID: strings.Repeat("e", 64), CodexTargets: targets}}
			saveBrowserOperation(t, s, op)
			if err := s.beginArchivePreparation(op); err != nil {
				t.Fatal(err)
			}
			expected := archivePreparationReadExpectation(t, s, op)
			switch fault {
			case "absent":
				expected.CodexTargets = nil
			case "revision":
				expected.CodexTargets.Revision++
			case "incarnation":
				expected.CodexTargets.Incarnation = strings.Repeat("f", 64)
			case "lead":
				expected.CodexTargets.ThreadID = "other-lead"
			case "members":
				expected.CodexTargets.Members = nil
			case "member-thread":
				*expected.CodexTargets.Members[0].ThreadID = "other-member"
			case "original-root":
				expected.OriginalRoot = targets.ThreadID
			}
			err = ValidateArchivePreparationRead(s.config.Workspace, s.config.UserStateRoot, expected)
			if (err == nil) != (fault == "equal") {
				t.Fatal(fault, err)
			}
		})
	}
}

func TestArchivePreparationInputIsStrictExpectedData(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	good, _ := json.Marshal(archivePreparationReadExpectation(t, s, op))
	for _, raw := range [][]byte{nil, []byte(`null`), []byte(`{}`), append(append([]byte{}, good...), []byte(`{}`)...), append([]byte(`{"workspace":"other",`), good[1:]...), append([]byte(`{"repair":"not expected data",`), good[1:]...), append([]byte(`{"codex_targets":null,`), good[1:]...), []byte(strings.Repeat(" ", (64<<10)+1))} {
		if _, err := DecodeArchivePreparationInput(raw); err == nil {
			t.Fatalf("accepted malformed input %q", raw)
		}
	}
	if _, err := DecodeArchivePreparationInput(good); err != nil {
		t.Fatal(err)
	}
}

func TestArchivePreparationCheckForwardsOriginalReceipt(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	p, _ := s.archivePreparationFor(op.Slug)
	path := filepath.Join(t.TempDir(), "stdin.json")
	script := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = archive-check ] && [ \"$5\" = --archive-preparation-input ] || exit 23\ncat > '%s'\n", path)
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	s.config.DevSession = "/unselected/dev-session"
	s.config.CodexViewerCLI = func() string { return helper }
	expected := archivePreparationReadExpectation(t, s, op)
	// A different current record must not be adopted by the launcher.
	changed := op
	changed.ReceiptID = strings.Repeat("f", 64)
	changed.Attempt++
	saveBrowserOperation(t, s, changed)
	if _, _, err := s.runArchivePreparationCheck(context.Background(), op, p); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeArchivePreparationInput(data)
	if err != nil || !reflect.DeepEqual(got, expected) {
		t.Fatal(got, err)
	}
}

func TestArchivePreparationThreadlessCheckBindsOriginalRequest(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	manifest := filepath.Join(s.config.Workspace, "work", op.Slug, "portal.yml")
	if err := os.WriteFile(manifest, []byte("schema: 1\nslug: example\nrepositories: []\nartifacts: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	summary, err := session.Find(s.config.Workspace, op.Slug)
	if err != nil {
		t.Fatal(err)
	}
	target, err := lifecycleTargetIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	op.Options.TargetID = target
	p, _ := s.archivePreparationFor(op.Slug)
	p.TargetID = target
	p.Thread = ""
	helper := filepath.Join(t.TempDir(), "dev-session")
	script := "#!/bin/sh\n[ \"$1\" = archive-check ] && [ \"$5\" = --archive-preparation-input ] || exit 23\ncat\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	s.config.DevSession = helper
	output, _, err := s.runArchivePreparationCheck(context.Background(), op, p)
	var got ArchivePreparationInput
	if err != nil || json.Unmarshal([]byte(output), &got) != nil || got.OriginalRoot != "" || got.CodexTargets != nil ||
		got.JournalID != p.JournalID || got.Attempt != op.Attempt || got.ReceiptID != op.ReceiptID || got.TargetID != target {
		t.Fatal(output, err)
	}
}

func TestArchivePreparationReadinessExceedsNativeDeadline(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	p, _ := s.archivePreparationFor(op.Slug)
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\ncat >/dev/null\nsleep 31\nprintf ready\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s.config.DevSession = helper
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	err := s.withArchivePreparationAdmission(ctx, op, p, func(call context.Context) error {
		output, _, err := s.runArchivePreparationCheck(call, op, p)
		if err == nil && output != "ready" {
			t.Fatalf("incomplete readiness output: %q", output)
		}
		return err
	})
	if err != nil {
		t.Fatal("filesystem readiness inherited short native deadline", err)
	}
}

func TestArchivePreparationCheckCancellationJoinsCommand(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	p, _ := s.archivePreparationFor(op.Slug)
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\ncat >/dev/null\necho started\nexec sleep 60\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s.config.DevSession = helper
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	output, _, err := s.runArchivePreparationCheck(ctx, op, p)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(output, "started") || time.Since(start) > 10*time.Second {
		t.Fatalf("canceled command was not joined promptly: %q %v", output, err)
	}
}

func TestArchivePreparationBrowserCancellationJoinsReadiness(t *testing.T) {
	s, op, _, _ := archivePreparationFixture(t)
	directory := t.TempDir()
	started := filepath.Join(directory, "started")
	helper := filepath.Join(directory, "dev-session")
	if err := os.WriteFile(helper, []byte(fmt.Sprintf("#!/bin/sh\ncat >/dev/null\nprintf '%%s' $$ > %q\nexec sleep 60\n", started)), 0700); err != nil {
		t.Fatal(err)
	}
	s.config.DevSession = helper
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- s.runArchivePreparation(ctx, op) }()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case err := <-ended:
			t.Fatal("readiness exited before cancellation", err)
		case <-ctx.Done():
			t.Fatal("readiness never started")
		case <-time.After(10 * time.Millisecond):
		}
	}
	response := postArchiveCancellation(s, op)
	if response.Code != http.StatusOK {
		t.Fatal(response.Code, response.Body.String())
	}
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("readiness was not canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("browser cancellation did not join readiness")
	}
	pidBytes, err := os.ReadFile(started)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	if _, err := fmt.Sscanf(string(pidBytes), "%d", &pid); err != nil {
		t.Fatal(err)
	}
	if err := unix.Kill(pid, 0); !errors.Is(err, unix.ESRCH) {
		t.Fatal("readiness process remains", err)
	}
	runtime, err := session.LockRuntimeExclusive(s.config.AuthorityDir, op.Slug)
	if err != nil {
		t.Fatal("readiness retained runtime lock", err)
	}
	defer runtime.Close()
	_, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_EX)
	if err != nil {
		t.Fatal("readiness retained transition lock", err)
	}
	unlock()
	p, _ := s.archivePreparationFor(op.Slug)
	if p.State != "canceled" {
		t.Fatal("worker overwrote cancellation", p.State)
	}
}

func TestArchivePreparationReaderWait(t *testing.T) {
	for _, cancelWait := range []bool{false, true} {
		s, op, c, marker := archivePreparationFixture(t)
		manifest := filepath.Join(s.config.Workspace, "work", op.Slug, "portal.yml")
		if err := os.WriteFile(manifest, []byte("schema: 1\nslug: example\nrepositories: []\nartifacts: []\n"), 0600); err != nil {
			t.Fatal(err)
		}
		summary, err := session.Find(s.config.Workspace, op.Slug)
		if err != nil {
			t.Fatal(err)
		}
		op.Options.TargetID, err = lifecycleTargetIdentity(summary)
		if err != nil {
			t.Fatal(err)
		}
		op.ReceiptID = strings.Repeat("c", 64)
		saveBrowserOperation(t, s, op)
		if err := s.beginArchivePreparation(op); err != nil {
			t.Fatal(err)
		}
		script, err := os.ReadFile(s.config.DevSession)
		if err != nil {
			t.Fatal(err)
		}
		script = []byte(strings.ReplaceAll(string(script), "unmanaged_entry", "saved_reader_unavailable"))
		if err := os.WriteFile(s.config.DevSession, script, 0700); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- s.runArchivePreparation(ctx, op) }()
		for {
			p, _ := s.archivePreparationFor(op.Slug)
			if p.Error == archiveReaderWaitMessage {
				break
			}
			select {
			case err := <-done:
				t.Fatalf("no wait: %v %#v", err, p)
			case <-time.After(10 * time.Millisecond):
			}
		}
		if cancelWait {
			cancel()
		} else if err := os.WriteFile(marker, nil, 0600); err != nil {
			t.Fatal(err)
		}
		err = <-done
		p, _ := s.archivePreparationFor(op.Slug)
		if c.sends != 0 || p.NoProgress != 0 || !p.matches(op) || cancelWait && !errors.Is(err, context.Canceled) || !cancelWait && (err != nil || p.State != "archiving") {
			t.Fatal(p, err)
		}
	}
}

func TestArchivePreparationConversationBlockerRechecksWithoutRepair(t *testing.T) {
	for _, scenario := range []struct {
		name       string
		diagnostic string
		recover    bool
		cancel     bool
	}{
		{"transient deadline", "read exact Codex thread metadata: context deadline exceeded", true, false},
		{"persistent deadline", "read exact Codex thread metadata: context deadline exceeded", false, false},
		{"wrong identity", "retained thread has the wrong directory", false, false},
		{"canceled wait", "read exact Codex thread metadata: context deadline exceeded", false, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			s, op, c, marker := archivePreparationFixture(t)
			archiveReadinessFixture(t, s, marker, archiveCheckResult{
				Schema: 1, Workspace: s.config.Workspace, Slug: op.Slug, Total: 6, Passed: 5, Stage: 2,
				Count: 1, Blockers: []archiveBlocker{{Code: "conversation", Message: scenario.diagnostic}},
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.runArchivePreparation(ctx, op) }()
		wait:
			for {
				p, _ := s.archivePreparationFor(op.Slug)
				if p.Error == archiveConversationWaitMessage {
					break wait
				}
				select {
				case err := <-done:
					t.Fatalf("preparation finished before the readiness recheck: %v", err)
				case <-time.After(10 * time.Millisecond):
				}
			}
			if scenario.recover {
				if err := os.WriteFile(marker, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario.cancel {
				cancel()
			}
			err := <-done
			p, _ := s.archivePreparationFor(op.Slug)
			if c.sends != 0 || p.Round != 0 || p.NoProgress != 0 || p.MessageID != "" || p.Delivery != nil || !p.matches(op) {
				t.Fatalf("conversation blocker reached repair or changed the receipt: sends=%d preparation=%#v", c.sends, p)
			}
			switch {
			case scenario.recover:
				if err != nil || p.State != "archiving" || p.Error != "" || p.Check == nil || !p.Check.Ready {
					t.Fatalf("readiness recheck failed: %v, %#v", err, p)
				}
			case scenario.cancel:
				if !errors.Is(err, context.Canceled) || p.State == "archiving" {
					t.Fatalf("cancel did not stop readiness: %v, %#v", err, p)
				}
			default:
				if err == nil || !strings.Contains(err.Error(), "Check the preparation details and retry.") || p.State != "failed" {
					t.Fatalf("unproved identity did not stop readiness: %v, %#v", err, p)
				}
				if p.Check == nil || len(p.Check.Blockers) != 1 || p.Check.Blockers[0].Message != scenario.diagnostic {
					t.Fatalf("readiness lost its diagnostic: %#v", p.Check)
				}
			}
		})
	}
}
