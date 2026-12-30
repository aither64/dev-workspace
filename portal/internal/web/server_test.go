package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/cluster"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/repository"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"golang.org/x/sys/unix"
)

type currentInstructionRecordingCodex struct {
	*cpuFixtureNative
	calls          int
	current        codexproviders.ResolvedBinding
	policy         codex.ThreadPolicy
	turnsErr       error
	turnChecks     []string
	observationErr error
	reconcileErr   error
	observed       int
}

func (c *currentInstructionRecordingCodex) RequireThreadTurnsIdle(_ context.Context, thread string) error {
	c.turnChecks = append(c.turnChecks, thread)
	return c.turnsErr
}

func (c *currentInstructionRecordingCodex) ObserveThreadIdentity(ctx context.Context, id, cwd, project string, state workspacecodex.ArchiveState) (workspacecodex.ThreadObservation, error) {
	c.observed++
	if c.observationErr != nil {
		return workspacecodex.ThreadObservation{}, c.observationErr
	}
	return c.cpuFixtureNative.ObserveThreadIdentity(ctx, id, cwd, project, state)
}

func (c *currentInstructionRecordingCodex) ReconcileCurrentLeadInstructions(_ context.Context, current codexproviders.ResolvedBinding, _ string, policy codex.ThreadPolicy) error {
	c.calls++
	c.current, c.policy = current, policy
	return c.reconcileErr
}

func (c *currentInstructionRecordingCodex) ForkedHeadlessThreadMaterialized(ctx context.Context, thread, cwd, source string) (bool, error) {
	if map[string]string{"root-child": "thread-1", "member-child": "member-origin"}[thread] != source || source == "" {
		return false, fmt.Errorf("unexpected synthetic fork %q from %q", thread, source)
	}
	if err := c.VerifyThread(ctx, thread, cwd); err != nil {
		return false, err
	}
	return true, nil
}

func TestCurrentLeadInstructionAuthorityMatchesBinding(t *testing.T) {
	for _, bindingSchema := range []int{3, 4} {
		for _, fault := range []string{"none", "authority-schema", "revision", "incarnation"} {
			t.Run(fmt.Sprintf("binding%d/%s", bindingSchema, fault), func(t *testing.T) {
				s, store, _, statePath := lifecycleBoundCaptureFixture(t)
				if err := os.WriteFile(filepath.Join(s.config.PackageRoot, "share/workspace-portal/runtime-contract.json"), []byte(`{"codexProviderBindingStateSchema":4,"codexProviderForkTransitionPolicy":2,"codexRuntimeAuthoritySchema":4}`), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := store.Update(context.Background(), "example", "thread-1", false, func(r *teamruntime.Roster) error {
					r.PresetID, r.CatalogDigest, r.TeamDigest = "solo", strings.Repeat("a", 64), strings.Repeat("b", 64)
					r.LeadModel, r.LeadEffort = "fixture-model", "high"
					r.LeadInstructions = "Retain the original lead task and access."
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(statePath)
				if err != nil {
					t.Fatal(err)
				}
				var state codexproviders.State
				if err := json.Unmarshal(data, &state); err != nil {
					t.Fatal(err)
				}
				if bindingSchema == 4 {
					state.Schema, state.Workers = 4, map[string]codexproviders.WorkerSelection{}
					data, _ = json.Marshal(state)
					if err := os.WriteFile(statePath, data, 0600); err != nil {
						t.Fatal(err)
					}
					manifest := filepath.Join(s.config.Workspace, "work/example/portal.yml")
					data, err = os.ReadFile(manifest)
					if err != nil {
						t.Fatal(err)
					}
					text := strings.Replace(string(data), "schema: 6", "schema: 7", 1)
					text = strings.Replace(text, "binding_schema: 3", "binding_schema: 4", 1)
					if err := os.WriteFile(manifest, []byte(text), 0600); err != nil {
						t.Fatal(err)
					}
				}
				authority, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, "example", s.config.Workspace)
				if err != nil {
					t.Fatal(err)
				}
				authority.Schema = bindingSchema
				switch fault {
				case "authority-schema":
					authority.Schema = 7 - bindingSchema
				case "revision":
					authority.CodexBindingRevision--
				case "incarnation":
					authority.TmuxIdentity = strings.Repeat("d", 64)
				}
				data, _ = json.Marshal(authority)
				if err := os.WriteFile(filepath.Join(s.config.AuthorityDir, "example.json"), data, 0600); err != nil {
					t.Fatal(err)
				}
				// Reuse the existing semantic-read double with the complete sealed
				// current/history set, rather than a recovery-only metadata reader.
				base := s.config.Codex.(*boundRecoveryTestCodex)
				scopes := map[string]turnretry.Scope{}
				for _, thread := range []string{"thread-1", "root-child", "member-origin", "member-child"} {
					scopes[thread] = turnretry.Scope{Workspace: s.config.Workspace, Slug: "example", Root: "thread-1", Thread: thread, Socket: s.config.CodexSocket}
				}
				client := &currentInstructionRecordingCodex{cpuFixtureNative: &cpuFixtureNative{Client: base.boundMemberCodex.Client, scopes: scopes}}
				s.config.Codex = client
				completed := false
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				err = s.reconcileCurrentLeadInstructions(ctx, "example", "thread-1", func() { completed = true })
				if fault != "none" {
					if err == nil || completed || client.calls != 0 {
						t.Fatalf("changed authority reached reconciliation: error=%v completed=%t calls=%d", err, completed, client.calls)
					}
					return
				}
				if err != nil || !completed || client.calls != 1 || client.current.ThreadID != "root-child" || client.current.Key.OriginalThreadID != "thread-1" || !strings.Contains(client.policy.DeveloperInstructions, "Retain the original lead task and access.") {
					t.Fatalf("current lead/original policy reconciliation failed: error=%v completed=%t calls=%d target=%+v", err, completed, client.calls, client.current)
				}
			})
		}
	}
}

func TestCurrentLeadInstructionChecksOnlyItsTarget(t *testing.T) {
	for _, mode := range []string{"busy", "unavailable", "unrelated-observation-fails", "native-identity-refuses", "target-refuses"} {
		t.Run(mode, func(t *testing.T) {
			s, _, _, _ := lifecycleBoundCaptureFixture(t)
			base := s.config.Codex.(*boundRecoveryTestCodex)
			scopes := map[string]turnretry.Scope{}
			for _, thread := range []string{"thread-1", "root-child", "member-origin", "member-child"} {
				scopes[thread] = turnretry.Scope{Workspace: s.config.Workspace, Slug: "example", Root: "thread-1", Thread: thread, Socket: s.config.CodexSocket}
			}
			client := &currentInstructionRecordingCodex{cpuFixtureNative: &cpuFixtureNative{Client: base.boundMemberCodex.Client, scopes: scopes}}
			s.config.Codex = client
			completed := 0
			attempt := func() error {
				return s.reconcileCurrentLeadInstructions(context.Background(), "example", "thread-1", func() { completed++ })
			}
			switch mode {
			case "busy", "unavailable":
				client.turnsErr = errors.New("active turn")
				if mode == "unavailable" {
					client.turnsErr = context.DeadlineExceeded
				}
				for i := 0; i < 20; i++ {
					if err := attempt(); err == nil {
						t.Fatal("busy or unavailable lead was reconciled")
					}
				}
				if len(client.turnChecks) != 20 || client.observed != 0 || client.calls != 0 || completed != 0 {
					t.Fatalf("busy passes repeated retained work: turns=%d observed=%d calls=%d completed=%d", len(client.turnChecks), client.observed, client.calls, completed)
				}
				client.turnsErr = nil
			case "unrelated-observation-fails":
				// A broken member/monitor observation must not gate a valid
				// current-lead-only instruction update or trigger history reads.
				client.observationErr = errors.New("unrelated retained evidence unavailable")
			case "native-identity-refuses":
				verify := s.config.VerifyThread
				s.config.VerifyThread = func(context.Context, string, string) error {
					return errors.New("current native identity changed")
				}
				if err := attempt(); err == nil || completed != 0 || client.calls != 0 {
					t.Fatalf("native identity refusal lost: error=%v calls=%d completed=%d", err, client.calls, completed)
				}
				s.config.VerifyThread = verify
			case "target-refuses":
				client.reconcileErr = errors.New("current lead submission unresolved")
				if err := attempt(); !errors.Is(err, client.reconcileErr) || completed != 0 || client.calls != 1 {
					t.Fatalf("target refusal lost: error=%v calls=%d completed=%d", err, client.calls, completed)
				}
				client.calls, client.reconcileErr = 0, nil
			}
			if err := attempt(); err != nil || completed != 1 || client.calls != 1 || client.observed != 0 || client.current.ThreadID != "root-child" {
				t.Fatalf("idle lead did not receive target-only reconciliation: error=%v observed=%d calls=%d completed=%d target=%s", err, client.observed, client.calls, completed, client.current.ThreadID)
			}
			if len(client.turnChecks) == 0 {
				t.Fatal("missing current lead preflight")
			}
			for _, thread := range client.turnChecks {
				if thread != "root-child" {
					t.Fatalf("preflight used historical root: %s", thread)
				}
			}
		})
	}
}

func TestTeamRequestPreservesOptionalSettingsPairPresence(t *testing.T) {
	for _, test := range []struct {
		body                string
		model, effort, null bool
	}{
		{`{"action":"add","role":"implementer"}`, false, false, false},
		{`{"action":"add","role":"implementer","model":"x","reasoningEffort":"high"}`, true, true, false},
		{`{"action":"add","role":"implementer","model":""}`, true, false, false},
		{`{"action":"add","role":"implementer","model":null,"reasoningEffort":null}`, true, true, true},
	} {
		var request teamRequestBody
		if err := json.Unmarshal([]byte(test.body), &request); err != nil {
			t.Fatal(err)
		}
		if request.modelProvided != test.model || request.effortProvided != test.effort || request.settingsNull != test.null {
			t.Fatalf("%s: presence = %v/%v, null = %v", test.body, request.modelProvided, request.effortProvided, request.settingsNull)
		}
	}
	var request teamRequestBody
	if err := json.Unmarshal([]byte(`{"action":"add","unexpected":true}`), &request); err == nil {
		t.Fatal("unknown team field accepted")
	}
}

func TestTransitionLockBlocksPortalMutationsDuringHostChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transition.lock")
	owner, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	server := newTestServer(t)
	server.config.TransitionLock = path
	acquired := make(chan func(), 1)
	failed := make(chan error, 1)
	go func() {
		unlock, err := server.lockTransition()
		if err != nil {
			failed <- err
			return
		}
		acquired <- unlock
	}()
	select {
	case <-acquired:
		t.Fatal("shared transition lock ignored the host's exclusive lock")
	case err := <-failed:
		t.Fatal(err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := unix.Flock(int(owner.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case unlock := <-acquired:
		unlock()
	case err := <-failed:
		t.Fatal(err)
	case <-time.After(2 * time.Second):
		t.Fatal("portal did not acquire the released transition lock")
	}
}

func TestStartupContextLeavesWorkerShutdownToClose(t *testing.T) {
	fixture := newTestServer(t)
	fixture.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server, err := NewContext(ctx, fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	cancel()
	if err := server.operationContext.Err(); err != nil {
		t.Fatal("startup context canceled operational workers before Close", err)
	}
	server.Close()
	if !errors.Is(server.operationContext.Err(), context.Canceled) {
		t.Fatal("Close did not cancel operational workers")
	}
}

func TestDirectThreadPageShowsLifecycleAndTeamControls(t *testing.T) {
	server := newTestServer(t)
	defer server.Close()
	prepareInteractiveConversation(t, server, "example")
	server.config.VerifyThread = func(_ context.Context, id, cwd string) error {
		if id != "thread-1" || cwd != filepath.Join(server.config.Workspace, "work", "example") {
			return fmt.Errorf("unexpected interactive fixture %q in %q", id, cwd)
		}
		return nil
	}
	tmux := filepath.Join(t.TempDir(), "tmux")
	tmuxLine := strings.Join([]string{
		"$1", "example", "1", "example", server.config.Workspace, "example",
		"/run/dev-workspace-tmux/tmux.sock", "thread-1", server.config.CodexSocket, "0.152.1",
		"%1", strings.Repeat("a", 64),
	}, "\t")
	if err := os.WriteFile(tmux, []byte("#!/bin/sh\nprintf '%s\\n' '"+tmuxLine+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.Tmux = tmux

	page := httptest.NewRecorder()
	server.Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/example/", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("session page = %d %q", page.Code, page.Body.String())
	}
	body := page.Body.String()
	for _, available := range []string{
		`id="fork-open"`, `id="archive-session-open"`,
		`id="delete-session-open"`, `id="auto-archive-hold"`, `id="session-tab-team"`,
	} {
		if !strings.Contains(body, available) {
			t.Fatalf("direct-thread page omitted lifecycle or team control %s", available)
		}
	}
	for _, available := range []string{`id="plan-implement-new"`, `id="plan-session-dialog"`} {
		if !strings.Contains(body, available) {
			t.Fatalf("session page lost plan-to-new control %s", available)
		}
	}
}

func TestLegacyConversationPathsRemainAvailableDuringRollbackWindow(t *testing.T) {
	tests := []struct {
		method string
		parts  []string
		path   string
	}{
		{http.MethodGet, []string{"example", "thread"}, "/codex/conversations/example/thread"},
		{http.MethodGet, []string{"example", "thread", "page"}, "/codex/conversations/example/thread/page"},
		{http.MethodGet, []string{"example", "activity"}, "/codex/conversations/example/activity"},
		{http.MethodGet, []string{"example", "events"}, "/codex/conversations/example/events"},
		{http.MethodGet, []string{"example", "pending"}, "/codex/conversations/example/pending"},
		{http.MethodGet, []string{"example", "provider"}, "/codex/conversations/example/provider"},
		{http.MethodGet, []string{"example", "goal"}, "/codex/conversations/example/goal"},
		{http.MethodPost, []string{"example", "goal"}, "/codex/conversations/example/goal"},
		{http.MethodDelete, []string{"example", "goal"}, ""},
		{http.MethodPost, []string{"example", "provider"}, ""},
		{http.MethodDelete, []string{"example", "provider"}, ""},
		{http.MethodGet, []string{"example", "queue"}, "/codex/conversations/example/queue"},
		{http.MethodPost, []string{"example", "message"}, "/codex/conversations/example/message"},
		{http.MethodPost, []string{"example", "message-ack"}, "/codex/conversations/example/message-ack"},
		{http.MethodPost, []string{"example", "queue"}, "/codex/conversations/example/queue"},
		{http.MethodDelete, []string{"example", "queue", "queued-1"}, "/codex/conversations/example/queue/queued-1"},
		{http.MethodPost, []string{"example", "queue", "start"}, "/codex/conversations/example/queue/start"},
		{http.MethodPost, []string{"example", "queue", "reconcile"}, "/codex/conversations/example/queue/reconcile"},
		{http.MethodPost, []string{"example", "settings"}, "/codex/conversations/example/settings"},
		{http.MethodPost, []string{"example", "interrupt"}, "/codex/conversations/example/interrupt"},
		{http.MethodPost, []string{"example", "respond"}, "/codex/conversations/example/respond"},
	}
	for _, test := range tests {
		if path := legacyConversationPath(test.parts, test.method); path != test.path {
			t.Errorf("legacyConversationPath(%q, %q) = %q, want %q", test.parts, test.method, path, test.path)
		}
	}
	for _, parts := range [][]string{
		{"example", "archive"}, {"example", "delete"}, {"example", "operation"},
		{"example", "release-cluster"}, {"example", "queue", "not-started"},
	} {
		if path := legacyConversationPath(parts, http.MethodPost); path != "" {
			t.Errorf("workspace operation %q was aliased to %q", parts, path)
		}
	}
}

func TestSessionAPIRejectsNoncanonicalPathsBeforeDispatch(t *testing.T) {
	server := newTestServer(t)
	conversationCalls := 0
	server.conversation = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conversationCalls++
		w.WriteHeader(http.StatusNoContent)
	})
	tests := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/sessions/%65xample/thread"},
		{http.MethodGet, "/api/sessions/%2Fexample/thread"},
		{http.MethodGet, "/api/sessions/example/%74hread"},
		{http.MethodGet, "/api/sessions/example/thread/"},
		{http.MethodGet, "/api/sessions//example/thread"},
		{http.MethodGet, "/api//sessions/example/thread"},
		{http.MethodGet, "/api/sessions/example//thread"},
		{http.MethodGet, "/api/sessions/example/./thread"},
		{http.MethodGet, "/api/sessions/example/../thread"},
		{http.MethodGet, "/api/sessions/example/%70rovider"},
		{http.MethodGet, "/api/sessions/example/provider/"},
		{http.MethodGet, "/api/sessions/ž/thread"},
		{http.MethodGet, `/api/sessions/{/thread`},
		{http.MethodDelete, "/api/sessions/example/queue/ž"},
		{http.MethodDelete, `/api/sessions/example/queue/"`},
		{http.MethodPost, "/api/sessions/%65xample/archive"},
		{http.MethodPost, "/api/sessions/example/delete/"},
		{http.MethodPost, "/api/sessions/example/operation/%72etry"},
		{http.MethodPost, "/api/sessions/example/operation/%63ancel"},
		{http.MethodPost, "/api/sessions/example/creation/cancel"},
	}
	handler := server.Handler()
	for _, test := range tests {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, strings.NewReader(`{}`))
			if test.method != http.MethodGet {
				request.Header.Set("Origin", server.config.BaseURL)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusNotFound {
				t.Fatalf("status = %d: %s", response.Code, response.Body.String())
			}
		})
	}
	if conversationCalls != 0 {
		t.Fatalf("conversation handler called %d times", conversationCalls)
	}
	server.operationMu.Lock()
	defer server.operationMu.Unlock()
	if len(server.operations) != 0 {
		t.Fatalf("lifecycle operations started: %#v", server.operations)
	}
}

func TestTransitionLockWaitHonorsContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transition.lock")
	owner, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	server := newTestServer(t)
	server.config.TransitionLock = path
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := server.lockTransitionContext(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock transition error = %v, want deadline exceeded", err)
	}
}

func TestPortalMutationRejectsProfileSwitchWhileWaiting(t *testing.T) {
	for _, scenario := range []string{"successful", "compensated"} {
		t.Run(scenario, func(t *testing.T) {
			server := newTestServer(t)
			path := filepath.Join(t.TempDir(), "transition.lock")
			owner, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close()
			if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			server.config.TransitionLock = path

			request := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(""))
			request.Header.Set("Origin", server.config.BaseURL)
			response := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				server.Handler().ServeHTTP(response, request)
				close(done)
			}()
			select {
			case <-done:
				t.Fatal("portal mutation did not wait for the transition")
			case <-time.After(10 * time.Millisecond):
			}

			oldTarget, err := os.Readlink(server.config.HostProfile)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(server.config.HostProfile); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), server.config.HostProfile); err != nil {
				t.Fatal(err)
			}
			if scenario == "compensated" {
				if err := os.Remove(server.config.HostProfile); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(oldTarget, server.config.HostProfile); err != nil {
					t.Fatal(err)
				}
			}
			if err := unix.Flock(int(owner.Fd()), unix.LOCK_UN); err != nil {
				t.Fatal(err)
			}

			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("portal mutation did not continue after the transition")
			}
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
			}
			if !strings.Contains(response.Body.String(), "superseded workspace package") {
				t.Fatalf("body = %q", response.Body.String())
			}
		})
	}
}

func TestLifecycleExecutorDoesNotHoldConversationMutexWhileWaitingForRuntime(t *testing.T) {
	server := newTestServer(t)
	path := filepath.Join(t.TempDir(), "transition.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	server.config.TransitionLock = path
	started, release := filepath.Join(t.TempDir(), "started"), filepath.Join(t.TempDir(), "release")
	t.Setenv("LIFECYCLE_STARTED", started)
	t.Setenv("LIFECYCLE_RELEASE", release)
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n"+
		"[ \"$DEV_WORKSPACE_TRANSITION_LOCK_FD\" = 3 ] || exit 23\n"+
		"touch \"$LIFECYCLE_STARTED\"\nwhile [ ! -e \"$LIFECYCLE_RELEASE\" ]; do sleep 0.01; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	summary := browserTargetFixture(t, server, "work", "active", "")
	targetID, err := lifecycleTargetIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	mutation := server.messageLock("example")
	if err := mutation.Lock(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer mutation.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- server.runLifecycleOperation(ctx, "example", "archive", []string{"archive", "example", "--as-is"}, lifecycleOperationOptions{Mode: "abandoned", TargetID: targetID})
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("executor blocked behind the conversation mutex")
		}
		time.Sleep(time.Millisecond)
	}
	probe, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if err := unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("executor lost package exclusion: %v", err)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("executor did not complete while conversation mutex was held")
	}
}

func TestLifecycleOperationRejectsProfileSwitchWhileWaiting(t *testing.T) {
	for _, scenario := range []string{"successful", "compensated"} {
		t.Run(scenario, func(t *testing.T) {
			server := newTestServer(t)
			path := filepath.Join(t.TempDir(), "transition.lock")
			owner, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close()
			if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			server.config.TransitionLock = path
			marker := filepath.Join(t.TempDir(), "called")
			helper := filepath.Join(t.TempDir(), "dev-session")
			if err := os.WriteFile(helper, []byte("#!/bin/sh\ntouch \"$MARKER\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("MARKER", marker)
			server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)

			result := make(chan error, 1)
			go func() {
				result <- server.runLifecycleOperation(
					context.Background(), "example", "archive", []string{"archive", "example", "--as-is"},
					lifecycleOperationOptions{},
				)
			}()
			select {
			case err := <-result:
				t.Fatalf("lifecycle operation did not wait for the transition: %v", err)
			case <-time.After(100 * time.Millisecond):
			}

			oldTarget, err := os.Readlink(server.config.HostProfile)
			if err != nil {
				t.Fatal(err)
			}
			newTarget := t.TempDir()
			if err := os.Remove(server.config.HostProfile); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(newTarget, server.config.HostProfile); err != nil {
				t.Fatal(err)
			}
			if scenario == "compensated" {
				if err := os.Remove(server.config.HostProfile); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(oldTarget, server.config.HostProfile); err != nil {
					t.Fatal(err)
				}
			}
			if err := unix.Flock(int(owner.Fd()), unix.LOCK_UN); err != nil {
				t.Fatal(err)
			}

			select {
			case err := <-result:
				if err == nil || !strings.Contains(err.Error(), "superseded workspace package") {
					t.Fatalf("compensated switch result = %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("lifecycle operation did not reject the compensated switch")
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("superseded lifecycle helper ran: %v", err)
			}
		})
	}
}

func TestLifecycleOperationRechecksTheDeletionTargetBeforeTheCommand(t *testing.T) {
	server := newTestServer(t)
	tracking := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "active")
	if err := os.WriteFile(
		filepath.Join(tracking, "portal.yml"),
		[]byte("schema: 1\nslug: example\nrepositories: []\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	invoked := filepath.Join(t.TempDir(), "invoked")
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(
		helper, []byte("#!/bin/sh\ntouch \"$INVOKED\"\n"), 0o755,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INVOKED", invoked)
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	err := server.runLifecycleOperation(
		context.Background(), "example", "delete", []string{"delete", "example", "--as-is"},
		lifecycleOperationOptions{TargetID: strings.Repeat("a", 64)},
	)
	if err == nil || !strings.Contains(err.Error(), "does not match the current session") {
		t.Fatalf("replacement deletion preflight error = %v", err)
	}
	if _, err := os.Stat(invoked); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replacement session delete command ran: %v", err)
	}
}

func TestArtifactsUseAPassiveAllowlistAndDownloadDisposition(t *testing.T) {
	for _, extension := range []string{".shtml", ".ehtml", ".html", ".svg", ".svgz", ".js", ".xhtml", ".xml"} {
		t.Run(extension, func(t *testing.T) {
			server := newTestServer(t)
			writeArtifactSession(t, server.config.Workspace, "report"+extension)
			request := httptest.NewRequest(http.MethodGet, "/artifacts/example/report"+extension, nil)
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(response.Header().Get("Content-Disposition"), "attachment;") {
				t.Fatalf("passive attachment = %d %v", response.Code, response.Header())
			}
		})
	}

	server := newTestServer(t)
	writeArtifactSession(t, server.config.Workspace, "report.txt")
	request := httptest.NewRequest(http.MethodGet, "/artifacts/example/report.txt", nil)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	if !strings.HasPrefix(response.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("Content-Disposition = %q", response.Header().Get("Content-Disposition"))
	}
	if response.Header().Get("Content-Security-Policy") != "sandbox; default-src 'none'" {
		t.Fatalf("artifact CSP = %q", response.Header().Get("Content-Security-Policy"))
	}
}

func TestArtifactPreviewRendersSanitizedMarkdownAndEscapedText(t *testing.T) {
	server := newTestServer(t)
	writeArtifactSession(t, server.config.Workspace, "report.md")
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.WriteFile(
		filepath.Join(directory, "report.md"),
		[]byte("# Report\n\n<script>alert(1)</script>\n\n[bad](javascript:alert(1))\n\n"+
			"[encoded](&#106;avascript:alert(1))\n\n<javascript:alert(document.domain)>\n\n"+
			"![alt](javascript:alert(document.domain))\n\n| A | B |\n| - | - |\n| 1 | 2 |\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(
		http.MethodGet, "/api/sessions/example/artifact-preview?path=report.md", nil,
	))
	if response.Code != http.StatusOK {
		t.Fatalf("Markdown preview = %d %q", response.Code, response.Body.String())
	}
	var markdown map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &markdown); err != nil {
		t.Fatal(err)
	}
	if markdown["kind"] != "markdown" || strings.Contains(markdown["html"], "<script") ||
		strings.Contains(markdown["html"], `href="javascript:`) ||
		strings.Contains(markdown["html"], `src="javascript:`) ||
		strings.Contains(markdown["html"], "&#106;avascript:") {
		t.Fatalf("Markdown preview = %#v", markdown)
	}
	for _, element := range []string{"<table>", "<thead>", "<tbody>", "<th>", "<td>"} {
		if !strings.Contains(markdown["html"], element) {
			t.Fatalf("Markdown table is missing %s: %#v", element, markdown)
		}
	}

	writeArtifactSession(t, server.config.Workspace, "report.txt")
	if err := os.WriteFile(filepath.Join(directory, "report.txt"), []byte("<script>plain</script>"), 0o644); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(
		http.MethodGet, "/api/sessions/example/artifact-preview?path=report.txt", nil,
	))
	var textPreview map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &textPreview); err != nil {
		t.Fatal(err)
	}
	if textPreview["kind"] != "text" || textPreview["text"] != "<script>plain</script>" {
		t.Fatalf("text preview = %#v", textPreview)
	}
}

func TestArtifactImagePreviewIsInlineAndStillConfined(t *testing.T) {
	server := newTestServer(t)
	writeArtifactSession(t, server.config.Workspace, "image.png")
	if err := os.WriteFile(filepath.Join(server.config.Workspace, "work", "example", "image.png"), []byte("\x89PNG\r\n\x1a\nfixture"), 0644); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(
		http.MethodGet, "/api/sessions/example/artifact-preview?path=image.png", nil,
	))
	var preview map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview["kind"] != "image" || preview["url"] != "/artifact-previews/example/image.png" {
		t.Fatalf("image preview = %#v", preview)
	}
	response = httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, preview["url"], nil))
	if response.Code != http.StatusOK ||
		!strings.HasPrefix(response.Header().Get("Content-Disposition"), "inline;") {
		t.Fatalf("inline image = %d %#v", response.Code, response.Header())
	}

	response = httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(
		http.MethodGet, "/api/sessions/example/artifact-preview?path=../image.png", nil,
	))
	if response.Code != http.StatusNotFound {
		t.Fatalf("escaping preview status = %d", response.Code)
	}
}

func writeArtifactSession(t *testing.T, workspace, name string) {
	t.Helper()
	directory := filepath.Join(workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\nartifacts:\n  - label: Report\n    path: " + name + "\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	if err := os.WriteFile(filepath.Join(directory, name), []byte("artifact"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeWebTrackingFiles(t *testing.T, directory, lifecycle string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, "state.md"), []byte("---\nlifecycle: "+lifecycle+"\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "plan.md"), []byte("# Plan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestIndexDefersCodexActivityAndReturnsEnrichedStatus(t *testing.T) {
	server := newTestServer(t)
	base := time.Date(2026, 9, 8, 10, 0, 0, 0, time.UTC)
	writeSession := func(slug, threadID string, updated time.Time) {
		directory := filepath.Join(server.config.Workspace, "work", slug)
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := "schema: 1\nslug: " + slug + "\ncodex:\n  thread_id: " + threadID +
			"\ncreation:\n  state: ready\n  initial_goal_sent: true\n"
		if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		writeWebTrackingFiles(t, directory, "active")
		for _, name := range []string{"portal.yml", "plan.md", "state.md"} {
			if err := os.Chtimes(filepath.Join(directory, name), updated, updated); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeSession("2026-09-07-recent-files", "thread-1", base.Add(time.Hour))
	writeSession("2026-09-06-recent-codex", "thread-2", base)
	controller := &browserContractCodex{activities: []workspacecodex.ThreadActivity{{
		ID: "thread-2", Cwd: filepath.Join(server.config.Workspace, "work", "2026-09-06-recent-codex"),
		UpdatedAt: base.Add(2 * time.Hour),
	}}}
	server.config.Codex = controller
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	body := response.Body.String()
	if len(controller.activityInputs) != 0 {
		t.Fatalf("initial index performed Codex I/O: %#v", controller.activityInputs)
	}
	if !strings.Contains(body, "data-index-generated-at") || !strings.Contains(body, "data-session-slug") ||
		!strings.Contains(body, `id="operations"`) ||
		!strings.Contains(body, `id="new-session-progress"`) {
		t.Fatalf("initial index lacks enrichment hooks: %s", body)
	}

	response = httptest.NewRecorder()
	refreshTestIndexStatus(t, server, response)
	if response.Code != http.StatusOK {
		t.Fatalf("index status = %d %q", response.Code, response.Body.String())
	}
	if len(controller.activityInputs) != 2 || controller.activityInputs[1].ID != "thread-2" ||
		controller.activityInputs[1].Cwd != filepath.Join(server.config.Workspace, "work", "2026-09-06-recent-codex") {
		t.Fatalf("activity identities = %#v", controller.activityInputs)
	}
	var status struct {
		Sessions      []indexSessionStatus `json:"sessions"`
		Authoritative bool                 `json:"authoritative"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Authoritative {
		t.Fatalf("complete index status was not authoritative: %q", response.Body.String())
	}
	bySlug := make(map[string]indexSessionStatus)
	for _, item := range status.Sessions {
		bySlug[item.Slug] = item
	}
	if !bySlug["2026-09-06-recent-codex"].UpdatedAt.Equal(base.Add(2*time.Hour)) ||
		!bySlug["2026-09-07-recent-files"].UpdatedAt.Equal(base.Add(time.Hour)) {
		t.Fatalf("enriched status = %#v", status.Sessions)
	}

	controller.activityErr = errors.New("App Server unavailable")
	server.indexStatusMu.Lock()
	server.indexStatusCache = cachedIndexStatus{}
	server.indexStatusMu.Unlock()
	response = httptest.NewRecorder()
	refreshTestIndexStatus(t, server, response)
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	bySlug = make(map[string]indexSessionStatus)
	for _, item := range status.Sessions {
		bySlug[item.Slug] = item
	}
	if !bySlug["2026-09-07-recent-files"].UpdatedAt.Equal(base.Add(time.Hour)) ||
		!bySlug["2026-09-06-recent-codex"].UpdatedAt.Equal(base) {
		t.Fatalf("filesystem fallback status = %#v", status.Sessions)
	}
}

func TestIndexStatusMarksPartialSessionListNonAuthoritative(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte("schema: 1\nslug: example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	if err := os.MkdirAll(filepath.Join(server.config.Workspace, "archive"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(directory, filepath.Join(server.config.Workspace, "archive", "invalid-session")); err != nil {
		t.Fatal(err)
	}

	response := httptest.NewRecorder()
	refreshTestIndexStatus(t, server, response)
	var payload struct {
		Sessions      []indexSessionStatus `json:"sessions"`
		Authoritative bool                 `json:"authoritative"`
		Warning       string               `json:"warning"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &payload) != nil {
		t.Fatalf("index status = %d %q", response.Code, response.Body.String())
	}
	if payload.Authoritative || payload.Warning == "" || len(payload.Sessions) != 1 || payload.Sessions[0].Slug != "example" {
		t.Fatalf("partial index status = %#v", payload)
	}
}

func TestIndexStatusDoesNotPromoteASessionRepositoryConflict(t *testing.T) {
	server := newTestServer(t)
	repository := filepath.Join(server.config.Workspace, "repos", "example.git")
	worktree := filepath.Join(server.config.Workspace, "worktrees", "example", "example")
	if err := os.MkdirAll(filepath.Dir(repository), 0o755); err != nil {
		t.Fatal(err)
	}
	runWebGit(t, "init", "--bare", "--initial-branch=master", repository)
	runWebGit(t, "--git-dir="+repository, "config", "remote.origin.url", "git@github.com:example-org/example.git")
	seed := t.TempDir()
	runWebGit(t, "init", "--initial-branch=master", seed)
	runWebGit(t, "-C", seed, "config", "user.email", "test@example.invalid")
	runWebGit(t, "-C", seed, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(seed, "README"), []byte("test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runWebGit(t, "-C", seed, "add", "README")
	runWebGit(t, "-C", seed, "commit", "-m", "seed")
	head := strings.TrimSpace(webGitOutput(t, "-C", seed, "rev-parse", "HEAD"))
	runWebGit(t, "--git-dir="+repository, "fetch", seed, head+":refs/heads/live")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatal(err)
	}
	runWebGit(t, "--git-dir="+repository, "worktree", "add", worktree, "live")

	tracking := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\nrepositories:\n" +
		"  - name: example\n    project: example\n" +
		"    github: example-org/example\n    branch: registered\n"
	if err := os.WriteFile(filepath.Join(tracking, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "active")

	status := server.computeIndexStatus(context.Background())
	if status.warning != "" {
		t.Fatalf("session repository conflict became a global warning: %q", status.warning)
	}
	if len(status.statuses) != 1 || status.statuses[0].RepositoryCount != 1 {
		t.Fatalf("index status = %#v", status.statuses)
	}
}

func TestIndexStatusReportsRepositoryDiscoveryFailure(t *testing.T) {
	server := newTestServer(t)
	if err := os.Mkdir(filepath.Join(server.config.Workspace, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	status := server.computeIndexStatus(context.Background())
	if status.warning != "Some repository status is unavailable." {
		t.Fatalf("repository discovery warning = %q", status.warning)
	}
}

func TestIndexStatusReportsArchivePlacement(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "archive", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\nfinalized_at: '2026-09-09T10:00:00Z'\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "complete")

	response := httptest.NewRecorder()
	refreshTestIndexStatus(t, server, response)
	var payload struct {
		Sessions []indexSessionStatus `json:"sessions"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &payload) != nil {
		t.Fatalf("index status = %d %q", response.Code, response.Body.String())
	}
	if len(payload.Sessions) != 1 || payload.Sessions[0].Slug != "example" || !payload.Sessions[0].Archived {
		t.Fatalf("archive placement = %#v", payload.Sessions)
	}
}

func TestIndexStatusUsesOneBoundedRefreshForConcurrentRequests(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n" +
		"creation:\n  state: ready\n  initial_goal_sent: true\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	release := make(chan struct{})
	controller := &browserContractCodex{activityWait: release}
	server.config.Codex = controller
	handler := server.Handler()
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/index-status", nil))
			responses <- response
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		controller.mu.Lock()
		calls := controller.activityCalls
		controller.mu.Unlock()
		if calls == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("index refresh calls = %d", calls)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Initial HTML and published membership stay usable while enrichment blocks.
	started := time.Now()
	initial := httptest.NewRecorder()
	handler.ServeHTTP(initial, httptest.NewRequest(http.MethodGet, "/", nil))
	if time.Since(started) > time.Second || !strings.Contains(initial.Body.String(), `data-session-slug="example"`) {
		t.Fatal("initial membership blocked behind enrichment")
	}
	membership := httptest.NewRecorder()
	handler.ServeHTTP(membership, httptest.NewRequest(http.MethodGet, "/api/index-status?progress=1", nil))
	var minimal struct {
		Sessions      []indexSessionStatus `json:"sessions"`
		Authoritative bool                 `json:"authoritative"`
	}
	if err := json.Unmarshal(membership.Body.Bytes(), &minimal); err != nil {
		t.Fatal(err)
	}
	if !minimal.Authoritative || len(minimal.Sessions) != 1 || minimal.Sessions[0].Slug != "example" || minimal.Sessions[0].RunningClustersKnown || minimal.Sessions[0].RunningClusters != 0 {
		t.Fatalf("membership missing or unknown clusters asserted: %s", membership.Body.String())
	}
	t.Logf("blocked optional activity: initial list served in %s; activity calls=1", time.Since(started))
	// Both cold responses must return while native enrichment is still blocked.
	for range 2 {
		select {
		case response := <-responses:
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "loading") {
				t.Fatalf("cold response = %d %s", response.Code, response.Body.String())
			}
		case <-time.After(time.Second):
			t.Fatal("cache read waited for native enrichment")
		}
	}
	releasedAt := time.Now()
	close(release)
	waitTestIndexRefresh(t, server, releasedAt)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/index-status", nil))
	controller.mu.Lock()
	calls := controller.activityCalls
	controller.mu.Unlock()
	if response.Code != http.StatusOK || calls != 1 {
		t.Fatalf("cached index status = %d, calls = %d", response.Code, calls)
	}
	server.indexStatusMu.Lock()
	created := server.indexStatusCache.created
	server.indexStatusMu.Unlock()
	if created.Before(releasedAt) {
		t.Fatalf("cache timestamp %s predates refresh completion %s", created, releasedAt)
	}
}

func TestIndexStatusIncludesOperationsBeforeTheirJournalExists(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte("schema: 1\nslug: example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	server.operationMu.Lock()
	operation := lifecycleOperation{
		Slug: "example", Kind: "archive", State: "running", Phase: "starting",
		StartedAt: now, UpdatedAt: now, Redirect: "/",
		Options: lifecycleOperationOptions{Mode: "complete"},
	}
	if err := server.replaceLifecycleOperationLocked("example", operation); err != nil {
		t.Fatal(err)
	}
	server.operationMu.Unlock()

	response := httptest.NewRecorder()
	refreshTestIndexStatus(t, server, response)
	var payload struct {
		Sessions []indexSessionStatus `json:"sessions"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &payload) != nil ||
		len(payload.Sessions) != 1 || payload.Sessions[0].PendingLifecycle != "archive" {
		t.Fatalf("index operation = %d %#v %q", response.Code, payload, response.Body.String())
	}
}

func TestMutationRequiresExactOrigin(t *testing.T) {
	handler := newTestServer(t).Handler()
	for name, origin := range map[string]string{
		"missing": "",
		"null":    "null",
		"wrong":   "https://unexpected.example.test",
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/not-a-route", strings.NewReader("{}"))
			request.Header.Set("Origin", origin)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d", response.Code)
			}
		})
	}
	request := httptest.NewRequest(http.MethodPost, "/not-a-route", strings.NewReader("{}"))
	request.Header.Set("Origin", "https://workspace.example.test")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("same-origin status = %d", response.Code)
	}
}

func TestSecurityResponsesAreNotCached(t *testing.T) {
	response := httptest.NewRecorder()
	newTestServer(t).Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if actual := response.Header().Get("Cache-Control"); actual != "no-store" {
		t.Fatalf("Cache-Control = %q", actual)
	}
	if actual := response.Header().Get("Strict-Transport-Security"); actual != "" {
		t.Fatalf("backend must leave Strict-Transport-Security to nginx, got %q", actual)
	}
	if actual := response.Header().Get("Referrer-Policy"); actual != "same-origin" {
		t.Fatalf("Referrer-Policy = %q", actual)
	}
}

func TestNewRejectsAnHTTPBaseURL(t *testing.T) {
	_, err := New(Config{Workspace: t.TempDir(), BaseURL: "http://workspace.example.test"})
	if err == nil || !strings.Contains(err.Error(), "requires an HTTPS") {
		t.Fatalf("HTTP base URL result = %v", err)
	}
}

func TestPortalTrustedOriginsRequireDistinctHTTPSOrigins(t *testing.T) {
	base := "https://workspace.example.test"
	origins, err := portalTrustedOrigins(base, []string{"https://alias.workspace.example.test"})
	if err != nil || !slices.Equal(origins, []string{base, "https://alias.workspace.example.test"}) {
		t.Fatalf("trusted origins = %#v, %v", origins, err)
	}
	for _, aliases := range [][]string{
		{base},
		{"http://alias.workspace.example.test"},
		{"https://alias.workspace.example.test/path"},
		{"https://alias.workspace.example.test?query=1"},
	} {
		if _, err := portalTrustedOrigins(base, aliases); err == nil {
			t.Fatalf("aliases %#v were accepted", aliases)
		}
	}
}

func TestRegisteredAliasOriginReachesConversationUploadsAndPortalMutations(t *testing.T) {
	const alias = "https://alias.workspace.example.test"
	server := newTestServerWithTrustedOrigins(t, []string{alias})
	defer server.Close()
	prepareInteractiveConversation(t, server, "example")
	server.config.Codex = &browserContractCodex{transcript: codex.Transcript{
		ThreadID: "thread-1", Status: "idle", CollaborationMode: "default",
	}}
	handler := server.Handler()

	request := httptest.NewRequest(http.MethodGet, "/api/sessions/example/thread", nil)
	request.Header.Set("Origin", alias)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("alias conversation = %d: %s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/api/sessions/example/thread", nil)
	request.Header.Set("Origin", "https://attacker.example.test")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("unregistered conversation origin = %d", response.Code)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/upload-drafts", nil)
	request.Header.Set("Origin", alias)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("alias portal mutation = %d: %s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/uploads/d-missing/file", nil)
	request.Header.Set("Origin", alias)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("alias upload request = %d: %s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/uploads/d-missing/file", nil)
	request.Header.Set("Origin", "https://attacker.example.test")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("unregistered upload origin = %d", response.Code)
	}
}

func TestPortalLabelsAndSSHAttachHostAreConfigurable(t *testing.T) {
	server := newTestServer(t)
	server.config.DisplayLabel = "Example development"
	server.config.HostLabel = "build-host"
	server.config.SSHHost = "build-host.example.test"
	index := httptest.NewRecorder()
	server.Handler().ServeHTTP(index, httptest.NewRequest(http.MethodGet, "/", nil))
	if index.Code != http.StatusOK || !strings.Contains(index.Body.String(), "Example development") ||
		!strings.Contains(index.Body.String(), "From build-host") {
		t.Fatalf("configured index = %d %q", index.Code, index.Body.String())
	}
	summary := &session.Summary{
		Manifest: session.Manifest{Slug: "example"}, Interactive: true,
		Tmux: session.Tmux{SocketPath: "/run/example.sock"},
	}
	page := httptest.NewRecorder()
	server.render(page, "session", pageData{
		BaseURL: server.config.BaseURL, Session: summary,
	})
	if !strings.Contains(page.Body.String(), "Attach from build-host") ||
		!strings.Contains(page.Body.String(), "ssh -t build-host.example.test") {
		t.Fatalf("configured session page = %q", page.Body.String())
	}
	server.config.SSHHost = ""
	page = httptest.NewRecorder()
	server.render(page, "session", pageData{
		BaseURL: server.config.BaseURL, Session: summary,
	})
	if strings.Contains(page.Body.String(), "Attach over SSH") {
		t.Fatalf("session page rendered an unset SSH host: %q", page.Body.String())
	}
}

func TestNewRequiresAnAbsoluteInstalledDevSessionCommand(t *testing.T) {
	for _, command := range []string{"", "dev-session"} {
		_, err := New(Config{
			Workspace: t.TempDir(), BaseURL: "https://workspace.example.test", DevSession: command,
		})
		if err == nil || !strings.Contains(err.Error(), "absolute dev-session") {
			t.Fatalf("dev-session %q result = %v", command, err)
		}
	}
}

func TestSessionCreationKeepsStandardOutputSeparateFromWarnings(t *testing.T) {
	server := newTestServer(t)
	defer server.Close()
	server.config.Codex = &creationTestCodex{browserContractCodex: &browserContractCodex{}}
	helper := filepath.Join(t.TempDir(), "dev-session")
	script := "#!/bin/sh\nprintf 'diagnostic warning\\n' >&2\nprintf '{\"slug\":\"2026-09-03-example\",\"threadId\":\"thread-1\"}\\n'\n"
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	request := httptest.NewRequest(
		http.MethodPost,
		"/sessions",
		strings.NewReader("creation_date=2026-09-03&name=example&goal=Implement+the+feature"),
	)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", server.config.BaseURL)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	if location := response.Header().Get("Location"); location != "/2026-09-03-example/" {
		t.Fatalf("Location = %q", location)
	}
}

func TestSessionCreationAcceptsMaximallyEncodedMessageAtPublishedLimit(t *testing.T) {
	server := newTestServer(t)
	defer server.Close()
	server.config.Codex = &creationTestCodex{browserContractCodex: &browserContractCodex{}}
	helper := filepath.Join(t.TempDir(), "dev-session")
	script := "#!/bin/sh\nprintf '{\"slug\":\"2026-09-03-example\",\"threadId\":\"thread-1\"}\\n'\n"
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	goal := strings.Repeat("é", session.MaxMessageBytes/len("é"))
	form := url.Values{
		"creation_date": {"2026-09-03"},
		"name":          {"example"},
		"goal":          {goal},
	}.Encode()
	if len([]byte(form)) <= 32*1024 || len([]byte(form)) > session.MaxFormRequestBodyBytes {
		t.Fatalf("encoded form size = %d, ceiling = %d", len([]byte(form)), session.MaxFormRequestBodyBytes)
	}
	request := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(form))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", server.config.BaseURL)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
}

func TestJSONTransportAcceptsMaximallyEscapedMessageAtPublishedLimit(t *testing.T) {
	server := newTestServer(t)
	body := `{"message":"` + strings.Repeat(`\u0000`, session.MaxMessageBytes) + `"}`
	if len([]byte(body)) <= 64*1024 || len([]byte(body)) > session.MaxJSONRequestBodyBytes {
		t.Fatalf("encoded JSON size = %d, ceiling = %d", len([]byte(body)), session.MaxJSONRequestBodyBytes)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/example/message", strings.NewReader(body))
	response := httptest.NewRecorder()
	var payload struct {
		Message string `json:"message"`
	}
	if !server.decodeJSON(response, request, &payload) {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	if len([]byte(payload.Message)) != session.MaxMessageBytes {
		t.Fatalf("decoded message size = %d", len([]byte(payload.Message)))
	}
}

func TestMessageAcknowledgementSerializesAConcurrentBrowserRetry(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n" +
		"  thread_id: thread-1\n  socket_path: /run/dev-workspace-codex/app-server.sock\n" +
		"  client_version: 0.152.1\ncreation:\n  state: ready\n  initial_goal_sent: true\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	writeWebRuntimeAuthority(t, server, "example")
	acknowledgementEntered := make(chan struct{}, 1)
	acknowledgementRelease := make(chan struct{})
	retryEntered := make(chan struct{}, 1)
	clientID := "00000000-0000-4000-8000-000000000004"
	server.config.Codex = &browserContractCodex{
		message: clientID, messageID: clientID,
		acknowledgementEntered: acknowledgementEntered,
		acknowledgementRelease: acknowledgementRelease,
		retryEntered:           retryEntered,
	}

	acknowledgement := httptest.NewRecorder()
	acknowledgementDone := make(chan struct{})
	go func() {
		request := httptest.NewRequest(
			http.MethodPost, "/codex/conversations/example/message-ack", strings.NewReader(
				`{"acknowledgements":[{"clientUserMessageId":"`+clientID+`","digest":"`+
					strings.Repeat("a", 64)+`"}]}`,
			),
		)
		request.Header.Set("Origin", server.config.BaseURL)
		server.Handler().ServeHTTP(acknowledgement, request)
		close(acknowledgementDone)
	}()
	select {
	case <-acknowledgementEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf(
			"message acknowledgement did not enter the Codex client: %d %q",
			acknowledgement.Code, acknowledgement.Body.String(),
		)
	}

	retry := httptest.NewRecorder()
	retryDone := make(chan struct{})
	go func() {
		request := httptest.NewRequest(
			http.MethodPost, "/codex/conversations/example/message", strings.NewReader(
				`{"message":"`+clientID+`","clientUserMessageId":"`+clientID+`","retry":true}`,
			),
		)
		request.Header.Set("Origin", server.config.BaseURL)
		server.Handler().ServeHTTP(retry, request)
		close(retryDone)
	}()
	select {
	case <-retryEntered:
		t.Fatal("browser retry entered while its acknowledgement held the session message lock")
	case <-time.After(100 * time.Millisecond):
	}
	close(acknowledgementRelease)
	select {
	case <-acknowledgementDone:
	case <-time.After(2 * time.Second):
		t.Fatal("message acknowledgement did not finish")
	}
	select {
	case <-retryDone:
	case <-time.After(2 * time.Second):
		t.Fatal("browser retry did not continue after acknowledgement")
	}
	if acknowledgement.Code != http.StatusOK || retry.Code != http.StatusAccepted {
		t.Fatalf(
			"acknowledgement = %d %q, retry = %d %q",
			acknowledgement.Code, acknowledgement.Body.String(), retry.Code, retry.Body.String(),
		)
	}
}

func TestImplementPlanSerializesAConcurrentConversationMutation(t *testing.T) {
	server := newTestServer(t)
	summary := prepareInteractiveConversation(t, server, "example")
	plan := "Make the change."
	readEntered := make(chan struct{}, 1)
	readRelease := make(chan struct{})
	queueEntered := make(chan struct{}, 1)
	controller := &browserContractCodex{
		readEntered: readEntered, readRelease: readRelease, queueEntered: queueEntered,
		settings: codex.ThreadSettings{CollaborationMode: "plan"},
		transcript: codex.Transcript{LatestTurnID: "turn-plan",
			ThreadID: "thread-1", Status: "idle", CollaborationMode: "plan",
			Entries: []codex.TranscriptEntry{{
				TurnID: "turn-plan", TurnStatus: "completed", Kind: "plan", Text: plan,
			}},
		},
	}
	server.config.Codex = controller
	implementation := httptest.NewRecorder()
	implementationDone := make(chan struct{})
	go func() {
		body := fmt.Sprintf(
			`{"action":"same","planContextVersion":2,"planTurnId":"turn-plan","planSha256":"%s","clientUserMessageId":"00000000-0000-4000-8000-000000000001"}`,
			planDigest(plan),
		)
		server.implementPlan(implementation, httptest.NewRequest(
			http.MethodPost, "/", strings.NewReader(body),
		), summary)
		close(implementationDone)
	}()
	select {
	case <-readEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("plan implementation did not enter its serialized read")
	}

	queued := httptest.NewRecorder()
	queuedDone := make(chan struct{})
	go func() {
		request := httptest.NewRequest(
			http.MethodPost, "/codex/conversations/example/queue", strings.NewReader(
				`{"message":"later","clientUserMessageId":"00000000-0000-4000-8000-000000000002"}`,
			),
		)
		request.Header.Set("Origin", server.config.BaseURL)
		server.Handler().ServeHTTP(queued, request)
		close(queuedDone)
	}()
	select {
	case <-queueEntered:
		t.Fatal("conversation mutation interleaved with plan implementation")
	case <-time.After(100 * time.Millisecond):
	}
	close(readRelease)
	for name, done := range map[string]<-chan struct{}{
		"plan implementation": implementationDone,
		"queued mutation":     queuedDone,
	} {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s did not finish", name)
		}
	}
	if implementation.Code != http.StatusAccepted || queued.Code != http.StatusAccepted {
		t.Fatalf(
			"implementation = %d %q, queue = %d %q",
			implementation.Code, implementation.Body.String(), queued.Code, queued.Body.String(),
		)
	}
}

func TestConversationMessageLimitMatchesTheRuntimeContract(t *testing.T) {
	server := newTestServer(t)
	prepareInteractiveConversation(t, server, "example")
	server.config.Codex = &browserContractCodex{}
	for _, operation := range []string{"message", "queue"} {
		for _, test := range []struct {
			size   int
			status int
		}{{session.MaxMessageBytes, http.StatusAccepted}, {session.MaxMessageBytes + 1, http.StatusBadRequest}} {
			body, err := json.Marshal(map[string]string{
				"message":             strings.Repeat("x", test.size),
				"clientUserMessageId": "00000000-0000-4000-8000-000000000003",
			})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(
				http.MethodPost, "/codex/conversations/example/"+operation, bytes.NewReader(body),
			)
			request.Header.Set("Origin", server.config.BaseURL)
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("%s with %d bytes = %d: %s", operation, test.size, response.Code, response.Body.String())
			}
		}
	}
}

func TestSessionCreationPassesOnlyPublicArgumentsToTheInstalledCommand(t *testing.T) {
	server := newTestServer(t)
	defer server.Close()
	server.config.Codex = &creationTestCodex{browserContractCodex: &browserContractCodex{}}
	server.config.CodexSocket = "/run/dev-workspace-codex/app-server.sock"
	server.config.CodexVersion = "0.152.1"
	directory := t.TempDir()
	arguments := filepath.Join(directory, "arguments")
	helper := filepath.Join(directory, "dev-session")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$ARGUMENTS\"\nprintf '{\"slug\":\"2026-09-03-example\",\"threadId\":\"thread-1\"}\\n'\n"
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARGUMENTS", arguments)
	viewer := fixtureDevSessionCommand(t, server.config.Workspace, helper)
	server.config.CodexViewerCLI = func() string { return viewer }
	server.config.DevSession = filepath.Join(directory, "old-profile")
	server.config.TransitionLock = filepath.Join(directory, "transition.lock")
	if err := os.WriteFile(server.config.TransitionLock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(
		"creation_date=2026-09-03&name=example&goal=Implement+the+feature",
	))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", server.config.BaseURL)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(
		"creation_date=2026-09-03&name=example&goal=Implement+the+feature",
	))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", server.config.BaseURL)
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("replay status = %d, body = %q", response.Code, response.Body.String())
	}
	awaitCreation(t, server, "2026-09-03-example")
	data, err := os.ReadFile(arguments)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimSpace(string(data)), "\n")
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "start 2026-09-03-example --as-is --exclusive") || strings.Contains(joined, "--new") {
		t.Fatalf("dev-session arguments = %q", argv)
	}
	if strings.Contains(joined, "--model") || strings.Contains(joined, "--effort") {
		t.Fatalf("unmanaged creation synthesized settings in %q", argv)
	}
	for _, privateFlag := range []string{
		"--require-runtime", "--workspace", "--tmux-socket", "--authority-dir",
		"--codex-socket", "--codex-version", "--codex-command",
		"--portal-base-url", "--portal-command",
	} {
		if strings.Contains(joined, privateFlag) {
			t.Fatalf("portal passed private flag %q in %q", privateFlag, argv)
		}
	}
}

// Keep the real page, binding, HTTP and receipt paths; the existing native
// submission double records effects without contacting an App Server.
type composerProjectionCodex struct {
	*boundRecoveryTestCodex
	target string
	sent   []string
}

func (c *composerProjectionCodex) ReadThread(_ context.Context, thread string) (codex.Transcript, error) {
	return codex.Transcript{ThreadID: thread, Status: "idle", Entries: []codex.TranscriptEntry{}}, nil
}
func (c *composerProjectionCodex) ReadThreadPage(_ context.Context, thread, _ string) (codex.TranscriptPage, error) {
	return codex.TranscriptPage{Transcript: codex.Transcript{ThreadID: thread, Status: "idle", Entries: []codex.TranscriptEntry{}}}, nil
}
func (c *composerProjectionCodex) PrepareSend(thread, text, id, action string, steered bool) error {
	if thread != c.target {
		return errors.New("unexpected composer target")
	}
	return c.native.PrepareSend("thread-1", text, id, action, steered)
}
func (c *composerProjectionCodex) Send(ctx context.Context, thread, text, id, action string) (codex.SendReceipt, error) {
	if thread != c.target {
		return codex.SendReceipt{}, errors.New("unexpected composer target")
	}
	if receipt, found, err := c.native.ReconcileSend(ctx, "thread-1", text, id, action); err != nil || found {
		return receipt, err
	}
	c.sent = append(c.sent, thread)
	return c.native.Send(ctx, "thread-1", text, id, action)
}
func (c *composerProjectionCodex) SendWithOptions(ctx context.Context, thread, text, id, action string, _ codex.TurnOptions) (codex.SendReceipt, error) {
	return c.Send(ctx, thread, text, id, action)
}
func (c *composerProjectionCodex) ReconcileSend(ctx context.Context, thread, text, id, action string) (codex.SendReceipt, bool, error) {
	if thread != c.target {
		return codex.SendReceipt{}, false, errors.New("unexpected composer target")
	}
	return c.native.ReconcileSend(ctx, "thread-1", text, id, action)
}
func (c *composerProjectionCodex) SendAttempted(ctx context.Context, thread, text, id, action string) (bool, error) {
	if thread != c.target {
		return false, errors.New("unexpected composer target")
	}
	return c.native.SendAttempted(ctx, "thread-1", text, id, action)
}
func (c *composerProjectionCodex) SendAttemptedWithOptions(ctx context.Context, thread, text, id, action string, _ codex.TurnOptions) (bool, error) {
	return c.SendAttempted(ctx, thread, text, id, action)
}

func TestSessionPageSeedsCurrentComposerTarget(t *testing.T) {
	for _, versions := range [][2]int{{3, 3}, {4, 3}, {4, 4}} {
		for _, member := range []string{"", "implementer0"} {
			t.Run(fmt.Sprintf("state%d-binding%d/member=%s", versions[0], versions[1], member), func(t *testing.T) {
				s, store, _, _ := boundWorkerReaderFixture(t, versions[0], versions[1])
				target, url, id := "root-child", "/example/", "example"
				if member != "" {
					target, url, id = "member-child", url+"?member="+member, teamConversationID(id, member)
				}
				if _, err := store.Update(context.Background(), "example", "thread-1", false, func(r *teamruntime.Roster) error {
					r.Members[0].Model, r.Members[0].Effort = "model-1", "high"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if err := s.recoveryStore().Update(context.Background(), "example", func(r *session.Recovery) error {
					r.ActiveThreads = append(r.ActiveThreads, "member-child")
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				client := &composerProjectionCodex{boundRecoveryTestCodex: s.config.Codex.(*boundRecoveryTestCodex), target: target}
				s.config.Codex = client
				// Retained-input admission separately verifies the immutable
				// origin's cwd; all four actual identities exist in this fixture.
				s.config.VerifyThread = func(_ context.Context, thread, cwd string) error {
					if !slices.Contains([]string{"thread-1", "root-child", "member-origin", "member-child"}, thread) || cwd != filepath.Join(s.config.Workspace, "work/example") {
						return errors.New("unexpected session identity")
					}
					return nil
				}

				manifestPath := filepath.Join(s.config.Workspace, "work/example/portal.yml")
				before, err := os.ReadFile(manifestPath)
				if err != nil {
					t.Fatal(err)
				}
				summary, err := session.Find(s.config.Workspace, "example")
				if err != nil {
					t.Fatal(err)
				}
				lifecycleID, err := lifecycleTargetIdentity(summary)
				if err != nil {
					t.Fatal(err)
				}
				page := httptest.NewRecorder()
				s.Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, url, nil))
				for _, marker := range []string{`data-thread-id="` + target + `"`, `data-root-thread-id="thread-1"`, `data-interactive="true"`, `id="message-form"`, `data-lifecycle-target-id="` + lifecycleID + `"`} {
					if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), marker) {
						t.Fatalf("current composer page missing %s: %d %s", marker, page.Code, page.Body.String())
					}
				}
				transcript := httptest.NewRecorder()
				s.Handler().ServeHTTP(transcript, httptest.NewRequest(http.MethodGet, "/codex/conversations/"+id+"/thread", nil))
				var observed codex.Transcript
				if err := json.Unmarshal(transcript.Body.Bytes(), &observed); err != nil || transcript.Code != http.StatusOK || observed.ThreadID != target {
					t.Fatalf("transcript does not match composer: %d %s (%v)", transcript.Code, transcript.Body.String(), err)
				}
				resolved, resolveErr := s.resolveConversation(context.Background(), conversation.ResolveRequest{ID: id, Operation: "message", Method: http.MethodPost, Mutation: true})
				if resolveErr != nil {
					t.Fatalf("current send admission: %v", resolveErr)
				}
				if resolved.ThreadID != target {
					t.Fatalf("send target %s differs from page %s", resolved.ThreadID, target)
				}
				resolved.Release()
				body := `{"message":"Current worker input","clientUserMessageId":"00000000-0000-4000-8000-000000000001"}`
				first := postCreation(t, s, "/codex/conversations/"+id+"/message", body, "application/json")
				retry := postCreation(t, s, "/codex/conversations/"+id+"/message", strings.TrimSuffix(body, "}")+`,"retry":true}`, "application/json")
				if first.Code != http.StatusAccepted || retry.Code != http.StatusAccepted || first.Body.String() != retry.Body.String() ||
					len(client.sent) != 1 || client.sent[0] != target || client.native.messageID != "00000000-0000-4000-8000-000000000001" {
					t.Fatalf("current submit/retry changed target or receipt: %d %s; %d %s; sends=%v", first.Code, first.Body.String(), retry.Code, retry.Body.String(), client.sent)
				}
				after, err := os.ReadFile(manifestPath)
				roster, rosterErr := store.Load("example", "thread-1")
				if err != nil || !bytes.Equal(before, after) || rosterErr != nil || roster.Members[0].Thread != "member-origin" {
					t.Fatal("page/send changed original identity", err, rosterErr)
				}
			})
		}
	}
}

func TestSessionPageRefusesUnprovedComposerTarget(t *testing.T) {
	for _, fault := range []string{"stale-authority", "malformed-binding", "reserved", "removed", "retiring", "replaced-member", "unknown-member"} {
		t.Run(fault, func(t *testing.T) {
			s, store, state, statePath := boundWorkerReaderFixture(t, 4, 4)
			url := "/example/?member=implementer0"
			switch fault {
			case "stale-authority":
				authority, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, "example", s.config.Workspace)
				if err != nil {
					t.Fatal(err)
				}
				authority.CodexBindingRevision--
				writeWorkerReaderJSON(t, filepath.Join(s.config.AuthorityDir, "example.json"), authority)
			case "malformed-binding":
				binding := state.Bindings["example"]
				row := binding.Conversations["member-origin"]
				row.EvidenceDigest = "invalid"
				binding.Conversations["member-origin"] = row
				state.Bindings["example"] = binding
				writeWorkerReaderJSON(t, statePath, state)
			case "reserved":
				catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
				if err != nil {
					t.Fatal(err)
				}
				state.Operation = &codexproviders.Operation{ID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Target: "openai", CatalogDigest: catalog.Digest, Phase: "applying", Strategy: "fork-v2", Stage: "accepted", Blockers: []string{}, Sessions: []string{"example"}, Roots: map[string]string{"example": "thread-1"}}
				writeWorkerReaderJSON(t, statePath, state)
			case "unknown-member":
				url = "/example/?member=reviewer0"
			default:
				if _, err := store.Update(context.Background(), "example", "thread-1", false, func(r *teamruntime.Roster) error {
					switch fault {
					case "removed":
						now := time.Now().UTC()
						r.Members[0].State = "removed"
						r.Members[0].RemovedAt = &now
					case "retiring":
						r.Members[0].RetireIntent = "remove"
						r.Members[0].ProjectID = "00000000-0000-4000-8000-000000000001"
					case "replaced-member":
						r.Members[0].Thread = "replacement-original"
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			page := httptest.NewRecorder()
			s.Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, url, nil))
			if page.Code == http.StatusOK && (strings.Contains(page.Body.String(), `data-interactive="true"`) || strings.Contains(page.Body.String(), `id="message-form"`)) {
				t.Fatalf("unproved selection enabled a composer: status %d body=%s form=%t", page.Code, regexp.MustCompile(`<body[^>]*>`).FindString(page.Body.String()), strings.Contains(page.Body.String(), `id="message-form"`))
			}
		})
	}
}

func TestSessionPageUsesOnlyTrustedLiveRuntimeAuthority(t *testing.T) {
	for _, testCase := range []struct {
		name         string
		authority    bool
		codexVersion string
		wantAttach   bool
	}{
		{"trusted-live", true, "0.152.1", true},
		{"compatible-upgrade", true, "0.153.0", true},
		{"manifest-only", false, "0.152.1", false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			server := newTestServer(t)
			server.config.CodexVersion = testCase.codexVersion
			directory := filepath.Join(server.config.Workspace, "work", "example")
			if err := os.MkdirAll(directory, 0o755); err != nil {
				t.Fatal(err)
			}
			manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n  socket_path: /run/dev-workspace-codex/app-server.sock\n  client_version: 0.152.1\n" +
				"creation:\n  state: ready\n  initial_goal_sent: true\n"
			if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			writeWebTrackingFiles(t, directory, "active")
			if testCase.authority {
				writeWebRuntimeAuthority(t, server, "example")
			}
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/example/", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
			}
			hasAttach := strings.Contains(response.Body.String(), "dev-session attach example\"")
			if hasAttach != testCase.wantAttach {
				t.Fatalf("attach visibility = %t, want %t", hasAttach, testCase.wantAttach)
			}
			if strings.Contains(response.Body.String(), "dev-session attach example --as-is") {
				t.Fatal("session page advertises an unnecessary --as-is option")
			}
			if testCase.authority {
				body := response.Body.String()
				for _, marker := range []string{`id="codex-model"`, `id="codex-effort"`, `id="codex-settings-dialog"`} {
					if !strings.Contains(body, marker) {
						t.Fatalf("session page is missing setting %s", marker)
					}
				}
				for _, marker := range []string{`id="codex-settings-apply"`, `id="codex-settings-cancel"`} {
					if strings.Contains(body, marker) {
						t.Fatalf("session page retained obsolete setting %s", marker)
					}
				}
			}
		})
	}
}

func TestSessionWithoutAThreadExplainsHowToStartSharedSessions(t *testing.T) {
	server := newTestServer(t)
	client := &browserContractCodex{}
	server.config.Codex = client
	server.config.VerifyThread = func(context.Context, string, string) error {
		t.Fatal("no-thread session reached native verification")
		return nil
	}
	directory := filepath.Join(server.config.Workspace, "work", "legacy")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 2\nslug: legacy\ncodex: {}\ncreation:\n  state: creating\n  initial_goal_sent: false\n  initial_goal_attempted: false\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/legacy/", nil))
	if response.Code != http.StatusOK ||
		!strings.Contains(response.Body.String(), "This session has no shared Codex conversation") ||
		!strings.Contains(response.Body.String(), "dev-session start &lt;short-name&gt;") ||
		!strings.Contains(response.Body.String(), `id="delete-session-open"`) {
		t.Fatalf("legacy page = %d %q", response.Code, response.Body.String())
	}
	for _, control := range []string{`id="session-tab-codex"`, `id="message-form"`, `id="interrupt"`} {
		if strings.Contains(response.Body.String(), control) {
			t.Fatalf("no-thread page advertised conversation authority: %s", control)
		}
	}
	details := httptest.NewRecorder()
	server.Handler().ServeHTTP(details, httptest.NewRequest(http.MethodGet, "/api/sessions/legacy/details", nil))
	var payload struct {
		SessionBackend          string `json:"sessionBackend"`
		Interactive             bool   `json:"interactive"`
		ConversationInteractive bool   `json:"conversationInteractive"`
	}
	if details.Code != http.StatusOK || json.Unmarshal(details.Body.Bytes(), &payload) != nil ||
		payload.SessionBackend != "codex" || payload.Interactive || payload.ConversationInteractive {
		t.Fatalf("legacy details = %d %s", details.Code, details.Body.String())
	}
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/legacy/message", strings.NewReader(`{"text":"must not send","clientMessageId":"11111111-1111-4111-8111-111111111111"}`))
	request.Header.Set("Origin", server.config.BaseURL)
	request.Header.Set("Content-Type", "application/json")
	mutation := httptest.NewRecorder()
	server.Handler().ServeHTTP(mutation, request)
	if mutation.Code != http.StatusNotFound {
		t.Fatalf("no-thread mutation = %d %s", mutation.Code, mutation.Body.String())
	}
	client.mu.Lock()
	sends := client.sendCount
	client.mu.Unlock()
	if sends != 0 || len(server.creations) != 0 {
		t.Fatal("no-thread reads or denied mutation dispatched native creation/input")
	}
	if data, err := os.ReadFile(filepath.Join(directory, "portal.yml")); err != nil || string(data) != manifest {
		t.Fatalf("no-thread requests changed retained manifest: %v", err)
	}
}

func TestWorkflowPageBackendRequiresSupportedCodexManifest(t *testing.T) {
	for _, test := range []struct {
		name, manifest string
		schema         int
		valid          bool
	}{
		{"legacy", "schema: 1\nslug: example\ncodex: {}\n", 1, true},
		{"provider-binding-v3", "schema: 6\nslug: example\ncodex:\n  thread_id: original-root\n  socket_path: /run/codex.sock\n  client_version: 0.172.0\n  binding_schema: 3\n  binding_origin_schema: 1\n", 6, true},
		{"worker-binding-v4", "schema: 7\nslug: example\ncodex:\n  thread_id: original-root\n  socket_path: /run/codex.sock\n  client_version: 0.172.0\n  binding_schema: 4\n  binding_origin_schema: 1\n", 7, true},
		{"archived", "schema: 3\nslug: example\ncodex: {}\narchive_operation_id: " + strings.Repeat("a", 64) + "\nfinalized_at: '2026-11-12T00:00:00Z'\n", 3, true},
		{"zero", "schema: 0\nslug: example\n", 0, false},
		{"unknown", "schema: 99\nslug: example\n", 99, false},
		{"invalid-creating", "schema: 2\nslug: example\ncodex: {}\ncreation:\n  state: ready\n  initial_goal_sent: true\n  initial_goal_attempted: false\n", 2, false},
		{"mixed", "schema: 2\nslug: example\ncodex: {}\ncreation:\n  state: creating\n  initial_goal_sent: false\n  initial_goal_attempted: false\nbackend:\n  kind: pi\n  contract: 1\n  session_incarnation: " + strings.Repeat("a", 64) + "\n", 2, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newTestServer(t)
			server.config.VerifyThread = func(context.Context, string, string) error { return nil }
			root, lifecycle := "work", "active"
			if test.schema == 3 {
				root, lifecycle = "archive", "complete"
			}
			directory := filepath.Join(server.config.Workspace, root, "example")
			if err := os.MkdirAll(directory, 0755); err != nil {
				t.Fatal(err)
			}
			manifest := strings.ReplaceAll(test.manifest, "/run/codex.sock", server.config.CodexSocket)
			if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0644); err != nil {
				t.Fatal(err)
			}
			writeWebTrackingFiles(t, directory, lifecycle)
			summary, err := session.Find(server.config.Workspace, "example")
			if !test.valid {
				if err == nil {
					t.Fatal("owning decoder accepted an invalid or mixed manifest")
				}
				if test.schema == 0 || test.schema == 99 {
					_, _, err = server.workflowPageBackend(&session.Summary{Manifest: session.Manifest{Schema: test.schema, Slug: "example"}})
					if err == nil {
						t.Fatal("absence of Pi state granted unsupported Codex schema")
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			kind, binding, err := server.workflowPageBackend(summary)
			if err != nil || kind != "codex" || binding != nil {
				t.Fatalf("validated Codex classification = %s %#v %v", kind, binding, err)
			}
			if test.schema == 6 || test.schema == 7 {
				for _, path := range []string{"/example/", "/api/sessions/example/details"} {
					response := httptest.NewRecorder()
					server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
					if response.Code != http.StatusOK {
						t.Fatalf("bound session page %s = %d %s", path, response.Code, response.Body.String())
					}
				}
				server.normalizeInteractivity(context.Background(), summary)
				if summary.Interactive || summary.RecoveryReady {
					t.Fatal("page classification granted execution without binding authority")
				}
			}
		})
	}
}

func writeWebRuntimeAuthority(t *testing.T, server *Server, slug string) {
	t.Helper()
	authority := session.RuntimeAuthority{
		Schema: 1, State: "ready", Slug: slug, Workspace: server.config.Workspace,
		TmuxSocket: "/run/dev-workspace-tmux/tmux.sock", TmuxSessionID: "$1",
		TmuxIdentity:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		CodexThreadID: "thread-1", CodexSocketPath: server.config.CodexSocket,
		CodexClientVersion: "0.152.1",
	}
	data, err := json.Marshal(authority)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(server.config.AuthorityDir, slug+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	tmux := filepath.Join(t.TempDir(), "tmux")
	line := strings.Join([]string{
		"$1", slug, "1", slug, server.config.Workspace, slug,
		authority.TmuxSocket, authority.CodexThreadID, authority.CodexSocketPath,
		authority.CodexClientVersion, "%1", authority.TmuxIdentity,
	}, "\t")
	script := "#!/bin/sh\ncase \"$*\" in *pane_current_command*) printf '%s\\n' '%1\t$1\t0\tbash\t/bin/bash';; *) printf '%s\\n' '" + line + "';; esac\n"
	if err := os.WriteFile(tmux, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.Tmux = tmux
	server.config.VerifyThread = func(_ context.Context, threadID, cwd string) error {
		if threadID != authority.CodexThreadID || cwd != filepath.Join(server.config.Workspace, "work", slug) {
			return errors.New("unexpected thread identity")
		}
		return nil
	}
}

func TestNonInteractiveSessionRejectsEventStreams(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\ncreation:\n  state: creating\nrepositories: []\nartifacts: []\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	request := httptest.NewRequest(http.MethodGet, "/codex/conversations/example/events", nil)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "conversation is unavailable") {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
}

func TestTerminalSessionWithoutRuntimeDoesNotRenderMutationControls(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	server.render(response, "session", pageData{
		BaseURL: "https://workspace.example.test",
		Session: &session.Summary{
			Manifest: session.Manifest{Slug: "example", Codex: session.Codex{ThreadID: "thread-1"}},
			Terminal: true,
		},
	})
	body := response.Body.String()
	for _, marker := range []string{`id="pending"`, `id="message-form"`, `id="interrupt"`} {
		if strings.Contains(body, marker) {
			t.Fatalf("noninteractive terminal session rendered %s", marker)
		}
	}
}

func TestSessionPageUsesPersistentSidebarAndSectionPanels(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	server.render(response, "session", pageData{
		BaseURL:           "https://workspace.example.test",
		LifecycleTargetID: strings.Repeat("a", 64),
		Session: &session.Summary{Manifest: session.Manifest{
			Schema: 1, Slug: "example", Codex: session.Codex{ThreadID: "thread-1"},
			Artifacts: []session.Artifact{{Label: "Report", Path: "report.md"}},
		}},
		Artifacts: []session.Artifact{
			{Label: "Plan", Path: "plan.md"},
			{Label: "State", Path: "state.md"},
			{Label: "Report", Path: "report.md"},
		},
	})
	body := response.Body.String()
	for _, marker := range []string{
		`class="workspace-sidebar"`, `aria-orientation="vertical"`, `class="session-tabs"`, `href="#codex"`, `data-session-tab="codex"`,
		`aria-label="Workspace menu"`, `popovertarget="sidebar-menu"`, `popover="auto"`,
		`href="/operations" autofocus`, `class="sidebar-home"`, `<h1>example</h1>`,
		`data-lifecycle-target-id="` + strings.Repeat("a", 64) + `"`,
		`href="#handoff"`, `data-session-tab="handoff"`,
		`href="#repositories"`, `data-session-tab="repositories"`,
		`href="#resources"`, `data-session-tab="resources"`,
		`data-resource-tab="clusters"`, `data-resource-tab="reservations"`, `data-resource-tab="services"`,
		`id="codex" class="tab-panel chat-panel active"`, `href="#files"`,
		`data-session-tab="files"`, `id="session-files"`, `id="files-refresh"`,
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("session page lacks %s", marker)
		}
	}
	for _, marker := range []string{`data-artifact-path=`, `id="artifact-preview"`, `data-session-tab="plan"`, `data-session-tab="state"`, `id="plan"`, `id="state"`} {
		if strings.Contains(body, marker) {
			t.Fatalf("session page retained separate tracking tab %s", marker)
		}
	}
	stylesheet, err := assets.ReadFile("static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{
		"grid-template-columns: minmax(0, 1fr)", ".message { min-width: 0; max-width: 100%",
		".table-scroll { max-width: 100%; overflow-x: auto; }", ".message.markdown table",
		".document table", ".message details > summary",
	} {
		if !strings.Contains(string(stylesheet), marker) {
			t.Fatalf("transcript styling does not contain %q", marker)
		}
	}
	if strings.Contains(string(stylesheet), ".message.markdown { white-space: normal; overflow") {
		t.Fatal("Markdown messages still create overflow containers")
	}
	for _, oldLayout := range []string{"session-layout", "chat-column", "workspace-column"} {
		if strings.Contains(body, oldLayout) {
			t.Fatalf("session page still contains %q", oldLayout)
		}
	}
}

func TestDirectTeamStatusProvidesControls(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	server.render(response, "session", pageData{
		BaseURL:   server.config.BaseURL,
		Session:   &session.Summary{Manifest: session.Manifest{Schema: 1, Slug: "example", Codex: session.Codex{ThreadID: "thread-1"}}, Interactive: true},
		TeamRoles: teamRoles(teamruntime.Presets()),
	})
	body := response.Body.String()
	for _, marker := range []string{
		`id="session-tab-team"`, `id="team-member-status"`, `Independent conversations`, `<code>lead</code>`,
		`data-direct-team-form`, `Start from a preset`, `Add member`,
		`class="member-selector"><span>Member</span><select id="codex-member"`,
		`<option value="architect">Architect</option>`, `<option value="reviewer">Reviewer</option>`,
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("direct team page omitted %q: %q", marker, body)
		}
	}
	teamStart := strings.Index(body, `<section id="team"`)
	teamEnd := strings.Index(body, `<section id="repositories"`)
	if teamStart < 0 || teamEnd < teamStart {
		t.Fatalf("direct team section is malformed: %q", body)
	}
	if !strings.Contains(body[teamStart:teamEnd], "<button") || !strings.Contains(body[teamStart:teamEnd], "<form") {
		t.Fatalf("direct team status omitted its controls: %q", body[teamStart:teamEnd])
	}
	response = httptest.NewRecorder()
	server.render(response, "session", pageData{
		BaseURL:      server.config.BaseURL,
		Session:      &session.Summary{Manifest: session.Manifest{Schema: 1, Slug: "example", Codex: session.Codex{ThreadID: "thread-1"}}, Interactive: true},
		DirectTeam:   &teamruntime.Roster{Members: []teamruntime.Member{{Address: "implementer0", State: "ready", Thread: "member-thread"}}},
		ReadyMembers: []teamruntime.Member{{Address: "implementer0", State: "ready", Thread: "member-thread"}},
	})
	body = response.Body.String()
	teamStart = strings.Index(body, `<section id="team"`)
	teamEnd = strings.Index(body, `<section id="repositories"`)
	if teamStart < 0 || teamEnd < teamStart {
		t.Fatalf("direct team section is malformed: %q", body)
	}
	if !strings.Contains(body, `<option value="implementer0"`) {
		t.Fatal("Codex member selector omits the ready member")
	}
	if strings.Contains(body[teamStart:teamEnd], `data-action="assign"`) || strings.Contains(body[teamStart:teamEnd], `Assign work`) {
		t.Fatal("team tab still renders the assignment form")
	}
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{`directTeamRequest`, `data-direct-team-form`, `data-team-remove`, `data-team-retry`, `data-team-settings`} {
		if !strings.Contains(string(javascript), marker) {
			t.Fatalf("direct team controls do not handle %q", marker)
		}
	}
	// Pi uses the shared form handler. The Codex DOM above must still omit
	// assignments, and the retired assignment storage must remain absent.
	for _, marker := range []string{`direct-team-assignment:`, `assignmentStorage`} {
		if strings.Contains(string(javascript), marker) {
			t.Fatalf("browser client still contains the assignment form path %q", marker)
		}
	}
}

func TestDirectTeamStatusShowsSavedMemberAccess(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	server.render(response, "session", pageData{
		BaseURL:             server.config.BaseURL,
		TeamExecutionAccess: "full_access",
		Session:             &session.Summary{Manifest: session.Manifest{Schema: 1, Slug: "example", Codex: session.Codex{ThreadID: "thread-1"}}, Interactive: true},
		DirectTeam: &teamruntime.Roster{Members: []teamruntime.Member{
			{Address: "architect0", State: "ready", Access: "workspace_write", Model: "model-1", Effort: "high"},
			{Address: "reviewer0", State: "ready", Access: "read_only", Model: "model-1", Effort: "high"},
			{Address: "legacy0", State: "ready", Model: "model-1", Effort: "high"},
		}},
	})
	body := response.Body.String()
	for _, marker := range []string{`Full access for every member.`, `Saved:`, `<code>architect0</code>`, `Workspace write`, `<code>reviewer0</code>`, `Read only`, `<code>legacy0</code>`, `Access unrecorded`} {
		if !strings.Contains(body, marker) {
			t.Fatalf("direct team page omitted %q", marker)
		}
	}
}

func TestTeamHTTPAssignmentUsesLeadSender(t *testing.T) {
	server := newTestServer(t)
	defer server.Close()
	prepareInteractiveConversation(t, server, "example")
	server.config.Codex = workspacecodex.NewWithOptions(server.config.CodexSocket, server.config.Workspace,
		codex.ClientOptions{SubmissionLedgerPath: filepath.Join(t.TempDir(), "team-attempts.json")})
	store, err := teamruntime.NewStore(server.config.UserStateRoot, server.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "example", "thread-1", true, func(*teamruntime.Roster) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		from    string
		code    int
		message string
	}{
		{name: "spoofed member", from: `,"from":"implementer0"`, code: http.StatusBadRequest, message: "The portal can only assign work as lead."},
		{name: "omitted sender", code: http.StatusConflict, message: "team member is unavailable"},
		{name: "explicit lead", from: `,"from":"lead"`, code: http.StatusConflict, message: "team member is unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := `{"action":"assign","to":"missing0","message":"work","messageId":"0123456789abcdef0123456789abcdef"` + test.from + `}`
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/api/sessions/example/team", strings.NewReader(body))
			request.Header.Set("Origin", server.config.BaseURL)
			server.Handler().ServeHTTP(response, request)
			if response.Code != test.code || !strings.Contains(response.Body.String(), test.message) {
				t.Fatalf("assignment response = %d %q, want %d and %q", response.Code, response.Body.String(), test.code, test.message)
			}
		})
	}
}

func TestNewSessionShowsConcretePresetLeadSettings(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	data := pageData{
		BaseURL: "https://workspace.example.test", CreationDate: "2026-09-22",
		AgentTeams: &agentTeamsPage{Managed: true, DefaultTeam: "delegated", CatalogDigest: strings.Repeat("a", 64),
			Teams: []agentTeamRow{{Name: "delegated", Label: "Full team", Description: "Separate design and review",
				MemberCount: 4, RoleSummary: "1 lead, 1 architect, 1 implementer, 1 reviewer", LeadModel: "gpt-6-sol", LeadEffort: "high"},
				{Name: "solo", Label: "Solo", MemberCount: 1, RoleSummary: "1 lead", LeadModel: "model-solo", LeadEffort: "high"},
				{Name: "lead_designed", Label: "Lead-designed team", MemberCount: 3, RoleSummary: "1 lead, 1 implementer, 1 reviewer", LeadModel: "model-lead", LeadEffort: "xhigh"}}},
	}
	server.render(response, "index", data)
	body := response.Body.String()
	for _, marker := range []string{`Full team (4): 1 lead, 1 architect, 1 implementer, 1 reviewer</option>`,
		`Solo (1): 1 lead</option>`, `Lead-designed team (3): 1 lead, 1 implementer, 1 reviewer</option>`,
		`data-roles="1 lead, 1 architect, 1 implementer, 1 reviewer"`,
		`data-lead-model="gpt-6-sol"`, `data-lead-effort="high"`, `<span data-creation-model-label>Lead model</span><select name="model" data-model-select required><option value="gpt-6-sol" selected>gpt-6-sol</option>`,
		`<span data-creation-effort-label>Lead reasoning effort</span><select name="effort" data-effort-select required><option value="high" selected>high</option>`, `data-cli-command`, `The CLI asks for the initial request on stdin.`} {
		if !strings.Contains(body, marker) {
			t.Fatalf("new session omitted %q", marker)
		}
	}
	if strings.Contains(body, `Selected team default`) || strings.Contains(body, `Configured default`) {
		t.Fatal("new session still exposes an ambiguous lead override")
	}
	data.Session = &session.Summary{Manifest: session.Manifest{Slug: "example"}, Interactive: true}
	response = httptest.NewRecorder()
	server.render(response, "session", data)
	for _, marker := range []string{`Full team (4): 1 lead, 1 architect, 1 implementer, 1 reviewer</option>`,
		`Solo (1): 1 lead</option>`, `Lead-designed team (3): 1 lead, 1 implementer, 1 reviewer</option>`} {
		if !strings.Contains(response.Body.String(), marker) {
			t.Fatalf("plan-to-new-session dialog omitted %q", marker)
		}
	}
}

func TestBrowserClientShipsMessageAndLifecycleInteractions(t *testing.T) {
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{
		"shouldSubmitMessage(event)", "event.shiftKey", "event.isComposing", "form.requestSubmit()",
		"await beforeRequestInputAction(snoozeAutoResolution)",
		"entry.html", "archive-session", "revive-session", "artifactPreview", "controlCluster", "fork-dialog",
		"data-cluster-service-tab", "data-reveal-secret", "index-status",
		"const signature = JSON.stringify([entries,", "client.operation().then(async (operation)",
		"dialog.showModal()", `lifecycleKind === "revive" && (needsOptions || lastLifecycleOperation.code === "target_changed")`,
		`openLifecycleConfirmation("delete")`, "confirmationForLifecycle",
		"void retryRevive(lifecycleRetry)", "indexStatusFreshForPage", "setTimeout(refreshIndexProgress, Math.max(refreshPolicy.indexProgressMs,",
		"renderIndexOperations(payload.operations)", "indexNavigationPending = true",
		`timedProgress(progress, "Preparing session")`, `operation")}/retry`, "fork-progress",
	} {
		if !strings.Contains(string(javascript), marker) {
			t.Fatalf("browser client does not contain %q", marker)
		}
	}
	if strings.Contains(string(javascript), "if (pendingLifecycle) {\n    client.operation()") {
		t.Fatal("browser reload still hides lifecycle operations that precede their journal")
	}
	if strings.Contains(string(javascript), "client.operation().then((operation) => {\n    if (operation.state === \"complete\")") {
		t.Fatal("a completed lifecycle operation still redirects on every page load")
	}
}

func TestCreationAndMemberReasoningSelectorsRequireExplicitValues(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n" +
		"  socket_path: /run/dev-workspace-codex/app-server.sock\n  client_version: 0.152.1\n" +
		"creation:\n  state: ready\n  initial_goal_sent: true\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	writeWebRuntimeAuthority(t, server, "example")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/example/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	body := response.Body.String()
	if count := strings.Count(body, `data-effort-select`); count != 5 {
		t.Fatalf("reasoning effort selects = %d", count)
	}
	if !strings.Contains(body, `name="effort" data-effort-select required`) {
		t.Fatal("creation and member settings do not require an explicit effort")
	}
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(javascript),
		`const existingSettings = modelSelect.dataset.existingSettings === "true"`) ||
		!strings.Contains(string(javascript), `if (!newSession && !existingSettings && !effortSelect.required)`) {
		t.Fatal("existing-thread settings still offer unsupported automatic reasoning")
	}
}

func TestSessionPageGroupsClusterServicesAndRepositoryRevisionState(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	server.render(response, "session", pageData{
		Session: &session.Summary{Manifest: session.Manifest{Slug: "example"}, Interactive: true},
		Repositories: []repository.Status{{
			Name: "workspace", GitHub: "example/workspace", Branch: "feature", DefaultBranch: "master",
			Origin: &repository.Origin{Provider: "github", Repository: "example/workspace", Label: "GitHub", URL: "https://github.com/example/workspace"},
			OriginLinks: &repository.OriginLinks{
				RepositoryURL: "https://github.com/example/workspace",
				CompareURL:    "https://github.com/example/workspace/compare/master...feature",
			},
			LocalHeadSHA: strings.Repeat("a", 40), RemoteHeadSHA: strings.Repeat("b", 40),
			PushStatus: repository.PushStatusDivergent,
			Runs: []repository.Run{
				{WorkflowName: "queued workflow", Status: "queued", HeadSHA: strings.Repeat("a", 40), URL: "https://example.test/queued"},
				{WorkflowName: "running workflow", Status: "in_progress", HeadSHA: strings.Repeat("a", 40), URL: "https://example.test/running"},
			},
		}},
		Clusters: []cluster.Status{{
			Kind: "alpha", Label: "Alpha", State: "running", Ready: true,
			Services: []cluster.Service{{
				Label: "Web UI", URL: "https://webui.example.test/",
				Accounts: []cluster.Account{{Label: "Administrator", Fields: []cluster.Field{
					{Label: "Login", Value: "admin"},
					{Label: "Password", Value: "secret", Secret: true},
				}}},
			}},
			Commands: []cluster.Command{{Label: "node1", Value: "ssh node1"}},
		}},
	})
	body := response.Body.String()
	for _, marker := range []string{
		"Local HEAD", "GitHub HEAD", "Diverged",
		`href="https://github.com/example/workspace" target="_blank" rel="noreferrer">Origin ↗</a>`,
		`href="https://github.com/example/workspace/compare/master...feature" target="_blank" rel="noreferrer" aria-label="Compare on GitHub">Compare ↗</a>`,
		`data-cluster-service-tab="0"`,
		`data-cluster-service-panel="0"`, `<div class="service-link"><span>Link</span>`,
		`href="https://webui.example.test/" target="_blank" rel="noreferrer">https://webui.example.test/</a>`, "Administrator",
		`type="password"`, `data-reveal-secret`, "Connect", `class="cluster-toolbar"`, `data-cluster-action="release"`,
		`class="run-state queued" title="Status: queued">queued</span>queued workflow`,
		`class="run-state in_progress" title="Status: in_progress">in progress</span>running workflow`,
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("session page lacks %q: %s", marker, body)
		}
	}
}

func TestSessionRepositoryActionsStayOutsideClosedLocalHistory(t *testing.T) {
	for _, archived := range []bool{false, true} {
		t.Run(fmt.Sprintf("archived=%t", archived), func(t *testing.T) {
			server := newTestServer(t)
			response := httptest.NewRecorder()
			server.render(response, "session", pageData{
				Session:      &session.Summary{Manifest: session.Manifest{Slug: "example"}, Archived: archived},
				Repositories: []repository.Status{{ReviewID: repository.ReviewID("project"), Name: "project", Branch: "feature"}},
			})
			body := response.Body.String()
			start := strings.Index(body, `<article class="panel repo-card"`)
			if start < 0 {
				t.Fatalf("repository card missing: %s", body)
			}
			card := body[start:]
			end := strings.Index(card, "</article>")
			if end < 0 {
				t.Fatal("repository card did not close")
			}
			card = card[:end]
			disclosure := strings.Index(card, `<details class="repository-history">`)
			actions := strings.Index(card, `class="repository-review-actions"`)
			if disclosure < 0 || actions < 0 || actions > disclosure ||
				!strings.Contains(card[disclosure:], `<summary>Local commits <span class="repository-history-summary muted" data-repository-history-summary>Loading totals…</span></summary>`) ||
				!strings.Contains(card[disclosure:], "data-repository-commits") {
				t.Fatalf("closed history/action structure is wrong: %s", card)
			}
			for _, selector := range []string{"data-review-branch", "data-review-refresh"} {
				if position := strings.Index(card, selector); position < actions || position > disclosure {
					t.Fatalf("%s is inside history: %s", selector, card)
				}
			}
			for _, selector := range []string{`data-review-worktree="staged"`, `data-review-worktree="unstaged"`} {
				position := strings.Index(card, selector)
				if archived && position >= 0 || !archived && (position < actions || position > disclosure) {
					t.Fatalf("working action %s has wrong visibility: %s", selector, card)
				}
			}
			if position := strings.Index(card, "repository-head-change"); position < actions || position > disclosure {
				t.Fatalf("head notice is hidden with history: %s", card)
			}
		})
	}
}

func TestForkSessionInvokesUnifiedDevSessionCommand(t *testing.T) {
	server := newTestServer(t)
	defer server.Close()
	prepareInteractiveConversation(t, server, "source")
	server.config.Codex = &browserContractCodex{transcript: codex.Transcript{ThreadID: "thread-1", Model: "model-1", ReasoningEffort: "high"}}
	directory := t.TempDir()
	arguments := filepath.Join(directory, "arguments")
	helper := filepath.Join(directory, "dev-session")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGUMENTS\"\nprintf '{\"slug\":\"2026-09-04-forked\"}\\n'\n"
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARGUMENTS", arguments)
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/source/fork", strings.NewReader(
		`{"name":"forked","creationDate":"2026-09-04"}`,
	))
	response := httptest.NewRecorder()
	server.forkSession(response, request, &session.Summary{Manifest: session.Manifest{Slug: "source"}})
	if response.Code != http.StatusAccepted {
		t.Fatalf("status/body = %d %q", response.Code, response.Body.String())
	}
	awaitCreation(t, server, "2026-09-04-forked")
	data, err := os.ReadFile(arguments)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(strings.Fields(string(data)), " ")
	if !strings.Contains(joined, "fork source 2026-09-04-forked --as-is --json") {
		t.Fatalf("fork arguments = %q", joined)
	}
}

func TestCloseCancelsAndDrainsArchiveOperations(t *testing.T) {
	server := newTestServer(t)
	slug := "2026-09-05-shutdown"
	tracking := filepath.Join(server.config.Workspace, "work", slug)
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "complete")
	if err := os.WriteFile(
		filepath.Join(tracking, "portal.yml"),
		[]byte("schema: 1\nslug: "+slug+"\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	devSession := filepath.Join(t.TempDir(), "dev-session")
	started := filepath.Join(t.TempDir(), "started")
	script := "#!/bin/sh\nprintf started > \"$STARTED\"\nsleep 30\n"
	if err := os.WriteFile(devSession, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARTED", started)
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, devSession)
	summary, err := session.Find(server.config.Workspace, slug)
	if err != nil {
		t.Fatal(err)
	}
	targetID, err := lifecycleTargetIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.startArchive(response, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
			`{"mode":"complete","targetId":%q}`, targetID,
		)),
	), summary)
	if response.Code != http.StatusAccepted {
		t.Fatalf("archive start status/body = %d %q", response.Code, response.Body.String())
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			server.operationMu.Lock()
			operation := server.operations[slug]
			server.operationMu.Unlock()
			t.Fatalf("archive helper did not start: %#v", operation)
		}
		time.Sleep(10 * time.Millisecond)
	}
	closed := make(chan struct{})
	go func() {
		server.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("server shutdown did not drain the canceled archive operation")
	}
	server.operationMu.Lock()
	operation := server.operations["2026-09-05-shutdown"]
	server.operationMu.Unlock()
	if operation.State != "failed" || !strings.Contains(operation.Error, context.Canceled.Error()) {
		t.Fatalf("archive operation after shutdown = %#v", operation)
	}
	retry := httptest.NewRecorder()
	server.startArchive(retry, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
			`{"mode":"complete","targetId":%q}`, targetID,
		)),
	), summary)
	if retry.Code != http.StatusServiceUnavailable {
		t.Fatalf("archive start during shutdown status/body = %d %q", retry.Code, retry.Body.String())
	}
}

func TestLifecycleOperationDoesNotRemainRunningWhenFinalPersistenceFails(t *testing.T) {
	server := newTestServer(t)
	slug := "2026-09-05-final-persistence"
	tracking := filepath.Join(server.config.Workspace, "work", slug)
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "complete")
	if err := os.WriteFile(
		filepath.Join(tracking, "portal.yml"), []byte("schema: 1\nslug: "+slug+"\n"), 0o644,
	); err != nil {
		t.Fatal(err)
	}
	started := filepath.Join(t.TempDir(), "started")
	release := filepath.Join(t.TempDir(), "release")
	helper := filepath.Join(t.TempDir(), "dev-session")
	script := `#!/bin/sh
: > "$STARTED"
while [ ! -e "$RELEASE" ]; do sleep 0.01; done
exit 19
`
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARTED", started)
	t.Setenv("RELEASE", release)
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	summary, err := session.Find(server.config.Workspace, slug)
	if err != nil {
		t.Fatal(err)
	}
	targetID, err := lifecycleTargetIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.startArchive(response, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
			`{"mode":"complete","targetId":%q}`, targetID,
		)),
	), summary)
	if response.Code != http.StatusAccepted {
		t.Fatalf("archive start status/body = %d %q", response.Code, response.Body.String())
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("lifecycle helper did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	blockedDirectory := server.operationStore.directory + ".blocked"
	if err := os.Rename(server.operationStore.directory, blockedDirectory); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(server.operationStore.directory, []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Remove(server.operationStore.directory)
		_ = os.Rename(blockedDirectory, server.operationStore.directory)
	}()
	if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	operation := waitLifecycleOperation(t, server, slug)
	if operation.State != "failed" || operation.Phase != "starting" ||
		!strings.Contains(operation.Error, "could not save its final status") {
		t.Fatalf("operation after final persistence failure = %#v", operation)
	}
}

func TestLifecycleStatusReportsDurablePhaseAndRetainsFailure(t *testing.T) {
	server := newTestServer(t)
	root := filepath.Join(server.config.Workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(
		`{"schema":2,"slug":"example","workspace":%q,"phase":"clusters_released","mode":"complete","operation_id":%q}`,
		server.config.Workspace, strings.Repeat("a", 64),
	)
	if err := os.WriteFile(filepath.Join(root, "example.archive.json"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := server.lifecycleOperationForSlug("example"); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.lifecycleStatus(response, "example")
	var operation lifecycleOperation
	if err := json.Unmarshal(response.Body.Bytes(), &operation); err != nil {
		t.Fatal(err)
	}
	if operation.Kind != "archive" || operation.State != "paused" ||
		operation.Phase != "clusters_released" || operation.StartedAt == "" || operation.UpdatedAt == "" {
		t.Fatalf("durable lifecycle status = %#v", operation)
	}

	server.operationMu.Lock()
	failed := lifecycleOperation{
		Slug: "example", Kind: "archive", State: "failed", Phase: operation.Phase,
		StartedAt: operation.StartedAt, UpdatedAt: operation.UpdatedAt,
		Error: "helper failed", Redirect: "/", ReceiptID: operation.ReceiptID,
		Options: lifecycleOperationOptions{
			Mode: "complete", JournalID: strings.Repeat("a", 64), JournalExpected: true,
		},
	}
	if err := server.replaceLifecycleOperationLocked("example", failed); err != nil {
		t.Fatal(err)
	}
	server.operationMu.Unlock()
	response = httptest.NewRecorder()
	server.lifecycleStatus(response, "example")
	if err := json.Unmarshal(response.Body.Bytes(), &operation); err != nil {
		t.Fatal(err)
	}
	if operation.State != "failed" || operation.Phase != "clusters_released" ||
		operation.Error != "helper failed" {
		t.Fatalf("failed lifecycle status = %#v", operation)
	}
}

func TestJournalOnlyDeletionRemainsVisibleAndRetryable(t *testing.T) {
	server := newTestServer(t)
	root := filepath.Join(server.config.Workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(
		`{"schema":1,"slug":"example","workspace":%q,"phase":"tracking_preserved","force":false,"operation_id":%q}`,
		server.config.Workspace, strings.Repeat("a", 64),
	)
	if err := os.WriteFile(filepath.Join(root, "example.removal.json"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	index := httptest.NewRecorder()
	handler.ServeHTTP(index, httptest.NewRequest(http.MethodGet, "/", nil))
	if index.Code != http.StatusOK || !strings.Contains(index.Body.String(), `href="/example/"`) {
		t.Fatalf("journal-only index = %d %q", index.Code, index.Body.String())
	}

	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/example/", nil))
	if page.Code != http.StatusOK ||
		!strings.Contains(page.Body.String(), "Deletion recovery") ||
		!strings.Contains(page.Body.String(), `data-pending-lifecycle="delete"`) ||
		!strings.Contains(page.Body.String(), `id="delete-session-dialog"`) {
		t.Fatalf("journal-only operation page = %d %q", page.Code, page.Body.String())
	}
}

func TestWorkflowLookupErrorDoesNotClaimThereAreNoRuns(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	server.render(response, "session", pageData{
		Session: &session.Summary{Manifest: session.Manifest{Slug: "example"}},
		Repositories: []repository.Status{{
			Name: "workspace", PushStatus: repository.PushStatusExactlyPushed,
			Origin:      &repository.Origin{Provider: "github", Repository: "example/workspace", Label: "GitHub", URL: "https://github.com/example/workspace"},
			OriginError: "request timed out", GitHubError: "request timed out",
		}},
	})
	body := response.Body.String()
	if !strings.Contains(body, "GitHub: request timed out") ||
		strings.Contains(body, "No workflow runs for this revision") {
		t.Fatalf("workflow error rendering = %q", body)
	}
}

func TestStoppedCompleteAndArchivedSessionsKeepVerifiedReadOnlyTranscripts(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		root      string
		lifecycle string
		finalized bool
	}{{"stopped", "work", "active", false}, {"complete", "work", "complete", false}, {"archived", "archive", "complete", true}} {
		t.Run(testCase.name, func(t *testing.T) {
			server := newTestServer(t)
			directory := filepath.Join(server.config.Workspace, testCase.root, "example")
			if err := os.MkdirAll(directory, 0o755); err != nil {
				t.Fatal(err)
			}
			manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n" +
				"  socket_path: /run/dev-workspace-codex/app-server.sock\n  client_version: 0.152.1\n" +
				"creation:\n  state: ready\n  initial_goal_sent: true\nrepositories: []\nartifacts: []\n"
			if testCase.finalized {
				manifest += "finalized_at: '2026-09-03T12:00:00Z'\n"
			}
			if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			writeWebTrackingFiles(t, directory, testCase.lifecycle)
			expectedCwd := filepath.Join(server.config.Workspace, "work", "example")
			server.config.VerifyThread = func(_ context.Context, threadID, cwd string) error {
				if threadID != "thread-1" || cwd != expectedCwd {
					return errors.New("wrong thread identity")
				}
				return nil
			}
			server.config.Codex = &browserContractCodex{
				transcript: codex.Transcript{ThreadID: "thread-1", Status: "idle", Entries: []codex.TranscriptEntry{{
					Kind: "agentMessage", Text: "# Persisted answer\n\n| Item | State |\n| --- | --- |\n| Portal | Ready |\n\n<script>alert(1)</script>",
				}}},
			}

			page := httptest.NewRecorder()
			server.Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/example/", nil))
			if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Loading conversation") {
				t.Fatalf("page status/body = %d %q", page.Code, page.Body.String())
			}
			for _, control := range []string{`id="pending"`, `id="message-form"`, `id="interrupt"`} {
				if strings.Contains(page.Body.String(), control) == testCase.finalized {
					t.Fatalf("recovery/archived page has wrong visibility for %s", control)
				}
			}
			if !testCase.finalized && !strings.Contains(page.Body.String(), `id="message-send" type="submit" disabled`) {
				t.Fatal("stopped session enabled Send before recovery")
			}

			api := httptest.NewRecorder()
			server.Handler().ServeHTTP(api, httptest.NewRequest(http.MethodGet, "/codex/conversations/example/thread", nil))
			if api.Code != http.StatusOK || !strings.Contains(api.Body.String(), "Persisted answer") {
				t.Fatalf("thread status/body = %d %q", api.Code, api.Body.String())
			}
			var transcript codex.Transcript
			if err := json.Unmarshal(api.Body.Bytes(), &transcript); err != nil {
				t.Fatal(err)
			}
			if len(transcript.Entries) != 1 || !strings.Contains(transcript.Entries[0].HTML, "<h1>Persisted answer</h1>") ||
				!strings.Contains(transcript.Entries[0].HTML, "<table>") ||
				strings.Contains(transcript.Entries[0].HTML, "<script") {
				t.Fatalf("sanitized transcript Markdown = %#v", transcript.Entries)
			}
			for _, operation := range []string{"pending", "queue"} {
				response := httptest.NewRecorder()
				server.Handler().ServeHTTP(response, httptest.NewRequest(
					http.MethodGet, "/codex/conversations/example/"+operation, nil,
				))
				if response.Code != http.StatusForbidden {
					t.Fatalf("passive GET %s = %d: %s", operation, response.Code, response.Body.String())
				}
			}
			snapshot := httptest.NewRecorder()
			server.Handler().ServeHTTP(snapshot, httptest.NewRequest(
				http.MethodGet, "/codex/conversations/example/snapshot", nil,
			))
			if snapshot.Code != http.StatusNotFound {
				t.Fatalf("passive snapshot = %d: %s", snapshot.Code, snapshot.Body.String())
			}
		})
	}
}

func TestServerCloseEndsActiveConversationEventStreams(t *testing.T) {
	server := newTestServer(t)
	prepareInteractiveConversation(t, server, "example")
	events := make(chan struct{})
	subscribed := make(chan struct{}, 1)
	server.config.Codex = &browserContractCodex{events: events, subscribed: subscribed}
	done := make(chan struct{})
	go func() {
		server.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(
			http.MethodGet, "/codex/conversations/example/events", nil,
		))
		close(done)
	}()
	select {
	case <-subscribed:
	case <-time.After(2 * time.Second):
		t.Fatal("conversation event stream did not subscribe")
	}
	server.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("conversation event stream remained open after server close")
	}
}

func TestTerminalUnarchivedSessionRemainsInteractive(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n" +
		"  socket_path: /run/dev-workspace-codex/app-server.sock\n  client_version: 0.152.1\n" +
		"creation:\n  state: ready\n  initial_goal_sent: true\nrepositories: []\nartifacts: []\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "complete")
	writeWebRuntimeAuthority(t, server, "example")

	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/example/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status/body = %d %q", response.Code, response.Body.String())
	}
	body := response.Body.String()
	for _, control := range []string{`id="message-form"`, `id="fork-open"`, "Complete · open"} {
		if !strings.Contains(body, control) {
			t.Fatalf("terminal open session is missing %s", control)
		}
	}
}

func TestArchiveRequiresAnExplicitMode(t *testing.T) {
	server := newTestServer(t)
	summary := &session.Summary{
		Manifest:  session.Manifest{Slug: "2026-09-07-example"},
		Lifecycle: "complete",
	}
	for _, body := range []string{`{}`, `{"mode":"invalid"}`} {
		response := httptest.NewRecorder()
		server.startArchive(response, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), summary)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("archive request %s returned %d %q", body, response.Code, response.Body.String())
		}
	}
	server.operationMu.Lock()
	defer server.operationMu.Unlock()
	if len(server.operations) != 0 {
		t.Fatalf("archive without a valid mode started operations: %#v", server.operations)
	}
}

func TestCreatingAuthorityNeverGrantsControls(t *testing.T) {
	for _, authorityState := range []string{"creating", "ready"} {
		t.Run(authorityState, func(t *testing.T) {
			server := newTestServer(t)
			directory := filepath.Join(server.config.Workspace, "work", "example")
			if err := os.MkdirAll(directory, 0o755); err != nil {
				t.Fatal(err)
			}
			manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n  socket_path: /run/dev-workspace-codex/app-server.sock\n  client_version: 0.152.1\n" +
				"creation:\n  state: creating\n  initial_goal_sent: false\n  goal_sha256: " + strings.Repeat("a", 64) + "\n"
			if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			writeWebTrackingFiles(t, directory, "active")
			writeWebRuntimeAuthority(t, server, "example")
			authorityPath := filepath.Join(server.config.AuthorityDir, "example.json")
			var authority session.RuntimeAuthority
			data, _ := os.ReadFile(authorityPath)
			if err := json.Unmarshal(data, &authority); err != nil {
				t.Fatal(err)
			}
			authority.State = authorityState
			data, _ = json.Marshal(authority)
			if err := os.WriteFile(authorityPath, data, 0o600); err != nil {
				t.Fatal(err)
			}

			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/example/", nil))
			if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `id="message-form"`) {
				t.Fatalf("creating page = %d %q", response.Code, response.Body.String())
			}
		})
	}
}

func TestPersistedThreadWithWrongCwdIsNotReadable(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n  socket_path: /run/dev-workspace-codex/app-server.sock\n  client_version: 0.152.1\ncreation:\n  state: ready\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	server.config.VerifyThread = func(context.Context, string, string) error { return errors.New("wrong cwd") }
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/codex/conversations/example/thread", nil))
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "conversation is unavailable") {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
}

func TestBrowserClientIncludesFreeFormOtherInput(t *testing.T) {
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"question.isOther", `input.value = "__other__"`, "None of the above"} {
		if !strings.Contains(string(javascript), marker) {
			t.Fatalf("browser client does not contain %q", marker)
		}
	}
}

func TestSessionDeletionCanClearBrowserStateBeforeTranscriptLoads(t *testing.T) {
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	template, err := assets.ReadFile("templates/session.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(javascript), `let currentThreadId = body.dataset.threadId || "";`) {
		t.Fatal("browser client does not initialize deletion identity from the rendered session")
	}
	if !strings.Contains(string(template), `data-thread-id="{{if .SelectedThreadID}}{{.SelectedThreadID}}{{else}}{{.Session.Codex.ThreadID}}{{end}}"`) {
		t.Fatal("session page does not render the persisted thread identity")
	}
}

func TestReconcilesDeveloperInstructionsForActiveManifestThreads(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n" +
		"creation:\n  state: ready\n  initial_goal_sent: true\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	broken := filepath.Join(server.config.Workspace, "work", "broken")
	if err := os.MkdirAll(broken, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, "portal.yml"), []byte("not: [yaml"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, broken, "active")
	controller := &instructionReconcilingCodex{browserContractCodex: &browserContractCodex{}}
	server.config.Codex = controller
	server.operationWG.Add(1)
	server.reconcileThreadInstructions()
	if len(controller.threadIDs) != 1 || controller.threadIDs[0] != "thread-1" {
		t.Fatalf("reconciled instruction threads = %#v", controller.threadIDs)
	}
	if len(controller.policies) != 1 || controller.policies[0] != workspacecodex.LeadThreadPolicy("example", server.config.Workspace, "") {
		t.Fatalf("reconciled lead policies = %#v", controller.policies)
	}
	if controller.deadlines != 1 {
		t.Fatalf("reconciliation attempts with deadline = %d", controller.deadlines)
	}
}

func TestRetriesDeveloperInstructionReconciliation(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n" +
		"creation:\n  state: ready\n  initial_goal_sent: true\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	controller := &instructionReconcilingCodex{
		browserContractCodex: &browserContractCodex{}, failures: 1,
		afterFailure: func() {
			updated := strings.Replace(manifest, "thread-1", "thread-2", 1)
			if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(updated), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}
	server.config.Codex = controller
	server.operationWG.Add(1)
	server.reconcileThreadInstructions()
	if len(controller.threadIDs) != 2 || controller.threadIDs[0] != "thread-1" ||
		controller.threadIDs[1] != "thread-2" || controller.deadlines != 2 {
		t.Fatalf("instruction reconciliation attempts = %#v", controller.threadIDs)
	}
}

type instructionReconcilingCodex struct {
	*browserContractCodex
	threadIDs    []string
	policies     []codex.ThreadPolicy
	failures     int
	failureErr   error
	deadlines    int
	afterFailure func()
}

func (client *instructionReconcilingCodex) ReconcileThreadInstructionsWithPolicy(
	ctx context.Context, threadID string, policy codex.ThreadPolicy,
) error {
	client.threadIDs = append(client.threadIDs, threadID)
	client.policies = append(client.policies, policy)
	if _, ok := ctx.Deadline(); ok {
		client.deadlines++
	}
	if client.failures > 0 {
		client.failures--
		if client.afterFailure != nil {
			client.afterFailure()
		}
		if client.failureErr != nil {
			return client.failureErr
		}
		return errors.New("temporary reconciliation failure")
	}
	return nil
}

type browserContractCodex struct {
	mu                     sync.Mutex
	message                string
	messageID              string
	acknowledged           []string
	acknowledgementEntered chan<- struct{}
	acknowledgementRelease <-chan struct{}
	retryEntered           chan<- struct{}
	actionContext          string
	sendCount              int
	sendRetryCount         int
	sendErr                error
	queued                 string
	queueDeleted           string
	queueStarted           string
	settings               codex.ThreadSettings
	settingsErr            error
	interrupt              bool
	decision               string
	answers                map[string]map[string][]string
	snoozed                string
	emptyPrompts           bool
	transcript             codex.Transcript
	activities             []workspacecodex.ThreadActivity
	activityInputs         []workspacecodex.ThreadActivity
	activityErr            error
	activityWait           <-chan struct{}
	activityCalls          int
	readEntered            chan<- struct{}
	readRelease            <-chan struct{}
	queueEntered           chan<- struct{}
	events                 <-chan struct{}
	subscribed             chan<- struct{}
}

func (client *browserContractCodex) ReconcileThreadInstructionsWithPolicy(
	_ context.Context, _ string, _ codex.ThreadPolicy,
) error {
	return nil
}

func (client *browserContractCodex) ListThreadActivity(
	ctx context.Context, expected []workspacecodex.ThreadActivity,
) ([]workspacecodex.ThreadActivity, error) {
	client.mu.Lock()
	client.activityInputs = append([]workspacecodex.ThreadActivity(nil), expected...)
	client.activityCalls++
	wait := client.activityWait
	activities := append([]workspacecodex.ThreadActivity(nil), client.activities...)
	err := client.activityErr
	client.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return activities, err
}

func (client *browserContractCodex) VerifyThread(_ context.Context, threadID, _ string) error {
	if threadID != "thread-1" {
		return errors.New("unexpected verification thread")
	}
	return nil
}

func (client *browserContractCodex) ReadThread(_ context.Context, threadID string) (codex.Transcript, error) {
	if client.readEntered != nil {
		select {
		case client.readEntered <- struct{}{}:
		default:
		}
	}
	if client.readRelease != nil {
		<-client.readRelease
	}
	if client.transcript.ThreadID != "" {
		return client.transcript, nil
	}
	return codex.Transcript{ThreadID: threadID}, nil
}

func (client *browserContractCodex) ListModels(_ context.Context) ([]codex.Model, error) {
	return []codex.Model{{
		ID: "model-1", Model: "model-1", DisplayName: "Model 1", IsDefault: true,
		DefaultReasoningEffort:    "medium",
		SupportedReasoningEfforts: []codex.ReasoningEffortOption{{ReasoningEffort: "medium"}, {ReasoningEffort: "high"}},
	}}, nil
}

func (client *browserContractCodex) ListCollaborationModes(_ context.Context) ([]codex.CollaborationMode, error) {
	return []codex.CollaborationMode{
		{Name: "Default", Mode: "default"}, {Name: "Plan", Mode: "plan"},
	}, nil
}

func (client *browserContractCodex) UpdateThreadSettings(
	_ context.Context, threadID string, update codex.ThreadSettingsUpdate,
) (codex.ThreadSettings, error) {
	if threadID != "thread-1" {
		return codex.ThreadSettings{}, errors.New("unexpected settings thread")
	}
	client.mu.Lock()
	if update.Model != nil {
		client.settings.Model = *update.Model
	}
	if update.ReasoningEffort != nil {
		client.settings.ReasoningEffort = *update.ReasoningEffort
	}
	if update.CollaborationMode != nil {
		client.settings.CollaborationMode = *update.CollaborationMode
	}
	client.mu.Unlock()
	return client.settings, client.settingsErr
}

func (client *browserContractCodex) Send(
	_ context.Context, threadID, message, clientID, actionContext string,
) (codex.SendReceipt, error) {
	if threadID != "thread-1" {
		return codex.SendReceipt{}, errors.New("unexpected message thread")
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	client.message = message
	client.messageID = clientID
	client.actionContext = actionContext
	client.sendCount++
	if client.sendErr != nil {
		return codex.SendReceipt{}, client.sendErr
	}
	return codex.SendReceipt{
		TurnID: "turn-1", ClientUserMessageID: clientID, Steered: true,
	}, nil
}

func (client *browserContractCodex) ReconcileSend(
	_ context.Context, _, message, clientID, actionContext string,
) (codex.SendReceipt, bool, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.messageID != clientID || client.sendCount == 0 {
		return codex.SendReceipt{}, false, nil
	}
	if client.message != message || client.actionContext != actionContext {
		return codex.SendReceipt{}, false, errors.New("message identity was reused for another action")
	}
	if client.sendErr != nil {
		return codex.SendReceipt{}, false, client.sendErr
	}
	return codex.SendReceipt{TurnID: "turn-1", ClientUserMessageID: clientID, Steered: true}, true, nil
}

func (client *browserContractCodex) DiscardPreparedSend(_, message, clientID, actionContext string) (bool, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.messageID != clientID {
		return true, nil
	}
	if client.message != message || client.actionContext != actionContext {
		return false, errors.New("message identity was reused for another action")
	}
	if client.sendCount != 0 {
		return false, nil
	}
	client.messageID = ""
	return true, nil
}

func (client *browserContractCodex) PrepareSend(
	threadID, message, clientID, actionContext string, _ bool,
) error {
	if threadID != "thread-1" {
		return errors.New("unexpected message thread")
	}
	client.mu.Lock()
	client.message = message
	client.messageID = clientID
	client.actionContext = actionContext
	client.mu.Unlock()
	return nil
}

func (client *browserContractCodex) SendAttempted(
	_ context.Context, threadID, message, clientID, _ string,
) (bool, error) {
	if threadID != "thread-1" {
		return false, errors.New("unexpected message thread")
	}
	if client.retryEntered != nil {
		select {
		case client.retryEntered <- struct{}{}:
		default:
		}
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	client.sendRetryCount++
	if client.messageID == "" {
		return false, nil
	}
	if client.messageID != clientID || client.message != message {
		return false, errors.New("message identity was reused with different text")
	}
	return true, nil
}

func (client *browserContractCodex) AcknowledgeSends(
	_ context.Context, threadID string, acknowledgements []codex.SendAcknowledgement,
) ([]string, error) {
	if threadID != "thread-1" {
		return nil, errors.New("unexpected message acknowledgement thread")
	}
	client.mu.Lock()
	acknowledged := make([]string, 0, len(acknowledgements))
	for _, acknowledgement := range acknowledgements {
		client.acknowledged = append(client.acknowledged, acknowledgement.ClientUserMessageID)
		acknowledged = append(acknowledged, acknowledgement.ClientUserMessageID)
	}
	entered := client.acknowledgementEntered
	release := client.acknowledgementRelease
	client.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if release != nil {
		<-release
	}
	return acknowledged, nil
}

func (client *browserContractCodex) ListQueue(_ context.Context, threadID string) ([]codex.QueueEntry, error) {
	if threadID != "thread-1" {
		return nil, errors.New("unexpected queue thread")
	}
	return []codex.QueueEntry{{ID: "queued-1", Text: "queued item", ClientUserMessageID: "client-1"}}, nil
}

func (client *browserContractCodex) Queue(
	_ context.Context, threadID, message, clientID string,
) (codex.QueueEntry, error) {
	if threadID != "thread-1" {
		return codex.QueueEntry{}, errors.New("unexpected queue thread")
	}
	client.mu.Lock()
	client.queued = message
	client.mu.Unlock()
	if client.queueEntered != nil {
		select {
		case client.queueEntered <- struct{}{}:
		default:
		}
	}
	return codex.QueueEntry{ID: "queued-2", Text: message, ClientUserMessageID: clientID}, nil
}

func (client *browserContractCodex) DeleteQueueEntry(_ context.Context, threadID, id string) error {
	if threadID != "thread-1" {
		return errors.New("unexpected queue thread")
	}
	client.mu.Lock()
	client.queueDeleted = id
	client.mu.Unlock()
	return nil
}

func (client *browserContractCodex) DeleteQueueEntryWithCompletion(ctx context.Context, threadID, id string, complete func() error) error {
	if err := client.DeleteQueueEntry(ctx, threadID, id); err != nil {
		return err
	}
	return complete()
}
func (client *browserContractCodex) ReconcileQueueDeletionsWithCompletion(context.Context, string, func(string) error) error {
	return nil
}

func (client *browserContractCodex) StartQueue(_ context.Context, threadID, queuedSubmissionID string) error {
	if threadID != "thread-1" {
		return errors.New("unexpected queue thread")
	}
	client.mu.Lock()
	client.queueStarted = queuedSubmissionID
	client.mu.Unlock()
	return nil
}

func (client *browserContractCodex) Interrupt(_ context.Context, threadID string) error {
	if threadID != "thread-1" {
		return errors.New("unexpected interrupt thread")
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	client.interrupt = true
	return nil
}

func (client *browserContractCodex) Subscribe(_ context.Context, threadID string) (<-chan struct{}, func(), error) {
	if threadID != "thread-1" {
		return nil, nil, errors.New("unexpected event thread")
	}
	if client.subscribed != nil {
		select {
		case client.subscribed <- struct{}{}:
		default:
		}
	}
	if client.events != nil {
		return client.events, func() {}, nil
	}
	events := make(chan struct{})
	close(events)
	return events, func() {}, nil
}

func (client *browserContractCodex) PromptsWithItems(_ context.Context, threadID string) ([]codex.Prompt, error) {
	if threadID != "thread-1" {
		return nil, errors.New("unexpected pending thread")
	}
	if client.emptyPrompts {
		return nil, nil
	}
	return []codex.Prompt{{
		ID: "approval-1", Kind: "command", ThreadID: threadID,
		AvailableDecisions: []string{"accept", "decline"}, AuthorityAvailable: true,
	}}, nil
}

func (client *browserContractCodex) RespondAnswers(
	_ context.Context, id, threadID string, answers map[string]map[string][]string,
) error {
	if id != "question-1" || threadID != "thread-1" {
		return errors.New("unexpected answer target")
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	client.answers = answers
	return nil
}

func (client *browserContractCodex) SnoozeUserInput(id, threadID string) error {
	if id == "" || threadID != "thread-1" {
		return errors.New("unexpected snooze target")
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	client.snoozed = id
	return nil
}

func (client *browserContractCodex) RespondDecision(_ context.Context, id, threadID, decision string) error {
	if id != "approval-1" || threadID != "thread-1" {
		return errors.New("unexpected decision target")
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	client.decision = decision
	return nil
}

func TestImplementPlanRejectsAStalePlan(t *testing.T) {
	server := newTestServer(t)
	controller := &browserContractCodex{transcript: codex.Transcript{LatestTurnID: "turn-new",
		ThreadID: "thread-1", Status: "idle", CollaborationMode: "plan",
		Entries: []codex.TranscriptEntry{{
			TurnID: "turn-new", TurnStatus: "completed", Kind: "plan", Text: "Current plan",
		}},
	}}
	server.config.Codex = controller
	request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		`{"action":"same","planContextVersion":2,"planTurnId":"turn-old","planSha256":"bad","clientUserMessageId":"00000000-0000-4000-8000-000000000001"}`,
	))
	response := httptest.NewRecorder()

	server.implementPlan(response, request, &session.Summary{Manifest: session.Manifest{
		Slug: "example", Codex: session.Codex{ThreadID: "thread-1"},
	}})

	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "stale") {
		t.Fatalf("stale plan response = %d %q", response.Code, response.Body.String())
	}
}

func TestImplementPlanContinuesInTheSameThread(t *testing.T) {
	server := newTestServer(t)
	plan := "1. Make the change.\n2. Test it."
	controller := &browserContractCodex{
		settings: codex.ThreadSettings{
			Model: "model-1", ReasoningEffort: "high", CollaborationMode: "plan",
		},
		transcript: codex.Transcript{LatestTurnID: "turn-plan",
			ThreadID: "thread-1", Status: "idle", CollaborationMode: "plan",
			Entries: []codex.TranscriptEntry{{
				TurnID: "turn-plan", TurnStatus: "completed", Kind: "plan", Text: plan,
			}},
		},
	}
	server.config.Codex = controller
	body := fmt.Sprintf(
		`{"action":"same","planContextVersion":2,"planTurnId":"turn-plan","planSha256":"%s","clientUserMessageId":"00000000-0000-4000-8000-000000000001"}`,
		planDigest(plan),
	)
	request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	response := httptest.NewRecorder()

	server.implementPlan(response, request, &session.Summary{Manifest: session.Manifest{
		Slug: "example", Codex: session.Codex{ThreadID: "thread-1"},
	}})

	if response.Code != http.StatusAccepted {
		t.Fatalf("same-thread plan response = %d %q", response.Code, response.Body.String())
	}
	if controller.message != "Implement the plan." ||
		controller.actionContext != "plan:turn-plan:"+planDigest(plan) ||
		controller.settings.CollaborationMode != "default" {
		t.Fatalf("plan implementation state = %#v", controller)
	}
}

func TestImplementPlanKeepsItsDurableAttemptWhenTheMessageFails(t *testing.T) {
	server := newTestServer(t)
	plan := "Make the change."
	controller := &browserContractCodex{
		sendErr: errors.New("send failed"),
		settings: codex.ThreadSettings{
			Model: "model-1", ReasoningEffort: "high", CollaborationMode: "plan",
		},
		transcript: codex.Transcript{LatestTurnID: "turn-plan",
			ThreadID: "thread-1", Status: "idle", CollaborationMode: "plan",
			Entries: []codex.TranscriptEntry{{
				TurnID: "turn-plan", TurnStatus: "completed", Kind: "plan", Text: plan,
			}},
		},
	}
	server.config.Codex = controller
	body := fmt.Sprintf(
		`{"action":"same","planContextVersion":2,"planTurnId":"turn-plan","planSha256":"%s","clientUserMessageId":"00000000-0000-4000-8000-000000000001"}`,
		planDigest(plan),
	)
	response := httptest.NewRecorder()
	server.implementPlan(response, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(body),
	), &session.Summary{Manifest: session.Manifest{
		Slug: "example", Codex: session.Codex{ThreadID: "thread-1"},
	}})

	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed plan response = %d %q", response.Code, response.Body.String())
	}
	if controller.settings.CollaborationMode != "default" {
		t.Fatalf("collaboration mode = %q", controller.settings.CollaborationMode)
	}
}

func TestImplementPlanKeepsDefaultModeAndReconcilesAnUnknownSend(t *testing.T) {
	server := newTestServer(t)
	plan := "Make the change."
	controller := &browserContractCodex{
		sendErr: &codex.UnknownSendOutcomeError{Err: errors.New("connection changed")},
		settings: codex.ThreadSettings{
			Model: "model-1", ReasoningEffort: "high", CollaborationMode: "plan",
		},
		transcript: codex.Transcript{LatestTurnID: "turn-plan",
			ThreadID: "thread-1", Status: "idle", CollaborationMode: "plan",
			Entries: []codex.TranscriptEntry{{
				TurnID: "turn-plan", TurnStatus: "completed", Kind: "plan", Text: plan,
			}},
		},
	}
	server.config.Codex = controller
	body := fmt.Sprintf(
		`{"action":"same","planContextVersion":2,"planTurnId":"turn-plan","planSha256":"%s","clientUserMessageId":"00000000-0000-4000-8000-000000000001"}`,
		planDigest(plan),
	)
	summary := &session.Summary{Manifest: session.Manifest{
		Slug: "example", Codex: session.Codex{ThreadID: "thread-1"},
	}}
	first := httptest.NewRecorder()
	server.implementPlan(first, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(body),
	), summary)
	if first.Code != http.StatusConflict {
		t.Fatalf("unknown plan response = %d %q", first.Code, first.Body.String())
	}
	if controller.settings.CollaborationMode != "default" {
		t.Fatalf("unknown send restored collaboration mode = %q", controller.settings.CollaborationMode)
	}

	controller.sendErr = nil
	controller.transcript.CollaborationMode = "default"
	retry := httptest.NewRecorder()
	server.implementPlan(retry, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(body),
	), summary)
	if retry.Code != http.StatusAccepted {
		t.Fatalf("reconciled plan response = %d %q", retry.Code, retry.Body.String())
	}
}

func TestImplementPlanRetriesAfterTheModeChangeResponseIsLost(t *testing.T) {
	server := newTestServer(t)
	plan := "Make the change."
	controller := &browserContractCodex{
		settingsErr: errors.New("settings response was lost"),
		settings: codex.ThreadSettings{
			Model: "model-1", ReasoningEffort: "high", CollaborationMode: "plan",
		},
		transcript: codex.Transcript{LatestTurnID: "turn-plan",
			ThreadID: "thread-1", Status: "idle", CollaborationMode: "plan",
			Entries: []codex.TranscriptEntry{{
				TurnID: "turn-plan", TurnStatus: "completed", Kind: "plan", Text: plan,
			}},
		},
	}
	server.config.Codex = controller
	body := fmt.Sprintf(
		`{"action":"same","planContextVersion":2,"planTurnId":"turn-plan","planSha256":"%s","clientUserMessageId":"00000000-0000-4000-8000-000000000001"}`,
		planDigest(plan),
	)
	summary := &session.Summary{Manifest: session.Manifest{
		Slug: "example", Codex: session.Codex{ThreadID: "thread-1"},
	}}
	first := httptest.NewRecorder()
	server.implementPlan(first, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(body),
	), summary)
	if first.Code != http.StatusConflict || controller.settings.CollaborationMode != "default" {
		t.Fatalf(
			"lost settings response = %d %q, mode %q",
			first.Code, first.Body.String(), controller.settings.CollaborationMode,
		)
	}

	controller.settingsErr = nil
	controller.transcript.CollaborationMode = "default"
	retry := httptest.NewRecorder()
	server.implementPlan(retry, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(body),
	), summary)
	if retry.Code != http.StatusAccepted || controller.message != "Implement the plan." || controller.sendCount != 1 {
		t.Fatalf(
			"settings retry = %d %q, message %q, sends %d",
			retry.Code, retry.Body.String(), controller.message, controller.sendCount,
		)
	}
}

func TestImplementPlanStartsANewSessionWithTheExactPlan(t *testing.T) {
	server := newTestServer(t)
	defer server.Close()
	providerTestCatalog(t, server, "http://127.0.0.1:1")
	if err := os.MkdirAll(filepath.Join(server.config.HostProfile, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(server.config.HostProfile, "bin", "workspace-host"), []byte("#!/bin/sh\nprintf '%s\\n' '[{\"model\":\"model-1\",\"supportedReasoningEfforts\":[{\"reasoningEffort\":\"high\"}]}]'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	prepareInteractiveConversation(t, server, "example")
	directory := t.TempDir()
	arguments := filepath.Join(directory, "arguments")
	goalCopy := filepath.Join(directory, "goal")
	helper := filepath.Join(directory, "dev-session")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$ARGUMENTS"
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--goal-file" ]; then
    cp "$2" "$GOAL_COPY"
    break
  fi
  shift
done
printf '{"slug":"2026-09-07-implement-feature"}\n'
`
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARGUMENTS", arguments)
	t.Setenv("GOAL_COPY", goalCopy)
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	plan := "1. Make the change.\n2. Test it."
	server.config.Codex = &browserContractCodex{transcript: codex.Transcript{LatestTurnID: "turn-plan",
		ThreadID: "thread-1", Status: "idle", Model: "source-only-model", ReasoningEffort: "high",
		CollaborationMode: "plan", Entries: []codex.TranscriptEntry{{
			TurnID: "turn-plan", TurnStatus: "completed", Kind: "plan", Text: plan,
		}},
	}}
	body := fmt.Sprintf(
		`{"action":"new","provider":"openai","planTurnId":"turn-plan","planSha256":"%s","name":"implement-feature","creationDate":"2026-09-07","model":"model-1","reasoningEffort":"high"}`,
		planDigest(plan),
	)
	response := httptest.NewRecorder()
	server.implementPlan(response, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(body),
	), &session.Summary{Manifest: session.Manifest{
		Slug: "example", Codex: session.Codex{ThreadID: "thread-1"},
	}})

	if response.Code != http.StatusAccepted {
		t.Fatalf("new-session plan response = %d %q", response.Code, response.Body.String())
	}
	receipt := awaitCreation(t, server, "2026-09-07-implement-feature")
	goal, err := os.ReadFile(goalCopy)
	if err != nil {
		t.Fatalf("plan helper was not invoked: %v; receipt: %s", err, receipt.Error)
	}
	wantGoal := "Implement the following approved plan from session example.\n\n" + plan
	if string(goal) != wantGoal {
		t.Fatalf("new session goal = %q, want %q", goal, wantGoal)
	}
	argv, err := os.ReadFile(arguments)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(argv)), "\n")
	if len(lines) != 24 || lines[0] != "start" || lines[1] != "2026-09-07-implement-feature" ||
		lines[2] != "--as-is" || lines[3] != "--exclusive" || lines[4] != "--no-attach" ||
		lines[5] != "--goal-file" || lines[7] != "--json" ||
		lines[8] != "--model" || lines[9] != "model-1" ||
		lines[10] != "--effort" || lines[11] != "high" || lines[12] != "--provider" || lines[13] != "openai" {
		t.Fatalf("new session arguments = %#v", lines)
	}
}

func TestDeleteSessionUsesOneBrowserConfirmationAndTheDestructiveCLI(t *testing.T) {
	template, err := assets.ReadFile("templates/session.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(template), `name="confirmation"`) {
		t.Fatal("delete dialog still requires a typed session slug")
	}
	server := newTestServer(t)
	tracking := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "active")
	if err := os.WriteFile(
		filepath.Join(tracking, "portal.yml"),
		[]byte("schema: 1\nslug: example\ncodex:\n  thread_id: deleted-thread\nrepositories: []\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	arguments := filepath.Join(directory, "arguments")
	helper := filepath.Join(directory, "dev-session")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGUMENTS\"\n"
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARGUMENTS", arguments)
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	targetID := deletionTargetForTest(t, server, "example")
	response := httptest.NewRecorder()
	server.deleteSession(response, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
			`{"force":true,"targetId":%q}`, targetID,
		)),
	), "example")
	if response.Code != http.StatusAccepted {
		t.Fatalf("delete response = %d %q", response.Code, response.Body.String())
	}
	operation := waitLifecycleOperation(t, server, "example")
	if operation.State != "complete" || operation.Kind != "delete" ||
		operation.StartedAt == "" || operation.UpdatedAt == "" ||
		operation.Options.TargetID != targetID ||
		operation.Options.DeletedThreadID != "deleted-thread" {
		t.Fatalf("delete operation = %#v", operation)
	}
	statusResponse := httptest.NewRecorder()
	server.Handler().ServeHTTP(statusResponse, httptest.NewRequest(
		http.MethodGet, "/api/sessions/example/operation", nil,
	))
	if statusResponse.Code != http.StatusOK ||
		!strings.Contains(statusResponse.Body.String(), `"state":"complete"`) {
		t.Fatalf("deleted session operation status = %d %q", statusResponse.Code, statusResponse.Body.String())
	}
	data, err := os.ReadFile(arguments)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 7 || strings.Join(lines[:5], "\n") !=
		"delete\nexample\n--as-is\n--portal-authorized\n--force" ||
		lines[5] != "--portal-operation-id" || !messageDigestPattern.MatchString(lines[6]) {
		t.Fatalf("delete arguments = %#v", lines)
	}
}

func TestDeleteSessionRejectsAStalePageAndAcceptsTheCurrentTarget(t *testing.T) {
	server := newTestServer(t)
	tracking := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "active")
	if err := os.WriteFile(
		filepath.Join(tracking, "portal.yml"),
		[]byte("schema: 1\nslug: example\ncodex:\n  thread_id: deleted-thread\nrepositories: []\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	deletedTargetID := deletionTargetForTest(t, server, "example")
	if err := os.RemoveAll(tracking); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "active")
	if err := os.WriteFile(
		filepath.Join(tracking, "portal.yml"),
		[]byte("schema: 1\nslug: example\ncodex:\n  thread_id: replacement-thread\nrepositories: []\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	server.operationMu.Lock()
	if err := server.replaceLifecycleOperationLocked("example", lifecycleOperation{
		Slug: "example", Kind: "delete", State: "complete", Phase: "complete",
		StartedAt: now, UpdatedAt: now, Redirect: "/",
		Options: lifecycleOperationOptions{
			TargetID: deletedTargetID, DeletedThreadID: "deleted-thread",
		},
	}); err != nil {
		server.operationMu.Unlock()
		t.Fatal(err)
	}
	server.operationMu.Unlock()
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	currentTargetID := deletionTargetForTest(t, server, "example")
	if currentTargetID == deletedTargetID {
		t.Fatal("recreated session retained its deletion identity")
	}
	stale := httptest.NewRecorder()
	server.deleteSession(stale, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
			`{"force":false,"targetId":%q}`, deletedTargetID,
		)),
	), "example")
	if stale.Code != http.StatusConflict ||
		!strings.Contains(stale.Body.String(), "does not match the current session") {
		t.Fatalf("stale page deletion = %d %q", stale.Code, stale.Body.String())
	}
	response := httptest.NewRecorder()
	server.deleteSession(response, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
			`{"force":false,"targetId":%q}`, currentTargetID,
		)),
	), "example")
	if response.Code != http.StatusAccepted {
		t.Fatalf("delete response = %d %q", response.Code, response.Body.String())
	}
	operation := waitLifecycleOperation(t, server, "example")
	if operation.Options.TargetID != currentTargetID ||
		operation.Options.DeletedThreadID != "replacement-thread" {
		t.Fatalf("replacement deletion operation = %#v", operation)
	}
}

func TestDeleteSessionRejectsAnAbsentFreshTarget(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	server.deleteSession(response, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
			`{"force":false,"targetId":%q}`, strings.Repeat("a", 64),
		)),
	), "example")
	if response.Code != http.StatusConflict ||
		!strings.Contains(response.Body.String(), "session no longer exists") {
		t.Fatalf("absent deletion response = %d %q", response.Code, response.Body.String())
	}
}

func TestReadOnlySessionPageDeletionUsesThePersistedIdentity(t *testing.T) {
	server := newTestServer(t)
	tracking := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "active")
	if err := os.WriteFile(
		filepath.Join(tracking, "portal.yml"),
		[]byte("schema: 1\nslug: example\ncodex:\n  thread_id: persisted-thread\nrepositories: []\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	page := httptest.NewRecorder()
	server.sessionPage(page, httptest.NewRequest(http.MethodGet, "/example/", nil), "example")
	if page.Code != http.StatusOK {
		t.Fatalf("read-only session page = %d %q", page.Code, page.Body.String())
	}
	match := regexp.MustCompile(`data-lifecycle-target-id="([0-9a-f]{64})"`).FindStringSubmatch(
		page.Body.String(),
	)
	if len(match) != 2 {
		t.Fatalf("read-only session page has no deletion target: %q", page.Body.String())
	}
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	response := httptest.NewRecorder()
	server.deleteSession(response, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
			`{"force":false,"targetId":%q}`, match[1],
		)),
	), "example")
	if response.Code != http.StatusAccepted {
		t.Fatalf("read-only session deletion = %d %q", response.Code, response.Body.String())
	}
	operation := waitLifecycleOperation(t, server, "example")
	if operation.State != "complete" || operation.Options.DeletedThreadID != "persisted-thread" {
		t.Fatalf("read-only session deletion operation = %#v", operation)
	}
}

func TestDeleteRetryRefusesARecreatedSession(t *testing.T) {
	server := newTestServer(t)
	tracking := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "active")
	if err := os.WriteFile(
		filepath.Join(tracking, "portal.yml"),
		[]byte("schema: 1\nslug: example\ncodex:\n  thread_id: replacement-thread\nrepositories: []\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	server.operationMu.Lock()
	if err := server.replaceLifecycleOperationLocked("example", lifecycleOperation{
		Slug: "example", Kind: "delete", State: "failed", Phase: "starting",
		StartedAt: now, UpdatedAt: now, Redirect: "/", Error: "portal stopped",
		ReceiptID: strings.Repeat("d", 64),
		Options: lifecycleOperationOptions{
			TargetID: strings.Repeat("a", 64), DeletedThreadID: "deleted-thread",
			JournalID: strings.Repeat("c", 64),
		},
	}); err != nil {
		server.operationMu.Unlock()
		t.Fatal(err)
	}
	server.operationMu.Unlock()
	invoked := filepath.Join(t.TempDir(), "invoked")
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(
		helper, []byte("#!/bin/sh\ntouch \"$INVOKED\"\n"), 0o755,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INVOKED", invoked)
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	response := httptest.NewRecorder()
	server.retryLifecycleOperation(response, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
			`{"receiptId":%q,"journalId":%q}`,
			strings.Repeat("d", 64), strings.Repeat("c", 64),
		)),
	), "example")
	if response.Code != http.StatusConflict ||
		!strings.Contains(response.Body.String(), "does not match the current session") {
		t.Fatalf("replacement retry response = %d %q", response.Code, response.Body.String())
	}
	if _, err := os.Stat(invoked); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replacement session delete command ran: %v", err)
	}
}

func TestDeleteRetryRequiresTheDisplayedReceiptBeforeAJournalExists(t *testing.T) {
	server := newTestServer(t)
	tracking := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "active")
	if err := os.WriteFile(
		filepath.Join(tracking, "portal.yml"),
		[]byte("schema: 1\nslug: example\nrepositories: []\n"), 0o644,
	); err != nil {
		t.Fatal(err)
	}
	receiptJournalID := strings.Repeat("a", 64)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	server.operationMu.Lock()
	if err := server.replaceLifecycleOperationLocked("example", lifecycleOperation{
		Slug: "example", Kind: "delete", State: "failed", Phase: "starting",
		StartedAt: now, UpdatedAt: now, Redirect: "/", Error: "helper did not start",
		ReceiptID: strings.Repeat("b", 64),
		Options: lifecycleOperationOptions{
			TargetID:  deletionTargetForTest(t, server, "example"),
			JournalID: receiptJournalID,
		},
	}); err != nil {
		server.operationMu.Unlock()
		t.Fatal(err)
	}
	server.operationMu.Unlock()

	invoked := filepath.Join(t.TempDir(), "invoked")
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\ntouch \"$INVOKED\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INVOKED", invoked)
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	for _, body := range []string{fmt.Sprintf(
		`{"receiptId":%q}`, strings.Repeat("b", 64),
	), fmt.Sprintf(
		`{"receiptId":%q,"journalId":%q}`,
		strings.Repeat("b", 64), strings.Repeat("c", 64),
	)} {
		response := httptest.NewRecorder()
		server.retryLifecycleOperation(response, httptest.NewRequest(
			http.MethodPost, "/", strings.NewReader(body),
		), "example")
		if response.Code != http.StatusConflict ||
			!strings.Contains(response.Body.String(), "lifecycle operation changed") {
			t.Fatalf("stale receipt retry = %d %q", response.Code, response.Body.String())
		}
	}
	if _, err := os.Stat(invoked); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale receipt invoked delete helper: %v", err)
	}
}

func TestLifecycleJournalRevalidatedAfterPackageAdmission(t *testing.T) {
	for _, kind := range []string{"archive", "delete"} {
		t.Run(kind, func(t *testing.T) {
			server := newTestServer(t)
			journalRoot := filepath.Join(server.config.Workspace, "worktrees", ".locks")
			if err := os.MkdirAll(journalRoot, 0o700); err != nil {
				t.Fatal(err)
			}
			name, payload := "archive", `"schema":2,"phase":"prepared","mode":"complete"`
			if kind == "delete" {
				name, payload = "removal", `"schema":1,"phase":"validated","force":true`
			}
			journal := filepath.Join(journalRoot, "example."+name+".json")
			write := func(id string) {
				t.Helper()
				if err := os.WriteFile(journal, []byte(fmt.Sprintf(`{%s,"slug":"example","workspace":%q,"operation_id":%q}`, payload, server.config.Workspace, id)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(strings.Repeat("a", 64))
			progress, err := session.PendingLifecycleProgress(server.config.Workspace, "example")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "transition.lock")
			gate, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Close()
			if err := unix.Flock(int(gate.Fd()), unix.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			server.config.TransitionLock = path
			result := make(chan error, 1)
			go func() {
				result <- server.runLifecycleOperation(context.Background(), "example", kind, nil, lifecycleOperationOptions{JournalExpected: true, JournalID: progress.JournalID, JournalEvidence: progress.Evidence})
			}()
			write(strings.Repeat("b", 64))
			if err := unix.Flock(int(gate.Fd()), unix.LOCK_UN); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-result:
				if err == nil || !strings.Contains(err.Error(), "lifecycle operation changed") {
					t.Fatalf("replaced journal reached executor: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("executor did not settle")
			}
		})
	}
}

func TestLifecycleRetryCompareAndSwapRejectsAReplacementReceipt(t *testing.T) {
	server := newTestServer(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	replacement := lifecycleOperation{
		Slug: "example", Kind: "archive", State: "failed", Phase: "starting",
		StartedAt: now, UpdatedAt: now, Redirect: "/", ReceiptID: strings.Repeat("b", 64),
		Options: lifecycleOperationOptions{
			Mode: "complete", JournalID: strings.Repeat("c", 64),
		},
	}
	server.operationMu.Lock()
	if err := server.replaceLifecycleOperationLocked("example", replacement); err != nil {
		server.operationMu.Unlock()
		t.Fatal(err)
	}
	server.operationMu.Unlock()
	response := httptest.NewRecorder()
	server.startLifecycleOperation(
		t.Context(), response, "example", "archive", "/", []string{"archive", "example"},
		replacement.Options, strings.Repeat("a", 64),
	)
	if response.Code != http.StatusConflict ||
		!strings.Contains(response.Body.String(), "operation changed") {
		t.Fatalf("stale retry CAS = %d %q", response.Code, response.Body.String())
	}
	server.operationMu.Lock()
	current := server.operations["example"]
	server.operationMu.Unlock()
	if current.ReceiptID != replacement.ReceiptID || current.State != "failed" {
		t.Fatalf("replacement receipt was overwritten: %#v", current)
	}
}

func TestPreJournalLifecycleRetryRejectsReplacementTracking(t *testing.T) {
	for _, testCase := range []struct {
		kind      string
		root      string
		lifecycle string
		options   lifecycleOperationOptions
	}{
		{
			kind: "archive", root: "work", lifecycle: "active",
			options: lifecycleOperationOptions{Mode: "abandoned"},
		},
		{
			kind: "revive", root: "archive", lifecycle: "complete",
			options: lifecycleOperationOptions{},
		},
	} {
		t.Run(testCase.kind, func(t *testing.T) {
			server := newTestServer(t)
			tracking := filepath.Join(server.config.Workspace, testCase.root, "example")
			writeTracking := func(threadID string) {
				t.Helper()
				if err := os.MkdirAll(tracking, 0o755); err != nil {
					t.Fatal(err)
				}
				writeWebTrackingFiles(t, tracking, testCase.lifecycle)
				manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: " + threadID + "\n"
				if testCase.root == "archive" {
					manifest += "finalized_at: \"2026-09-09T10:06:13Z\"\n"
				}
				if err := os.WriteFile(filepath.Join(tracking, "portal.yml"), []byte(manifest), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			writeTracking("thread-a")
			testCase.options.TargetID = deletionTargetForTest(t, server, "example")
			testCase.options.JournalID = strings.Repeat("a", 64)
			now := time.Now().UTC().Format(time.RFC3339Nano)
			receiptID := strings.Repeat("b", 64)
			server.operationMu.Lock()
			if err := server.replaceLifecycleOperationLocked("example", lifecycleOperation{
				Slug: "example", Kind: testCase.kind, State: "failed", Phase: "starting",
				StartedAt: now, UpdatedAt: now, Redirect: operationRedirect("example", testCase.kind),
				ReceiptID: receiptID, Error: "helper did not start", Options: testCase.options,
			}); err != nil {
				server.operationMu.Unlock()
				t.Fatal(err)
			}
			server.operationMu.Unlock()
			if err := os.RemoveAll(tracking); err != nil {
				t.Fatal(err)
			}
			writeTracking("thread-b")

			invoked := filepath.Join(t.TempDir(), "invoked")
			helper := filepath.Join(t.TempDir(), "dev-session")
			if err := os.WriteFile(helper, []byte("#!/bin/sh\ntouch \"$INVOKED\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("INVOKED", invoked)
			server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
			response := httptest.NewRecorder()
			server.retryLifecycleOperation(response, httptest.NewRequest(
				http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
					`{"receiptId":%q,"journalId":%q}`,
					receiptID, testCase.options.JournalID,
				)),
			), "example")
			if response.Code != http.StatusConflict ||
				!strings.Contains(response.Body.String(), "does not match the current session") {
				t.Fatalf("replacement retry = %d %q", response.Code, response.Body.String())
			}
			if _, err := os.Stat(invoked); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("replacement %s command ran: %v", testCase.kind, err)
			}
		})
	}
}

func TestPortalLifecycleOperationsDelegateToOneHighLevelCommand(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		start     func(*Server, http.ResponseWriter, *http.Request, *session.Summary)
		body      string
		summary   *session.Summary
		expected  string
		operation string
	}{
		{
			name: "explicit archive", start: (*Server).startArchive,
			body:     `{"mode":"archived"}`,
			summary:  &session.Summary{Manifest: session.Manifest{Slug: "example"}, Lifecycle: "active"},
			expected: "archive\nexample\n--as-is\n--portal-authorized\n", operation: "archive",
		},
		{
			name: "complete archive", start: (*Server).startArchive,
			body:     `{"mode":"complete"}`,
			summary:  &session.Summary{Manifest: session.Manifest{Slug: "example"}, Lifecycle: "active"},
			expected: "archive\nexample\n--as-is\n--portal-authorized\n--require-merged\n", operation: "archive",
		},
		{
			name: "abandoned archive", start: (*Server).startArchive,
			body:     `{"mode":"abandoned"}`,
			summary:  &session.Summary{Manifest: session.Manifest{Slug: "example"}, Lifecycle: "active"},
			expected: "archive\nexample\n--as-is\n--portal-authorized\n--abandoned\n", operation: "archive",
		},
		{
			name: "revive", start: (*Server).startRevive,
			body:     `{"allowAbandoned":false}`,
			summary:  &session.Summary{Manifest: session.Manifest{Slug: "example"}, Archived: true, Lifecycle: "complete"},
			expected: "revive\nexample\n--as-is\n--portal-authorized\n", operation: "revive",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			server := newTestServer(t)
			root := "work"
			if testCase.summary.Archived {
				root = "archive"
			}
			tracking := filepath.Join(server.config.Workspace, root, "example")
			if err := os.MkdirAll(tracking, 0o755); err != nil {
				t.Fatal(err)
			}
			writeWebTrackingFiles(t, tracking, testCase.summary.Lifecycle)
			manifest := "schema: 1\nslug: example\n"
			if testCase.summary.Archived {
				manifest += "finalized_at: \"2026-09-09T10:06:13Z\"\n"
			}
			if err := os.WriteFile(
				filepath.Join(tracking, "portal.yml"),
				[]byte(manifest), 0o644,
			); err != nil {
				t.Fatal(err)
			}
			summary, err := session.Find(server.config.Workspace, "example")
			if err != nil {
				t.Fatal(err)
			}
			targetID, err := lifecycleTargetIdentity(summary)
			if err != nil {
				t.Fatal(err)
			}
			var requestBody map[string]any
			if err := json.Unmarshal([]byte(testCase.body), &requestBody); err != nil {
				t.Fatal(err)
			}
			requestBody["targetId"] = targetID
			encodedBody, err := json.Marshal(requestBody)
			if err != nil {
				t.Fatal(err)
			}
			arguments := filepath.Join(t.TempDir(), "arguments")
			helper := filepath.Join(t.TempDir(), "dev-session")
			ready, err := json.Marshal(archiveCheckResult{Schema: 1, Workspace: server.config.Workspace, Slug: "example", Ready: true, Total: 6, Passed: 6, Stage: 6, Blockers: []archiveBlocker{}})
			if err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\nif [ \"$1\" = archive-check ]; then\ncat <<'READY'\n" + string(ready) + "\nREADY\nexit 0\nfi\nprintf '%s\\n' \"$@\" > \"$ARGUMENTS\"\n"
			if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("ARGUMENTS", arguments)
			server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
			response := httptest.NewRecorder()
			testCase.start(server, response, httptest.NewRequest(
				http.MethodPost, "/", strings.NewReader(string(encodedBody)),
			), summary)
			if response.Code != http.StatusAccepted {
				t.Fatalf("start = %d %q", response.Code, response.Body.String())
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				server.operationMu.Lock()
				operation := server.operations["example"]
				server.operationMu.Unlock()
				if operation.State == "complete" {
					if operation.Kind != testCase.operation {
						t.Fatalf("operation = %#v", operation)
					}
					break
				}
				if operation.State == "failed" {
					t.Fatalf("operation = %#v", operation)
				}
				if time.Now().After(deadline) {
					t.Fatal("operation did not complete")
				}
				time.Sleep(10 * time.Millisecond)
			}
			data, err := os.ReadFile(arguments)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(data), testCase.expected) {
				t.Fatalf("arguments = %q", data)
			}
			trailing := strings.TrimPrefix(string(data), testCase.expected)
			parts := strings.Split(strings.TrimSpace(trailing), "\n")
			if len(parts) != 2 || parts[0] != "--portal-operation-id" ||
				!messageDigestPattern.MatchString(parts[1]) {
				t.Fatalf("operation identity arguments = %q", trailing)
			}
		})
	}
}

func TestDeleteSessionExcludesConcurrentWorkspaceOperations(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	if err := os.WriteFile(
		filepath.Join(directory, "portal.yml"), []byte("schema: 1\nslug: example\n"), 0o644,
	); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexec flock -x \"$DELETE_RUNTIME_LOCK\" true\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	t.Setenv("DELETE_RUNTIME_LOCK", filepath.Join(server.config.AuthorityDir, "example.lock"))
	runtimeLock, err := session.LockRuntimeShared(server.config.AuthorityDir, "example")
	if err != nil {
		t.Fatal(err)
	}
	defer runtimeLock.Close()

	request := httptest.NewRequest(
		http.MethodPost, "/api/sessions/example/delete",
		strings.NewReader(fmt.Sprintf(
			`{"force":false,"targetId":%q}`,
			deletionTargetForTest(t, server, "example"),
		)),
	)
	request.Header.Set("Origin", "https://workspace.example.test")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("delete response = %d %q", response.Code, response.Body.String())
	}
	time.Sleep(100 * time.Millisecond)
	server.operationMu.Lock()
	operation := server.operations["example"]
	server.operationMu.Unlock()
	if operation.State != "running" {
		t.Fatalf("deletion did not wait for the shared session runtime lock: %#v", operation)
	}
	runtimeLock.Close()
	operation = waitLifecycleOperation(t, server, "example")
	if operation.State != "complete" {
		t.Fatalf("deletion did not continue after the shared session runtime lock was released: %#v", operation)
	}
}

func TestDeleteOperationRetryUsesTheJournaledForceSetting(t *testing.T) {
	server := newTestServer(t)
	root := filepath.Join(server.config.Workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	journal := fmt.Sprintf(
		`{"schema":1,"slug":"example","workspace":%q,"phase":"validated","force":true,"operation_id":%q}`,
		server.config.Workspace, strings.Repeat("a", 64),
	)
	journalPath := filepath.Join(root, "example.removal.json")
	if err := os.WriteFile(journalPath, []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	arguments := filepath.Join(t.TempDir(), "arguments")
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(
		helper, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGUMENTS\" || exit 1\nrm -- \"$DELETE_JOURNAL\" || exit 1\nexit 0\n"), 0o755,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARGUMENTS", arguments)
	t.Setenv("DELETE_JOURNAL", journalPath)
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	freshDelete := httptest.NewRecorder()
	server.deleteSession(freshDelete, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(`{"force":false}`),
	), "example")
	if freshDelete.Code != http.StatusConflict ||
		!strings.Contains(freshDelete.Body.String(), "Use the retry action") {
		t.Fatalf("pending journal through fresh delete = %d %q", freshDelete.Code, freshDelete.Body.String())
	}
	pendingOperation, exists, err := server.lifecycleOperationForSlug("example")
	if err != nil || !exists {
		t.Fatalf("discover delete operation = %t, %v", exists, err)
	}
	response := httptest.NewRecorder()
	server.retryLifecycleOperation(response, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
			`{"receiptId":%q,"journalId":%q}`,
			pendingOperation.ReceiptID, strings.Repeat("a", 64),
		)),
	), "example")
	if response.Code != http.StatusAccepted {
		t.Fatalf("delete retry = %d %q", response.Code, response.Body.String())
	}
	completed := waitLifecycleOperation(t, server, "example")
	if completed.State != "complete" || completed.ReceiptID != pendingOperation.ReceiptID ||
		completed.Attempt != pendingOperation.Attempt+1 || !completed.Options.Force ||
		completed.StartedAt != pendingOperation.StartedAt {
		t.Fatalf("delete retry operation = %#v", completed)
	}
	if _, err := os.Stat(journalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("delete retry journal remains: %v", err)
	}
	reconciled, exists, err := server.lifecycleOperationForSlug("example")
	if err != nil || !exists || reconciled.State != "complete" ||
		reconciled.ReceiptID != completed.ReceiptID || reconciled.Attempt != completed.Attempt ||
		reconciled.Options.Force != completed.Options.Force ||
		reconciled.Options.JournalID != completed.Options.JournalID ||
		reconciled.StartedAt != completed.StartedAt {
		t.Fatalf("completed delete retry reconciliation = %#v, %t, %v", reconciled, exists, err)
	}
	data, err := os.ReadFile(arguments)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "delete\nexample\n--as-is\n--portal-authorized\n--force\n--portal-operation-id\n"+
		strings.Repeat("a", 64)+"\n" {
		t.Fatalf("delete retry arguments = %q", data)
	}
}

func TestDeleteOperationRetryCanUpgradeTheJournaledForceSetting(t *testing.T) {
	server := newTestServer(t)
	root := filepath.Join(server.config.Workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	journalID := strings.Repeat("a", 64)
	journal := fmt.Sprintf(
		`{"schema":1,"slug":"example","workspace":%q,"phase":"prepared","force":false,"operation_id":%q}`,
		server.config.Workspace, journalID,
	)
	journalPath := filepath.Join(root, "example.removal.json")
	if err := os.WriteFile(journalPath, []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	arguments := filepath.Join(t.TempDir(), "arguments")
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(
		helper, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGUMENTS\" || exit 1\nrm -- \"$DELETE_JOURNAL\" || exit 1\nexit 0\n"), 0o755,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARGUMENTS", arguments)
	t.Setenv("DELETE_JOURNAL", journalPath)
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	operation, exists, err := server.lifecycleOperationForSlug("example")
	if err != nil || !exists {
		t.Fatalf("discover delete operation = %t, %v", exists, err)
	}
	originalStartedAt := operation.StartedAt
	response := httptest.NewRecorder()
	server.retryLifecycleOperation(response, httptest.NewRequest(
		http.MethodPost, "/", strings.NewReader(fmt.Sprintf(
			`{"receiptId":%q,"journalId":%q,"force":true}`,
			operation.ReceiptID, journalID,
		)),
	), "example")
	if response.Code != http.StatusAccepted {
		t.Fatalf("force-upgrade retry = %d %q", response.Code, response.Body.String())
	}
	completed := waitLifecycleOperation(t, server, "example")
	if completed.State != "complete" || !completed.Options.Force ||
		completed.StartedAt != originalStartedAt || completed.ReceiptID != operation.ReceiptID ||
		completed.Attempt != operation.Attempt+1 {
		t.Fatalf("force-upgrade operation = %#v", completed)
	}
	if _, err := os.Stat(journalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("force-upgrade journal remains: %v", err)
	}
	reconciled, exists, err := server.lifecycleOperationForSlug("example")
	if err != nil || !exists || reconciled.State != "complete" ||
		reconciled.ReceiptID != completed.ReceiptID || reconciled.Attempt != completed.Attempt ||
		reconciled.Options.Force != completed.Options.Force ||
		reconciled.Options.JournalID != completed.Options.JournalID ||
		reconciled.StartedAt != completed.StartedAt {
		t.Fatalf("completed force-upgrade reconciliation = %#v, %t, %v", reconciled, exists, err)
	}
	data, err := os.ReadFile(arguments)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "delete\nexample\n--as-is\n--portal-authorized\n--force\n"+
		"--portal-operation-id\n"+journalID+"\n" {
		t.Fatalf("force-upgrade arguments = %q", data)
	}
}

func TestDeleteSessionRetryReachesTheRemovalJournalAfterTrackingMoved(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	if err := os.WriteFile(
		filepath.Join(directory, "portal.yml"), []byte("schema: 1\nslug: example\n"), 0o644,
	); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "first-attempt")
	journalRoot := filepath.Join(server.config.Workspace, "worktrees", ".locks")
	if err := os.MkdirAll(journalRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(journalRoot, "example.removal.json")
	journalSource := filepath.Join(t.TempDir(), "removal.json")
	journal := fmt.Sprintf(
		`{"schema":1,"slug":"example","workspace":%q,"phase":"validated","force":false,"operation_id":"OPERATION_ID"}`,
		server.config.Workspace,
	)
	if err := os.WriteFile(journalSource, []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(t.TempDir(), "dev-session")
	script := `#!/bin/sh
operation_id=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--portal-operation-id" ]; then
    operation_id="$2"
    break
  fi
  shift
done
if [ ! -e "$DELETE_MARKER" ]; then
  : > "$DELETE_MARKER"
  sed "s/OPERATION_ID/$operation_id/" "$DELETE_JOURNAL_SOURCE" > "$DELETE_JOURNAL"
  chmod 600 "$DELETE_JOURNAL"
  rm -rf -- "$DELETE_TRACKING"
  exit 19
fi
rm -f -- "$DELETE_JOURNAL"
exit 0
`
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DELETE_MARKER", marker)
	t.Setenv("DELETE_TRACKING", directory)
	t.Setenv("DELETE_JOURNAL", journalPath)
	t.Setenv("DELETE_JOURNAL_SOURCE", journalSource)
	server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
	handler := server.Handler()
	targetID := deletionTargetForTest(t, server, "example")
	request := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(
			http.MethodPost, "/api/sessions/example/delete",
			strings.NewReader(fmt.Sprintf(
				`{"force":false,"targetId":%q}`,
				targetID,
			)),
		)
		r.Header.Set("Origin", "https://workspace.example.test")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		return response
	}

	first := request()
	if first.Code != http.StatusAccepted {
		t.Fatalf("first deletion = %d %q", first.Code, first.Body.String())
	}
	operation := waitLifecycleOperation(t, server, "example")
	if operation.State != "failed" || operation.Phase != "validated" ||
		!strings.Contains(operation.Error, "exit status 19") {
		t.Fatalf("first deletion operation = %#v", operation)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("tracking still exists after simulated move: %v", err)
	}
	retryRequest := httptest.NewRequest(
		http.MethodPost, "/api/sessions/example/operation/retry",
		strings.NewReader(fmt.Sprintf(
			`{"receiptId":%q,"journalId":%q}`,
			operation.ReceiptID, operation.Options.JournalID,
		)),
	)
	retryRequest.Header.Set("Origin", "https://workspace.example.test")
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, retryRequest)
	if second.Code != http.StatusAccepted {
		t.Fatalf("retry deletion = %d %q", second.Code, second.Body.String())
	}
	operation = waitLifecycleOperation(t, server, "example")
	if operation.State != "complete" {
		t.Fatalf("retry deletion operation = %#v", operation)
	}
}

func TestShippedBrowserClientMatchesSessionAPI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the shipped browser contract test")
	}
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n" +
		"  thread_id: thread-1\n  socket_path: /run/dev-workspace-codex/app-server.sock\n" +
		"  client_version: 0.152.1\ncreation:\n  state: ready\n  initial_goal_sent: true\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	writeWebRuntimeAuthority(t, server, "example")
	controller := &browserContractCodex{transcript: codex.Transcript{
		ThreadID: "thread-1", Status: "idle", CollaborationMode: "default",
		Entries: []codex.TranscriptEntry{{Kind: "agentMessage", Text: "contract response"}},
	}}
	server.config.Codex = controller
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	legacyThread, err := http.Get(httpServer.URL + "/api/sessions/example/thread")
	if err != nil {
		t.Fatal(err)
	}
	defer legacyThread.Body.Close()
	if legacyThread.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(legacyThread.Body)
		t.Fatalf("legacy thread endpoint = %d: %s", legacyThread.StatusCode, body)
	}
	assetResponse, err := http.Get(httpServer.URL + "/codex/assets/conversation.js")
	if err != nil {
		t.Fatal(err)
	}
	defer assetResponse.Body.Close()
	if assetResponse.StatusCode != http.StatusOK {
		t.Fatalf("conversation browser module = %d", assetResponse.StatusCode)
	}
	asset, err := io.ReadAll(assetResponse.Body)
	if err != nil {
		t.Fatal(err)
	}
	modulePath := filepath.Join(t.TempDir(), "conversation.mjs")
	dependencies := []string{"uploads.js", "sync.js", "refresh.js", "questions.js", "citations.js", "retry.js", "retry_activity.js", "delivery_retry.js", "deliveries.js"}
	if bytes.Contains(asset, []byte("./goal-ui.js?")) {
		dependencies = append(dependencies, "goal-ui.js")
	}
	for _, name := range dependencies {
		dependency, err := http.Get(httpServer.URL + "/codex/assets/" + name)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(dependency.Body)
		dependency.Body.Close()
		if err != nil || dependency.StatusCode != http.StatusOK {
			t.Fatal("browser dependency unavailable", name, err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(modulePath), name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(modulePath, asset, 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(
		node, "browser_contract_test.cjs", httpServer.URL, server.config.BaseURL, modulePath,
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("browser contract failed: %v\n%s", err, output)
	}
	controller.mu.Lock()
	defer controller.mu.Unlock()
	answer := ""
	if choice, ok := controller.answers["choice"]; ok {
		if answers := choice["answers"]; len(answers) > 0 {
			answer = answers[0]
		}
	}
	if controller.message != "browser message" ||
		controller.messageID != "00000000-0000-4000-8000-000000000004" ||
		controller.sendRetryCount != 1 ||
		len(controller.acknowledged) != 1 ||
		controller.acknowledged[0] != "00000000-0000-4000-8000-000000000004" ||
		controller.actionContext != "" ||
		controller.queued != "queue message" ||
		controller.queueDeleted != "start" || controller.queueStarted != "queued-1" ||
		controller.settings.CollaborationMode != "plan" || !controller.interrupt ||
		controller.decision != "accept" || controller.snoozed != "question-1" || answer != "yes" {
		t.Fatalf("browser operations were not delivered: %#v", controller)
	}
}

type monitorTranscriptPagedCodex struct{ browserContractCodex }

func (c *monitorTranscriptPagedCodex) ReadThreadPage(ctx context.Context, thread, _ string) (codex.TranscriptPage, error) {
	transcript, err := c.ReadThread(ctx, thread)
	return codex.TranscriptPage{Transcript: transcript}, err
}

func TestMonitorTranscriptNativeHistoryHTTP(t *testing.T) {
	server := newTestServer(t)
	prepareInteractiveConversation(t, server, "example")
	ci, _ := monitorTranscriptSources()
	text := monitorTranscriptEnvelope(t, ci, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", Conclusion: "success"})
	server.config.Codex = &monitorTranscriptPagedCodex{browserContractCodex{transcript: codex.Transcript{ThreadID: "thread-1", Status: "idle", Entries: []codex.TranscriptEntry{{Kind: "userMessage", Text: text, ItemID: "notification", ClientUserMessageID: "original", ClientUserMessageDigest: "digest"}}}}}
	for _, path := range []string{"/api/sessions/example/thread", "/api/sessions/example/thread/page", "/api/sessions/example/thread/page?cursor=" + strings.Repeat("A", 32)} {
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		var transcript codex.Transcript
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &transcript) != nil || len(transcript.Entries) != 1 {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body.String())
		}
		entry := transcript.Entries[0]
		if entry.Kind != "userMessage" || entry.Text != text || entry.ClientUserMessageID != "original" || entry.ClientUserMessageDigest != "digest" || entry.Activity == nil || entry.Activity.Action != "monitorOutcome" || entry.Activity.Status != "passed" || entry.DisplayText == nil || strings.Contains(*entry.DisplayText, monitorOutcomePrefix) || entry.Details != text {
			t.Fatal("full/live/older-page notification changed canonical input or lost presentation", entry)
		}
	}
}

func TestRepositoryCacheDoesNotCrossArchiveTransition(t *testing.T) {
	server := newTestServer(t)
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\ncase \"$1\" in repo) printf 'main\\n' ;; run) printf '[]\\n' ;; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	server.repository.GH = gh
	updated := time.Now()
	repository := session.Repository{
		Name: "example", GitHub: "example-org/example", Branch: "feature", DefaultBranch: "master",
		InitialBaseSHA: strings.Repeat("1", 40), FinalHeadSHA: strings.Repeat("2", 40),
	}
	active := &session.Summary{Manifest: session.Manifest{Slug: "example", Repositories: []session.Repository{repository}}, UpdatedAt: updated}
	activeStatus := server.repositories(context.Background(), active)
	if len(activeStatus) != 1 || !strings.Contains(activeStatus[0].CompareURL, "master...feature") {
		t.Fatalf("active status = %#v", activeStatus)
	}
	archived := *active
	archived.Terminal = true
	archived.Archived = true
	archivedStatus := server.repositories(context.Background(), &archived)
	if len(archivedStatus) != 1 || !strings.Contains(archivedStatus[0].CompareURL, strings.Repeat("1", 40)+"..."+strings.Repeat("2", 40)) {
		t.Fatalf("archived status reused mutable cache: %#v", archivedStatus)
	}
}

func waitLifecycleOperation(t *testing.T, server *Server, slug string) lifecycleOperation {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		server.operationMu.Lock()
		operation := server.operations[slug]
		server.operationMu.Unlock()
		if operation.State == "complete" || operation.State == "failed" {
			return operation
		}
		if time.Now().After(deadline) {
			t.Fatalf("lifecycle operation did not finish: %#v", operation)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func deletionTargetForTest(t *testing.T, server *Server, slug string) string {
	t.Helper()
	summary, err := session.Find(server.config.Workspace, slug)
	if err != nil {
		t.Fatal(err)
	}
	targetID, err := lifecycleTargetIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	return targetID
}

func prepareInteractiveConversation(t *testing.T, server *Server, slug string) *session.Summary {
	t.Helper()
	directory := filepath.Join(server.config.Workspace, "work", slug)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: " + slug + "\ncodex:\n" +
		"  thread_id: thread-1\n  socket_path: /run/dev-workspace-codex/app-server.sock\n" +
		"  client_version: 0.152.1\ncreation:\n  state: ready\n  initial_goal_sent: true\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	writeWebRuntimeAuthority(t, server, slug)
	return &session.Summary{Manifest: session.Manifest{
		Slug: slug, Codex: session.Codex{ThreadID: "thread-1"},
	}}
}

func newTestServer(t *testing.T) *Server {
	return newTestServerWithTrustedOrigins(t, nil)
}

func newTestServerWithTrustedOrigins(t *testing.T, trustedOrigins []string) *Server {
	t.Helper()
	return newTestServerWithAuthority(t, trustedOrigins, filepath.Join(t.TempDir(), "authority"))
}

func newTestServerWithAuthority(t *testing.T, trustedOrigins []string, authorityDir string) *Server {
	t.Helper()
	// The host may have a real provider catalog; fixtures opt in explicitly.
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", filepath.Join(t.TempDir(), "absent-catalog.json"))
	workspace := t.TempDir()
	if err := os.MkdirAll(authorityDir, 0o700); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(t.TempDir(), "profile")
	if err := os.Symlink(t.TempDir(), profile); err != nil {
		t.Fatal(err)
	}
	server, err := New(Config{
		Workspace:      workspace,
		BaseURL:        "https://workspace.example.test",
		TrustedOrigins: trustedOrigins,
		DevSession:     fixtureDevSessionCommand(t, workspace, "/run/current-system/sw/bin/dev-session"),
		HostProfile:    profile,
		AuthorityDir:   authorityDir,
		CodexSocket:    "/run/dev-workspace-codex/app-server.sock",
		CodexVersion:   "0.152.1",
		UserStateRoot:  filepath.Join(t.TempDir(), "state"),
		Logger:         log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	return server
}

func runWebGit(t *testing.T, args ...string) {
	t.Helper()
	if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %s: %v", args, output, err)
	}
}

func webGitOutput(t *testing.T, args ...string) string {
	t.Helper()
	output, err := exec.Command("git", args...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(output)
}

func TestSessionDetailsReplaceClusterStateAfterStopAndReset(t *testing.T) {
	server := newTestServer(t)
	helper := filepath.Join(t.TempDir(), "provider")
	state := filepath.Join(server.config.Workspace, ".dev-clusters", "alpha", "clusters", "example")
	if err := os.MkdirAll(state, 0755); err != nil {
		t.Fatal(err)
	}
	server.clusters = cluster.Runner{Workspace: server.config.Workspace, Cache: &cluster.StatusCache{}, Providers: []cluster.Provider{{Name: "alpha", Label: "Alpha", Helper: helper}}}
	summary := &session.Summary{Manifest: session.Manifest{Schema: 1, Slug: "example"}, Interactive: true}
	read := func(script string) string {
		t.Helper()
		if err := os.WriteFile(helper, []byte("#!/bin/sh\n"+script+"\n"), 0755); err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		server.sessionDetails(response, httptest.NewRequest("GET", "/api/sessions/example/details", nil), summary)
		if response.Code != 200 {
			t.Fatal(response.Body.String())
		}
		var payload struct {
			ClustersHTML string `json:"clustersHTML"`
			ClusterCount int    `json:"clusterCount"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload.ClustersHTML
	}
	running := read(`printf '%s' '{"schema":2,"kind":"alpha","found":true,"state":"running","ready":true,"services":[{"label":"Web UI","accounts":[{"label":"Admin","fields":[{"label":"Password","value":"temporary-secret","secret":true}]}]}]}'`)
	if !strings.Contains(running, "temporary-secret") {
		t.Fatal("missing running credentials")
	}
	busy := read("exit 75")
	if !strings.Contains(busy, "temporary-secret") || !strings.Contains(busy, "Cluster is changing") {
		t.Fatalf("lost transition context: %s", busy)
	}

	if err := os.RemoveAll(state); err != nil {
		t.Fatal(err)
	}
	absent := read("exit 1")
	if strings.Contains(absent, "data-cluster=") || !strings.Contains(absent, "No development cluster state") {
		t.Fatalf("stale reset state: %s", absent)
	}
	if err := os.MkdirAll(state, 0755); err != nil {
		t.Fatal(err)
	}
	restarting := read("exit 75")
	if strings.Contains(restarting, "temporary-secret") || strings.Contains(restarting, ">running<") || strings.Contains(restarting, ">yes<") || !strings.Contains(restarting, ">changing<") {
		t.Fatalf("resurrected previous cluster: %s", restarting)
	}
	stopped := read(`printf '%s' '{"schema":2,"kind":"alpha","found":true,"state":"stopped","ready":false,"services":[]}'`)
	if strings.Contains(stopped, "temporary-secret") || !strings.Contains(stopped, ">stopped<") {
		t.Fatalf("stale stopped state: %s", stopped)
	}
}

func TestSessionDetailsRetainsDirectTeamRoster(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n" +
		"  socket_path: /run/dev-workspace-codex/app-server.sock\n  client_version: 0.152.1\n" +
		"creation:\n  state: ready\n  initial_goal_sent: true\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	writeWebRuntimeAuthority(t, server, "example")
	store, err := teamruntime.NewStore(server.config.UserStateRoot, server.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "example", "thread-1", true, func(roster *teamruntime.Roster) error {
		roster.Members = append(roster.Members, teamruntime.Member{
			Address: "implementer0", Role: "implementer", Thread: "member-thread", Model: "gpt-6-sol", Effort: "xhigh", State: "ready", AddedAt: time.Now().UTC(),
		}, teamruntime.Member{
			Address: "reviewer0", Role: "reviewer", Thread: "old-reviewer", State: "removed", AddedAt: time.Now().UTC(),
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	type details struct {
		TeamHTML     string   `json:"teamHTML"`
		ReadyMembers []string `json:"readyMembers"`
	}
	read := func(member string) details {
		t.Helper()
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/api/sessions/example/details?member="+member, nil))
		if response.Code != http.StatusOK {
			t.Fatal(response.Body.String())
		}
		var payload details
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	payload := read("implementer0")
	if !strings.Contains(payload.TeamHTML, "implementer0") || strings.Contains(payload.TeamHTML, "No team roster yet") {
		t.Fatalf("direct roster disappeared during refresh: %s", payload.TeamHTML)
	}
	if !strings.Contains(payload.TeamHTML, `data-action="add"`) ||
		!strings.Contains(payload.TeamHTML, `Removed members (1)`) ||
		!slices.Equal(payload.ReadyMembers, []string{"implementer0"}) {
		t.Fatalf("team controls disappeared during refresh: %#v", payload)
	}

	t.Run("runtime verification timeout", func(t *testing.T) {
		verify := server.config.VerifyThread
		t.Cleanup(func() { server.config.VerifyThread = verify })
		server.config.VerifyThread = func(context.Context, string, string) error { return context.DeadlineExceeded }
		if members := read("implementer0").ReadyMembers; members != nil {
			t.Fatalf("runtime verification timeout populated readyMembers: %v", members)
		}
		server.config.VerifyThread = verify
		if members := read("implementer0").ReadyMembers; !slices.Equal(members, []string{"implementer0"}) {
			t.Fatalf("ready member did not recover: %v", members)
		}
	})
	t.Run("removed member", func(t *testing.T) {
		if members := read("reviewer0").ReadyMembers; !slices.Equal(members, []string{"implementer0"}) {
			t.Fatalf("verified removal did not publish the ready list: %v", members)
		}
	})
	t.Run("retirement in progress", func(t *testing.T) {
		if _, err := store.Update(context.Background(), "example", "thread-1", false, func(roster *teamruntime.Roster) error {
			roster.Members[0].ProjectID = "11111111-1111-4111-8111-111111111111"
			roster.Members[0].RetireIntent = "replace"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if members := read("implementer0").ReadyMembers; members != nil {
			t.Fatalf("unready retained member was treated as removed: %v", members)
		}
	})
}

type memberPageProbe struct {
	conversation.Client
	calls int
}

type memberQueueProbe struct {
	*workspacecodex.Client
	policy codex.ThreadPolicy
	calls  int
}

func (probe *memberQueueProbe) QueueWithPolicy(_ context.Context, thread, text, id string, policy codex.ThreadPolicy) (codex.QueueEntry, error) {
	probe.calls++
	probe.policy = policy
	return codex.QueueEntry{ID: "queued-member", Text: text, ClientUserMessageID: id}, nil
}

func (probe *memberPageProbe) ReadThreadPage(_ context.Context, threadID, cursor string) (codex.TranscriptPage, error) {
	probe.calls++
	return codex.TranscriptPage{Transcript: codex.Transcript{
		ThreadID: threadID, Model: "stale-model", ReasoningEffort: "low",
	}}, nil
}

func TestMemberConversationUsesOnlyReadySessionMember(t *testing.T) {
	server := newTestServer(t)
	defer server.Close()
	server.config.Codex = workspacecodex.NewWithOptions(server.config.CodexSocket, server.config.Workspace,
		codex.ClientOptions{SubmissionLedgerPath: filepath.Join(t.TempDir(), "member-attempts.json")})
	server.config.HostProfile = ""
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n" +
		"  socket_path: /run/dev-workspace-codex/app-server.sock\n  client_version: 0.152.1\n" +
		"creation:\n  state: ready\n  initial_goal_sent: true\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	writeWebRuntimeAuthority(t, server, "example")
	store, err := teamruntime.NewStore(server.config.UserStateRoot, server.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "example", "thread-1", true, func(roster *teamruntime.Roster) error {
		roster.Members = append(roster.Members,
			teamruntime.Member{Address: "implementer0", Role: "implementer", Thread: "member-thread", Model: "gpt-6-sol", Effort: "xhigh", Behavior: "implementer", Access: "workspace_write", State: "ready", AddedAt: time.Now().UTC()},
			teamruntime.Member{Address: "reviewer0", Role: "reviewer", Thread: "old-reviewer", State: "removed", AddedAt: time.Now().UTC()},
		)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	page := httptest.NewRecorder()
	server.Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/example/?member=implementer0", nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `data-conversation-id="example~implementer0"`) ||
		!strings.Contains(page.Body.String(), `data-thread-id="member-thread"`) ||
		!strings.Contains(page.Body.String(), `<option value="implementer0" selected>`) {
		t.Fatalf("member page did not select the ready thread: %d %s", page.Code, page.Body.String())
	}
	request := conversation.ResolveRequest{ID: "example~implementer0", Operation: "thread"}
	target, err := server.resolveConversation(context.Background(), request)
	if err != nil || target.ThreadID != "member-thread" {
		t.Fatalf("ready member resolution = %#v, %v", target, err)
	}
	if _, ok := target.Client.(conversation.PromptResponder); !ok {
		t.Fatal("member conversation lost token-bound prompt responses")
	}
	if _, ok := target.Client.(conversation.QueueDeletionCompleter); !ok {
		t.Fatal("member conversation lost attachment-aware queue deletion")
	}
	if _, ok := target.Client.(conversation.TranscriptPageReader); !ok {
		t.Fatal("member conversation lost bounded transcript paging")
	}
	var memberClient memberConversationClient
	switch wrapped := target.Client.(type) {
	case memberPagedConversationClient:
		memberClient = wrapped.memberConversationClient
	case memberPagedPendingConversationClient:
		memberClient = wrapped.memberConversationClient
	default:
		t.Fatalf("unexpected member adapter %T", target.Client)
	}
	_, nativeRevisions := server.config.Codex.(pendingRevisionProvider)
	_, wrappedRevisions := target.Client.(pendingRevisionProvider)
	if nativeRevisions != wrappedRevisions {
		t.Fatal("member adapter changed optional pending capability")
	}
	probe := &memberPageProbe{Client: memberClient.Client}
	pagedClient := memberPagedConversationClient{memberConversationClient: memberClient}
	pagedClient.Client = probe
	pageResult, err := pagedClient.ReadThreadPage(context.Background(), "member-thread", "")
	if err != nil || pageResult.Model != "gpt-6-sol" || pageResult.ReasoningEffort != "xhigh" || probe.calls != 1 {
		t.Fatalf("member page policy = %#v, %v; reads = %d", pageResult, err, probe.calls)
	}
	if _, err := pagedClient.ReadThreadPage(context.Background(), "other-thread", ""); err == nil || probe.calls != 1 {
		t.Fatalf("member page accepted a different thread: %v; reads = %d", err, probe.calls)
	}
	firstOptions, err := memberClient.turnOptions("message", "message-1", "")
	if err != nil || firstOptions.ReasoningEffort != "xhigh" {
		t.Fatalf("member turn options = %#v, %v", firstOptions, err)
	}
	controller := server.config.Codex.(*workspacecodex.Client)
	if err := controller.PrepareSendWithOptions("member-thread", "message", "message-1", "", false, firstOptions); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "example", "thread-1", false, func(roster *teamruntime.Roster) error {
		roster.Members[0].Effort = "high"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	retryOptions, err := memberClient.turnOptions("message", "message-1", "")
	if err != nil || retryOptions.ReasoningEffort != "xhigh" {
		t.Fatalf("member retry changed original options: %#v, %v", retryOptions, err)
	}
	if attempted, err := memberClient.SendAttempted(context.Background(), "member-thread", "message", "message-1", ""); err != nil || !attempted {
		t.Fatalf("member retry discovery = %t, %v", attempted, err)
	}
	queueProbe := &memberQueueProbe{Client: controller}
	memberClient.Client = queueProbe
	memberClient.service.Catalog = &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}
	entry, err := memberClient.Queue(context.Background(), "member-thread", "queued member work", "queued-client")
	if err != nil || entry.ID != "queued-member" || queueProbe.calls != 1 || queueProbe.policy.Sandbox != "danger-full-access" || queueProbe.policy.ApprovalPolicy != "never" {
		t.Fatalf("member enqueue omitted installed execution policy: %#v, %#v, %v", entry, queueProbe.policy, err)
	}
	if _, err := memberClient.Queue(context.Background(), "other-thread", "queued member work", "queued-client"); err == nil || queueProbe.calls != 1 {
		t.Fatal("member queue accepted a different thread")
	}
	target.Release()
	for _, id := range []string{"example~reviewer0", "example~architect0", "example~bad-address", "other~implementer0"} {
		if target, err := server.resolveConversation(context.Background(), conversation.ResolveRequest{ID: id, Operation: "thread"}); err == nil {
			target.Release()
			t.Fatalf("unavailable member %q resolved", id)
		}
	}
}

func TestTeamRolesIncludeConfiguredCustomRolesAcrossPresets(t *testing.T) {
	presets := []teamruntime.Preset{
		{ID: "solo", Roles: []string{"lead"}},
		{ID: "default", Members: []teamruntime.MemberSpec{{Role: "implementer"}, {Role: "reviewer"}}},
		{ID: "security", Members: []teamruntime.MemberSpec{{Role: "security"}, {Role: "reviewer"}}},
	}
	roles := teamRoles(presets)
	want := []string{"implementer", "reviewer", "security"}
	if len(roles) != len(want) {
		t.Fatalf("role options = %#v", roles)
	}
	for index, role := range roles {
		if role.ID != want[index] {
			t.Fatalf("role options = %#v", roles)
		}
	}
}

// Embed the existing production collaborator interface; only public reads used
// by this admission test are replaced. No native persistence is fabricated.
type ordinaryRetainedCodex struct {
	*workspacecodex.Client
	cwd                       string
	unknown, unresolved, busy bool
	drift                     func()
}

func (client *ordinaryRetainedCodex) ProveArchivedRootThread(context.Context, string, string) (workspacecodex.ArchiveState, error) {
	return workspacecodex.ArchiveActive, nil
}

func (client *ordinaryRetainedCodex) ObserveThreadIdentity(_ context.Context, id, cwd, _ string, _ workspacecodex.ArchiveState) (workspacecodex.ThreadObservation, error) {
	if client.unresolved {
		return workspacecodex.ThreadObservation{}, errors.New("opaque submission proof failure")
	}
	if client.drift != nil {
		client.drift()
		client.drift = nil
	}
	diagnostics := []workspacecodex.ObservationDiagnostic{}
	if client.busy {
		diagnostics = append(diagnostics, workspacecodex.ObservationDiagnostic{Code: "queued_input", Category: "busy", Message: "Queued input."})
	}
	return workspacecodex.ThreadObservation{Schema: 1, ThreadID: id, Cwd: cwd, ActivityKnown: true, Idle: !client.busy, ActivityToken: strings.Repeat("a", 64), Diagnostics: diagnostics}, nil
}

func (client *ordinaryRetainedCodex) ListThreads(_ context.Context, options codex.ThreadListOptions) ([]codex.ThreadMetadata, *string, error) {
	threads := []codex.ThreadMetadata{{ID: "thread-1", Cwd: client.cwd, Source: "vscode"}}
	if client.unknown {
		threads = append(threads, codex.ThreadMetadata{ID: "foreign", Cwd: client.cwd, Source: "exec"})
	}
	return threads, nil, nil
}

func (client *ordinaryRetainedCodex) LoadedThreadIDs(context.Context) ([]string, error) {
	return []string{}, nil
}

func TestCreationlessConversationMutationRequiresCurrentRetainedProof(t *testing.T) {
	for _, scenario := range []string{"idle", "known busy", "submission unknown", "unknown writer", "root drift", "creation receipt"} {
		t.Run(scenario, func(t *testing.T) {
			server := newTestServer(t)
			defer server.Close()
			directory := filepath.Join(server.config.Workspace, "work", "example")
			if err := os.MkdirAll(directory, 0755); err != nil {
				t.Fatal(err)
			}
			writeWebTrackingFiles(t, directory, "active")
			manifest := "schema: 1\nslug: example\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: thread-1\n  socket_path: " + server.config.CodexSocket + "\n  client_version: 0.152.1\n"
			manifestPath := filepath.Join(directory, "portal.yml")
			if err := os.WriteFile(manifestPath, []byte(manifest), 0644); err != nil {
				t.Fatal(err)
			}
			writeWebRuntimeAuthority(t, server, "example")
			client := &ordinaryRetainedCodex{cwd: directory, busy: scenario == "known busy", unresolved: scenario == "submission unknown", unknown: scenario == "unknown writer"}
			server.config.Codex = client
			if scenario == "root drift" {
				client.drift = func() {
					if err := os.WriteFile(manifestPath, []byte(strings.Replace(manifest, "thread-1", "replacement", 1)), 0644); err != nil {
						t.Fatal(err)
					}
				}
			}
			if scenario == "creation receipt" {
				root := filepath.Join(server.operationStore.directory, "creations")
				if err := os.MkdirAll(root, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "example.old.json"), []byte(`{"state":"ready"}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// The old migration wrapper queried this command for every mutation.
			// Ordinary admission must use receipt/native owners without invoking it.
			marker := filepath.Join(t.TempDir(), "unexpected-status")
			command := filepath.Join(t.TempDir(), "dev-session")
			if err := os.WriteFile(command, []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 9\n"), 0755); err != nil {
				t.Fatal(err)
			}
			server.config.DevSession = command
			target, err := server.resolveConversation(context.Background(), conversation.ResolveRequest{ID: "example", Mutation: true, Operation: "message"})
			allowed := scenario == "idle" || scenario == "known busy"
			if (err == nil) != allowed {
				t.Fatalf("%s admission: %v", scenario, err)
			}
			if err == nil {
				defer target.Release()
				if target.ThreadID != "thread-1" || !target.Capabilities.Send {
					t.Fatalf("lost ordinary retained root/control: %#v", target)
				}
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("ordinary admission invoked migration status")
			}
			if scenario != "root drift" {
				data, err := os.ReadFile(manifestPath)
				if err != nil || string(data) != manifest {
					t.Fatal("admission fabricated creation or changed tracking")
				}
			}
		})
	}
}

// Test enrichment waits for the owner pass; HTTP cache reads themselves never wait.
func waitTestIndexRefresh(t *testing.T, server *Server, after time.Time) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		server.indexStatusMu.Lock()
		ready := server.indexStatusCache.created.After(after) && server.indexStatusWait == nil
		server.indexStatusMu.Unlock()
		if ready {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("background index refresh did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}
func refreshTestIndexStatus(t *testing.T, server *Server, response *httptest.ResponseRecorder) {
	t.Helper()
	server.indexStatusMu.Lock()
	before := server.indexStatusCache.created
	server.indexStatusRetryAt = time.Time{}
	server.indexStatusMu.Unlock()
	server.requestDisplayRefresh(true)
	waitTestIndexRefresh(t, server, before)
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/index-status?progress=1", nil))
}

// Rendered choices below are controlled browser data only. POST admission is
// tested separately; this does not attest an installed provider/runtime.
func TestPiNewSessionFormBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 for the existing Playwright fixture")
	}
	for _, mode := range []string{"pi-only", "pi-direct", "attachment-controls"} {
		t.Run(mode, func(t *testing.T) {
			s := creationSettingsTestServer(t)
			httpServer := httptest.NewUnstartedServer(nil)
			s.config.BaseURL = "https://" + httpServer.Listener.Addr().String()
			s.trustedOrigins = []string{s.config.BaseURL}
			handler := s.Handler()
			httpServer.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/fixture/pi-form" {
					data := pageData{CreationDate: "2026-11-13", AgentTeams: s.agentTeamsPage(), MaxMessageBytes: session.MaxMessageBytes}
					if r.URL.Query().Get("unavailable") == "" {
						data.PiCreation = &piCreationPage{Provider: "Builtin fixture", Digest: strings.Repeat("b", 64), Model: "model-lead", Thinking: "xhigh", ModelsJSON: `[{"model":"model-lead","label":"Lead model","thinking":["high","xhigh"]},{"model":"gpt-6.2-sol","label":"Solo model","thinking":["high"]}]`}
						if mode == "pi-direct" {
							digest, effort := strings.Repeat("c", 64), "high"
							if r.URL.Query().Get("previous") == "1" {
								digest, effort = strings.Repeat("d", 64), "xhigh"
							}
							data.PiCreation.ProviderOptionsJSON = fmt.Sprintf(`{"defaultProvider":"codex-lb","providers":[
								{"id":"codex-lb","label":"codex-lb","daybreak":false,"piProviderDigest":%q,"defaultModel":"model-lead","defaultEffort":"xhigh","models":[{"model":"model-lead","supportedReasoningEfforts":[{"reasoningEffort":"xhigh"}]}]},
								{"id":"openai","label":"Codex subscription","daybreak":true,"piProviderDigest":%q,"defaultModel":"model-lead","defaultEffort":%q,"models":[{"model":"model-lead","supportedReasoningEfforts":[{"reasoningEffort":%q}]}]}]}`, data.PiCreation.Digest, digest, effort, effort)
						}
					}
					s.render(w, "index", data)
					return
				}
				handler.ServeHTTP(w, r)
			})
			httpServer.StartTLS()
			defer httpServer.Close()
			command := exec.Command("node", "creation_settings_browser_test.cjs", httpServer.URL, mode)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("Pi form browser: %v\n%s", err, output)
			} else {
				t.Log(string(output))
			}
		})
	}
}

func TestInstructionFailureKeepsStartupDuplicateSuppression(t *testing.T) {
	server := newTestServer(t)
	prepareInteractiveConversation(t, server, "example")
	var output bytes.Buffer
	server.config.Logger = log.New(&output, "", 0)
	failure := errors.New("current instruction target unavailable")
	controller := &instructionReconcilingCodex{browserContractCodex: &browserContractCodex{}, failures: 2, failureErr: failure}
	server.config.Codex = controller
	server.operationWG.Add(1)
	server.reconcileThreadInstructions()
	if len(controller.threadIDs) != 3 || controller.deadlines != 3 {
		t.Fatal("retry/pending/deadline behavior changed", controller.threadIDs, controller.deadlines)
	}
	if strings.Count(output.String(), failure.Error()) != 1 {
		t.Fatal("duplicate natural retry failure logged", output.String())
	}
	if strings.Contains(output.String(), "NEVER_LOG") {
		t.Fatal("raw diagnostic text logged")
	}
}
