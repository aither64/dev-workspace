package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

func monitorHTTPFixture(t *testing.T) (*Server, *session.Summary, string) {
	t.Helper()
	s := newTestServer(t)
	prepareInteractiveConversation(t, s, "example")
	summary, err := session.Find(s.config.Workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := monitorViewIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	return s, summary, identity
}
func monitorHTTPRequest(t *testing.T, s *Server, identity, method string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "/api/sessions/example/monitors", nil)
	if identity != "" {
		r.Header.Set("X-Session-Observation", identity)
	}
	w := httptest.NewRecorder()
	s.sessionAPI(w, r)
	return w
}
func decodeMonitorHTTP(t *testing.T, w *httptest.ResponseRecorder) monitorViewSnapshot {
	t.Helper()
	var result monitorViewSnapshot
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	return result
}
func monitorHTTPFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	result := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			result[path] = string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestMonitorViewHTTPEmptyObservationAndMethods(t *testing.T) {
	s, summary, identity := monitorHTTPFixture(t)
	before := monitorHTTPFiles(t, s.config.UserStateRoot)
	result := decodeMonitorHTTP(t, monitorHTTPRequest(t, s, identity, http.MethodGet))
	if result.Availability != "available" || result.Observation != identity || result.Items == nil || len(result.Items) != 0 {
		t.Fatal(result)
	}
	if !reflect.DeepEqual(before, monitorHTTPFiles(t, s.config.UserStateRoot)) {
		t.Fatal("empty GET changed state")
	}
	for _, expected := range []string{"", "previous-incarnation"} {
		if w := monitorHTTPRequest(t, s, expected, http.MethodGet); w.Code != 409 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	s.monitorViewAPI(w, httptest.NewRequest(http.MethodPost, "/", nil), summary)
	if w.Code != 405 || w.Header().Get("Allow") != "GET" {
		t.Fatal(w.Code, w.Body.String())
	}
	// A known unsupported binding is distinct from a valid empty store.
	summary.Schema = 99
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Session-Observation", identity)
	w = httptest.NewRecorder()
	s.monitorViewAPI(w, r, summary)
	if result := decodeMonitorHTTP(t, w); result.Availability != "unsupported" {
		t.Fatal(result)
	}
}

func TestMonitorViewHTTPRetainsStoppedFactsAndHidesPrivateState(t *testing.T) {
	s, summary, identity := monitorHTTPFixture(t)
	store, err := monitoroperation.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	owner := monitoroperation.Owner{Slug: summary.Slug, RootThreadID: summary.Codex.ThreadID, Incarnation: identity, Socket: summary.Codex.SocketPath, SocketEpoch: "retained-epoch", RuntimeSchema: 1, OriginTurnID: "origin"}
	service := monitoroperation.Service{Store: store, ResolveLead: func(context.Context, string) (monitoroperation.Owner, error) { return owner, nil }, Resolve: func(string) (monitoroperation.Owner, error) { return owner, nil }, LockSession: func(context.Context, string) (func(), error) { return func() {}, nil }, Admit: func(context.Context, monitoroperation.Owner) error { return nil }}
	req := monitoroperation.StartRequest{ID: strings.Repeat("1", 32), Brief: "PRIVATE BRIEF", Source: monitoroperation.Source{Kind: "ci", Provider: "github", Repository: "example/project", WorkflowID: "12", RunID: "34", RunAttempt: 2, Commit: strings.Repeat("a", 40)}}
	if _, err := service.StartCIObservation(context.Background(), owner.LeadTarget(), req); err != nil {
		t.Fatal(err)
	}
	before := monitorHTTPFiles(t, s.config.UserStateRoot)
	w := monitorHTTPRequest(t, s, identity, http.MethodGet)
	result := decodeMonitorHTTP(t, w)
	if result.Availability != "available" || len(result.Items) != 1 || result.Items[0].Recipient.Current || result.Items[0].Effective || result.Items[0].Recipient.ThreadID != owner.RootThreadID {
		t.Fatal(result)
	}
	for _, private := range []string{req.Brief, "socket", "envelope", "requestDigest", "utilityPolicy", "retained-epoch"} {
		if strings.Contains(w.Body.String(), private) {
			t.Fatal("private field leaked", private)
		}
	}
	if !reflect.DeepEqual(before, monitorHTTPFiles(t, s.config.UserStateRoot)) {
		t.Fatal("GET modified retained records")
	}
	// An incompatible store is unavailable, never an empty successful inventory.
	dir := filepath.Join(s.config.UserStateRoot, "monitor-operations", fmt.Sprintf("%x", sha256.Sum256([]byte(s.config.Workspace))), "observers")
	if err := os.WriteFile(filepath.Join(dir, req.ID+".json"), []byte(`{"schema":99,"detail":"PRIVATE diagnostic"}`), 0600); err != nil {
		t.Fatal(err)
	}
	w = monitorHTTPRequest(t, s, identity, http.MethodGet)
	result = decodeMonitorHTTP(t, w)
	if result.Availability != "unavailable" || result.Notice == nil || strings.Contains(w.Body.String(), "PRIVATE") {
		t.Fatal(result, w.Body.String())
	}
}

func TestMonitorViewHTTPPiScopedPassiveRead(t *testing.T) {
	s, receipt, native := newPiCreationFixture(t)
	if err := s.initializePiCreation(receipt); err != nil {
		t.Fatal(err)
	}
	piTeamPackageFixture(t, s)
	s.cancelOperations()
	s.displayRefreshWG.Wait()
	s.operationWG.Wait()
	summary, err := session.Find(s.config.Workspace, receipt.Request.Slug)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := monitorViewIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	before := monitorHTTPFiles(t, s.config.UserStateRoot)
	ensures, creates, sends := native.ensures, native.creates, native.sends
	read := func(scope, generation string) monitorViewSnapshot {
		r := httptest.NewRequest(http.MethodGet, "/api/sessions/"+receipt.Request.Slug+"/monitors", nil)
		r.Header.Set("X-Session-Observation", identity)
		r.Header.Set("X-Workspace-Conversation-Scope", scope)
		r.Header.Set("X-Workspace-Pi-Generation", generation)
		w := httptest.NewRecorder()
		s.sessionAPI(w, r)
		return decodeMonitorHTTP(t, w)
	}
	result := read(piWorkflowNamespace(native.state.Conversation), native.runtime.Generation)
	if result.Availability != "available" || len(result.Items) != 0 {
		t.Fatal(result)
	}
	if result := read("pi-workflow-v1:"+strings.Repeat("f", 64), native.runtime.Generation); result.Availability != "unavailable" {
		t.Fatal("stale scope admitted", result)
	}
	if result := read(piWorkflowNamespace(native.state.Conversation), strings.Repeat("f", 64)); result.Availability != "unavailable" {
		t.Fatal("stale generation admitted", result)
	}
	if native.ensures != ensures || native.creates != creates || native.sends != sends {
		t.Fatal("GET caused native effects")
	}
	if !reflect.DeepEqual(before, monitorHTTPFiles(t, s.config.UserStateRoot)) {
		t.Fatal("GET changed retained Pi bytes")
	}
}

func TestMonitorViewHTTPLegacyProviderProofAndCurrentRecheck(t *testing.T) {
	s, _, summary := recoveryNoticeTestServer(t)
	originalState := s.config.UserStateRoot
	providerTestCatalog(t, s, "http://127.0.0.1:1")
	s.config.UserStateRoot = originalState
	path, err := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	state := codexproviders.State{Schema: 1, Workspace: s.config.WorkspaceName, Root: s.config.Workspace, Socket: s.config.CodexSocket, Active: "pool"}
	data, _ := json.Marshal(state)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.recoveryStore().Set(context.Background(), "example", summary.Codex.ThreadID, s.config.CodexSocket, true, true); err != nil {
		t.Fatal(err)
	}
	owner := s.monitorViewCurrentOwner(summary)
	if owner == nil || owner.Provider != "pool" {
		t.Fatal("provider-bound current owner unavailable", owner)
	}
	owner.OriginTurnID = "origin"
	store, err := monitoroperation.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	service := monitoroperation.Service{Store: store, ResolveLead: func(context.Context, string) (monitoroperation.Owner, error) { return *owner, nil }, Resolve: func(string) (monitoroperation.Owner, error) { return *owner, nil }, LockSession: func(context.Context, string) (func(), error) { return func() {}, nil }, Admit: func(context.Context, monitoroperation.Owner) error { return nil }}
	req := monitoroperation.StartRequest{ID: strings.Repeat("1", 32), Brief: "check", Source: monitoroperation.Source{Kind: "ci", Provider: "github", Repository: "example/project", WorkflowID: "12", RunID: "34", RunAttempt: 1, Commit: strings.Repeat("a", 40)}}
	now := time.Now().UTC()
	finished := now.Add(-time.Second)
	zero := 0
	for attempt := 1; attempt <= 2; attempt++ {
		req.ID = strings.Repeat(fmt.Sprint(attempt), 32)
		req.Source.RunAttempt = attempt
		record, err := service.StartCIObservation(context.Background(), owner.LeadTarget(), req)
		if err != nil {
			t.Fatal(err)
		}
		record.Remote = &monitoroperation.CISnapshot{Status: "in_progress", ObservedAt: now}
		record.Poll = &monitoroperation.PollReceipt{ID: strings.Repeat("a", 32), OwnerEpoch: "current", State: "joined", StartedAt: now.Add(-2 * time.Second), FinishedAt: &finished, ExitStatus: &zero, Handle: "owned"}
		data, _ = json.Marshal(record)
		monitorPath := filepath.Join(s.config.UserStateRoot, "monitor-operations", fmt.Sprintf("%x", sha256.Sum256([]byte(s.config.Workspace))), "observers", req.ID+".json")
		if err := os.WriteFile(monitorPath, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	identity, err := monitorViewIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	before := monitorHTTPFiles(t, s.config.UserStateRoot)
	result := decodeMonitorHTTP(t, monitorHTTPRequest(t, s, identity, http.MethodGet))
	assertCount := func(result monitorViewSnapshot) {
		t.Helper()
		count := 0
		for _, item := range result.Items {
			if item.Recipient.Current && item.Effective {
				count++
			}
		}
		if result.Availability != "available" || len(result.Items) != 2 || count != 2 {
			t.Fatal("current recipient monitoring count", result, count)
		}
	}
	assertCount(result)
	if !reflect.DeepEqual(before, monitorHTTPFiles(t, s.config.UserStateRoot)) {
		t.Fatal("current health read changed state")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	result = decodeMonitorHTTP(t, monitorHTTPRequest(t, s, identity, http.MethodGet))
	assertCount(result)
}

func TestMonitorViewPassivePollOwnership(t *testing.T) {
	s := newTestServer(t)
	p := monitoroperation.PollReceipt{ID: strings.Repeat("a", 32), OwnerEpoch: "current", State: "running", StartedAt: time.Now().UTC(), Handle: "owned"}
	if s.ownsMonitorViewPoll("operation", p) || s.monitorCI != nil {
		t.Fatal("GET initialized observer")
	}
	s.monitorCIEpoch = "current"
	s.monitorCI = &ciPollController{calls: map[string]*ownedCIPoll{"operation": {receipt: p, done: make(chan struct{})}}}
	if !s.ownsMonitorViewPoll("operation", p) {
		t.Fatal("exact owned poll not recognized")
	}
	old := p
	old.OwnerEpoch = "old"
	if s.ownsMonitorViewPoll("operation", old) || s.ownsMonitorViewPoll("unknown", p) {
		t.Fatal("unowned/old epoch recognized")
	}
}

func TestMonitorViewPostProbeIdentityAndHealthRecheck(t *testing.T) {
	before := monitoroperation.Owner{Slug: "example", RootThreadID: "lead", Incarnation: "same-session", Socket: "/run/native.sock", SocketEpoch: "original", Provider: "original"}
	after := before
	after.SocketEpoch = "reactivated"
	after.Provider = "current"
	items := []monitoroperation.View{
		{ExecutionOwner: "native", Recipient: monitoroperation.ViewRecipient{ViewOwner: monitoroperation.ViewOwner{ThreadID: "lead"}, Current: true}, Effective: true, Health: monitoroperation.ViewHealth{State: "current"}},
		{ExecutionOwner: "runtime-ci", Recipient: monitoroperation.ViewRecipient{ViewOwner: monitoroperation.ViewOwner{ThreadID: "lead"}, Current: true}, Effective: true, Health: monitoroperation.ViewHealth{State: "current"}},
		{ExecutionOwner: "native", Recipient: monitoroperation.ViewRecipient{ViewOwner: monitoroperation.ViewOwner{ThreadID: "previous"}, Current: false}},
	}
	recheckMonitorViewItems(items, &before, &after)
	if !items[0].Recipient.Current || items[0].Effective || items[0].Health.State != "unknown" || !items[1].Recipient.Current || !items[1].Effective || items[2].Recipient.Current {
		t.Fatal("epoch change conflated identity/health", items)
	}
	after.RuntimeSchema = 3
	after.LeadThreadID = "new-child"
	recheckMonitorViewItems(items, &before, &after)
	for _, item := range items {
		if item.Recipient.Current || item.Effective {
			t.Fatal("target change retained current count", items)
		}
	}
}

type monitorViewNoProbeClient struct {
	monitorPortalClient
	probes int
}

func (c *monitorViewNoProbeClient) ReadThreadMetadata(context.Context, string, bool) (codex.ThreadMetadata, error) {
	c.probes++
	return codex.ThreadMetadata{}, fmt.Errorf("unexpected native metadata read")
}
func (c *monitorViewNoProbeClient) ReadTurnState(context.Context, string) (codex.TurnState, error) {
	c.probes++
	return codex.TurnState{}, fmt.Errorf("unexpected native turn read")
}

func TestMonitorViewHTTPCatalogFreeRecipientAndPendingResult(t *testing.T) {
	s, _, summary := recoveryNoticeTestServer(t)
	if err := s.recoveryStore().Set(context.Background(), summary.Slug, summary.Codex.ThreadID, s.config.CodexSocket, true, true); err != nil {
		t.Fatal(err)
	}
	owner := s.monitorViewCurrentOwner(summary)
	if owner == nil || owner.Provider != "" {
		t.Fatal("catalog-free recipient identity unavailable", owner)
	}
	// Registration already retained its exact provider; display reads deliberately
	// have no native provider lookup port in this supported legacy configuration.
	owner.Provider, owner.OriginTurnID = "saved-provider", "origin"
	store, err := monitoroperation.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	launchClient := &monitorWorkerLaunchClient{projects: map[string]string{}, threads: map[string]codex.ThreadMetadata{}}
	service := monitoroperation.Service{Store: store, Client: launchClient,
		ResolveLead: func(context.Context, string) (monitoroperation.Owner, error) { return *owner, nil }, Resolve: func(string) (monitoroperation.Owner, error) { return *owner, nil },
		LockSession: func(context.Context, string) (func(), error) { return func() {}, nil }, Admit: func(context.Context, monitoroperation.Owner) error { return nil }, Activate: func(context.Context, monitoroperation.Owner, string) error { return nil },
		Policy: func(context.Context, monitoroperation.Owner) (monitoroperation.UtilityPolicy, error) {
			return monitoroperation.UtilityPolicy{PackageRoot: s.config.Workspace, CatalogDigest: strings.Repeat("a", 64), NativeName: "watcher", Model: "gpt-6-luna", Effort: "low", Instructions: "Observe only", Sandbox: "danger-full-access", ApprovalPolicy: "never", MaxConcurrent: 2}, nil
		},
	}
	for _, id := range []string{strings.Repeat("1", 32), strings.Repeat("2", 32)} {
		op, err := service.Start(context.Background(), owner.LeadTarget(), monitoroperation.StartRequest{ID: id, Brief: "local check", Source: monitoroperation.Source{Kind: "local", Argv: []string{"check"}, Cwd: s.config.Workspace, InputIdentity: "source", Revision: "head", InvocationID: id}})
		if err != nil {
			t.Fatal(err)
		}
		if id == strings.Repeat("1", 32) {
			zero := 0
			if _, err := service.Report(context.Background(), op.Launch.ThreadID, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}); err != nil {
				t.Fatal(err)
			}
		}
	}
	noProbe := &monitorViewNoProbeClient{}
	s.config.Codex = noProbe
	identity, err := monitorViewIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	before := monitorHTTPFiles(t, s.config.UserStateRoot)
	result := decodeMonitorHTTP(t, monitorHTTPRequest(t, s, identity, http.MethodGet))
	if result.Availability != "available" || len(result.Items) != 2 {
		t.Fatal(result)
	}
	terminal, running := result.Items[0], result.Items[1]
	if !terminal.Recipient.Current || terminal.Recipient.ThreadID != summary.Codex.ThreadID || terminal.Result == nil || terminal.Notification.State != "pending" || terminal.Effective {
		t.Fatal("current pending result cannot reach Result ready", terminal)
	}
	if !running.Recipient.Current || running.Effective || running.Health.State != "unknown" || !running.Health.Supported || noProbe.probes != 0 {
		t.Fatal("missing provider authorized native probe", running, noProbe.probes)
	}
	if !reflect.DeepEqual(before, monitorHTTPFiles(t, s.config.UserStateRoot)) {
		t.Fatal("catalog-free read changed state")
	}
	// A genuine recovery hold still excludes the same recipient from live status.
	if err := s.recoveryStore().Set(context.Background(), summary.Slug, summary.Codex.ThreadID, s.config.CodexSocket, false, false); err != nil {
		t.Fatal(err)
	}
	held := decodeMonitorHTTP(t, monitorHTTPRequest(t, s, identity, http.MethodGet))
	for _, item := range held.Items {
		if item.Recipient.Current || item.Effective {
			t.Fatal("held runtime admitted", item)
		}
	}
	if noProbe.probes != 0 {
		t.Fatal("held runtime was probed")
	}
}
