package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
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
