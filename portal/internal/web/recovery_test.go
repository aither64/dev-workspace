package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

// Keep the existing native recovery double while supplying the real client
// interface required by the team policy owner. Only the named reads/activation
// below are exercised by these controls.
type boundRecoveryTestCodex struct {
	*boundMemberCodex
	native *recoveryTestCodex
}

func (c *boundRecoveryTestCodex) ReadThreadMetadata(ctx context.Context, thread string, turns bool) (codex.ThreadMetadata, error) {
	return c.native.ReadThreadMetadata(ctx, thread, turns)
}
func (c *boundRecoveryTestCodex) RequireThreadTurnsIdle(ctx context.Context, thread string) error {
	return c.native.RequireThreadTurnsIdle(ctx, thread)
}
func (c *boundRecoveryTestCodex) PromptsWithItems(ctx context.Context, thread string) ([]codex.Prompt, error) {
	if thread != "root-child" && thread != "member-child" {
		return nil, errors.New("unexpected current prompt target")
	}
	return c.native.PromptsWithItems(ctx, "thread-1")
}
func (c *boundRecoveryTestCodex) ListQueue(ctx context.Context, thread string) ([]codex.QueueEntry, error) {
	return c.native.ListQueue(ctx, thread)
}
func (c *boundRecoveryTestCodex) HasActiveGoal(ctx context.Context, thread string) (bool, error) {
	return c.native.HasActiveGoal(ctx, thread)
}
func (c *boundRecoveryTestCodex) ActivateThread(ctx context.Context, thread string, policy codex.ThreadPolicy) error {
	return c.native.ActivateThread(ctx, thread, policy)
}

func boundRecoveryFixture(t *testing.T) (*Server, *recoveryTestCodex, *session.Summary, *teamruntime.Store, string) {
	t.Helper()
	s, c, summary := recoveryNoticeTestServer(t)
	oldSocket := s.config.CodexSocket
	socket := filepath.Join(filepath.Dir(oldSocket), "registered", "app-server.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(oldSocket, socket); err != nil {
		t.Fatal(err)
	}
	s.config.CodexSocket = socket
	s.config.AuthorityDir = filepath.Join(filepath.Dir(socket), "authority")
	if err := os.MkdirAll(s.config.AuthorityDir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("schema: 6\nslug: example\nrepositories: []\ncodex:\n  thread_id: thread-1\n  socket_path: %s\n  client_version: 0.172.0\n  binding_schema: 3\n  binding_origin_schema: 1\ncreation:\n  state: ready\n  initial_goal_sent: true\n", socket)
	if err := os.WriteFile(filepath.Join(s.config.Workspace, "work", "example", "portal.yml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	catalog := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(catalog, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
	state := codexproviders.State{Schema: 3, Workspace: "registered", Root: s.config.Workspace, Socket: socket, Active: "openai", BindingRevision: 2, Bindings: map[string]codexproviders.SessionBinding{"example": {RootThreadID: "thread-1", Incarnation: strings.Repeat("a", 64), Revision: 2, Conversations: map[string]codexproviders.ConversationBinding{
		"thread-1": {Member: "lead", ThreadID: "root-child", Provider: "openai", OperationID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", EvidenceDigest: strings.Repeat("c", 64)}, "member-origin": {Member: "implementer0", ThreadID: "member-child", Provider: "openai", OperationID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", EvidenceDigest: strings.Repeat("c", 64)}}}}}
	authority := session.RuntimeAuthority{Schema: 3, State: "ready", Slug: "example", Workspace: s.config.Workspace, TmuxSocket: "/run/dev-workspace-tmux/tmux.sock", TmuxSessionID: "$1", TmuxIdentity: strings.Repeat("a", 64), CodexThreadID: "thread-1", CodexActiveThreadID: "root-child", CodexBindingRevision: 2, CodexSocketPath: socket, CodexClientVersion: "0.172.0"}
	statePath, err := codexproviders.StatePath(s.config.UserStateRoot, "registered")
	if err != nil {
		t.Fatal(err)
	}
	for path, value := range map[string]any{statePath: state, filepath.Join(s.config.AuthorityDir, "example.json"): authority} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(value)
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	tmux, err := os.ReadFile(s.config.Tmux)
	if err != nil {
		t.Fatal(err)
	}
	tmux = []byte(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(string(tmux), oldSocket, socket), "thread-1", "root-child"), "0.152.1", "0.172.0"))
	if err := os.WriteFile(s.config.Tmux, tmux, 0700); err != nil {
		t.Fatal(err)
	}
	client := workspacecodex.NewWithOptions(socket, s.config.Workspace, codex.ClientOptions{})
	t.Cleanup(client.Close)
	s.config.Codex = &boundRecoveryTestCodex{boundMemberCodex: &boundMemberCodex{Client: client}, native: c}
	s.config.VerifyThread = func(_ context.Context, thread, cwd string) error {
		if (thread != "root-child" && thread != "member-child") || cwd != filepath.Join(s.config.Workspace, "work", "example") {
			return errors.New("not a current target")
		}
		return nil
	}
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "example", "thread-1", true, func(r *teamruntime.Roster) error {
		r.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Thread: "member-origin", State: "ready", Behavior: "general", Purpose: "general", Instructions: "Retained member task.", Access: "workspace_write", AddedAt: time.Now().UTC()}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	epoch, err := session.SocketIdentity(socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.recoveryStore().Update(context.Background(), "example", func(r *session.Recovery) error {
		r.SocketPath = socket
		r.SocketIdentity = epoch
		r.Automatic = false
		r.ActiveThreads = []string{"root-child"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	summary, err = session.Find(s.config.Workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	summary.Interactive = true
	return s, c, summary, store, statePath
}

func TestRecoveryStatusDuringProviderSwitch(t *testing.T) {
	for _, phase := range []string{"applying", "recovery-required", "applied"} {
		for _, affected := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/affected=%t", phase, affected), func(t *testing.T) {
				s, _, summary, _, path := boundRecoveryFixture(t)
				selected, err := filepath.EvalSymlinks(s.config.HostProfile)
				if err != nil {
					t.Fatal(err)
				}
				s.config.PackageRoot, s.config.WorkspaceName = selected, "registered"
				writeWorkerReaderJSON(t, filepath.Join(selected, "share/workspace-portal/runtime-contract.json"), map[string]int{
					"codexProviderBindingStateSchema": 4, "codexProviderForkTransitionPolicy": 2, "codexRuntimeAuthoritySchema": 4,
				})
				bytes, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var state codexproviders.State
				if err := json.Unmarshal(bytes, &state); err != nil {
					t.Fatal(err)
				}
				state.Schema, state.Workers = 4, map[string]codexproviders.WorkerSelection{}
				slug := "other"
				if affected {
					slug = summary.Slug
				}
				state.Operation = &codexproviders.Operation{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Target: "openai", CatalogDigest: strings.Repeat("a", 64), Phase: phase, Blockers: []string{}, Strategy: "fork-v2", Session: slug, Stage: "preparing", Sessions: []string{slug}, Roots: map[string]string{slug: "thread-1"}}
				if phase == "applied" {
					state.Operation.Stage = "restoring-terminals"
				}
				writeWorkerReaderJSON(t, path, state)
				// Real normalization loses passive routing during a reserved binding.
				s.normalizeInteractivity(context.Background(), summary)
				if affected && phase != "applied" && summary.Interactive {
					t.Fatal("switch granted interactivity")
				}
				// Also cover genuinely stopped runtime presence for terminal/unrelated operations.
				summary.Interactive = false
				status := s.recoveryStatus(summary)
				want := "stopped"
				if affected && phase != "applied" {
					want = "unavailable"
				}
				if status.State != want || !status.ExecutionHeld {
					t.Fatalf("got %+v, want %s and held", status, want)
				}
				if want == "unavailable" && !strings.Contains(status.Error, "provider transition") {
					t.Fatalf("missing switch reason: %+v", status)
				}
				summary.Archived = true
				if got := s.recoveryStatus(summary); got.State != "stopped" {
					t.Fatalf("archive changed: %+v", got)
				}
			})
		}
	}
}

func TestBoundRecoveryPublishesOnlyCurrentGrantsAndPreservesOrigin(t *testing.T) {
	s, c, summary, _, _ := boundRecoveryFixture(t)
	ctx := context.Background()
	epoch, err := session.SocketIdentity(s.config.CodexSocket)
	if err != nil {
		t.Fatal(err)
	}
	if s.recoveryHeld(summary.Slug, "root-child") || !s.recoveryHeld(summary.Slug, "thread-1") || !s.recoveryHeld(summary.Slug, "member-origin") {
		t.Fatal("ancestor/current grant confused")
	}
	if err := s.publishRecovery(ctx, summary.Slug, "thread-1", "member-origin", epoch); err == nil {
		t.Fatal("ancestor received recovery grant")
	}
	if err := s.publishRecovery(ctx, summary.Slug, "thread-1", "member-child", epoch); err != nil {
		t.Fatal(err)
	}
	record, err := s.recoveryStore().Load(summary.Slug)
	if err != nil || record.Automatic || record.ThreadID != "thread-1" || !record.Active("member-child", epoch) || record.Active("member-origin", epoch) || len(c.calls) != 0 {
		t.Fatal("grant publication changed origin/preference or native state", record, c.calls, err)
	}
	if err := s.loadRecovery(ctx, summary.Slug, "thread-1", "member-origin", "implementer0"); err == nil {
		t.Fatal("ancestor activated")
	}
	if err := s.loadRecovery(ctx, summary.Slug, "thread-1", "member-child", "implementer0"); err != nil {
		t.Fatal("current child activation failed", err)
	}
	if len(c.calls) != 1 || c.calls[0] != "resume:member-child" {
		t.Fatal("activation used wrong target", c.calls)
	}
}

func installRecoveryFailureHelper(t *testing.T, s *Server, code string) string {
	t.Helper()
	helper, calls := filepath.Join(t.TempDir(), "dev-session"), filepath.Join(t.TempDir(), "calls")
	prior := "'" + strings.ReplaceAll(s.config.DevSession, "'", "'\"'\"'") + "'"
	script := "#!/bin/sh\nif [ \"$1\" != resume ]; then exec " + prior + " \"$@\"; fi\nprintf '%s\\n' \"$*\" >> '" + calls + "'\necho 'another dev-session command is changing example' >&2\nexit " + code + "\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	s.config.DevSession = helper
	return calls
}

func failRecoveryHelper(t *testing.T, s *Server, code string) string {
	t.Helper()
	calls := installRecoveryFailureHelper(t, s, code)
	s.restoreRuntime(context.Background(), "example")
	return calls
}

func TestRecoveryTemporaryFailureRetiresAfterRuntimeBecomesLive(t *testing.T) {
	for _, kind := range []string{"active", "idle", "queue", "goal", "unknown", "original"} {
		t.Run(kind, func(t *testing.T) {
			s, c, summary := recoveryNoticeTestServer(t)
			ctx := context.Background()
			c.status = map[string]any{"type": "notLoaded"}
			want := "waiting"
			switch kind {
			case "active":
				want = "active"
			case "idle", "original":
				want = "idle"
			case "queue":
				c.queue = []codex.QueueEntry{{ID: "old", Text: "saved request"}}
			case "goal":
				c.goal = true
			case "unknown":
				want = "unavailable"
				c.status = map[string]any{"type": "systemError"}
			}
			var original codex.SendReceipt
			if kind == "original" {
				c.sendErr = &codex.UnknownSendOutcomeError{Err: errors.New("lost receipt")}
				original, _ = c.browserContractCodex.Send(ctx, "thread-1", "original", "original-id", "")
			}
			if err := s.recoveryStore().Update(ctx, "example", func(record *session.Recovery) error {
				record.Continuation = &session.RecoveryContinuation{RequestID: "existing-decision", Prompt: true}
				if kind == "active" {
					record.ActiveThreads = []string{"thread-1"}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			calls := failRecoveryHelper(t, s, "75")
			if status := s.recoveryStatus(summary); status.State != "failed" || !status.Retry {
				t.Fatal("fixture did not exercise actual temporary helper failure", status)
			}
			before, err := s.recoveryStore().Load("example")
			if err != nil {
				t.Fatal(err)
			}
			beforeSends, beforeQueue := c.sendCount, append([]codex.QueueEntry(nil), c.queue...)
			if s.recoverRuntimeSession(ctx, *summary, time.Now().Add(time.Hour), make(chan struct{}, 2)) {
				t.Fatal("live runtime launched another restore during backoff")
			}
			status := s.recoveryStatus(summary)
			if status.State != want || status.ExecutionHeld != (kind != "active") {
				t.Fatal("live runtime retained admission failure or lost work blocker", status)
			}
			after, err := s.recoveryStore().Load("example")
			if err != nil || !reflect.DeepEqual(before, after) || len(c.calls) != 0 || c.sendCount != beforeSends || !reflect.DeepEqual(beforeQueue, c.queue) {
				t.Fatal("reconciliation changed permission, continuation or executed work", before, after, c.calls, err)
			}
			if kind == "original" {
				receipt, found, err := c.ReconcileSend(ctx, "thread-1", "original", "original-id", "")
				var unknown *codex.UnknownSendOutcomeError
				if !errors.As(err, &unknown) || receipt != original || found || c.sendCount != beforeSends {
					t.Fatal("unknown original changed", receipt, found, err)
				}
			}
			if data, err := os.ReadFile(calls); err != nil || !bytes.Equal(data, []byte("resume example --as-is\n")) {
				t.Fatal("helper was replayed", string(data), err)
			}
		})
	}
}

func TestRecoverySweepReadsPermissionOnce(t *testing.T) {
	for _, bound := range []bool{false, true} {
		for _, temporary := range []bool{false, true} {
			t.Run(fmt.Sprintf("bound=%t/temporary=%t", bound, temporary), func(t *testing.T) {
				var s *Server
				var c *recoveryTestCodex
				var summary *session.Summary
				if bound {
					s, c, summary, _, _ = boundRecoveryFixture(t)
					selected, err := filepath.EvalSymlinks(s.config.HostProfile)
					if err != nil {
						t.Fatal(err)
					}
					s.config.PackageRoot, s.config.WorkspaceName = selected, "registered"
					writeWorkerReaderJSON(t, filepath.Join(selected, "share/workspace-portal/runtime-contract.json"), map[string]int{
						"codexProviderBindingStateSchema": 3, "codexProviderForkTransitionPolicy": 1, "codexRuntimeAuthoritySchema": 3,
					})
				} else {
					s, c, summary = recoveryNoticeTestServer(t)
				}
				if err := s.requireProviderAdmission(summary.Slug); err != nil {
					t.Fatal("fixture cannot enter recovery sweep", err)
				}
				ctx := context.Background()
				if err := s.recoveryStore().Update(ctx, summary.Slug, func(record *session.Recovery) error {
					record.Automatic = true
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				before, err := s.recoveryStore().Load(summary.Slug)
				if err != nil {
					t.Fatal(err)
				}
				digest := sha256.Sum256([]byte(s.config.Workspace))
				path := filepath.Join(s.config.UserStateRoot, "session-recovery", hex.EncodeToString(digest[:]), summary.Slug+".json")
				watch := watchRouteFiles(t, map[string]string{"recovery": path})
				verify, verifies := s.config.VerifyThread, 0
				s.config.VerifyThread = func(ctx context.Context, thread, cwd string) error {
					verifies++
					return verify(ctx, thread, cwd)
				}
				wantReads, wantVerifies := 1, 2
				if temporary {
					wantReads, wantVerifies = 2, 4
				}
				for range 4 {
					if temporary {
						s.setRecoveryStatus(summary.Slug, recoveryStatus{State: "failed", Retry: true, ExecutionHeld: true, Error: "temporary runtime refusal"})
					}
					verifies = 0
					if s.recoverRuntimeSession(ctx, *summary, time.Now().Add(time.Hour), make(chan struct{}, 2)) {
						t.Fatal("live runtime launched another restore")
					}
					if got := watch.drain(t)["recovery"]; got != wantReads {
						t.Fatalf("recovery reads = %d, want %d; runtime observation repeated execution-hold work", got, wantReads)
					}
					if verifies != wantVerifies || s.recoveryOperations[summary.Slug].State != "" {
						t.Fatalf("runtime observation or temporary retirement skipped: verifies=%d status=%+v", verifies, s.recoveryOperations[summary.Slug])
					}
				}
				after, err := s.recoveryStore().Load(summary.Slug)
				if err != nil || !reflect.DeepEqual(before, after) || len(c.calls) != 0 || c.sendCount != 0 {
					t.Fatal("passive recovery changed permission or executed work", before, after, c.calls, err)
				}
			})
		}
	}
}

func TestRuntimePresenceLeavesExecutionHoldToControls(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprintf("bound=%t", bound), func(t *testing.T) {
			var s *Server
			var summary *session.Summary
			target := "thread-1"
			if bound {
				s, _, summary, _, _ = boundRecoveryFixture(t)
				target = "root-child"
			} else {
				s, _, summary = recoveryNoticeTestServer(t)
			}
			epoch, err := session.SocketIdentity(s.config.CodexSocket)
			if err != nil {
				t.Fatal(err)
			}
			for _, active := range []bool{false, true, false} {
				if err := s.recoveryStore().Update(context.Background(), summary.Slug, func(record *session.Recovery) error {
					record.SocketIdentity = epoch
					record.ActiveThreads = []string{}
					if active {
						record.ActiveThreads = append(record.ActiveThreads, target)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				checked := *summary
				s.normalizeRuntimePresence(context.Background(), &checked)
				if !checked.Interactive || !checked.ExecutionHeld || checked.Tmux.CodexThreadID != target {
					t.Fatal("runtime presence computed or granted execution permission", checked)
				}
				s.normalizeInteractivity(context.Background(), &checked)
				if !checked.Interactive || checked.ExecutionHeld == active || checked.Tmux.CodexThreadID != target {
					t.Fatal("full normalization lost the fresh current-target hold", checked)
				}
			}
		})
	}
}

func TestRecoveryTemporaryFailureKeepsUnprovenOrHardFailures(t *testing.T) {
	for _, refusal := range []string{"hard", "automatic", "root", "socket", "generation", "provider", "lifecycle", "creation", "creation-job", "runtime", "native"} {
		t.Run(refusal, func(t *testing.T) {
			s, c, summary := recoveryNoticeTestServer(t)
			code := "75"
			if refusal == "hard" {
				code = "1"
			}
			calls := failRecoveryHelper(t, s, code)
			observed := s.recoveryOperations["example"]
			switch refusal {
			case "automatic":
				if err := s.recoveryStore().Update(context.Background(), "example", func(record *session.Recovery) error { record.Automatic = false; return nil }); err != nil {
					t.Fatal(err)
				}
			case "root":
				summary.Codex.ThreadID = "different-root"
			case "socket":
				summary.Codex.SocketPath = "/different.sock"
			case "generation":
				if err := os.Remove(s.config.HostProfile); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), s.config.HostProfile); err != nil {
					t.Fatal(err)
				}
			case "provider":
				stateRoot := s.config.UserStateRoot
				providerTestCatalog(t, s, "http://127.0.0.1:1")
				s.config.UserStateRoot = stateRoot
				path, _ := codexproviders.StatePath(stateRoot, s.config.WorkspaceName)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				state := codexproviders.State{Schema: 2, Workspace: s.config.WorkspaceName, Root: s.config.Workspace, Socket: s.config.CodexSocket, Active: "pool", Operation: &codexproviders.Operation{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Target: "openai", CatalogDigest: strings.Repeat("a", 64), Phase: "applying", Strategy: "scoped-v1", Session: "example", Stage: "preparing", Sessions: []string{"example"}, Roots: map[string]string{"example": "thread-1"}}}
				data, _ := json.Marshal(state)
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				if s.requireProviderAdmission("example") == nil {
					t.Fatal("fixture did not reserve provider")
				}
			case "lifecycle":
				dir := filepath.Join(s.config.Workspace, "worktrees", ".locks")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "example.archive.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			case "creation":
				path := filepath.Join(s.config.Workspace, "work", "example", "portal.yml")
				data, _ := os.ReadFile(path)
				if err := os.WriteFile(path, bytes.ReplaceAll(data, []byte("state: ready"), []byte("state: creating")), 0600); err != nil {
					t.Fatal(err)
				}
			case "creation-job":
				s.creations["example"] = creationReceipt{State: "running"}
			case "runtime":
				if err := os.Remove(filepath.Join(s.config.AuthorityDir, "example.json")); err != nil {
					t.Fatal(err)
				}
			case "native":
				s.config.VerifyThread = func(context.Context, string, string) error { return errors.New("native identity unknown") }
			}
			s.retireTemporaryRecovery(context.Background(), summary, observed)
			if got := s.recoveryOperations["example"]; got != observed || len(c.calls) != 0 || c.sendCount != 0 {
				t.Fatal("unproven recovery cleared or dispatched", got, observed, c.calls)
			}
			if data, err := os.ReadFile(calls); err != nil || string(data) != "resume example --as-is\n" {
				t.Fatal("repeated helper", string(data), err)
			}
		})
	}
}

func TestRecoveryTemporaryFailurePreservesReplacementAndOwningJob(t *testing.T) {
	for _, replacement := range []string{"hard", "temporary", "job", "closing"} {
		t.Run(replacement, func(t *testing.T) {
			s, _, summary := recoveryNoticeTestServer(t)
			failRecoveryHelper(t, s, "75")
			observed := s.recoveryOperations["example"]
			entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			verify := s.config.VerifyThread
			first := true
			s.config.VerifyThread = func(ctx context.Context, thread, cwd string) error {
				if first {
					first = false
					close(entered)
					<-release
				}
				return verify(ctx, thread, cwd)
			}
			go func() { defer close(done); s.retireTemporaryRecovery(context.Background(), summary, observed) }()
			<-entered
			newer := recoveryStatus{State: "failed", Error: "new identity refusal"}
			switch replacement {
			case "temporary":
				newer.Retry = true
			case "job":
				jobRelease := make(chan struct{})
				if !s.launchRecovery("example", func() { <-jobRelease }) {
					t.Fatal("job refused")
				}
				defer close(jobRelease)
				// Even an identical snapshot must survive while a job owns it.
				newer = observed
			case "closing":
				s.Close()
				newer = observed
			}
			s.setRecoveryStatus("example", newer)
			close(release)
			<-done
			if got := s.recoveryOperations["example"]; got != newer {
				t.Fatal("newer recovery was retired", got, newer)
			}
		})
	}
}

func TestRecoveryContinueUsesFreshDecisionAfterActivationStopAndSocketLoss(t *testing.T) {
	s, c := recoveryTestServer(t)
	ctx := context.Background()
	first, err := s.acceptContinuation(ctx, "example", "thread-1", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.continueRecovery(ctx, "example", "thread-1", first); err != nil {
		t.Fatal(err)
	}
	record, err := s.recoveryStore().Load("example")
	if err != nil || record.Continuation != nil {
		t.Fatal("completed decision retained", record, err)
	}
	c.queue = nil // The native worker consumed the first prompt.
	if err := s.recoveryStore().Set(ctx, "example", "thread-1", s.config.CodexSocket, false, false); err != nil {
		t.Fatal(err)
	}
	if err := s.recoveryStore().Set(ctx, "example", "thread-1", s.config.CodexSocket, true, false); err != nil {
		t.Fatal(err)
	}
	second, err := s.acceptContinuation(ctx, "example", "thread-1", "second")
	if err != nil || second != "second" {
		t.Fatal("stop reused completed receipt", second, err)
	}
	if err := s.continueRecovery(ctx, "example", "thread-1", second); err != nil {
		t.Fatal(err)
	}
	c.queue = nil
	// Simulate losing only App Server: tmux and portal survive, so Set need not run.
	if err := os.Remove(s.config.CodexSocket); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", s.config.CodexSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	third, err := s.acceptContinuation(ctx, "example", "thread-1", "third")
	if err != nil || third != "third" {
		t.Fatal("socket loss reused receipt", third, err)
	}
	if err := s.continueRecovery(ctx, "example", "thread-1", third); err != nil {
		t.Fatal(err)
	}
	if len(c.queue) != 1 || c.queue[0].ClientUserMessageID != "third" {
		t.Fatal("new recovery did not continue", c.queue)
	}
}

func TestRecoveryHelperTemporaryFailureRemainsEligibleForAutomaticRetry(t *testing.T) {
	s, _ := recoveryTestServer(t)
	marker := filepath.Join(t.TempDir(), "first-attempt")
	helper := filepath.Join(t.TempDir(), "dev-session")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nif [ ! -e '"+marker+"' ]; then touch '"+marker+"'; echo 'native request temporarily unavailable' >&2; exit 75; fi\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s.config.DevSession = helper
	s.restoreRuntime(context.Background(), "example")
	failed := s.recoveryOperations["example"]
	if failed.State != "failed" || !failed.Retry {
		t.Fatal("transient helper failure became permanent", failed)
	}
	s.restoreRuntime(context.Background(), "example")
	if status := s.recoveryOperations["example"]; status.State != "waiting" {
		t.Fatal("retry did not restore runtime", status)
	}
	if err := os.WriteFile(helper, []byte("#!/bin/sh\necho 'identity refused' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s.restoreRuntime(context.Background(), "example")
	if status := s.recoveryOperations["example"]; status.State != "failed" || status.Retry {
		t.Fatal("identity refusal became automatic retry", status)
	}
}

type recoveryDeletionCodex struct {
	*recoveryTestCodex
	deleted, completed, reconciled bool
}

func (c *recoveryDeletionCodex) DeleteQueueEntryWithCompletion(_ context.Context, _, _ string, complete func() error) error {
	c.deleted = true
	if err := complete(); err != nil {
		return err
	}
	c.completed = true
	return nil
}
func (c *recoveryDeletionCodex) ReconcileQueueDeletionsWithCompletion(_ context.Context, _ string, complete func(string) error) error {
	c.reconciled = true
	return complete("interrupted-deletion")
}

func TestRecoveryHeldQueuePreservesAttachmentDeletionCompletion(t *testing.T) {
	s, base := recoveryTestServer(t)
	c := &recoveryDeletionCodex{recoveryTestCodex: base}
	client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
	if err := client.DeleteQueueEntryWithCompletion(context.Background(), "thread-1", "entry", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := (recoveryPagedConversationClient{client}).ReconcileQueueDeletionsWithCompletion(context.Background(), "thread-1", func(id string) error {
		if id != "interrupted-deletion" {
			t.Fatal(id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !c.deleted || !c.completed || !c.reconciled || len(base.calls) != 0 || !s.recoveryHeld("example", "thread-1") {
		t.Fatal("deletion lost completion or loaded thread", c)
	}
}

type recoveryTestCodex struct {
	*browserContractCodex
	queue          []codex.QueueEntry
	goal           bool
	calls          []string
	failActivation bool
	workspace      string
	status         map[string]any
	turnsErr       error
	notPrepared    bool
	preparations   int
	beforeSend     func()
	beforeMode     func()
	modeErr        error
}

func (c *recoveryTestCodex) LoadedThreadIDs(context.Context) ([]string, error) { return nil, nil }
func (c *recoveryTestCodex) HasActiveGoal(context.Context, string) (bool, error) {
	return c.goal, nil
}
func (c *recoveryTestCodex) ListQueue(context.Context, string) ([]codex.QueueEntry, error) {
	return c.queue, nil
}
func (c *recoveryTestCodex) Queue(_ context.Context, thread, text, id string) (codex.QueueEntry, error) {
	c.calls = append(c.calls, "queue/add:"+thread)
	for _, entry := range c.queue {
		if entry.ClientUserMessageID == id {
			return entry, nil
		}
	}
	entry := codex.QueueEntry{ID: "entry-" + id, Text: text, ClientUserMessageID: id}
	c.queue = append(c.queue, entry)
	return entry, nil
}
func (c *recoveryTestCodex) ActivateThread(_ context.Context, thread string, _ codex.ThreadPolicy) error {
	c.calls = append(c.calls, "resume:"+thread)
	if c.failActivation {
		return errors.New("lost activation response")
	}
	return nil
}

func (c *recoveryTestCodex) ReadThreadMetadata(_ context.Context, thread string, _ bool) (codex.ThreadMetadata, error) {
	status := c.status
	if status == nil {
		status = map[string]any{"type": "idle"}
	}
	return codex.ThreadMetadata{ID: thread, Cwd: filepath.Join(c.workspace, "work", "example"), Status: status}, nil
}
func (c *recoveryTestCodex) RequireThreadTurnsIdle(context.Context, string) error { return c.turnsErr }
func (c *recoveryTestCodex) PrepareSendWithOptions(thread, text, id, action string, steered bool, _ codex.TurnOptions) error {
	c.preparations++
	return c.PrepareSend(thread, text, id, action, steered)
}
func (c *recoveryTestCodex) IsPreparedSendWithOptions(_, _, _, _ string, _ codex.TurnOptions) (bool, error) {
	return !c.notPrepared, nil
}
func (c *recoveryTestCodex) ReconcileSendWithOptions(ctx context.Context, thread, text, id, action string, _ codex.TurnOptions) (codex.SendReceipt, bool, error) {
	return c.ReconcileSend(ctx, thread, text, id, action)
}
func (c *recoveryTestCodex) SendRecoveredWithOptions(ctx context.Context, thread, text, id, action string, _ codex.TurnOptions) (codex.SendReceipt, error) {
	c.calls = append(c.calls, "send:"+thread)
	if c.beforeSend != nil {
		c.beforeSend()
	}
	return c.Send(ctx, thread, text, id, action)
}
func (c *recoveryTestCodex) UpdateThreadSettings(ctx context.Context, thread string, update codex.ThreadSettingsUpdate) (codex.ThreadSettings, error) {
	c.calls = append(c.calls, "mode:"+thread)
	if c.beforeMode != nil {
		c.beforeMode()
	}
	if c.modeErr != nil {
		return codex.ThreadSettings{}, c.modeErr
	}
	return c.browserContractCodex.UpdateThreadSettings(ctx, thread, update)
}

func recoveryTestServer(t *testing.T) (*Server, *recoveryTestCodex) {
	t.Helper()
	s := newTestServer(t)
	s.config.RecoverSessions = true
	socketDir, err := os.MkdirTemp("", "recovery-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(socketDir) })
	s.config.CodexSocket = filepath.Join(socketDir, "codex.sock")
	listener, err := net.Listen("unix", s.config.CodexSocket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	dir := filepath.Join(s.config.Workspace, "work", "example")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, dir, "active")
	manifest := "schema: 1\nslug: example\ncodex:\n  thread_id: thread-1\n  socket_path: " + s.config.CodexSocket + "\n  client_version: 0.152.1\ncreation:\n  state: ready\n  initial_goal_sent: true\n"
	if err := os.WriteFile(filepath.Join(dir, "portal.yml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	c := &recoveryTestCodex{browserContractCodex: &browserContractCodex{emptyPrompts: true}, workspace: s.config.Workspace}
	s.config.Codex = c
	writeWebRuntimeAuthority(t, s, "example")
	if err := s.recoveryStore().Set(context.Background(), "example", "thread-1", s.config.CodexSocket, true, false); err != nil {
		t.Fatal(err)
	}
	return s, c
}

func TestRecoveryColdSendRefusesOlderWorkBeforeLoading(t *testing.T) {
	for _, work := range []string{"queue", "goal", "active", "unknown", "turn", "pending"} {
		t.Run(work, func(t *testing.T) {
			s, c := recoveryTestServer(t)
			switch work {
			case "queue":
				c.queue = []codex.QueueEntry{{ID: "old", Text: "older request", ClientUserMessageID: "old-id"}}
			case "goal":
				c.goal = true
			case "active":
				c.status = map[string]any{"type": "active"}
			case "unknown":
				c.status = map[string]any{"type": "systemError"}
			case "pending":
				c.emptyPrompts = false
			case "turn":
				c.turnsErr = errors.New("latest turn is in progress")
			}
			client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
			_, err := client.Send(context.Background(), "thread-1", "new request", "new-id", "")
			var unsent *codex.MessageNotSentError
			if !errors.As(err, &unsent) || unsent.Retryable || len(c.calls) != 0 || c.sendCount != 0 || !s.recoveryHeld("example", "thread-1") {
				t.Fatal(err, c.calls, c.sendCount)
			}
			if work == "queue" && (len(c.queue) != 1 || c.queue[0].ID != "old") {
				t.Fatal(c.queue)
			}
		})
	}
}

func TestRecoveryColdRetryPreservesHotSendOutcome(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(map[bool]string{false: "accepted", true: "unknown"}[unknown], func(t *testing.T) {
			s, c := recoveryTestServer(t)
			ctx := context.Background()
			if unknown {
				c.sendErr = &codex.UnknownSendOutcomeError{Err: errors.New("lost native response")}
			}
			// The first browser lost its reply after the hot send. The retained
			// receipt survives while native restart puts the root on hold.
			original, originalErr := c.browserContractCodex.Send(ctx, "thread-1", "original request", "same-id", "")
			client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
			receipt, err := client.Send(ctx, "thread-1", "original request", "same-id", "")
			if unknown {
				var outcome *codex.UnknownSendOutcomeError
				if !errors.As(err, &outcome) || originalErr == nil {
					t.Fatal("unknown attempt was resubmitted", receipt, err)
				}
			} else if err != nil || receipt != original {
				t.Fatal("accepted receipt changed", receipt, original, err)
			}
			if c.sendCount != 1 || len(c.calls) != 0 || len(c.queue) != 0 || !s.recoveryHeld("example", "thread-1") {
				t.Fatal("retry submitted or activated held work", c.calls, c.queue, c.sendCount)
			}
		})
	}
}

func TestRecoveryContinueRetriesOneDecisionAcrossBrowsers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		queue  bool
		goal   bool
		prompt bool
	}{
		{"empty", false, false, true}, {"queued", true, false, false}, {"goal", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c := recoveryTestServer(t)
			ctx := context.Background()
			c.goal = tc.goal
			if tc.queue {
				c.queue = []codex.QueueEntry{{ID: "older", Text: "saved request"}}
			}
			id, err := s.acceptContinuation(ctx, "example", "thread-1", "request-one")
			if err != nil {
				t.Fatal(err)
			}
			second, err := s.acceptContinuation(ctx, "example", "thread-1", "request-two")
			if err != nil || second != id {
				t.Fatal("retry replaced continuation", second, err)
			}
			c.failActivation = true
			if err := s.continueRecovery(ctx, "example", "thread-1", id); err == nil {
				t.Fatal("missing simulated failure")
			}
			c.failActivation = false
			if err := s.continueRecovery(ctx, "example", "thread-1", second); err != nil {
				t.Fatal(err)
			}
			if err := s.continueRecovery(ctx, "example", "thread-1", second); err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc.queue || tc.prompt {
				want = 1
			}
			if len(c.queue) != want {
				t.Fatal("duplicated continuation", c.queue)
			}
			if tc.prompt && c.queue[0].ClientUserMessageID != id {
				t.Fatal("prompt lost stable receipt")
			}
			if s.recoveryHeld("example", "thread-1") {
				t.Fatal("explicit continuation remained held")
			}
		})
	}
}

func TestRecoveryRefusesActivationBeforeTouchingNativeThread(t *testing.T) {
	s, c := recoveryTestServer(t)
	if err := s.recoveryStore().Retire(context.Background(), "example", "thread-1", s.config.CodexSocket, true); err != nil {
		t.Fatal(err)
	}
	if err := s.activateRecovery(context.Background(), "example", "thread-1", "thread-1", ""); err == nil {
		t.Fatal("missing record activated thread")
	}
	if len(c.calls) != 0 {
		t.Fatal("native thread touched before identity checks", c.calls)
	}
}

func TestRecoveryAdmissionCoalescesRetriesAndRejectsShutdown(t *testing.T) {
	s, _ := recoveryTestServer(t)
	entered, release := make(chan struct{}), make(chan struct{})
	if !s.launchRecovery("example", func() { close(entered); <-release }) {
		t.Fatal("first recovery refused")
	}
	<-entered
	if s.launchRecovery("example", func() { t.Error("duplicate recovery ran") }) {
		t.Fatal("duplicate admitted")
	}
	close(release)
	s.Close()
	if s.launchRecovery("example", func() { t.Error("recovery ran after shutdown") }) {
		t.Fatal("shutdown admitted work")
	}
}
