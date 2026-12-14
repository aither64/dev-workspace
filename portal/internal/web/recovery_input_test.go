package web

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestRecoveryUndismissedIdleRecordProjectsIdleWithoutPermission(t *testing.T) {
	s, c, summary := recoveryNoticeTestServer(t)
	c.status = map[string]any{"type": "notLoaded"}
	// This is the predecessor's unchanged held record, with no dismissal record.
	before, err := s.recoveryStore().Load("example")
	if err != nil {
		t.Fatal(err)
	}
	for _, terminal := range []string{"completed", "failed", "interrupted"} {
		c.transcript = codex.Transcript{ThreadID: "thread-1", Status: "idle", Entries: []codex.TranscriptEntry{{TurnID: "old-turn", TurnStatus: terminal}}}
		status := s.recoveryStatus(summary)
		if status.State != "idle" || !status.ExecutionHeld || status.NoticeDismissed || status.NoticeID != "" || status.InputBlockedReason != "" {
			t.Fatal(status)
		}
	}
	page := httptest.NewRecorder()
	s.Handler().ServeHTTP(page, httptest.NewRequest("GET", "/example/", nil))
	if page.Code != 200 || !strings.Contains(page.Body.String(), `class="notice full recovery-notice" role="status" aria-live="polite" hidden`) {
		t.Fatal(page.Code, page.Body.String())
	}
	details := httptest.NewRecorder()
	s.Handler().ServeHTTP(details, httptest.NewRequest("GET", "/api/sessions/example/details", nil))
	if details.Code != 200 || !strings.Contains(details.Body.String(), `"state":"idle","executionHeld":true`) {
		t.Fatal(details.Code, details.Body.String())
	}
	after, err := s.recoveryStore().Load("example")
	if err != nil || !reflect.DeepEqual(before, after) || !s.recoveryHeld("example", "thread-1") || len(c.calls) != 0 {
		t.Fatal(before, after, c.calls, err)
	}
	if _, err := os.Stat(s.threadRecordPath("recovery-notice", "thread-1")); !os.IsNotExist(err) {
		t.Fatal("classification wrote notice preference", err)
	}
}

func TestRecoveryInputModeConfirmedBeforeExactSendAndPermission(t *testing.T) {
	s, c := recoveryTestServer(t)
	ctx := context.Background()
	mode := "plan"
	client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
	if _, err := client.UpdateThreadSettings(ctx, "thread-1", codex.ThreadSettingsUpdate{CollaborationMode: &mode}); err != nil {
		t.Fatal(err)
	}
	if len(c.calls) != 0 {
		t.Fatal("mode save loaded native", c.calls)
	}
	c.beforeMode = func() {
		if !s.recoveryHeld("example", "thread-1") {
			t.Error("permission published before mode confirmation")
		}
	}
	c.beforeSend = func() {
		if c.settings.CollaborationMode != mode || !s.recoveryHeld("example", "thread-1") {
			t.Error("send preceded mode confirmation or hold", c.settings)
		}
	}
	receipt, err := client.Send(ctx, "thread-1", "say hi", "original-id", "")
	if err != nil || receipt.ClientUserMessageID != "original-id" || c.messageID != "original-id" || c.message != "say hi" || c.sendCount != 1 {
		t.Fatal(receipt, err, c.messageID)
	}
	if !reflect.DeepEqual(c.calls, []string{"resume:thread-1", "mode:thread-1", "send:thread-1"}) {
		t.Fatal(c.calls)
	}
	if s.recoveryHeld("example", "thread-1") || !s.recoveryHeld("example", "member-thread") {
		t.Fatal("permission changed for wrong thread")
	}
	if saved, err := s.coldSettings("example", "thread-1", "thread-1"); err != nil || saved != nil {
		t.Fatal(saved, err)
	}
	// Lost browser response: a retry only returns the original receipt.
	if got, err := client.Send(ctx, "thread-1", "say hi", "original-id", ""); err != nil || got != receipt || c.sendCount != 1 {
		t.Fatal(got, err, c.sendCount)
	}
}

func TestRecoveryInputFailureKeepsBindingAndNeverReplaysUnknown(t *testing.T) {
	for _, failure := range []string{"mode", "unsent", "unknown"} {
		t.Run(failure, func(t *testing.T) {
			s, c := recoveryTestServer(t)
			client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
			ctx := context.Background()
			mode := "plan"
			if _, err := client.UpdateThreadSettings(ctx, "thread-1", codex.ThreadSettingsUpdate{CollaborationMode: &mode}); err != nil {
				t.Fatal(err)
			}
			switch failure {
			case "mode":
				c.modeErr = errors.New("mode confirmation lost")
			case "unsent":
				c.sendErr = &codex.MessageNotSentError{Err: errors.New("native refused"), Retryable: false}
			case "unknown":
				c.sendErr = &codex.UnknownSendOutcomeError{Err: errors.New("native response lost")}
			}
			if _, err := client.Send(ctx, "thread-1", "same text", "same-id", ""); err == nil {
				t.Fatal("missing failure")
			}
			saved, err := s.coldSettings("example", "thread-1", "thread-1")
			if err != nil || saved == nil || saved.RequestID != "same-id" || saved.Mode != mode || !s.recoveryHeld("example", "thread-1") {
				t.Fatal(saved, err)
			}
			otherMode := "default"
			if _, err := client.UpdateThreadSettings(ctx, "thread-1", codex.ThreadSettingsUpdate{CollaborationMode: &otherMode}); err == nil {
				t.Fatal("changed unresolved mode")
			}
			count := c.sendCount
			if failure == "unknown" {
				_, err := client.Send(ctx, "thread-1", "same text", "same-id", "")
				var unknown *codex.UnknownSendOutcomeError
				if !errors.As(err, &unknown) || c.sendCount != count {
					t.Fatal("unknown replayed", err, c.sendCount)
				}
			} else if failure == "mode" {
				if _, err := client.Send(ctx, "thread-1", "different text", "other-id", ""); err == nil || c.sendCount != count {
					t.Fatal("conflicting request dispatched", err)
				}
				if c.messageID != "same-id" {
					t.Fatal("conflicting input overwrote original preparation", c.messageID)
				}
				c.modeErr = nil
				if _, err := client.Send(ctx, "thread-1", "same text", "same-id", ""); err != nil || c.sendCount != 1 {
					t.Fatal(err, c.sendCount)
				}
			}
		})
	}
}

func TestRecoveryUnprovenPreparationCannotLoadOrSend(t *testing.T) {
	s, c := recoveryTestServer(t)
	c.notPrepared = true
	client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
	_, err := client.Send(context.Background(), "thread-1", "original", "original-id", "")
	var unknown *codex.UnknownSendOutcomeError
	if !errors.As(err, &unknown) || len(c.calls) != 0 || !s.recoveryHeld("example", "thread-1") {
		t.Fatal(err, c.calls)
	}
}

func TestRecoveryBoundOriginalCannotRecreateMissingPreparation(t *testing.T) {
	s, c := recoveryTestServer(t)
	c.notPrepared = true
	if err := s.saveThreadRecord("next-settings", "thread-1", coldSettings{Slug: "example", Root: "thread-1", Thread: "thread-1", Mode: "plan", RequestID: "original-id", Epoch: "previous-epoch"}); err != nil {
		t.Fatal(err)
	}
	client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
	_, err := client.Send(context.Background(), "thread-1", "original", "original-id", "")
	var unknown *codex.UnknownSendOutcomeError
	if !errors.As(err, &unknown) || c.preparations != 0 || len(c.calls) != 0 || !s.recoveryHeld("example", "thread-1") {
		t.Fatal("unproven original was prepared or activated", err, c.preparations, c.calls)
	}
	saved, err := s.coldSettings("example", "thread-1", "thread-1")
	if err != nil || saved == nil || saved.Epoch != "previous-epoch" {
		t.Fatal("unproven original rebound", saved, err)
	}
}

func TestRecoveryAcceptedOldEpochReceiptNeverGrantsNewEpoch(t *testing.T) {
	s, c := recoveryTestServer(t)
	client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
	ctx := context.Background()
	epoch, _ := session.SocketIdentity(s.config.CodexSocket)
	if err := s.saveThreadRecord("next-settings", "thread-1", coldSettings{Slug: "example", Root: "thread-1", Thread: "thread-1", Mode: "plan", RequestID: "old-id", Epoch: epoch}); err != nil {
		t.Fatal(err)
	}
	// Native accepted, but the portal lost permission publication before restart.
	if _, err := c.Send(ctx, "thread-1", "old text", "old-id", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.config.CodexSocket); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", s.config.CodexSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if _, err := client.Send(ctx, "thread-1", "old text", "old-id", ""); err != nil || c.sendCount != 1 || !s.recoveryHeld("example", "thread-1") {
		t.Fatal(err, c.sendCount)
	}
}

func TestRecoveryColdRuntimeExcludesManagedWritersThroughReceipt(t *testing.T) {
	s, c, _ := recoveryNoticeTestServer(t)
	c.status = map[string]any{"type": "idle"}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	prior, err := session.LockRuntimeShared(s.config.AuthorityDir, "example")
	if err != nil {
		t.Fatal(err)
	}
	resolved := make(chan conversation.Target, 1)
	failed := make(chan error, 1)
	go func() {
		target, err := s.resolveConversation(ctx, conversation.ResolveRequest{ID: "example", Operation: "message", Method: "POST", Mutation: true})
		if err != nil {
			failed <- err
			return
		}
		resolved <- target
	}()
	select {
	case <-resolved:
		t.Fatal("cold activation passed admitted managed writer")
	case err := <-failed:
		t.Fatal(err)
	case <-time.After(25 * time.Millisecond):
	}
	prior.Close()
	var target conversation.Target
	select {
	case target = <-resolved:
	case err := <-failed:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer target.Release()
	// Another CLI/team/scheduler admission uses this exact authority lock.
	if lock, err := session.LockRuntimeShared(s.config.AuthorityDir, "example"); err == nil {
		lock.Close()
		t.Fatal("new managed writer entered cold activation")
	}
	entered, release := make(chan struct{}), make(chan struct{})
	c.beforeSend = func() { close(entered); <-release }
	done := make(chan error, 1)
	go func() { _, err := target.Client.Send(ctx, "thread-1", "new input", "exact-id", ""); done <- err }()
	<-entered
	if lock, err := session.LockRuntimeShared(s.config.AuthorityDir, "example"); err == nil {
		lock.Close()
		t.Fatal("managed writer entered before receipt")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	target.Release()
	lock, err := session.LockRuntimeShared(s.config.AuthorityDir, "example")
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
}

func TestRecoveryColdRefusalUsesExistingGuaranteedUnsentResponse(t *testing.T) {
	s, c, _ := recoveryNoticeTestServer(t)
	c.status = map[string]any{"type": "idle"}
	c.goal = true
	r := httptest.NewRequest("POST", "/codex/conversations/example/message", strings.NewReader(`{"message":"say hi","clientUserMessageId":"00000000-0000-4000-8000-000000000123"}`))
	r.Header.Set("Origin", s.config.BaseURL)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var result struct {
		Code               string
		NotSent, Retryable bool
	}
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	if w.Code != http.StatusServiceUnavailable || result.Code != "message_not_sent" || !result.NotSent || result.Retryable || len(c.calls) != 0 {
		t.Fatal(w.Code, w.Body.String(), c.calls)
	}
}

func recoveryInputGoalPolicy(t *testing.T, s *Server, enabled, pending bool) (userstate.GoalPolicyStore, userstate.GoalPolicy) {
	t.Helper()
	store := userstate.GoalPolicyStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
	policy := userstate.GoalPolicy{Schema: 1, Scope: userstate.GoalPolicyScope{Workspace: s.config.Workspace, Slug: "example", Root: "thread-1", Thread: "thread-1"}, Enabled: enabled, Pending: pending}
	if err := store.Save(policy); err != nil {
		t.Fatal(err)
	}
	return store, policy
}

func TestRecoveryInputPolicyBeforeNewPreparation(t *testing.T) {
	for _, kind := range []string{"absent", "off", "enabled", "pending-off", "pending-enabled", "foreign", "malformed", "unavailable"} {
		t.Run(kind, func(t *testing.T) {
			s, c := recoveryTestServer(t)
			// Unmarked local policy must not acquire a provider-catalog dependency.
			t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", filepath.Join(t.TempDir(), "absent-catalog"))
			if kind != "absent" {
				store, policy := recoveryInputGoalPolicy(t, s, strings.Contains(kind, "enabled"), strings.HasPrefix(kind, "pending"))
				if kind == "foreign" {
					policy.Scope.Thread = "foreign"
					if err := store.Save(policy); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "malformed" || kind == "unavailable" {
					paths, err := filepath.Glob(filepath.Join(userstate.WorkspaceDirectory(s.config.UserStateRoot, "goal-policy", s.config.Workspace), "example", "*.json"))
					if err != nil || len(paths) != 1 {
						t.Fatal(paths, err)
					}
					if kind == "malformed" {
						err = os.WriteFile(paths[0], []byte("{"), 0600)
					} else {
						err = os.Chmod(paths[0], 0644)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			ctx := context.Background()
			before, err := s.recoveryStore().Load("example")
			if err != nil {
				t.Fatal(err)
			}
			selected := coldSettings{Slug: "example", Root: "thread-1", Thread: "thread-1", Mode: "plan"}
			if err := s.saveThreadRecord("next-settings", "thread-1", selected); err != nil {
				t.Fatal(err)
			}
			client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
			receipt, err := client.Send(ctx, "thread-1", "new text", "new-id", "")
			allowed := kind == "absent" || kind == "off" || kind == "enabled"
			if allowed {
				if err != nil || receipt.ClientUserMessageID != "new-id" || c.preparations != 1 || c.sendCount != 1 {
					t.Fatal("effective or absent policy changed normal delivery", receipt, err, c.preparations, c.calls)
				}
				return
			}
			var unsent *codex.MessageNotSentError
			if !errors.As(err, &unsent) || unsent.Retryable || c.preparations != 0 || c.sendCount != 0 || len(c.calls) != 0 {
				t.Fatal("policy refusal prepared or activated new input", err, c.preparations, c.calls)
			}
			if strings.HasPrefix(kind, "pending") && !errors.Is(err, userstate.ErrGoalPolicyPending) {
				t.Fatal("pending refusal lost its cause", err)
			}
			after, readErr := s.recoveryStore().Load("example")
			saved, settingsErr := s.coldSettings("example", "thread-1", "thread-1")
			if readErr != nil || settingsErr != nil || !reflect.DeepEqual(before, after) || saved == nil || *saved != selected {
				t.Fatal("refusal changed recovery permission or bound settings", after, saved, readErr, settingsErr)
			}
		})
	}
}

// Reuse the native recovery double, adding only exact original-option/receipt
// controls needed to distinguish pending from unknown or accepted input.
type recoveryInputReceiptCodex struct {
	*recoveryTestCodex
	receipt      codex.SendReceipt
	found        bool
	reconcileErr error
	proofErr     error
	options      []codex.TurnOptions
}

func (c *recoveryInputReceiptCodex) ReconcileSendWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, bool, error) {
	return c.receipt, c.found, c.reconcileErr
}
func (c *recoveryInputReceiptCodex) IsPreparedSendWithOptions(thread, text, id, action string, options codex.TurnOptions) (bool, error) {
	c.options = append(c.options, options)
	if c.proofErr != nil {
		return false, c.proofErr
	}
	return !c.notPrepared && thread == "thread-1" && c.messageID == id && c.message == text && c.actionContext == action, nil
}
func (c *recoveryInputReceiptCodex) SendRecoveredWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, error) {
	c.options = append(c.options, options)
	return c.recoveryTestCodex.SendRecoveredWithOptions(ctx, thread, text, id, action, options)
}

func TestRecoveryInputPendingOriginalReceiptOrdering(t *testing.T) {
	for _, kind := range []string{"accepted", "queued", "old-epoch", "submitting-unknown", "queued-unknown", "malformed", "reconcile-error", "missing-proof", "proof-error", "prepared", "request-conflict", "mode-conflict"} {
		t.Run(kind, func(t *testing.T) {
			s, base := recoveryTestServer(t)
			c := &recoveryInputReceiptCodex{recoveryTestCodex: base}
			s.config.Codex = c
			store, policy := recoveryInputGoalPolicy(t, s, true, true)
			ctx := context.Background()
			epoch, err := session.SocketIdentity(s.config.CodexSocket)
			if err != nil {
				t.Fatal(err)
			}
			saved := coldSettings{Slug: "example", Root: "thread-1", Thread: "thread-1", Mode: "plan", RequestID: "original-id", Epoch: epoch}
			if kind == "old-epoch" {
				saved.Epoch = "old-epoch"
			}
			if err := s.saveThreadRecord("next-settings", "thread-1", saved); err != nil {
				t.Fatal(err)
			}
			var originalErr error
			switch kind {
			case "accepted", "old-epoch":
				c.receipt, c.found = codex.SendReceipt{TurnID: "accepted-turn", ClientUserMessageID: "original-id"}, true
			case "queued":
				c.receipt, c.found = codex.SendReceipt{QueuedSubmissionID: "accepted-queue", ClientUserMessageID: "original-id"}, true
			case "submitting-unknown", "queued-unknown":
				originalErr = &codex.UnknownSendOutcomeError{Err: errors.New(kind)}
				c.reconcileErr = originalErr
			case "malformed", "reconcile-error":
				originalErr = errors.New(kind)
				c.reconcileErr = originalErr
			case "proof-error":
				originalErr = errors.New("original proof unavailable")
				c.proofErr = originalErr
			case "prepared", "request-conflict", "mode-conflict":
				if err := c.PrepareSendWithOptions("thread-1", "original text", "original-id", "", false, codex.TurnOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			beforePreparations := c.preparations
			before, err := s.recoveryStore().Load("example")
			if err != nil {
				t.Fatal(err)
			}
			client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
			id, mode := "original-id", "plan"
			if kind == "request-conflict" {
				id = "different-id"
			} else if kind == "mode-conflict" {
				mode = "default"
			}
			receipt, err := client.sendCold(ctx, "original text", id, "", mode)
			if c.preparations != beforePreparations || c.sendCount != 0 || len(c.calls) != 0 {
				t.Fatal("pending original was prepared or dispatched", kind, err, c.preparations, c.calls)
			}
			if c.found {
				if err != nil || receipt != c.receipt || s.recoveryHeld("example", "thread-1") != (kind == "old-epoch") {
					t.Fatal("accepted receipt or epoch rules changed", receipt, err)
				}
				return
			}
			var unknown *codex.UnknownSendOutcomeError
			var unsent *codex.MessageNotSentError
			switch {
			case originalErr != nil:
				if err != originalErr || errors.As(err, &unsent) {
					t.Fatal("original error was reclassified by pending", err, originalErr)
				}
			case kind == "missing-proof":
				if !errors.As(err, &unknown) || errors.As(err, &unsent) {
					t.Fatal("missing proof became guaranteed-unsent", err)
				}
			case kind == "prepared":
				if !errors.As(err, &unsent) || unsent.Retryable || !errors.Is(err, userstate.ErrGoalPolicyPending) {
					t.Fatal("proven unsent input did not remain fenced", err)
				}
			default:
				if !errors.As(err, &unsent) || errors.Is(err, userstate.ErrGoalPolicyPending) || !strings.Contains(err.Error(), "Recover the pending original input") {
					t.Fatal("request/mode conflict lost precedence", err)
				}
			}
			after, readErr := s.recoveryStore().Load("example")
			afterSettings, settingsErr := s.coldSettings("example", "thread-1", "thread-1")
			afterPolicy, policyErr := store.Load(policy.Scope)
			if readErr != nil || settingsErr != nil || policyErr != nil || !reflect.DeepEqual(before, after) || afterSettings == nil || *afterSettings != saved || afterPolicy != policy {
				t.Fatal("refused original changed permission, binding or policy", afterSettings, readErr, settingsErr, policyErr)
			}
			if kind == "prepared" {
				policy.Pending = false
				if err := store.Save(policy); err != nil {
					t.Fatal(err)
				}
				if _, err := client.sendCold(ctx, "original text", "original-id", "", "plan"); err != nil || c.preparations != beforePreparations || c.sendCount != 1 {
					t.Fatal("effective policy did not retain original same-ID recovery", err, c.preparations, c.calls)
				}
			}
			for _, options := range c.options {
				if !reflect.DeepEqual(options, codex.TurnOptions{}) {
					t.Fatal("policy gate changed the original turn options", options)
				}
			}
		})
	}
}

func TestRecoveryInputPendingHTTPHasNoPreparation(t *testing.T) {
	s, c, _ := recoveryNoticeTestServer(t)
	c.status = map[string]any{"type": "idle"}
	store, policy := recoveryInputGoalPolicy(t, s, true, true)
	before, err := s.recoveryStore().Load("example")
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/codex/conversations/example/message", strings.NewReader(`{"message":"new pending work","clientUserMessageId":"00000000-0000-4000-8000-000000000123"}`))
	r.Header.Set("Origin", s.config.BaseURL)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var result struct {
		Code               string
		NotSent, Retryable bool
	}
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	after, readErr := s.recoveryStore().Load("example")
	afterPolicy, policyErr := store.Load(policy.Scope)
	saved, settingsErr := s.coldSettings("example", "thread-1", "thread-1")
	if w.Code != 503 || result.Code != "message_not_sent" || !result.NotSent || result.Retryable || strings.Contains(w.Body.String(), userstate.ErrGoalPolicyPending.Error()) || c.preparations != 0 || c.sendCount != 0 || len(c.calls) != 0 || saved != nil || readErr != nil || settingsErr != nil || policyErr != nil || afterPolicy != policy || !reflect.DeepEqual(before, after) {
		t.Fatal("pending HTTP created deferred work or changed its public disposition", w.Code, w.Body.String(), c.preparations, saved, readErr, settingsErr, policyErr)
	}
}

func TestRecoveryInputMemberPolicyDoesNotInheritLeadPending(t *testing.T) {
	s, c, _, _, _ := boundRecoveryFixture(t)
	store := userstate.GoalPolicyStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
	policy := userstate.GoalPolicy{Schema: 1, Scope: userstate.GoalPolicyScope{Workspace: s.config.Workspace, Slug: "example", Root: "thread-1", Thread: "root-child"}, Enabled: true, Pending: true}
	if err := store.Save(policy); err != nil {
		t.Fatal(err)
	}
	member, err := s.recoveryPolicy("example", "thread-1", "implementer0")
	if err != nil || !strings.Contains(member.DeveloperInstructions, "Retained member task.") || len(c.calls) != 0 {
		t.Fatal("lead pending preference replaced member admission", member, err, c.calls)
	}
}

func TestColdMessageAfterArchivePreparation(t *testing.T) {
	for _, state := range []string{"failed", "canceled", "checking", "paused", "archiving", "wrong-attempt", "missing", "cleanup", "journal", "running-receipt"} {
		t.Run(state, func(t *testing.T) {
			s, c, summary := recoveryNoticeTestServer(t)
			c.status = map[string]any{"type": "idle"}
			op := failedBrowserOperation(t, summary, "archive")
			op.Options.Mode = "archived"
			op.Phase = "lead_fixing_blockers"
			if state == "running-receipt" {
				op.State = "running"
			}
			if state == "canceled" {
				op.Phase = "canceled"
			}
			saveBrowserOperation(t, s, op)
			if err := s.beginArchivePreparation(op); err != nil {
				t.Fatal(err)
			}
			p, _ := s.archivePreparationFor(op.Slug)
			p.State = "failed"
			switch state {
			case "checking", "paused", "archiving", "canceled":
				p.State = state
			case "wrong-attempt":
				p.Attempt++
			case "cleanup", "journal":
				dir := filepath.Join(s.config.Workspace, "worktrees", ".locks")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				suffix := ".archive.json"
				if state == "cleanup" {
					suffix = ".archive-cleanup.json"
				}
				if err := os.WriteFile(filepath.Join(dir, op.Slug+suffix), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.saveArchivePreparationLocked(p); err != nil {
				t.Fatal(err)
			}
			if state == "missing" {
				if err := os.Remove(s.archivePreparationPath(op.Slug)); err != nil {
					t.Fatal(err)
				}
			}
			r := httptest.NewRequest("POST", "/codex/conversations/example/message", strings.NewReader(`{"message":"continue my work","clientUserMessageId":"00000000-0000-4000-8000-000000000123"}`))
			r.Header.Set("Origin", s.config.BaseURL)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if state == "failed" || state == "canceled" {
				if w.Code/100 != 2 || c.sendCount != 1 {
					t.Fatal(w.Code, w.Body.String(), c.sendCount)
				}
			} else if w.Code/100 == 2 || c.sendCount != 0 {
				t.Fatal("unproved preparation admitted a send", w.Code, c.sendCount)
			}
			if err := RequireObservationReceipts(summary, s.config.UserStateRoot, "", ""); err == nil {
				t.Fatal("conversation access also authorized background observation")
			}
			saved, err := s.operationStore.loadReadOnly()
			if err != nil || saved[op.Slug].ReceiptID != op.ReceiptID {
				t.Fatal("lost retry receipt", err)
			}
		})
	}
}
