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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/google/uuid"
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
	inspections  atomic.Int32
	replaced     atomic.Bool
	hostInspects atomic.Int32
	inspect      func(context.Context, int32, hostcontroller.HostObservation) (hostcontroller.HostObservation, error)
}

func (p *protectedHistoryHostFixture) Inspect(ctx context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	n := p.hostInspects.Add(1)
	fresh, err := p.snajpagentCompositionPeer.Inspect(ctx, ref)
	if err == nil && p.inspect != nil {
		return p.inspect(ctx, n, fresh)
	}
	return fresh, err
}

func delayProtectedHostInspect(ctx context.Context) error {
	delay := time.NewTimer(1300 * time.Millisecond)
	defer delay.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-delay.C:
		return ctx.Err()
	}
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
	server       *Server
	config       Config
	audience     snajpagentHistoryAudience
	grant        *snajpagentHistoryGrant
	host         *protectedHistoryHostFixture
	path         string
	initialID    string
	initialSeq   uint64
	marker       string
	reads        atomic.Int32
	opens        atomic.Int32
	livePins     atomic.Int32
	rechecks     atomic.Int32
	stalePin     atomic.Bool
	beforeRead   func()
	afterRecheck func()
	readFailure  error
}

func newProtectedHistoryFixture(t *testing.T, sensitive, attachments bool) *protectedHistoryFixture {
	t.Helper()
	return newProtectedHistoryFixtureWithCommitment(t, sensitive, attachments, false)
}

func newProtectedHistoryFixtureWithCommitment(t *testing.T, sensitive, attachments, committed bool, gateway ...string) *protectedHistoryFixture {
	t.Helper()
	return newProtectedHistoryFixtureWithPeer(t, sensitive, attachments, committed, newSnajpagentCompositionPeer(), gateway...)
}

func newProtectedHistoryFixtureWithPeer(t *testing.T, sensitive, attachments, committed bool, peer *snajpagentCompositionPeer, gateway ...string) *protectedHistoryFixture {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the managed owner requires a non-root workspace UID")
	}
	s, prepared, receipt, spec := snajpagentCompositionFixture(t)
	receipt.Request.Sensitive = sensitive
	prepared.Preparation.Snapshot.Input.Sensitive = sensitive
	if len(gateway) == 1 {
		receipt.Request.HostProvider = gateway[0]
	}
	if !attachments {
		receipt.Request.InitialInput.AttachmentIDs = []string{}
		prepared.Preparation.Snapshot.Input.Attachments = []string{}
		prepared.Wire = receipt.Request.InitialInput.Text
		prepared.Preparation.Snapshot.Goal = prepared.Wire
		receipt.Request.InitialInput.WireSHA256 = planDigest(prepared.Wire)
	}
	receipt.Request.InitialInput.PayloadDigest = receipt.Request.InitialInput.digest()
	spec.Descriptor.AppStorePath = s.config.PackageRoot
	if peer.launchAppStorePath != "" {
		spec.Descriptor.AppStorePath = peer.launchAppStorePath
	}
	spec.WorkspaceUID = uint32(os.Geteuid())
	spec.Worker.AllowPrimarySelection = peer.selectable
	if committed {
		spec.Worker.ManagedNewV1 = planDigest(receipt.Request.InitialInput.OperationID + receipt.Request.InitialInput.WireSHA256)
	}
	if peer.configureRetained != nil {
		peer.configureRetained(&receipt, &spec)
	}
	prepared.Preparation.Snapshot.Input.Provider = receipt.Request.preparedProvider()
	prepared.Preparation.InputDigest = versionedPreparationDigest(prepared.Preparation.Snapshot.Input, prepared.Preparation.InputVersion)
	prepared.Preparation.SnapshotDigest = preparationDigest(prepared.Preparation.Snapshot)
	receipt.Request.PreparationDigest = prepared.Preparation.SnapshotDigest
	progress := seedProtectedHistoryLead(t, s, prepared, receipt, spec, peer)
	slug := receipt.Request.Slug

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
						if fixture.afterRecheck != nil {
							fixture.afterRecheck()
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

func seedProtectedHistoryLead(t *testing.T, s *Server, prepared snajpagentPreparedNew, receipt snajpagentCreationReceipt,
	spec sessionlaunch.Spec, peer *snajpagentCompositionPeer,
) sessionlaunch.Progress {
	t.Helper()
	slug := receipt.Request.Slug
	ctx := t.Context()
	var creating sessionlaunch.Progress
	var err error
	if receipt.Request.Team != nil {
		// Seed retained Full custody through the real continuation records.
		// This fixture has no New or provider-launch authority.
		if err := s.publishSnajpagentCreationReceipt(receipt); err != nil {
			t.Fatal(err)
		}
		creating, err = s.withSnajpagentCreationController(ctx, receipt, spec, peer, peer,
			func(ctx context.Context, controller *sessionlaunch.Controller) (sessionlaunch.Progress, error) {
				return controller.Continue(ctx, spec)
			})
	} else {
		if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); err != nil {
			t.Fatal(err)
		}
		creating, err = s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer)
	}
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
	if receipt.Request.Sensitive {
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

	return progress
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

func (f *protectedHistoryFixture) openMounted(t *testing.T, pair, registry func(context.Context) error) {
	t.Helper()
	f.server.Close()
	history := *f.config.SnajpagentHistory
	protected := *history.protected
	protected.checkPair = pair
	history.protected = &protected
	f.config.SnajpagentHistory = &history
	f.config.SnajpagentNew = nil
	f.config.TrustedOrigins = []string{"https://workspace-alias.example.test"}
	f.config.CheckWorkspaceRegistration = func(ctx context.Context, name, root string) error {
		if name != f.audience.receipt.WorkspaceName || root != f.audience.receipt.Workspace {
			t.Error("different workspace registration scope")
			return sessionlaunch.ErrHeld
		}
		return registry(ctx)
	}
	s, err := New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	f.server = s
	f.grant = nil
}

func (f *protectedHistoryFixture) mountedRequest(t *testing.T, path, scope string, edit func(*http.Request)) *protectedHistoryResponse {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, f.config.BaseURL+path, nil)
	if scope != "" {
		req.Header.Set(snajpagentConversationScopeHeader, scope)
	}
	if edit != nil {
		edit(req)
	}
	w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	f.server.Handler().ServeHTTP(w, req)
	return w
}

func (f *protectedHistoryFixture) mountedLanding(t *testing.T) string {
	t.Helper()
	w := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	body := w.Body.String()
	match := regexp.MustCompile(`data-conversation-scope="([0-9a-f]{64})"`).FindStringSubmatch(body)
	if w.Code != http.StatusOK || len(match) != 2 || !strings.Contains(body, "data-protected-lead") ||
		w.Header().Get("Cache-Control") != "no-store" || !w.deadline.IsZero() {
		t.Fatalf("read-only landing = %d (%s)", w.Code, body)
	}
	for _, forbidden := range []string{
		"prompt [masked]", "answer [masked]", "Review the existing workspace", f.audience.handle.Conversation.NativeID,
		"id=\"message-form\"", "id=\"session-actions\"", "id=\"session-tab-team\"",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("shell disclosed %q", forbidden)
		}
	}
	services := f.config.SnajpagentHistory
	paging := services != nil && services.protected != nil && services.protected.paging
	if strings.Contains(body, `data-protected-paging="true"`) != paging ||
		strings.Contains(body, `id="history-controls"`) != paging {
		t.Fatal("landing paging controls differed from trusted capability")
	}
	f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	return match[1]
}

func TestInstalledSnajpagentReadDoesNotUseFixtureHistory(t *testing.T) {
	fixture := &SnajpagentHistoryServices{Redaction: func(context.Context, agentbackend.ExecutionHandle) (SnajpagentHistoryRedaction, error) {
		t.Fatal("installed reader tried fixture redaction")
		return SnajpagentHistoryRedaction{}, nil
	}}
	config := Config{SnajpagentHistory: fixture}
	if snajpagentHistoryServices(config) != fixture {
		t.Fatal("standalone fixture history was unavailable")
	}
	config.SnajpagentNew = &SnajpagentNewServices{}
	if snajpagentHistoryServices(config) != nil {
		t.Fatal("unqualified installed reader selected fixture history")
	}
	config.SnajpagentNew.CheckHistoryPair = func(context.Context) error { return nil }
	if snajpagentHistoryServices(config) != nil {
		t.Fatal("qualified installed reader selected fixture history")
	}
}

func TestSnajpagentPairedHistoryRequiresColdAdmission(t *testing.T) {
	allow := func(ctx context.Context) error { return ctx.Err() }
	for _, mode := range []GatewayTurnsMode{GatewayTurnsRead, GatewayTurnsWrite} {
		config := Config{AuthorityDir: "/fixture/authority", SnajpagentNew: &SnajpagentNewServices{
			GatewayTurns: mode, GatewayProvider: "fixture-gateway",
			CheckHistoryPair: allow, CheckAuthority: allow,
		}}
		if snajpagentHistoryServices(config) != nil {
			t.Fatalf("paired %s accepted without cold admission", mode)
		}
		config.CheckSnajpagentColdAdmission = func(ctx context.Context, _ *os.File) error { return ctx.Err() }
		config.SnajpagentNew.GatewayTextV1 = true
		if snajpagentHistoryServices(config) != nil {
			t.Fatalf("paired %s selected the legacy declaration too", mode)
		}
	}
}

func TestSnajpagentPairedHistorySeparatesStopAuthorities(t *testing.T) {
	for _, mode := range []GatewayTurnsMode{GatewayTurnsRead, GatewayTurnsWrite} {
		t.Run(string(mode), func(t *testing.T) {
			fresh, recovery, fork := 0, 0, 0
			config := Config{AuthorityDir: "/fixture/authority", CheckSnajpagentColdAdmission: func(context.Context, *os.File) error { return nil },
				SnajpagentNew: &SnajpagentNewServices{
					HostStateRoot: "/fixture/native", HostHelper: "/fixture/helper", GatewayTurns: mode,
					GatewayProvider: "fixture-gateway", CheckHistoryPair: func(context.Context) error { return nil },
					CheckAuthority:    func(context.Context) error { return nil },
					CheckStop:         func(context.Context) error { fresh++; return nil },
					CheckStopRecovery: func(context.Context) error { recovery++; return nil },
					CheckForkTransfer: func(context.Context) error { fork++; return nil },
				}}
			services := snajpagentHistoryServices(config)
			if services == nil || services.protected == nil || services.protected.admitStopRecovery == nil ||
				services.protected.resources == nil ||
				(services.protected.admitStop != nil) != (mode == GatewayTurnsWrite) {
				t.Fatal("paired mode did not preserve distinct fresh and recovery Stop grants")
			}
			selection := snajpagentFrontierSelection{HostProvider: "fixture-gateway", Provider: string(providerconfig.Gateway)}
			if err := services.protected.admitStopRecovery(t.Context(), SnajpagentReceiptScope{}, sessionlaunch.LeadCustody{}, selection); err != nil {
				t.Fatal(err)
			}
			if mode == GatewayTurnsWrite {
				if err := services.protected.admitStop(t.Context(), SnajpagentReceiptScope{}, sessionlaunch.LeadCustody{}, selection); err != nil {
					t.Fatal(err)
				}
				if err := services.protected.admitForkTransfer(t.Context(), SnajpagentReceiptScope{}, sessionlaunch.LeadCustody{}, selection); err != nil {
					t.Fatal(err)
				}
			} else if services.protected.admitForkTransfer != nil {
				t.Fatal("read-only mode exposed Fork transfer")
			}
			selection.HostProvider = "other"
			if err := services.protected.admitStopRecovery(t.Context(), SnajpagentReceiptScope{}, sessionlaunch.LeadCustody{}, selection); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("foreign selected gateway reached Stop recovery: %v", err)
			}
			if recovery != 1 || fresh != map[bool]int{false: 0, true: 1}[mode == GatewayTurnsWrite] ||
				fork != map[bool]int{false: 0, true: 1}[mode == GatewayTurnsWrite] {
				t.Fatalf("checks = Stop %d recovery %d Fork %d", fresh, recovery, fork)
			}
		})
	}
}

func TestSnajpagentProtectedInterruptUsesStagedTransport(t *testing.T) {
	response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	request := httptest.NewRequest(http.MethodPost, "https://portal.example/codex/conversations/example/interrupt", strings.NewReader("{}"))
	request.Header.Set("Origin", "https://portal.example")
	server := &Server{config: Config{BaseURL: "https://portal.example"}}
	if !server.stageSnajpagentWebStop(response, request) {
		t.Fatal("protected interrupt did not stage through the bounded terminal transport")
	}
	if staged, _ := request.Context().Value(snajpagentWebStopKey{}).(bool); !staged {
		t.Fatal("protected interrupt lost its staged marker")
	}
	if body, err := io.ReadAll(request.Body); err != nil || string(body) != "{}" {
		t.Fatalf("protected interrupt body = %q, %v", body, err)
	}
	request = httptest.NewRequest(http.MethodPost, "https://portal.example/codex/conversations/example/message", strings.NewReader("{}"))
	if transport := snajpagentHistoryRequestTransport(response, request); transport != nil {
		t.Fatal("plain protected mutation gained the Stop transport")
	}
}

func TestInstalledSnajpagentProtectedHistoryUsesOriginalCommittedLead(t *testing.T) {
	for _, installed := range []struct {
		name      string
		marked    bool
		committed bool
	}{
		{name: "unqualified pair"},
		{name: "legacy original worker", marked: true},
		{name: "committed original worker", marked: true, committed: true},
	} {
		t.Run(installed.name, func(t *testing.T) {
			f := newProtectedHistoryFixtureWithCommitment(t, true, false, installed.committed)
			const heldID = "9c616a8a-57ab-4fe9-9b41-089b9be0fe7e"
			held, grant, err := f.server.handoffManagedNew(t.Context(), heldID, managedNewFixtureInput("paused-second"),
				managedNewFixtureRuntime(f.config.PackageRoot, f.config.SnajpagentHistory.HostStateRoot))
			if err != nil || grant == nil {
				t.Fatalf("fixture handoff: %v", err)
			}
			slug := f.audience.receipt.Slug
			frozen := make(map[string][]byte)
			for _, path := range []string{
				f.server.preparationPath(heldID, false), f.server.creationPath(held.Slug), f.server.creationPath(slug),
			} {
				frozen[path], err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
			}

			template := f.config.SnajpagentHistory
			f.config.SnajpagentHistory = nil
			var pair, registry atomic.Bool
			var pairChecks atomic.Int32
			pair.Store(true)
			registry.Store(true)
			services := &SnajpagentNewServices{
				HostStateRoot: template.HostStateRoot,
				HostHelper:    "/nix/store/" + strings.Repeat("a", 32) + "-fixture/bin/workspace-snajpagent-host",
			}
			if installed.marked {
				services.CheckHistoryPair = func(ctx context.Context) error {
					pairChecks.Add(1)
					if !pair.Load() {
						return errors.New("private pair drift")
					}
					return ctx.Err()
				}
			}
			f.config.SnajpagentNew = services
			f.config.CheckWorkspaceRegistration = func(ctx context.Context, name, root string) error {
				if !registry.Load() || name != f.audience.receipt.WorkspaceName || root != f.audience.receipt.Workspace {
					return errors.New("private registry drift")
				}
				return ctx.Err()
			}
			f.server.Close()
			server, err := New(f.config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(server.Close)
			f.server = server
			if retained := server.preparations[heldID]; !retained.managedNew() || retained.Slug != held.Slug {
				t.Fatal("cold schema-4 preparation was not retained")
			}
			if _, _, err := server.readSnajpagentCreationReceipt(slug); err != nil {
				t.Fatalf("cold schema-6 receipt was not retained: %v", err)
			}
			if issuer := server.snajpagentHistoryIssuer(); installed.marked {
				if issuer == nil || !issuer.services.protected.requireCommittedLead {
					t.Fatal("configured installed history did not use the committed-lead gate")
				}
				// Replace only the test's live peering endpoints, after the
				// production constructor selects the installed read path.
				issuer.services.protected.host = template.protected.host
				issuer.services.protected.open = template.protected.open
			} else if issuer != nil {
				t.Fatal("schema-1 decoding enabled a history issuer without qualification")
			}
			if installed.committed {
				work := f.mountedRequest(t, "/api/index-status", "", nil)
				if work.Code != http.StatusOK || !strings.Contains(work.Body.String(), "protectedWorkLinks") ||
					pairChecks.Load() != 2 || f.opens.Load() != 0 {
					t.Fatalf("installed Work did not use two qualification checks and zero native reads: %d / %d / %d",
						work.Code, pairChecks.Load(), f.opens.Load())
				}
				token := f.mountedLanding(t)
				assertProtectedHistoryPage(t, f.mountedRequest(t, f.path, token, nil), f)
				// Publication reopens lead custody after the final pin check.
				// That reopen requalifies the package three times.
				if checks := pairChecks.Load(); checks != 22 {
					t.Fatalf("installed Work, shell and read used %d qualification checks, want 22", checks)
				}
				if f.opens.Load() != 1 || f.reads.Load() != 1 || f.host.inspections.Load() != 2 {
					t.Fatalf("unexpected protected read count: %d opens, %d reads, %d owner checks",
						f.opens.Load(), f.reads.Load(), f.host.inspections.Load())
				}
				registry.Store(false)
				assertProtectedHistoryHeld(t, f.mountedRequest(t, f.path, token, nil).ResponseRecorder)
				if f.opens.Load() != 1 {
					t.Fatal("registry drift reached native helper")
				}
				registry.Store(true)
				next := f.mountedLanding(t)
				if token == next {
					t.Fatal("withdrawn authority reused the old scope")
				}
				f.beforeRead = func() { pair.Store(false) }
				assertProtectedHistoryHeld(t, f.mountedRequest(t, f.path, next, nil).ResponseRecorder)
				if f.livePins.Load() != 0 || len(server.snajpagentHistory.grants) != 0 {
					t.Fatal("late pair withdrawal retained the original page grant or pin")
				}

				f.beforeRead = nil
				pair.Store(true)
				last := f.mountedLanding(t)
				lastGrant := f.grant
				if same := f.mountedLanding(t); same != last {
					t.Fatal("unchanged authority replaced the scope")
				}
				normal := f.mountedRequest(t, f.path, last, nil)
				assertProtectedHistoryPage(t, normal, f)
				if normal.flushes != 1 {
					t.Fatal("current scope did not flush its protected response")
				}
				opens, reads, rechecks, inspections := f.opens.Load(), f.reads.Load(), f.rechecks.Load(), f.host.inspections.Load()
				f.afterRecheck = func() { pair.Store(false) }
				denied := f.mountedRequest(t, f.path, last, nil)
				assertProtectedHistoryHeld(t, denied.ResponseRecorder)
				// The error still needs a deadline for net/http's final flush.
				if denied.flushes != 0 || denied.deadline.IsZero() {
					t.Fatal("withdrawal during the final pin check flushed protected bytes or left the refusal unbounded")
				}
				if f.opens.Load() != opens+1 || f.reads.Load() != reads+1 || f.rechecks.Load() != rechecks+1 || f.host.inspections.Load() != inspections+2 {
					t.Fatal("late withdrawal changed native read or custody costs")
				}
				if f.livePins.Load() != 0 || len(server.snajpagentHistory.grants) != 0 || lastGrant.ctx.Err() == nil {
					t.Fatal("withdrawal during the final pin check retained the grant or pin")
				}
				pair.Store(true)
				stale := f.mountedRequest(t, f.path, last, nil)
				assertProtectedHistoryHeld(t, stale.ResponseRecorder)
				if stale.Code != http.StatusNotFound || !strings.Contains(stale.Body.String(), "conversation_scope_retired") || f.opens.Load() != opens+1 {
					t.Fatal("restored authority reused a scope withdrawn during the final pin check")
				}
			} else {
				assertProtectedHistoryHeld(t, f.mountedRequest(t, "/"+slug+"/", "", nil).ResponseRecorder)
				assertProtectedHistoryHeld(t, f.mountedRequest(t, f.path, strings.Repeat("e", 64), nil).ResponseRecorder)
				if f.opens.Load() != 0 || f.host.inspections.Load() != 0 {
					t.Fatal("unqualified reader reached the native history endpoints")
				}
			}
			if f.host.started != 1 || f.host.workersStarted != 1 {
				t.Fatal("read-only command path attempted another start")
			}
			for path, before := range frozen {
				after, err := os.ReadFile(path)
				if err != nil || !slices.Equal(after, before) {
					t.Fatalf("passive retained input changed: %v", err)
				}
			}
		})
	}
}

func TestSnajpagentProtectedHistoryMountedIncompleteArchive(t *testing.T) {
	for _, missing := range []string{"state.md", "plan.md"} {
		t.Run(missing, func(t *testing.T) {
			f := newProtectedHistoryFixture(t, true, false)
			allow := func(context.Context) error { return nil }
			f.openMounted(t, allow, allow)
			scope := f.mountedLanding(t)
			slug := f.audience.receipt.Slug
			work := filepath.Join(f.config.Workspace, "work", slug)
			archive := filepath.Join(f.config.Workspace, "archive", slug)
			if err := os.MkdirAll(archive, 0o755); err != nil {
				t.Fatal(err)
			}
			evidence := make(map[string][]byte)
			for _, name := range []string{session.ManifestName, "state.md", "plan.md"} {
				data, err := os.ReadFile(filepath.Join(work, name))
				if err != nil {
					t.Fatal(err)
				}
				evidence[filepath.Join(work, name)] = data
				if name != missing {
					switch name {
					case session.ManifestName:
						data = append(data, []byte("archive_operation_id: "+strings.Repeat("a", 64)+"\nfinalized_at: '2026-09-03T12:00:00Z'\n")...)
					case "state.md":
						data = []byte(strings.Replace(string(data), "lifecycle: active", "lifecycle: archived", 1))
					}
					path := filepath.Join(archive, name)
					if err := os.WriteFile(path, data, 0o644); err != nil {
						t.Fatal(err)
					}
					evidence[path] = data
				}
			}
			if pending, err := session.PendingLifecycle(f.config.Workspace, slug); pending != "" || err != nil {
				t.Fatalf("unexpected lifecycle journal: %q, %v", pending, err)
			}
			_, native, err := session.Discover(f.config.Workspace)
			if err == nil || slices.Contains(native, slug) {
				t.Fatalf("discovery admitted duplicate %v, %v", native, err)
			}
			page := f.mountedRequest(t, f.path, scope, nil)
			landing := f.mountedRequest(t, "/"+slug+"/", "", nil)
			assertProtectedHistoryHeld(t, page.ResponseRecorder)
			assertProtectedHistoryHeld(t, landing.ResponseRecorder)
			if f.opens.Load() != 0 || f.reads.Load() != 0 || f.host.inspections.Load() != 0 {
				t.Fatal("an incomplete duplicate reached the helper or original owner")
			}
			for path, before := range evidence {
				after, err := os.ReadFile(path)
				if err != nil || !slices.Equal(before, after) {
					t.Fatalf("tracking evidence changed at %s: %v", path, err)
				}
			}
		})
	}
}

func TestSnajpagentProtectedHistoryMountedIndependentWorkLinks(t *testing.T) {
	t.Run("five Full leads", testSnajpagentIndependentFullWorkLinks)
	for _, order := range []struct {
		name       string
		busyOffset time.Duration
		firstBusy  bool
	}{{"busy last", -time.Hour, false}, {"busy first", time.Hour, true}} {
		t.Run(order.name, func(t *testing.T) {
			f := newProtectedHistoryFixture(t, true, false)
			writeArtifactSession(t, f.config.Workspace, "note.md")
			slug := f.audience.receipt.Slug
			const busy = "busy-lead"
			busyDir := filepath.Join(f.config.Workspace, "work", busy)
			data, err := os.ReadFile(filepath.Join(f.config.Workspace, "work", slug, session.ManifestName))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(busyDir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeWebTrackingFiles(t, busyDir, "active")
			busyManifest := filepath.Join(busyDir, session.ManifestName)
			if err := os.WriteFile(busyManifest, []byte(strings.Replace(string(data), "slug: "+slug, "slug: "+busy, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			stamp := time.Now().Add(order.busyOffset)
			for _, path := range []string{busyManifest, filepath.Join(busyDir, "plan.md"), filepath.Join(busyDir, "state.md")} {
				if err := os.Chtimes(path, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			var checks atomic.Int32
			var failAt atomic.Int32
			f.openMounted(t, func(context.Context) error {
				if checks.Add(1) == failAt.Load() {
					return errors.New("late private authority change")
				}
				return nil
			}, func(context.Context) error { return nil })
			lock, err := session.LockRuntimeExclusive(f.config.AuthorityDir, busy)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			_, native, err := session.Discover(f.config.Workspace)
			if err != nil || len(native) != 2 || !slices.Contains(native, busy) || (native[0] == busy) != order.firstBusy {
				t.Fatalf("unrecognized mixed fixture: %v, %v", native, err)
			}
			w := f.mountedRequest(t, "/", "", nil)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `href="/`+slug+`/"`) ||
				!strings.Contains(w.Body.String(), `href="/example/"`) || strings.Contains(w.Body.String(), `href="/`+busy+`/"`) {
				t.Errorf("mixed index lost authorized or ordinary work (order %v, status %d)", native, w.Code)
			}
			if checks.Load() != 2 {
				t.Errorf("optional links used %d common checks, want two", checks.Load())
			}
			w = f.mountedRequest(t, "/api/index-status", "", nil)
			var status struct {
				Links []string `json:"protectedWorkLinks"`
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &status) != nil || !slices.Equal(status.Links, []string{slug}) {
				t.Errorf("mixed status lost authorized work (order %v): %d %v", native, w.Code, status.Links)
			}
			if checks.Load() != 4 {
				t.Errorf("two dashboard calls used %d common checks, want four", checks.Load())
			}
			failAt.Store(checks.Load() + 2)
			w = f.mountedRequest(t, "/", "", nil)
			if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `href="/`+slug+`/"`) ||
				!strings.Contains(w.Body.String(), `href="/example/"`) {
				t.Errorf("late common hold did not preserve the ordinary index: %d", w.Code)
			}
			if f.opens.Load() != 0 || f.host.inspections.Load() != 0 || len(f.server.snajpagentHistory.grants) != 0 {
				t.Fatal("dashboard acquired a grant or opened native history")
			}
		})
	}
}

func testSnajpagentIndependentFullWorkLinks(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the managed owner requires a non-root workspace UID")
	}
	s, _, base, spec := snajpagentCompositionFixture(t)
	hostRoot := filepath.Dir(filepath.Dir(spec.InstanceDirectory))
	firstApp, otherApp := t.TempDir(), t.TempDir()
	var slugs []string
	stamp := time.Now()
	for i := range 5 {
		receipt := base
		team, err := freezeSnajpagentNewTeam(managedFullTeamFixture(2), nil)
		if err != nil {
			t.Fatal(err)
		}
		receipt.Schema, receipt.Request.Team = snajpagentTeamNewReceiptSchema, team
		receipt.Request.Slug = fmt.Sprintf("2026-12-11-full-%d", i)
		receipt.Request.HostProvider, receipt.Request.Sensitive = "fixture-gateway", false
		receipt.Request.PreparationID = uuid.NewString()
		input := &receipt.Request.InitialInput
		input.AttachmentIDs = []string{}
		input.WireSHA256 = planDigest(input.Text)
		input.PayloadDigest = input.digest()
		receipt.ReceiptID = planDigest(receipt.Request.Slug + "/receipt")
		receipt.Snajpagent.SessionIncarnation = planDigest(receipt.Request.Slug + "/session")
		receipt.Snajpagent.LeadIncarnation = planDigest(receipt.Request.Slug + "/lead")
		receipt.Snajpagent.HostInstanceID = uuid.NewString()
		receipt.Snajpagent.HostRequestID = uuid.NewString()
		receipt.Snajpagent.WorkerRequestID = uuid.NewString()
		receipt.Snajpagent.IRCControlVersion = 2
		receipt.Snajpagent.NativeTeamFallback = true
		receipt.Snajpagent.FixedPrimarySelection = true
		receipt.DeletionHistorySHA256, err = session.CompletedRemovalHistory(receipt.Workspace, receipt.Request.Slug, s.config.UserStateRoot)
		if err != nil {
			t.Fatal(err)
		}
		app := otherApp
		if i == 0 {
			app = firstApp
		}
		launch := newSnajpagentLaunchSpec(receipt, snajpagentNewRuntime{HostStateRoot: hostRoot, AppStorePath: app, installedWeb: true})
		peer := newSnajpagentCompositionPeer()
		peer.owner.SessionID = planDigest(receipt.Request.Slug + "/native")[:32]
		seedProtectedHistoryLead(t, s, snajpagentPreparedNew{Wire: input.Text}, receipt, launch, peer)
		for _, name := range []string{session.ManifestName, "plan.md", "state.md"} {
			when := stamp.Add(-time.Duration(i) * time.Hour)
			if err := os.Chtimes(filepath.Join(launch.Worker.WorkingDirectory, name), when, when); err != nil {
				t.Fatal(err)
			}
		}
		slugs = append(slugs, receipt.Request.Slug)
	}
	writeArtifactSession(t, s.config.Workspace, "note.md")
	if discovered := session.DiscoverSnajpagentNavigation(s.config.Workspace, false); !slices.Equal(discovered, slugs) {
		t.Fatalf("unexpected fixture discovery order %v", discovered)
	}
	var nativeCalls, pairChecks, failAt atomic.Int32
	host := &protectedHistoryHostFixture{snajpagentCompositionPeer: newSnajpagentCompositionPeer()}
	s.config.SnajpagentHistory = &SnajpagentHistoryServices{HostStateRoot: hostRoot,
		protected: &snajpagentProtectedHistoryServices{host: host, requireCommittedLead: true,
			open: func(context.Context, *history.HelperPool, snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
				nativeCalls.Add(1)
				return snajpagentPinnedHistory{}, sessionlaunch.ErrHeld
			},
		}}
	f := &protectedHistoryFixture{server: s, config: s.config,
		audience: snajpagentHistoryAudience{receipt: s.snajpagentHistoryScope(slugs[0])}}
	allow := func(ctx context.Context) error { return ctx.Err() }
	f.openMounted(t, func(ctx context.Context) error {
		if pairChecks.Add(1) == failAt.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}, allow)
	f.server.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
	first := &SnajpagentPairedWriter{PackageRoot: firstApp}
	other := &SnajpagentPairedWriter{PackageRoot: otherApp}
	f.server.config.SnajpagentNew = &SnajpagentNewServices{ManagedSessionV1: true,
		CheckTeam: allow, PairedWriter: first, RetainedPairedWriter: other}
	teams, err := teamruntime.NewStore(f.config.UserStateRoot, f.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	var writerChecks atomic.Int32
	countWriter := func(ctx context.Context) error {
		writerChecks.Add(1)
		return ctx.Err()
	}
	first.Check, other.Check = countWriter, countWriter
	assertLinks := func(w *protectedHistoryResponse, path string, want []string) {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("%s status %d", path, w.Code)
		}
		var got []string
		if path == "/" {
			var last = -1
			html := w.Body.String()
			if !strings.Contains(html, `href="/example/"`) {
				t.Fatal("ordinary Work disappeared")
			}
			for _, slug := range slugs {
				i := strings.Index(html, `href="/`+slug+`/"`)
				if i >= 0 {
					if i < last {
						t.Fatal("HTML Work changed discovery order")
					}
					last, got = i, append(got, slug)
				}
			}
		} else {
			var status struct {
				Links []string `json:"protectedWorkLinks"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
				t.Fatal(err)
			}
			got = status.Links
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s Work links = %v, want %v", path, got, want)
		}
	}
	read := func(path string, want []string, checks int32) {
		t.Helper()
		writerChecks.Store(0)
		before := pairChecks.Load()
		assertLinks(f.mountedRequest(t, path, "", nil), path, want)
		if pairChecks.Load()-before != 2 || writerChecks.Load() != checks {
			t.Fatalf("Work proof counts common=%d writer=%d, want 2/%d", pairChecks.Load()-before, writerChecks.Load(), checks)
		}
	}
	for _, path := range []string{"/", "/api/index-status"} {
		read(path, slugs, 10)
		for _, i := range []int{0, len(slugs) - 1} {
			unlock, err := teams.LockOperation(t.Context(), slugs[i])
			if err != nil {
				t.Fatal(err)
			}
			want := slices.Delete(slices.Clone(slugs), i, i+1)
			read(path, want, 8)
			unlock()
			read(path, slugs, 10)
		}
		var active, peak atomic.Int32
		openGate, recheckGate := make(chan struct{}), make(chan struct{})
		barrier := func(ctx context.Context) error {
			concurrent := active.Add(1)
			defer active.Add(-1)
			for prior := peak.Load(); concurrent > prior && !peak.CompareAndSwap(prior, concurrent); prior = peak.Load() {
			}
			step := writerChecks.Add(1)
			var gate <-chan struct{}
			switch {
			case step < 4:
				gate = openGate
			case step == 4:
				close(openGate)
			case step > 5 && step < 9:
				gate = recheckGate
			case step == 9:
				close(recheckGate)
			}
			if gate != nil {
				select {
				case <-gate:
				case <-ctx.Done():
				}
			}
			return ctx.Err()
		}
		first.Check, other.Check = barrier, barrier
		read(path, slugs, 10)
		if peak.Load() != 4 || active.Load() != 0 {
			t.Fatalf("Work phase workers peaked at %d with %d left", peak.Load(), active.Load())
		}
		first.Check, other.Check = countWriter, countWriter

		binding := filepath.Join(f.config.UserStateRoot, "session-backends", planDigest(f.config.Workspace), slugs[0]+".json")
		original, err := os.ReadFile(binding)
		if err != nil {
			t.Fatal(err)
		}
		var changed atomic.Bool
		first.Check = func(ctx context.Context) error {
			if changed.CompareAndSwap(false, true) {
				var copy session.BackendBinding
				if err := json.Unmarshal(original, &copy); err != nil {
					return err
				}
				copy.Revision++
				data, err := json.Marshal(copy)
				if err != nil {
					return err
				}
				if err := os.WriteFile(binding, data, 0600); err != nil {
					return err
				}
			}
			return countWriter(ctx)
		}
		read(path, slugs[1:], 9)
		if !changed.Load() {
			t.Fatal("fixture did not replace the first binding")
		}
		if err := os.WriteFile(binding, original, 0600); err != nil {
			t.Fatal(err)
		}
		first.Check = countWriter
		failAt.Store(pairChecks.Load() + 2)
		read(path, nil, 10)
		failAt.Store(0)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	first.Check = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	done := make(chan *protectedHistoryResponse, 1)
	go func() {
		done <- f.mountedRequest(t, "/api/index-status", "", func(r *http.Request) {
			*r = *r.WithContext(ctx)
		})
	}()
	select {
	case <-entered:
		cancel()
	case <-time.After(time.Second):
		t.Fatal("cancellation did not reach a held Work candidate")
	}
	assertLinks(<-done, "/api/index-status", nil)
	for _, slug := range slugs {
		lock, err := session.LockRuntimeExclusive(f.config.AuthorityDir, slug)
		if err != nil {
			t.Fatalf("Work retained runtime lock: %v", err)
		}
		lock.Close()
		unlock, err := teams.TryLockOperation(slug)
		if err != nil {
			t.Fatalf("Work retained Team lock: %v", err)
		}
		unlock()
	}
	if nativeCalls.Load() != 0 || host.inspections.Load() != 0 || len(f.server.snajpagentHistory.grants) != 0 {
		t.Fatal("Work invoked native activity or issued a grant")
	}
}

func TestSnajpagentProtectedHistoryMountedWorkSkipsRetainedOwner(t *testing.T) {
	f := newProtectedHistoryFixture(t, true, false)
	writeArtifactSession(t, f.config.Workspace, "note.md")
	allow := func(context.Context) error { return nil }
	f.openMounted(t, allow, allow)
	owner := filepath.Join(t.TempDir(), "owner")
	marker := filepath.Join(owner, "invoked")
	bin := filepath.Join(owner, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	helper := fmt.Sprintf(`#!/bin/sh
: > %q
sleep 0.3
exit 1
`, marker)
	if err := os.WriteFile(filepath.Join(bin, "workspace-portal"), []byte(helper), 0o700); err != nil {
		t.Fatal(err)
	}
	const id = "32d25cb5-80cc-400f-b2d0-348a4d76bb3b"
	maintenance := filepath.Join(f.config.UserStateRoot, "maintenance")
	operation := filepath.Join(maintenance, id)
	if err := os.MkdirAll(operation, 0o700); err != nil {
		t.Fatal(err)
	}
	wire := fmt.Sprintf(`{"schema":1,"operationId":%q,"profile":%q,"sourcePackage":%q}`, id, f.config.HostProfile, owner)
	if err := os.WriteFile(filepath.Join(operation, "operation.json"), []byte(wire), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/api/index-status"} {
		w := f.mountedRequest(t, path, "", nil)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `href="/`+f.audience.receipt.Slug+`/"`) ||
			strings.Contains(w.Body.String(), "protectedWorkLinks") {
			t.Errorf("unexpected dashboard authority: %d %s", w.Code, w.Body)
		}
		if path == "/" && !strings.Contains(w.Body.String(), `href="/example/"`) {
			t.Error("ordinary Work was not rendered")
		}
	}
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dashboard invoked historical maintenance owner: %v", err)
	}
}

func TestSnajpagentProtectedHistoryMountedLandingAndColdRead(t *testing.T) {
	f := newProtectedHistoryFixture(t, true, false)
	ordinary := "example"
	writeArtifactSession(t, f.config.Workspace, "note.md")
	var pair, registry atomic.Bool
	var pairChecks atomic.Int32
	pair.Store(true)
	registry.Store(true)
	checkPair := func(context.Context) error {
		pairChecks.Add(1)
		if !pair.Load() {
			return errors.New("private pair diagnostic")
		}
		return nil
	}
	checkRegistry := func(context.Context) error {
		if !registry.Load() {
			return errors.New("private changed alias set")
		}
		return nil
	}
	// A second, unissued schema-4 preparation survives cold startup with
	// the action services off. A lookup never drives it toward a worker.
	const preparationID = "99999999-9999-4999-8999-999999999999"
	held, grant, err := f.server.handoffManagedNew(t.Context(), preparationID, managedNewFixtureInput("held-second"),
		managedNewFixtureRuntime(f.config.PackageRoot, f.config.SnajpagentHistory.HostStateRoot))
	if err != nil || grant == nil {
		t.Fatalf("fixture handoff: %v", err)
	}
	preparation := f.server.preparationPath(preparationID, false)
	receipt := f.server.creationPath(f.audience.receipt.Slug)
	frozen := make(map[string][]byte)
	for _, path := range []string{preparation, receipt, f.server.creationPath(held.Slug)} {
		frozen[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	lockPath := filepath.Join(f.config.AuthorityDir, f.audience.receipt.Slug+".lock")
	lock, err := session.LockRuntimeExclusive(f.config.AuthorityDir, f.audience.receipt.Slug)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	f.openMounted(t, checkPair, checkRegistry)
	slug := f.audience.receipt.Slug
	index := f.mountedRequest(t, "/", "", nil)
	if !strings.Contains(index.Body.String(), "href=\"/"+slug+"/\"") || !strings.Contains(index.Body.String(), "href=\"/"+ordinary+"/\"") ||
		strings.Contains(index.Body.String(), held.Slug) {
		t.Fatalf("dashboard did not project only authorized and ordinary links: %s", index.Body)
	}
	indexStatus := func() []string {
		t.Helper()
		w := f.mountedRequest(t, "/api/index-status", "", nil)
		var status struct {
			Links []string `json:"protectedWorkLinks"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &status) != nil {
			t.Fatalf("status = %d %s", w.Code, w.Body)
		}
		return status.Links
	}
	for range 16 {
		if links := indexStatus(); !slices.Equal(links, []string{slug}) {
			t.Fatalf("fresh status links: %v", links)
		}
	}
	if f.opens.Load() != 0 || f.host.inspections.Load() != 0 || len(f.server.snajpagentHistory.grants) != 0 {
		t.Fatal("dashboard acquired a grant or opened native history")
	}
	beforeProgress := pairChecks.Load()
	if w := f.mountedRequest(t, "/api/index-status?progress=1", "", nil); strings.Contains(w.Body.String(), "protectedWorkLinks") ||
		pairChecks.Load() != beforeProgress {
		t.Fatal("progress-only status requested protected links")
	}
	for _, denied := range []func(*http.Request){
		func(r *http.Request) { r.Host = "workspace-alias.example.test" },
		func(r *http.Request) { r.Header.Set("Origin", "https://foreign.example.test") },
		func(r *http.Request) {
			r.Header.Add("Origin", f.config.BaseURL)
			r.Header.Add("Origin", f.config.BaseURL)
		},
	} {
		assertProtectedHistoryHeld(t, f.mountedRequest(t, "/"+slug+"/", "", denied).ResponseRecorder)
	}
	assertProtectedHistoryHeld(t, f.mountedRequest(t, f.path, strings.Repeat("a", 64), nil).ResponseRecorder)
	scope := f.mountedLanding(t)
	if w := f.mountedRequest(t, "/"+slug+"/", "", nil); w.Code != http.StatusOK ||
		strings.Contains(w.Body.String(), `id="restart-update-open"`) {
		t.Fatal("an unselected Update pair offered a restart")
	}
	if secondTab := f.mountedLanding(t); secondTab != scope {
		t.Fatalf("same audience got a new scope: %s, %s", scope, secondTab)
	}
	for _, denied := range []struct {
		path string
		edit func(*http.Request)
	}{
		{f.path, func(r *http.Request) { r.Host = "workspace-alias.example.test" }},
		{f.path, func(r *http.Request) { r.Header.Add(snajpagentConversationScopeHeader, scope) }},
		{f.path + "?cursor=older", nil},
		{"/codex/conversations/" + ordinary + "/thread/page", nil},
		{"/codex/conversations/" + held.Slug + "/thread/page", nil},
		{"/codex/conversations/" + slug + "/thread", nil},
	} {
		assertProtectedHistoryHeld(t, f.mountedRequest(t, denied.path, scope, denied.edit).ResponseRecorder)
	}
	if f.opens.Load() != 0 {
		t.Fatal("a denied request opened native history")
	}
	assertProtectedHistoryPage(t, f.mountedRequest(t, f.path, scope, nil), f)
	assertProtectedHistoryPage(t, f.mountedRequest(t, f.path, scope, nil), f)
	if f.opens.Load() != 2 || f.reads.Load() != 2 || f.host.inspections.Load() != 4 {
		t.Fatalf("mounted reads performed unexpected work: %d opens, %d reads, %d owner checks",
			f.opens.Load(), f.reads.Load(), f.host.inspections.Load())
	}

	registry.Store(false)
	if links := indexStatus(); len(links) != 0 {
		t.Fatalf("status retained links after registration drift: %v", links)
	}
	assertProtectedHistoryHeld(t, f.mountedRequest(t, f.path, scope, nil).ResponseRecorder)
	assertProtectedHistoryHeld(t, f.mountedRequest(t, "/"+slug+"/", "", nil).ResponseRecorder)
	registry.Store(true)
	next := f.mountedLanding(t)
	if next == scope {
		t.Fatal("registry revocation reused a grant")
	}

	f.beforeRead = func() { pair.Store(false) }
	assertProtectedHistoryHeld(t, f.mountedRequest(t, f.path, next, nil).ResponseRecorder)
	f.beforeRead = nil
	if len(f.server.snajpagentHistory.grants) != 0 {
		t.Fatal("late package revocation did not retire the mounted audience")
	}
	pair.Store(true)
	scope = f.mountedLanding(t)

	tracking := filepath.Join(f.config.Workspace, "work", slug)
	writeWebTrackingFiles(t, tracking, "complete")
	if links := indexStatus(); !slices.Equal(links, []string{slug}) {
		t.Fatalf("missing completed work link: %v", links)
	}
	assertProtectedHistoryPage(t, f.mountedRequest(t, f.path, scope, nil), f)
	scope = f.mountedLanding(t)
	assertProtectedHistoryPage(t, f.mountedRequest(t, f.path, scope, nil), f)
	if got, err := session.FindSnajpagentTracking(f.config.Workspace, slug); err != nil || got.Lifecycle != "complete" {
		t.Fatalf("history changed completion: %v, %v", got, err)
	}
	lead, err := f.server.openProtectedHistoryLead(t.Context(), f.audience.receipt)
	if err != nil {
		t.Fatalf("completed work lost its live lead: %v", err)
	}
	lead.release()
	writeWebTrackingFiles(t, tracking, "abandoned")
	if links := indexStatus(); len(links) != 0 {
		t.Fatalf("status exposed an abandoned lead: %v", links)
	}
	assertProtectedHistoryHeld(t, f.mountedRequest(t, f.path, scope, nil).ResponseRecorder)
	assertProtectedHistoryHeld(t, f.mountedRequest(t, "/"+slug+"/", "", nil).ResponseRecorder)
	writeWebTrackingFiles(t, tracking, "active")
	scope = f.mountedLanding(t)
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	assertProtectedHistoryHeld(t, f.mountedRequest(t, f.path, scope, nil).ResponseRecorder)
	assertProtectedHistoryHeld(t, f.mountedRequest(t, "/"+slug+"/", "", nil).ResponseRecorder)
	if links := indexStatus(); len(links) != 0 {
		t.Fatalf("status admitted a missing runtime lock: %v", links)
	}
	if _, err := os.Lstat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("passive read created runtime lock: %v", err)
	}
	lock, err = session.LockRuntimeExclusive(f.config.AuthorityDir, slug)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	f.openMounted(t, checkPair, checkRegistry)
	stale := f.mountedRequest(t, f.path, scope, nil)
	assertProtectedHistoryHeld(t, stale.ResponseRecorder)
	if stale.Code != http.StatusNotFound || !strings.Contains(stale.Body.String(), `"code":"conversation_scope_retired"`) {
		t.Fatal("cold scope did not return the retired scope response")
	}
	fresh := f.mountedLanding(t)
	lock, err = session.LockRuntimeExclusive(f.config.AuthorityDir, slug)
	if err != nil {
		t.Fatal(err)
	}
	busy := f.mountedRequest(t, f.path, fresh, nil)
	closeErr := lock.Close()
	assertProtectedHistoryHeld(t, busy.ResponseRecorder)
	if closeErr != nil || busy.Code != http.StatusServiceUnavailable || busy.Header().Get("Retry-After") != "1" ||
		busy.Header().Get("X-Workspace-History-Retry") != "" || strings.Contains(busy.Body.String(), "conversation_scope_retired") {
		t.Fatalf("busy scope was treated as retired: %d %v", busy.Code, closeErr)
	}
	assertProtectedHistoryPage(t, f.mountedRequest(t, f.path, fresh, nil), f)
	teams, err := teamruntime.NewStore(f.config.UserStateRoot, f.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	release, err := teams.LockOperation(t.Context(), slug)
	if err != nil {
		t.Fatal(err)
	}
	busy = f.mountedRequest(t, f.path, fresh, nil)
	release()
	assertProtectedHistoryHeld(t, busy.ResponseRecorder)
	if busy.Code != http.StatusServiceUnavailable || busy.Header().Get("Retry-After") != "1" {
		t.Fatalf("busy team retired the lead scope: %d", busy.Code)
	}
	assertProtectedHistoryPage(t, f.mountedRequest(t, f.path, fresh, nil), f)
	for path, before := range frozen {
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(before) {
			t.Fatalf("cold reading rewrote retained input: %v", err)
		}
	}
}

func TestSnajpagentHistoryScopeStaysReservedAfterOrdinarySlugReuse(t *testing.T) {
	s := newTestServer(t)
	writeArtifactSession(t, s.config.Workspace, "note.md")
	var legacyCalls int
	router, err := s.piConversationHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		legacyCalls++
		w.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{strings.Repeat("a", 64), ""} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, s.config.BaseURL+"/codex/conversations/example/thread/page", nil)
		if scope != "" {
			req.Header.Set(snajpagentConversationScopeHeader, scope)
		}
		aborted := recordProtectedHistoryAbort(router, w, req)
		if scope != "" {
			if !aborted || legacyCalls != 0 || w.Header().Get("Cache-Control") != "no-store" || w.Body.Len() != 0 {
				t.Fatal("old managed scope did not stop at the protected refusal boundary")
			}
		} else if w.Code != http.StatusNoContent || legacyCalls != 1 {
			t.Fatal("ordinary page read did not reach its existing reader")
		}
	}
}

func TestSnajpagentHistoryGrantsReuseBoundAndRetireObservedOnly(t *testing.T) {
	f := newProtectedHistoryFixture(t, false, false)
	runtime := f.server.snajpagentHistory
	first := f.grant
	if same := runtime.replaceHistoryGrant(&f.audience); same != first {
		t.Fatal("identical audience allocated another grant")
	}
	secondAudience := f.audience
	secondAudience.receipt.Slug = "second"
	secondAudience.handle.Conversation.Session.Slug = "second"
	second := runtime.replaceHistoryGrant(&secondAudience)
	changed := f.audience
	changed.policyRevision += "-replaced"
	replacement := runtime.replaceHistoryGrant(&changed)
	if second == nil || replacement == nil || first.scope == replacement.scope ||
		first.policyRevision == replacement.policyRevision || first.ctx.Err() == nil {
		t.Fatal("replacement scope, revision or lifetime was not isolated")
	}
	runtime.retireHistoryGrant(first)
	if current, _ := runtime.observedHistoryGrant(changed.receipt); current != replacement || second.ctx.Err() != nil {
		t.Fatal("an old request retired a successor or another slug")
	}
	for i := range maxSnajpagentHistoryGrants - 1 {
		audience := f.audience
		audience.receipt.Slug = fmt.Sprintf("admitted-%d", i)
		audience.handle.Conversation.Session.Slug = audience.receipt.Slug
		if runtime.replaceHistoryGrant(&audience) == nil {
			t.Fatal("bounded grant insertion failed")
		}
	}
	if len(runtime.grants) != maxSnajpagentHistoryGrants || second.ctx.Err() == nil || replacement.ctx.Err() != nil {
		t.Fatal("capacity did not retire the oldest live slot")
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
	flushes  int
	before   func()
}

func (w *protectedHistoryResponse) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func (w *protectedHistoryResponse) SetReadDeadline(time.Time) error { return nil }

func (w *protectedHistoryResponse) FlushError() error {
	w.flushes++
	return nil
}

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

// A direct recorder invocation lacks net/http's transport-abort recovery.
func recordProtectedHistoryAbort(handler http.Handler, w http.ResponseWriter, req *http.Request) (aborted bool) {
	defer func() {
		if caught := recover(); caught != nil {
			if caught != http.ErrAbortHandler {
				panic(caught)
			}
			aborted = true
		}
	}()
	handler.ServeHTTP(w, req)
	return false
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
		w.Header().Get("Cache-Control") != "no-store" || w.Header().Get(snajpagentSendFrontierHeader) != "" || !w.deadline.IsZero() ||
		page.ThreadID != f.audience.handle.Conversation.NativeID || page.Status != "idle" ||
		page.HasOlder || page.OlderCursor != nil || len(page.Entries) != 2 ||
		page.Entries[0].ItemID != fmt.Sprintf("event/%d/input_received", f.initialSeq) ||
		page.Entries[0].Text != "prompt [masked]" || page.Entries[1].ItemID != strings.Repeat("b", 32)+"/0" ||
		page.Entries[1].Text != "answer [masked]" || f.livePins.Load() != 0 {
		t.Fatalf("protected page failed: status=%d body=%s, %v", w.Code, w.Body, err)
	}
	return page
}

// Exercise the mounted endpoints, including custody and publication. Count
// work instead of wall time so this also runs on contended CI machines.
func TestSnajpagentChatColdAndReturnWork(t *testing.T) {
	f := newProtectedHistoryFixture(t, true, false)
	allow := func(ctx context.Context) error { return ctx.Err() }
	f.openMounted(t, allow, allow)
	token := f.mountedLanding(t)
	if f.opens.Load() != 0 || f.reads.Load() != 0 || f.host.inspections.Load() != 0 {
		t.Fatal("landing eagerly opened conversation history")
	}
	for i := int32(1); i <= 4; i++ {
		response := f.mountedRequest(t, f.path, token, nil)
		assertProtectedHistoryPage(t, response, f)
		if f.opens.Load() != i || f.reads.Load() != i || f.rechecks.Load() != i ||
			f.host.inspections.Load() != 2*i || f.livePins.Load() != 0 || response.flushes != 1 {
			t.Fatalf("page %d: opens=%d reads=%d rechecks=%d inspections=%d live pins=%d flushes=%d",
				i, f.opens.Load(), f.reads.Load(), f.rechecks.Load(), f.host.inspections.Load(), f.livePins.Load(), response.flushes)
		}
	}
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
	defer cancel()
	f.beforeRead = cancel
	canceledResponse := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	handler := f.server.Handler()
	aborted := recordProtectedHistoryAbort(handler, canceledResponse, f.request(canceled, f.path, f.grant, f.grant.scope))
	f.beforeRead = nil
	if !aborted || canceledResponse.Header().Get("Cache-Control") != "no-store" ||
		canceledResponse.Body.Len() != 0 || canceledResponse.flushes != 0 ||
		canceledResponse.deadline.IsZero() || canceledResponse.deadline.After(time.Now()) || f.livePins.Load() != 0 {
		t.Fatal("canceled protected read did not abort without publishing or retaining a pin")
	}

	// No rows leave through a writer without a bounded write deadline.
	unbounded := httptest.NewRecorder()
	opens := f.opens.Load()
	if !recordProtectedHistoryAbort(handler, unbounded, f.request(ctx, f.path, f.grant, f.grant.scope)) ||
		unbounded.Header().Get("Cache-Control") != "no-store" || unbounded.Body.Len() != 0 ||
		f.opens.Load() != opens || f.livePins.Load() != 0 {
		t.Fatal("a writer without deadline support produced a response or reached the journal")
	}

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
	writing     chan struct{}
	closed      chan struct{}
	once        sync.Once
	beforeWrite func([]byte)
}

func (p *protectedHistoryPipe) Write(b []byte) (int, error) {
	if p.beforeWrite != nil {
		p.beforeWrite(b)
	}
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

func startProtectedHistoryPipe(t *testing.T, handler http.Handler, beforeWrite func([]byte)) (net.Conn, *protectedHistoryPipe) {
	t.Helper()
	serverConn, client := net.Pipe()
	pipe := &protectedHistoryPipe{Conn: serverConn, writing: make(chan struct{}, 1), closed: make(chan struct{}), beforeWrite: beforeWrite}
	listener := &protectedHistoryListener{conn: pipe, done: make(chan struct{})}
	server := &http.Server{Handler: handler}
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
	return client, pipe
}

func TestSnajpagentDetailsIOBudgetDoesNotRefill(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	parent, _ := ctx.Deadline()
	now := time.Now()
	var armed []time.Time
	d := &snajpagentHTTPDeadline{
		ctx: ctx, at: now.Add(3 * time.Second),
		set: func(at time.Time) error { armed = append(armed, at); return nil },
	}
	w := &snajpagentHistoryTransport{
		deadline: d,
		detailsBudget: &snajpagentDetailsWriteBudget{
			parent: parent, firstIO: now.Add(-2 * time.Second), remaining: snajpagentHistoryWriteTimeout,
		},
	}
	if err := w.writeIO(true, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	remaining := w.detailsBudget.remaining
	if remaining <= 0 || remaining > 3*time.Second || d.at != parent {
		t.Fatalf("the brace did not charge the budget and park at the parent: %s, %v", remaining, d.at)
	}
	if err := w.writeIO(true, func() error {
		if d.at.After(time.Now().Add(remaining)) || !d.at.Before(parent) {
			t.Errorf("the private body acquired a fresh write allowance: %v", d.at)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(armed) != 3 || armed[0] != parent || armed[2] != parent || w.detailsBudget.remaining > remaining {
		t.Fatalf("body I/O did not preserve the cumulative allowance: %v", armed)
	}
	if err := w.writeIO(false, func() error {
		if !d.at.Before(parent) {
			t.Error("flush was not charged to the remaining write window")
		}
		d.at = time.Now().Add(-time.Nanosecond)
		return nil
	}); !errors.Is(err, context.DeadlineExceeded) || len(armed) != 4 {
		t.Fatalf("expired I/O was revived: %v, deadlines %v", err, armed)
	}
}

func TestSnajpagentDetailsIOBudgetKeepsEarlierParent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	parent, _ := ctx.Deadline()
	w := &snajpagentHistoryTransport{
		deadline: &snajpagentHTTPDeadline{ctx: ctx, at: parent, set: func(at time.Time) error {
			if at != parent {
				t.Errorf("the next write exceeded its parent: %v, parent %v", at, parent)
			}
			return nil
		}},
		detailsBudget: &snajpagentDetailsWriteBudget{parent: parent, remaining: snajpagentHistoryWriteTimeout},
	}
	if err := w.writeIO(true, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := w.writeIO(false, func() error {
		t.Error("canceled scope reached the next write")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation during the proof was lost: %v", err)
	}
}

func TestSnajpagentDetailsHTTP1WriteCancellationAndReuse(t *testing.T) {
	for _, mode := range []string{"keepalive", "cancel blocked body"} {
		t.Run(mode, func(t *testing.T) {
			scope, withdraw := context.WithCancel(t.Context())
			defer withdraw()
			result := []byte(`{"field":"` + strings.Repeat("x", 8192) + `"}` + "\n")
			joined := make(chan struct{})
			client, pipe := startProtectedHistoryPipe(t, http.HandlerFunc(func(response http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/next" {
					_, _ = io.WriteString(response, "next")
					return
				}
				defer close(joined)
				ctx, cancel := context.WithTimeout(scope, 30*time.Second)
				defer cancel()
				w := newSnajpagentHistoryTransport(response)
				if w == nil {
					t.Error("HTTP/1 did not expose a bounded transport")
					return
				}
				defer w.abortUnfinished()
				w.firstWriteCtx, w.single, w.stageBody, w.detailsTerminal = ctx, true, true, true
				w.checkPublication = func(ctx context.Context) error { return ctx.Err() }
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(result)
				w.finish()
			}), nil)
			if _, err := io.WriteString(client, "GET /details HTTP/1.1\r\nHost: fixture\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			if mode == "cancel blocked body" {
				awaitProtectedHistorySignal(t, pipe.writing)
				withdraw()
				awaitProtectedHistorySignal(t, joined)
				awaitProtectedHistorySignal(t, pipe.closed)
				return
			}
			reader := bufio.NewReader(client)
			read := func(want string) {
				t.Helper()
				response, err := http.ReadResponse(reader, nil)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if err != nil || response.StatusCode != http.StatusOK || string(body) != want {
					t.Fatalf("unexpected HTTP/1 response: status=%d, size=%d, err=%v",
						response.StatusCode, len(body), err)
				}
			}
			read(string(result))
			awaitProtectedHistorySignal(t, joined)
			if _, err := io.WriteString(client, "GET /next HTTP/1.1\r\nHost: fixture\r\nConnection: close\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			read("next")
		})
	}
}

func startProtectedHistoryHTTP(t *testing.T, f *protectedHistoryFixture, budget time.Duration, wrap func(http.ResponseWriter) http.ResponseWriter) (net.Conn, *protectedHistoryPipe) {
	t.Helper()
	grant := f.grant
	handler := f.server.Handler()
	mounted := f.server.snajpagentHistoryIssuer() != nil
	host := "fixture"
	if mounted {
		origin, err := url.Parse(f.config.BaseURL)
		if err != nil {
			t.Fatal(err)
		}
		host = origin.Host
	}
	client, pipe := startProtectedHistoryPipe(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if !mounted {
			ctx = context.WithValue(ctx, snajpagentHistoryGrantKey{}, grant)
		}
		if budget > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, budget)
			defer cancel()
		}
		if wrap != nil {
			w = wrap(w)
		}
		handler.ServeHTTP(w, r.WithContext(ctx))
	}), nil)
	if _, err := fmt.Fprintf(client, "GET %s HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nX-Workspace-Conversation-Scope: %s\r\nConnection: close\r\n\r\n",
		f.path, host, f.config.BaseURL, grant.scope); err != nil {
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

func TestSnajpagentProtectedHistoryMountedHTTPTransport(t *testing.T) {
	f := newProtectedHistoryFixture(t, false, false)
	allow := func(ctx context.Context) error { return ctx.Err() }
	f.openMounted(t, allow, allow)
	f.mountedLanding(t)
	client, pipe := startProtectedHistoryHTTP(t, f, 0, nil)
	awaitProtectedHistorySignal(t, pipe.writing)
	assertProtectedHistoryTransportFence(t, f)
	status, body := readProtectedHistoryHTTP(t, client)
	if status != http.StatusOK || !strings.Contains(string(body), "prompt [masked]") || !strings.Contains(string(body), "answer [masked]") {
		t.Fatalf("mounted protected transport = %d %s", status, body)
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

type protectedRefusalWriter struct{ http.ResponseWriter }

func (w protectedRefusalWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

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
			// Permit a bounded refusal without attesting the protected flush.
			return protectedRefusalWriter{w}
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

func TestSnajpagentProtectedHistoryHTTPTransportFraming(t *testing.T) {
	for _, size := range []int{32, 24 << 10} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			f := newProtectedHistoryFixture(t, false, false)
			services := f.server.snajpagentHistory.services.protected
			open := services.open
			services.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
				pin, err := open(ctx, pool, req)
				if err != nil {
					return pin, err
				}
				source := pin.source
				pin.source = protectedHistorySourceFunc(func(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
					page, err := source.ReadHistoryPage(ctx, req)
					if err == nil {
						page.Rows[1].Text = strings.Repeat("x", size)
					}
					return page, err
				})
				return pin, nil
			}
			var returned atomic.Bool
			var writes, late atomic.Int32
			handler := f.server.Handler()
			client, pipe := startProtectedHistoryPipe(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				defer returned.Store(true)
				ctx := context.WithValue(req.Context(), snajpagentHistoryGrantKey{}, f.grant)
				handler.ServeHTTP(w, req.WithContext(ctx))
			}), func(_ []byte) {
				writes.Add(1)
				if returned.Load() {
					late.Add(1)
				} else {
					assertProtectedHistoryTransportFence(t, f)
				}
			})
			if _, err := fmt.Fprintf(client, "GET %s HTTP/1.1\r\nHost: fixture\r\nOrigin: %s\r\nX-Workspace-Conversation-Scope: %s\r\nConnection: close\r\n\r\n",
				f.path, f.config.BaseURL, f.grant.scope); err != nil {
				t.Fatal(err)
			}
			awaitProtectedHistorySignal(t, pipe.writing)
			assertProtectedHistoryTransportFence(t, f)
			reply, err := http.ReadResponse(bufio.NewReader(client), nil)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(reply.Body)
			_ = reply.Body.Close()
			awaitProtectedHistorySignal(t, pipe.closed)
			if err != nil || reply.StatusCode != http.StatusOK ||
				reply.ContentLength != int64(len(body)) || len(reply.TransferEncoding) != 0 ||
				late.Load() != 0 || !strings.Contains(string(body), strings.Repeat("x", size)) {
				t.Fatalf("framing status %d, length %d/%d, encodings %v, late writes %d, error %v",
					reply.StatusCode, reply.ContentLength, len(body), reply.TransferEncoding, late.Load(), err)
			}
			if writes.Load() == 0 || size > 4096 && writes.Load() < 2 || f.opens.Load() != 1 || f.reads.Load() != 1 {
				t.Fatalf("unexpected writes %d, pins %d, reads %d", writes.Load(), f.opens.Load(), f.reads.Load())
			}
		})
	}
}

func TestSnajpagentCitationDisplay(t *testing.T) {
	token := "\ue200cite\ue202turn123view0\ue202turn456search1\ue202turn456view0\ue201"
	prefix := "Příliš 🐈 **Answer** "
	code := "\n\n`" + token + "`\n\n```\n" + token + "\n```\n\n[source unavailable]: https://example.test/unrelated"
	answer := backend.TranscriptEntry{Kind: "agentMessage", Text: prefix + token + code, TurnID: "turn", TurnStatus: "completed"}
	user := backend.TranscriptEntry{Kind: "userMessage", Text: token}
	page := backend.TranscriptPage{Transcript: backend.Transcript{Entries: []backend.TranscriptEntry{user, answer}}}
	newTestServer(t).presentSnajpagentHistory(&page)
	want := prefix + "[source unavailable]" + code
	got := page.Entries[1]
	if got.Text != want || strings.Contains(got.HTML, "<a ") || strings.Count(got.HTML, token) != 2 || !strings.Contains(got.HTML, "<strong>Answer</strong> [source unavailable]") ||
		page.Entries[0].Text != token || !strings.Contains(page.Entries[0].HTML, token) {
		t.Fatalf("citation presentation: %#v", page.Entries)
	}
	page.Entries = []backend.TranscriptEntry{answer}
	if !projectSnajpagentEarlierMessages(&page) || page.Entries[0].Text != want {
		t.Fatal("earlier plain text lost the citation fallback")
	}
}
