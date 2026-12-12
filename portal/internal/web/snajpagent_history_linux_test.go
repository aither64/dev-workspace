package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

const snajpagentHistoryTestDigest = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

func TestSnajpagentCandidateHistorySharesTheAdmittedHelper(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the managed owner requires a non-root workspace UID")
	}
	s, prepared, receipt, spec := snajpagentCompositionFixture(t)
	spec.Descriptor.AppStorePath = s.config.PackageRoot
	spec.WorkspaceUID = uint32(os.Geteuid())
	slug := receipt.Request.Slug
	ctx := t.Context()
	if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); err != nil {
		t.Fatal(err)
	}
	peer := newSnajpagentCompositionPeer()
	if _, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer); err != nil {
		t.Fatal(err)
	}
	_, err := s.publishSnajpagentCreationReady(ctx, receipt, spec, peer, peer, func(_ context.Context, ref sessionlaunch.InitialInputRef) (snajpagentObservedInput, error) {
		return compositionInputObservation(ref, receipt.Request.InitialInput), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tracking := filepath.Join(spec.Worker.WorkingDirectory, session.ManifestName)
	manifest := fmt.Sprintf(`schema: 8
slug: %s
sensitive: %t
backend:
  kind: snajpagent
  contract: 1
  session_incarnation: %s
creation:
  state: ready
  goal_sha256: %s
  initial_goal_sent: true
repositories: []
`, slug, receipt.Request.Sensitive, spec.Descriptor.Incarnation, receipt.Request.InitialInput.PayloadDigest)
	if err := os.MkdirAll(filepath.Dir(tracking), 0755); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{
		tracking: manifest, filepath.Join(filepath.Dir(tracking), "plan.md"): "# Fixture\n",
		filepath.Join(filepath.Dir(tracking), "state.md"): "---\nlifecycle: active\n---\n# Fixture\n",
	} {
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := session.FindSnajpagentTracking(s.config.Workspace, slug); err != nil {
		t.Fatal(err)
	}

	dotdir := filepath.Join(spec.InstanceDirectory, "members", "lead", "dotdir")
	executable := filepath.Join(spec.Descriptor.AppStorePath, "bin", "snajpagent")
	logPath := makeSnajpagentHistoryHelper(t, executable)
	config := s.config
	s.Close()
	registry := config.CheckWorkspaceRegistration
	var checks, observations, snapshots, redactionLeases atomic.Int32
	var denied, noRedaction, rotated, stale, waitForCancel atomic.Bool
	var redactionContext atomic.Pointer[context.Context]
	waiting := make(chan struct{})
	config.CheckWorkspaceRegistration = func(ctx context.Context, name, workspace string) error {
		checks.Add(1)
		if denied.Load() {
			return errors.New("synthetic registry denial")
		}
		return registry(ctx, name, workspace)
	}
	expected := agentbackend.ExecutionHandle{
		Conversation: agentbackend.ConversationRef{
			Session: agentbackend.SessionRef{Workspace: config.Workspace, Slug: slug, Incarnation: spec.Descriptor.Incarnation},
			Backend: snajpagentNewBackend, Member: "lead", Incarnation: spec.LeadIncarnation, NativeID: peer.owner.SessionID,
		}, Generation: peer.owner.InstanceID,
	}
	config.SnajpagentHistory = &SnajpagentHistoryServices{
		HostStateRoot: filepath.Dir(filepath.Dir(spec.InstanceDirectory)),
		observeOwner: func(ctx context.Context, dir, path string, owner ownerlaunch.Owner) (sessionview.State, error) {
			observations.Add(1)
			if dir != dotdir || path != executable || owner != peer.owner {
				return sessionview.State{}, errors.New("unexpected observer scope")
			}
			if stale.Load() {
				return sessionview.State{}, errors.New("synthetic owner mismatch")
			}
			if waitForCancel.Load() {
				close(waiting)
				<-ctx.Done()
				return sessionview.State{}, ctx.Err()
			}
			return sessionview.State{Sequence: 124, End: 4096, SHA256: snajpagentHistoryTestDigest, Schema: 4, Active: true}, nil
		},
		Redaction: func(ctx context.Context, handle agentbackend.ExecutionHandle) (SnajpagentHistoryRedaction, error) {
			snapshots.Add(1)
			if handle != expected || noRedaction.Load() {
				return SnajpagentHistoryRedaction{}, errors.New("synthetic redaction denial")
			}
			revision := "fixture-1"
			if rotated.Load() {
				revision = "fixture-2"
			}
			redactionLeases.Add(1)
			redactionContext.Store(&ctx)
			return SnajpagentHistoryRedaction{Target: handle, Revision: revision, Literals: []string{"synthetic-test-secret"}, Release: func() {
				redactionLeases.Add(-1)
			}}, nil
		},
	}
	s, err = New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	handler := s.Handler()
	path := "/codex/conversations/" + slug + "/thread/page"
	read := func(ctx context.Context, method, path, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, method, path, nil)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	// Simultaneous tabs share one helper, and each tab gets fresh admission
	// and one passive state read for precisely the original owner.
	const tabs = 4
	responses := make(chan *httptest.ResponseRecorder, tabs)
	for range tabs {
		go func() { responses <- read(ctx, http.MethodGet, path, config.BaseURL) }()
	}
	var cursor backend.HistoryCursor
	for range tabs {
		response := <-responses
		var page backend.TranscriptPage
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || response.Code != http.StatusOK ||
			page.ThreadID != peer.owner.SessionID || page.Status != "active" || !page.HasOlder || page.OlderCursor == nil ||
			len(page.Entries) != 1 || page.Entries[0].ItemID != "native-row-124" || page.Entries[0].Text != "answer [redacted]" {
			t.Fatalf("shared history page = %d %s, %v (registry=%d owner=%d redaction=%d)", response.Code, response.Body, err, checks.Load(), observations.Load(), snapshots.Load())
		}
		if cursor != "" && *page.OlderCursor != cursor {
			t.Fatal("same bound yielded a different cursor across tabs")
		}
		cursor = *page.OlderCursor
	}
	olderPath := path + "?cursor=" + url.QueryEscape(string(cursor))
	response := httptest.NewRecorder()
	handler.ServeHTTP(historyPublicationWriter{ResponseWriter: response, check: func() {
		if redactionLeases.Load() != 1 || (*redactionContext.Load()).Err() != nil {
			t.Error("history dropped redaction admission before publication")
		}
		if lock, err := session.LockRuntimeExclusive(config.AuthorityDir, slug); err == nil {
			lock.Close()
			t.Error("history dropped runtime admission before publication")
		}
	}}, httptest.NewRequestWithContext(ctx, http.MethodGet, olderPath, nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"itemId":"native-row-122"`) {
		t.Fatalf("older page = %d %s", response.Code, response.Body)
	}
	if checks.Load() != tabs+1 || observations.Load() != tabs+1 || snapshots.Load() != tabs+1 {
		t.Fatalf("unexpected calls: registry=%d owner=%d redaction=%d", checks.Load(), observations.Load(), snapshots.Load())
	}
	wantLog := "start\nsetup\n" + strings.Repeat("page\n", tabs+1)
	checkLog := func() {
		t.Helper()
		if data, err := os.ReadFile(logPath); err != nil || string(data) != wantLog {
			t.Fatalf("warm helper exchanges = %q, %v", data, err)
		}
	}
	checkLog()
	for _, target := range []struct{ method, path, origin string }{
		{http.MethodGet, strings.Replace(path, slug, slug+"~lead", 1), config.BaseURL},
		{http.MethodGet, strings.Replace(path, slug, slug+"~implementer0", 1), config.BaseURL},
		{http.MethodGet, strings.Replace(path, slug, "foreign", 1), config.BaseURL},
		{http.MethodGet, path, "https://foreign.example"},
		{http.MethodPost, strings.Replace(path, "thread/page", "message", 1), config.BaseURL},
	} {
		if got := read(ctx, target.method, target.path, target.origin); got.Code < 400 {
			t.Fatalf("foreign or unsupported request %s %s returned %d", target.method, target.path, got.Code)
		}
	}
	if checks.Load() != tabs+1 || observations.Load() != tabs+1 || snapshots.Load() != tabs+1 {
		t.Fatal("a foreign target reached the candidate admission")
	}
	denied.Store(true)
	if got := read(ctx, http.MethodGet, path, config.BaseURL); got.Code != http.StatusNotFound || observations.Load() != tabs+1 || snapshots.Load() != tabs+1 {
		t.Fatalf("registry refusal reached history: %d", got.Code)
	}
	denied.Store(false)
	noRedaction.Store(true)
	if got := read(ctx, http.MethodGet, path, config.BaseURL); got.Code != http.StatusNotFound || observations.Load() != tabs+1 {
		t.Fatalf("redaction refusal reached owner: %d", got.Code)
	}
	noRedaction.Store(false)
	stale.Store(true)
	if got := read(ctx, http.MethodGet, path, config.BaseURL); got.Code != http.StatusNotFound {
		t.Fatalf("owner refusal returned %d", got.Code)
	}
	stale.Store(false)
	rotated.Store(true)
	if got := read(ctx, http.MethodGet, olderPath, config.BaseURL); got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "transcript_reset_required") {
		t.Fatalf("revoked redaction cursor = %d %s", got.Code, got.Body)
	}
	checkLog()
	if got := read(ctx, http.MethodGet, path, config.BaseURL); got.Code != http.StatusOK {
		t.Fatalf("newest page at authorized new revision = %d %s", got.Code, got.Body)
	}
	wantLog += "start\nsetup\npage\n"
	if got := read(ctx, http.MethodGet, olderPath, config.BaseURL); got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "transcript_reset_required") {
		t.Fatalf("warming the replacement helper revived an old cursor: %d %s", got.Code, got.Body)
	}
	checkLog()

	waitForCancel.Store(true)
	cancelContext, cancel := context.WithCancel(ctx)
	defer cancel()
	resolved := make(chan error, 1)
	go func() {
		_, err := s.resolveSnajpagentHistory(cancelContext, conversation.ResolveRequest{ID: slug, Operation: "thread/page", Method: http.MethodGet})
		resolved <- err
	}()
	select {
	case <-waiting:
	case err := <-resolved:
		t.Fatalf("cancellation fixture did not reach observer: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation fixture did not reach observer")
	}
	if lock, err := session.LockRuntimeExclusive(config.AuthorityDir, slug); err == nil {
		lock.Close()
		t.Fatal("history did not retain the runtime read lock")
	}
	cancel()
	if err := <-resolved; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled history returned %v", err)
	}
	lock, err := session.LockRuntimeExclusive(config.AuthorityDir, slug)
	if err != nil {
		t.Fatalf("canceled history retained the runtime lock: %v", err)
	}
	lock.Close()
	if redactionLeases.Load() != 0 {
		t.Fatal("history retained a redaction lease after request completion")
	}
	if peer.prepared != 1 || peer.started != 1 || peer.workersStarted != 1 {
		t.Fatal("history triggered an owner effect")
	}
	checkLog()

	disabled := config
	disabled.SnajpagentHistory = nil
	other, err := New(disabled)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	w := httptest.NewRecorder()
	other.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("disabled history returned %d", w.Code)
	}
	checkLog()
}

type historyPublicationWriter struct {
	http.ResponseWriter
	check func()
}

func (w historyPublicationWriter) Write(data []byte) (int, error) {
	w.check()
	return w.ResponseWriter.Write(data)
}

func makeSnajpagentHistoryHelper(t *testing.T, path string) string {
	t.Helper()
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "history.log")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec " + quote(testBinary) + " -test.run '^TestSnajpagentHistoryHelperProcess$' -- " + quote(logPath) + " \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return logPath
}

func TestSnajpagentHistoryHelperProcess(t *testing.T) {
	index := slices.Index(os.Args, "--")
	if index < 0 {
		return
	}
	args := os.Args[index+1:]
	if len(args) != 5 || args[1] != "--internal-history-v1" || filepath.Base(args[2]) != "dotdir" || args[4] != "live" {
		t.Fatal("unexpected private helper arguments")
	}
	log, err := os.OpenFile(args[0], os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	fmt.Fprintln(log, "start")
	reader := bufio.NewScanner(os.Stdin)
	if !reader.Scan() || reader.Text() != `{"redactions":["synthetic-test-secret"]}` {
		t.Fatal("missing private redaction setup")
	}
	fmt.Fprintln(log, "setup")
	fmt.Printf("{\"type\":\"ready\",\"session\":%q}\n", args[3])
	for reader.Scan() {
		var req struct {
			Before    uint64 `json:"before"`
			Watermark struct {
				Sequence uint64 `json:"seq"`
				End      uint64 `json:"end"`
				SHA256   string `json:"sha256"`
			} `json:"watermark"`
		}
		if err := json.Unmarshal(reader.Bytes(), &req); err != nil || req.Watermark.Sequence != 124 ||
			req.Watermark.End != 4096 || req.Watermark.SHA256 != snajpagentHistoryTestDigest {
			t.Fatalf("unexpected history request: %s", reader.Bytes())
		}
		fmt.Fprintln(log, "page")
		row, next := "native-row-124", 124
		if req.Before == 124 {
			row, next = "native-row-122", 0
		} else if req.Before != 0 {
			t.Fatalf("unexpected history cut: %d", req.Before)
		}
		fmt.Printf(`{"type":"page","session":%q,"watermark":{"seq":124,"end":4096,"sha256":%q},"next_before":%d,"more":%t,"rows":[{"id":%q,"role":"assistant","text":"answer [redacted]"}]}`+"\n", args[3], snajpagentHistoryTestDigest, next, next != 0, row)
	}
	if err := reader.Err(); err != nil {
		t.Fatal(err)
	}
}

type protectedHistorySourceFunc func(context.Context, history.PageRequest) (history.NativePage, error)

func (f protectedHistorySourceFunc) ReadHistoryPage(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
	return f(ctx, req)
}

type protectedHistoryHostFixture struct {
	*snajpagentCompositionPeer
	inspections atomic.Int32
	replaced    atomic.Bool
}

func (p *protectedHistoryHostFixture) ExchangeWorker(ctx context.Context, fresh hostcontroller.HostObservation,
	ready supervisor.Observation, uid uint32, op supervisor.WorkerOperation, ref supervisor.WorkerRequestRef,
) (supervisor.WorkerWireReply, error) {
	if op != supervisor.WorkerWireInspect {
		return supervisor.WorkerWireReply{}, errors.New("history attempted non-passive worker operation")
	}
	p.inspections.Add(1)
	reply, err := p.snajpagentCompositionPeer.ExchangeWorker(ctx, fresh, ready, uid, op, ref)
	if err == nil && p.replaced.Load() {
		reply.Receipt.Owner.StartTicks++
	}
	return reply, err
}

type protectedHistoryFixture struct {
	server      *Server
	config      Config
	audience    snajpagentHistoryAudience
	grant       *snajpagentHistoryGrant
	host        *protectedHistoryHostFixture
	path        string
	initialID   string
	initialSeq  uint64
	marker      string
	reads       atomic.Int32
	opens       atomic.Int32
	livePins    atomic.Int32
	rechecks    atomic.Int32
	stalePin    atomic.Bool
	beforeRead  func()
	readFailure error
}

func newProtectedHistoryFixture(t *testing.T, sensitive, attachments bool) *protectedHistoryFixture {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the managed owner requires a non-root workspace UID")
	}
	s, prepared, receipt, spec := snajpagentCompositionFixture(t)
	receipt.Request.Sensitive = sensitive
	prepared.Preparation.Snapshot.Input.Sensitive = sensitive
	if !attachments {
		receipt.Request.InitialInput.AttachmentIDs = []string{}
		prepared.Preparation.Snapshot.Input.Attachments = []string{}
		prepared.Wire = receipt.Request.InitialInput.Text
		prepared.Preparation.Snapshot.Goal = prepared.Wire
		receipt.Request.InitialInput.WireSHA256 = planDigest(prepared.Wire)
	}
	receipt.Request.InitialInput.PayloadDigest = receipt.Request.InitialInput.digest()
	prepared.Preparation.InputDigest = versionedPreparationDigest(prepared.Preparation.Snapshot.Input, prepared.Preparation.InputVersion)
	prepared.Preparation.SnapshotDigest = preparationDigest(prepared.Preparation.Snapshot)
	receipt.Request.PreparationDigest = prepared.Preparation.SnapshotDigest
	spec.Descriptor.AppStorePath = s.config.PackageRoot
	spec.WorkspaceUID = uint32(os.Geteuid())
	slug := receipt.Request.Slug
	ctx := t.Context()
	if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); err != nil {
		t.Fatal(err)
	}
	peer := newSnajpagentCompositionPeer()
	creating, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer)
	if err != nil {
		t.Fatal(err)
	}
	ref := snajpagentRetainedInitialInputRef(creating, receipt)
	initial, err := json.Marshal(snajpagentInitialInputIssuance{
		Schema: 1, ReceiptID: receipt.ReceiptID, Owner: ref.Owner, Wire: prepared.Wire,
		Observation: compositionInputObservation(ref, receipt.Request.InitialInput).Observation,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := publishSnajpagentPrivateFile(s.snajpagentInitialInputPath(receipt), initial); err != nil {
		t.Fatal(err)
	}
	progress, err := s.publishSnajpagentCreationReady(ctx, receipt, spec, peer, peer,
		func(_ context.Context, ref sessionlaunch.InitialInputRef) (snajpagentObservedInput, error) {
			return compositionInputObservation(ref, receipt.Request.InitialInput), nil
		})
	if err != nil {
		t.Fatal(err)
	}

	privacy := ""
	if sensitive {
		privacy = "sensitive: true\n"
	}
	manifest := fmt.Sprintf(`schema: 8
slug: %s
%sbackend:
  kind: snajpagent
  contract: 1
  session_incarnation: %s
creation:
  state: ready
  goal_sha256: %s
  initial_goal_sent: true
repositories: []
`, slug, privacy, spec.Descriptor.Incarnation, planDigest(receipt.Request.InitialInput.Text))
	dir := spec.Worker.WorkingDirectory
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		session.ManifestName: manifest, "plan.md": "# Fixture\n", "state.md": "---\nlifecycle: active\n---\n# Fixture\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	config := s.config
	s.Close()
	// This base uses the existing private flag to decode retained receipts on restart.
	scope := SnajpagentReceiptScope{
		WorkspaceName: config.WorkspaceName, Workspace: config.Workspace, UserStateRoot: config.UserStateRoot, Slug: slug,
	}
	fixture := &protectedHistoryFixture{
		path: "/codex/conversations/" + slug + "/thread/page", initialID: receipt.Request.InitialInput.OperationID,
		initialSeq: progress.Input.Sequence, host: &protectedHistoryHostFixture{snajpagentCompositionPeer: peer},
		marker: filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "sensitive-sessions", scope.Workspace), slug+".json"),
		audience: snajpagentHistoryAudience{receipt: scope, sensitive: sensitive, policyRevision: "first-policy",
			handle: agentbackend.ExecutionHandle{
				Conversation: agentbackend.ConversationRef{
					Session: agentbackend.SessionRef{Workspace: scope.Workspace, Slug: slug, Incarnation: spec.Descriptor.Incarnation},
					Backend: snajpagentNewBackend, Member: "lead", Incarnation: spec.LeadIncarnation, NativeID: peer.owner.SessionID,
				},
				Generation: peer.owner.InstanceID,
			}},
	}
	if sensitive {
		fixture.writePrivacyMarker(t)
	}
	tracking, err := session.FindSnajpagentTracking(scope.Workspace, slug)
	if err != nil || !matchesSnajpagentTracking(tracking, receipt, "ready") {
		t.Fatalf("fixture ready projection held: %v", err)
	}
	if !matchesRetainedSnajpagentPrivacy(scope, sensitive) {
		t.Fatal("fixture privacy projection held")
	}
	config.SnajpagentHistory = &SnajpagentHistoryServices{
		HostStateRoot: filepath.Dir(filepath.Dir(spec.InstanceDirectory)),
		protected: &snajpagentProtectedHistoryServices{host: fixture.host,
			open: func(ctx context.Context, _ *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
				fixture.opens.Add(1)
				if ctx.Err() != nil || req.dotdir != filepath.Join(spec.InstanceDirectory, "members", "lead", "dotdir") ||
					req.executable != filepath.Join(config.PackageRoot, "bin", "snajpagent") ||
					req.cgroup != "/system.slice/workspace-snajpagent-session@"+spec.Descriptor.InstanceID+".service" ||
					req.owner != peer.owner || req.ref != fixture.audience.handle.Conversation ||
					req.policyRevision == "" || req.initialID != fixture.initialID || req.initialSequence != fixture.initialSeq {
					t.Error("protected source selected a different retained scope")
					return snajpagentPinnedHistory{}, sessionlaunch.ErrHeld
				}
				bound := history.Watermark{Sequence: fixture.initialSeq + 8, End: 4096, SHA256: snajpagentHistoryTestDigest}
				fixture.livePins.Add(1)
				return snajpagentPinnedHistory{bound: bound,
					close: func() { fixture.livePins.Add(-1) },
					recheck: func(ctx context.Context) error {
						fixture.rechecks.Add(1)
						if fixture.stalePin.Load() {
							return sessionlaunch.ErrHeld
						}
						return ctx.Err()
					},
					source: protectedHistorySourceFunc(func(_ context.Context, read history.PageRequest) (history.NativePage, error) {
						fixture.reads.Add(1)
						if read.Target != req.ref || read.Watermark != bound || read.Before != bound.Sequence+1 {
							t.Error("protected helper did not receive the exact newest bound")
							return history.NativePage{}, history.ErrInvalidPage
						}
						if fixture.beforeRead != nil {
							fixture.beforeRead()
						}
						if fixture.readFailure != nil {
							return history.NativePage{}, fixture.readFailure
						}
						return history.NativePage{Target: req.ref, Watermark: bound, Rows: []history.Row{
							{ID: fmt.Sprintf("event/%d/input_received", fixture.initialSeq), Role: "user", Text: "prompt [masked]"},
							{ID: strings.Repeat("b", 32) + "/0", Role: "assistant", Text: "answer [masked]"},
						}}, nil
					}),
				}, nil
			}},
	}
	fixture.config = config
	fixture.reopen(t)
	return fixture
}

func (f *protectedHistoryFixture) reopen(t *testing.T) {
	t.Helper()
	s, err := New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	f.server = s
	f.grant = s.snajpagentHistory.replaceHistoryGrant(&f.audience)
	if f.grant == nil {
		t.Fatal("private protected grant unavailable")
	}
}

func (f *protectedHistoryFixture) writePrivacyMarker(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.marker), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"schema": 1, "workspace": f.audience.receipt.Workspace, "slug": f.audience.receipt.Slug, "archived": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.marker, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

type protectedHistoryResponse struct {
	*httptest.ResponseRecorder
	deadline time.Time
	before   func()
}

func (w *protectedHistoryResponse) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func (w *protectedHistoryResponse) FlushError() error { return nil }

func (w *protectedHistoryResponse) Write(data []byte) (int, error) {
	if w.before != nil {
		w.before()
	}
	return w.ResponseRecorder.Write(data)
}

func (f *protectedHistoryFixture) request(ctx context.Context, path string, grant *snajpagentHistoryGrant, scope string) *http.Request {
	if grant != nil {
		ctx = context.WithValue(ctx, snajpagentHistoryGrantKey{}, grant)
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	r.Header.Set("Origin", f.config.BaseURL)
	if scope != "" {
		r.Header.Set("X-Workspace-Conversation-Scope", scope)
	}
	return r
}

func (f *protectedHistoryFixture) read(ctx context.Context) *protectedHistoryResponse {
	w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	f.server.Handler().ServeHTTP(w, f.request(ctx, f.path, f.grant, f.grant.scope))
	return w
}

func assertProtectedHistoryHeld(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	data := w.Body.String()
	if w.Code < 400 || w.Header().Get("Cache-Control") != "no-store" ||
		strings.Contains(data, "prompt [masked]") || strings.Contains(data, "answer [masked]") ||
		strings.Contains(data, "Review the existing workspace") || strings.Contains(data, "private source diagnostic") {
		t.Fatalf("protected read did not hold without content: status=%d body=%s", w.Code, data)
	}
}

func assertProtectedHistoryPage(t *testing.T, w *protectedHistoryResponse, f *protectedHistoryFixture) backend.TranscriptPage {
	t.Helper()
	var page backend.TranscriptPage
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK ||
		w.Header().Get("Cache-Control") != "no-store" || !w.deadline.IsZero() ||
		page.ThreadID != f.audience.handle.Conversation.NativeID || page.Status != "idle" ||
		page.HasOlder || page.OlderCursor != nil || len(page.Entries) != 2 ||
		page.Entries[0].ItemID != fmt.Sprintf("event/%d/input_received", f.initialSeq) ||
		page.Entries[0].Text != "prompt [masked]" || page.Entries[1].ItemID != strings.Repeat("b", 32)+"/0" ||
		page.Entries[1].Text != "answer [masked]" || f.livePins.Load() != 0 {
		t.Fatalf("protected page failed: status=%d body=%s, %v", w.Code, w.Body, err)
	}
	return page
}

func TestSnajpagentProtectedHistoryAdmissionAndColdRead(t *testing.T) {
	f := newProtectedHistoryFixture(t, true, false)
	ctx := t.Context()
	for _, denied := range []struct {
		grant          *snajpagentHistoryGrant
		scope, request string
	}{
		{nil, f.grant.scope, f.path},
		{f.grant, "", f.path},
		{f.grant, "wrong-scope", f.path},
		{f.grant, f.grant.scope, strings.Replace(f.path, "2026-12-11-example", "2026-12-11-other", 1)},
	} {
		w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		f.server.Handler().ServeHTTP(w, f.request(ctx, denied.request, denied.grant, denied.scope))
		assertProtectedHistoryHeld(t, w.ResponseRecorder)
	}
	if f.opens.Load() != 0 || f.host.inspections.Load() != 0 {
		t.Fatal("unauthorized audience read private owner state")
	}
	if err := os.Remove(f.marker); err != nil {
		t.Fatal(err)
	}
	assertProtectedHistoryHeld(t, f.read(ctx).ResponseRecorder)
	if f.opens.Load() != 0 {
		t.Fatal("sensitive source admitted without exact marker")
	}
	f.writePrivacyMarker(t)
	first := assertProtectedHistoryPage(t, f.read(ctx), f)
	if f.host.inspections.Load() != 2 || f.opens.Load() != 1 || f.rechecks.Load() != 1 || f.reads.Load() != 1 {
		t.Fatal("first page did not take exactly two fresh custody checks and one staged read")
	}

	old := f.grant
	f.server.Close()
	f.reopen(t)
	stale := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	f.server.Handler().ServeHTTP(stale, f.request(ctx, f.path, old, old.scope))
	assertProtectedHistoryHeld(t, stale.ResponseRecorder)
	second := assertProtectedHistoryPage(t, f.read(ctx), f)
	if !reflect.DeepEqual(first, second) || f.reads.Load() != 2 ||
		f.host.workersStarted != 1 || f.host.started != 1 {
		t.Fatal("cold history changed the page or restarted the source")
	}
}

func TestSnajpagentProtectedHistoryHoldsChangedCustodyAndCoverage(t *testing.T) {
	f := newProtectedHistoryFixture(t, false, false)
	ctx := t.Context()
	f.writePrivacyMarker(t) // A matching marker contradicts an ordinary grant.
	assertProtectedHistoryHeld(t, f.read(ctx).ResponseRecorder)
	if err := os.Remove(f.marker); err != nil {
		t.Fatal(err)
	}
	f.host.replaced.Store(true)
	assertProtectedHistoryHeld(t, f.read(ctx).ResponseRecorder)
	if f.opens.Load() != 0 {
		t.Fatal("replacement host owner reached the journal")
	}
	f.host.replaced.Store(false)

	f.readFailure = history.ErrProtectedCoverage
	assertProtectedHistoryHeld(t, f.read(ctx).ResponseRecorder)
	f.readFailure = errors.New("private source diagnostic")
	assertProtectedHistoryHeld(t, f.read(ctx).ResponseRecorder)
	f.readFailure = nil
	f.stalePin.Store(true)
	assertProtectedHistoryHeld(t, f.read(ctx).ResponseRecorder)
	f.stalePin.Store(false)
	canceled, cancel := context.WithCancel(ctx)
	f.beforeRead = cancel
	assertProtectedHistoryHeld(t, f.read(canceled).ResponseRecorder)
	f.beforeRead = nil

	// No rows leave through a writer without a bounded write deadline.
	unbounded := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(unbounded, f.request(ctx, f.path, f.grant, f.grant.scope))
	assertProtectedHistoryHeld(t, unbounded)

	// A lock replaced while staging cannot protect publication using the old FD.
	lock := filepath.Join(f.config.AuthorityDir, f.audience.receipt.Slug+".lock")
	f.beforeRead = func() {
		if err := os.Rename(lock, lock+".old"); err != nil {
			t.Error(err)
			return
		}
		if err := os.WriteFile(lock, nil, 0o600); err != nil {
			t.Error(err)
		}
	}
	assertProtectedHistoryHeld(t, f.read(ctx).ResponseRecorder)
	f.beforeRead = nil
	if err := os.Rename(lock+".old", lock); err != nil {
		t.Fatal(err)
	}

	w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	n := f.reads.Load()
	f.server.Handler().ServeHTTP(w, f.request(ctx, f.path+"?cursor="+strings.Repeat("a", 48), f.grant, f.grant.scope))
	assertProtectedHistoryHeld(t, w.ResponseRecorder)
	if f.reads.Load() != n {
		t.Fatal("older request reached the helper")
	}
	assertProtectedHistoryPage(t, f.read(ctx), f)
}

func TestSnajpagentProtectedHistoryHoldsAttachmentInput(t *testing.T) {
	f := newProtectedHistoryFixture(t, false, true)
	assertProtectedHistoryHeld(t, f.read(t.Context()).ResponseRecorder)
	if f.opens.Load() != 0 || f.host.inspections.Load() != 0 {
		t.Fatal("attachment input reached the original owner")
	}
}

func TestSnajpagentProtectedHistoryRevocationOrders(t *testing.T) {
	t.Run("revocation before publication", func(t *testing.T) {
		f := newProtectedHistoryFixture(t, false, false)
		staged, finish := make(chan struct{}), make(chan struct{})
		f.beforeRead = func() {
			close(staged)
			<-finish
		}
		done := make(chan *protectedHistoryResponse, 1)
		go func() { done <- f.read(t.Context()) }()
		select {
		case <-staged:
		case w := <-done:
			t.Fatalf("read completed without staging: %d %s", w.Code, w.Body)
		}
		f.server.snajpagentHistory.replaceHistoryGrant(nil)
		close(finish)
		assertProtectedHistoryHeld(t, (<-done).ResponseRecorder)
		if f.rechecks.Load() != 0 || f.livePins.Load() != 0 {
			t.Fatal("revoked page reached publication or leaked a pin")
		}
	})
	t.Run("publication before replacement", func(t *testing.T) {
		f := newProtectedHistoryFixture(t, false, false)
		writing, finish, served := make(chan struct{}), make(chan struct{}), make(chan struct{})
		runtime := f.server.snajpagentHistory
		w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		w.before = func() {
			if w.Code != http.StatusOK {
				return
			}
			if w.deadline.IsZero() || f.livePins.Load() != 1 {
				t.Error("protected bytes written without finite deadline and pinned source")
			}
			if runtime.publication.TryLock() {
				runtime.publication.Unlock()
				t.Error("publication fence released before the JSON write")
			}
			_, unlock, err := f.server.acquireTransition(unix.LOCK_EX | unix.LOCK_NB)
			if err == nil {
				unlock()
				t.Error("transition released before the JSON write")
			}
			if lock, err := session.LockRuntimeExclusive(f.config.AuthorityDir, f.audience.receipt.Slug); err == nil {
				_ = lock.Close()
				t.Error("runtime authority released before the JSON write")
			}
			close(writing)
			<-finish
		}
		go func() {
			f.server.Handler().ServeHTTP(w, f.request(t.Context(), f.path, f.grant, f.grant.scope))
			close(served)
		}()
		select {
		case <-writing:
		case <-served:
			t.Fatalf("read completed without a gated write: %d %s", w.Code, w.Body)
		}
		next := f.audience
		next.policyRevision = "second-policy"
		replacing, replaced := make(chan struct{}), make(chan *snajpagentHistoryGrant, 1)
		go func() {
			close(replacing)
			replaced <- runtime.replaceHistoryGrant(&next)
		}()
		<-replacing
		var grant *snajpagentHistoryGrant
		var received bool
		select {
		case grant, received = <-replaced:
			t.Error("replacement returned before the admitted JSON write")
		default:
		}
		close(finish)
		<-served
		assertProtectedHistoryPage(t, w, f)
		if !received {
			grant = <-replaced
		}
		if grant == nil || grant.scope == f.grant.scope || f.grant.ctx.Err() == nil {
			t.Fatal("replacement did not retire the original audience")
		}
		old := f.grant
		f.grant = grant
		stale := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		f.server.Handler().ServeHTTP(stale, f.request(t.Context(), f.path, old, old.scope))
		assertProtectedHistoryHeld(t, stale.ResponseRecorder)
		assertProtectedHistoryPage(t, f.read(t.Context()), f)
	})
}

// Use the real HTTP/1 server buffers and a pipe that cannot accept any write
// until the client reads. Recorder.Write only observes the application buffer.
type protectedHistoryPipe struct {
	net.Conn
	writing chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func (p *protectedHistoryPipe) Write(b []byte) (int, error) {
	select {
	case p.writing <- struct{}{}:
	default:
	}
	return p.Conn.Write(b)
}

func (p *protectedHistoryPipe) Close() error {
	err := p.Conn.Close()
	p.once.Do(func() { close(p.closed) })
	return err
}

type protectedHistoryListener struct {
	conn     net.Conn
	accepted atomic.Bool
	done     chan struct{}
	once     sync.Once
}

func (l *protectedHistoryListener) Accept() (net.Conn, error) {
	if !l.accepted.Swap(true) {
		return l.conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *protectedHistoryListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *protectedHistoryListener) Addr() net.Addr { return l.conn.LocalAddr() }

func startProtectedHistoryHTTP(t *testing.T, f *protectedHistoryFixture, budget time.Duration, wrap func(http.ResponseWriter) http.ResponseWriter) (net.Conn, *protectedHistoryPipe) {
	t.Helper()
	serverConn, client := net.Pipe()
	pipe := &protectedHistoryPipe{Conn: serverConn, writing: make(chan struct{}, 1), closed: make(chan struct{})}
	listener := &protectedHistoryListener{conn: pipe, done: make(chan struct{})}
	grant := f.grant
	handler := f.server.Handler()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), snajpagentHistoryGrantKey{}, grant)
		if budget > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, budget)
			defer cancel()
		}
		if wrap != nil {
			w = wrap(w)
		}
		handler.ServeHTTP(w, r.WithContext(ctx))
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("HTTP transport server: %v", err)
		}
	})
	if err := client.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(client, "GET %s HTTP/1.1\r\nHost: fixture\r\nOrigin: %s\r\nX-Workspace-Conversation-Scope: %s\r\nConnection: close\r\n\r\n",
		f.path, f.config.BaseURL, grant.scope); err != nil {
		t.Fatal(err)
	}
	return client, pipe
}

func awaitProtectedHistorySignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("protected HTTP transport did not reach its expected boundary")
	}
}

func readProtectedHistoryHTTP(t *testing.T, client net.Conn) (int, []byte) {
	t.Helper()
	response, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, data
}

func assertProtectedHistoryTransportFence(t *testing.T, f *protectedHistoryFixture) {
	t.Helper()
	if f.livePins.Load() != 1 {
		t.Error("original journal pin released before the real HTTP transport write")
	}
	if _, unlock, err := f.server.acquireTransition(unix.LOCK_EX | unix.LOCK_NB); err == nil {
		unlock()
		t.Error("transition lock released before the real HTTP transport write")
	}
	if lock, err := session.LockRuntimeExclusive(f.config.AuthorityDir, f.audience.receipt.Slug); err == nil {
		_ = lock.Close()
		t.Error("runtime lock released before the real HTTP transport write")
	}
	if f.server.snajpagentHistory.publication.TryLock() {
		f.server.snajpagentHistory.publication.Unlock()
		t.Error("publication gate released before the real HTTP transport write")
	}
}

func TestSnajpagentProtectedHistoryHTTPTransportPublication(t *testing.T) {
	f := newProtectedHistoryFixture(t, false, false)
	// Server.Handler already inserts the transparent diagnostics writer.
	client, pipe := startProtectedHistoryHTTP(t, f, 0, nil)
	awaitProtectedHistorySignal(t, pipe.writing)
	assertProtectedHistoryTransportFence(t, f)
	runtime := f.server.snajpagentHistory
	next := f.audience
	next.policyRevision = "new-transport-policy"
	entered, replaced := make(chan struct{}), make(chan *snajpagentHistoryGrant, 1)
	go func() {
		close(entered)
		replaced <- runtime.replaceHistoryGrant(&next)
	}()
	<-entered
	var grant *snajpagentHistoryGrant
	var early bool
	select {
	case grant = <-replaced:
		early = true
		t.Error("grant replacement returned before the transport write")
	default:
	}
	status, data := readProtectedHistoryHTTP(t, client)
	if status != http.StatusOK || !strings.Contains(string(data), "prompt [masked]") || !strings.Contains(string(data), "answer [masked]") {
		t.Fatalf("unexpected protected transport response: status=%d body=%s", status, data)
	}
	if !early {
		grant = <-replaced
	}
	if grant == nil || f.livePins.Load() != 0 {
		t.Fatal("publication did not release its pins and allow replacement")
	}
	f.grant = grant
	repeat, _ := startProtectedHistoryHTTP(t, f, 0, nil)
	repeatStatus, repeatData := readProtectedHistoryHTTP(t, repeat)
	if repeatStatus != status || string(repeatData) != string(data) {
		t.Fatal("replacement scope did not return the same completed page")
	}
}

type protectedShortHistoryWriter struct {
	http.ResponseWriter
	snajpagentHistoryTerminal
}

func (w protectedShortHistoryWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	if n > 0 && err == nil {
		return n - 1, nil
	}
	return n, err
}

func TestSnajpagentProtectedHistoryHTTPTransportHolds(t *testing.T) {
	t.Run("flush timeout closes without a late page", func(t *testing.T) {
		f := newProtectedHistoryFixture(t, false, false)
		client, pipe := startProtectedHistoryHTTP(t, f, time.Second, nil)
		awaitProtectedHistorySignal(t, pipe.writing)
		assertProtectedHistoryTransportFence(t, f)
		// Read nothing until the actual server-side connection closes. A
		// deadline cleared too early, or a close-time buffer drain, blocks here.
		awaitProtectedHistorySignal(t, pipe.closed)
		data, err := io.ReadAll(client)
		if len(data) != 0 || err != nil || f.livePins.Load() != 0 {
			t.Fatalf("timed-out transport left bytes or custody: %d bytes, %v, pins %d", len(data), err, f.livePins.Load())
		}
	})
	t.Run("short encoder write aborts before buffered bytes escape", func(t *testing.T) {
		f := newProtectedHistoryFixture(t, false, false)
		client, pipe := startProtectedHistoryHTTP(t, f, 0, func(w http.ResponseWriter) http.ResponseWriter {
			return protectedShortHistoryWriter{ResponseWriter: w, snajpagentHistoryTerminal: w.(snajpagentHistoryTerminal)}
		})
		// Read eagerly. The wrapped Write accepted the bytes into net/http's
		// buffer and reported a short write to the encoder. They must not
		// reach the client even though the encoder ignores the result.
		data, err := io.ReadAll(client)
		awaitProtectedHistorySignal(t, pipe.closed)
		if len(data) != 0 || err != nil || f.livePins.Load() != 0 {
			t.Fatalf("short write left bytes or custody: %d bytes, %v, pins %d", len(data), err, f.livePins.Load())
		}
	})
	t.Run("unknown transport holds before staging", func(t *testing.T) {
		f := newProtectedHistoryFixture(t, false, false)
		client, _ := startProtectedHistoryHTTP(t, f, 0, func(w http.ResponseWriter) http.ResponseWriter {
			return struct{ http.ResponseWriter }{w}
		})
		status, data := readProtectedHistoryHTTP(t, client)
		if status != http.StatusNotFound || strings.Contains(string(data), "[masked]") || f.opens.Load() != 0 {
			t.Fatalf("unknown transport reached protected staging: status=%d reads=%d", status, f.opens.Load())
		}
	})
	t.Run("revocation before flush sends no rows", func(t *testing.T) {
		f := newProtectedHistoryFixture(t, false, false)
		staged, finish := make(chan struct{}), make(chan struct{})
		f.beforeRead = func() {
			close(staged)
			<-finish
		}
		client, _ := startProtectedHistoryHTTP(t, f, 0, nil)
		awaitProtectedHistorySignal(t, staged)
		f.server.snajpagentHistory.replaceHistoryGrant(nil)
		close(finish)
		status, data := readProtectedHistoryHTTP(t, client)
		if status < 400 || strings.Contains(string(data), "[masked]") || f.livePins.Load() != 0 {
			t.Fatalf("revoked transport sent rows or retained custody: status=%d pins=%d", status, f.livePins.Load())
		}
	})
}
