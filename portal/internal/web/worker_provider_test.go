package web

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type workerProviderTestCodex struct {
	*browserContractCodex
	actual codex.ThreadSettings
}

type workerProviderResponse struct{ *httptest.ResponseRecorder }

func (workerProviderResponse) SetWriteDeadline(time.Time) error { return nil }
func (workerProviderResponse) SetReadDeadline(time.Time) error  { return nil }

func (c *workerProviderTestCodex) ReadThreadSettings(context.Context, string) (codex.ThreadSettings, error) {
	return c.actual, nil
}

func workerProviderFixture(t *testing.T) (*Server, *workerProviderTestCodex, codexWorkerProvider, backend.Identity) {
	t.Helper()
	s := newTestServer(t)
	prepareInteractiveConversation(t, s, "example")
	providerTestCatalog(t, s, "http://127.0.0.1:1")
	c := &workerProviderTestCodex{browserContractCodex: &browserContractCodex{}, actual: codex.ThreadSettings{Model: "model-1", ReasoningEffort: "high"}}
	s.config.Codex = c
	p := codexWorkerProvider{server: s, slug: "example", address: "lead", identity: "example"}
	return s, c, p, backend.Identity{ConversationID: "example"}
}

func TestWorkerProviderDeferredLeadSelection(t *testing.T) {
	s, _, p, id := workerProviderFixture(t)
	record := coldSettings{Slug: "example", Root: "thread-1", Thread: "thread-1", Model: "next-model", Effort: "medium"}
	if err := s.saveThreadRecord("next-settings", record.Thread, record); err != nil {
		t.Fatal(err)
	}
	summary, err := session.Find(s.config.Workspace, record.Slug)
	if err != nil {
		t.Fatal(err)
	}
	summary.RecoveryReady, summary.Interactive, summary.ExecutionHeld = true, true, true
	summary.Tmux.CodexThreadID = record.Thread
	data := pageData{Session: summary}
	s.setDeferredLeadSettings(&data)
	row := data.TeamManagement().Rows[0]
	if row.Address != "lead" || !row.DeferredModel || row.Model != record.Model || row.Effort != record.Effort {
		t.Fatalf("wrong saved selection: %+v", row)
	}
	provider, err := p.ReadWorkerProvider(context.Background(), id)
	if err != nil || provider.Model != "model-1" || provider.ReasoningEffort != "high" {
		t.Fatalf("provider read lost its applied selection: %+v %v", provider, err)
	}
}

func TestWorkerProviderCASRejectsChangedSourceSettingsBeforeHostEffects(t *testing.T) {
	s, c, p, id := workerProviderFixture(t)
	ctx := context.Background()
	source, err := p.ReadWorkerProvider(ctx, id)
	if err != nil || source.ProviderID != "pool" || !source.Inherited || source.DefaultProviderID != "pool" || len(source.Revision) != 64 {
		t.Fatal(source, err)
	}
	bin := filepath.Join(s.config.HostProfile, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(t.TempDir(), "calls")
	if err := os.WriteFile(filepath.Join(bin, "workspace-host"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+calls+"'\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	provider := "openai"
	change := backend.WorkerProviderChange{OperationID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", ExpectedRevision: source.Revision, ProviderID: &provider}
	c.actual.ReasoningEffort = "medium"
	_, err = p.ChangeWorkerProvider(ctx, id, change)
	var disposition *backend.WorkerProviderError
	if !errors.As(err, &disposition) || disposition.Code != "stale_revision" {
		t.Fatal("changed effort admitted", err)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatal("stale source reached host", err)
	}
	source, err = p.ReadWorkerProvider(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	change.ExpectedRevision = source.Revision
	_, _ = p.ChangeWorkerProvider(ctx, id, change)
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"provider", "request", s.config.WorkspaceName, "openai", change.OperationID, "--session", "example", "--worker", "lead", "--worker-identity", codexproviders.WorkerSelectionID(codexproviders.BindingKey{Workspace: s.config.Workspace, Slug: "example", Incarnation: strings.Repeat("a", 64), RootThreadID: "thread-1", Member: "lead", OriginalThreadID: "thread-1"}), "--expected-revision", "0", "--source-model", "model-1", "--source-reasoning-effort", "medium"}
	if !reflect.DeepEqual(strings.Split(strings.TrimSpace(string(data)), "\n"), want) {
		t.Fatal("host source/CAS tuple changed", string(data))
	}
}

func TestWorkerProviderBusyRefusalDiffersFromLostHostReply(t *testing.T) {
	s, _, p, id := workerProviderFixture(t)
	source, err := p.ReadWorkerProvider(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(s.config.HostProfile, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	provider := "openai"
	change := backend.WorkerProviderChange{OperationID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", ExpectedRevision: source.Revision, ProviderID: &provider}
	for _, stage := range []string{"request_lock_acquired", "service_start_wait", "rejected_busy"} {
		script := "#!/bin/sh\n"
		if stage == "rejected_busy" {
			// The competing switch can make the worker projection unavailable.
			script += "unlink '" + filepath.Join(s.config.AuthorityDir, "example.json") + "' || exit 2\n"
		}
		script += "echo 'workspace-host: provider_request stage=" + stage + "' >&2\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, "workspace-host"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		result, err := p.ChangeWorkerProvider(context.Background(), id, change)
		if stage == "rejected_busy" {
			if err != nil || result.State != "failed" || result.Reason != "switch_in_progress" || result.Applied != nil || !reflect.DeepEqual(result.Requested, change) {
				t.Fatal(result, err)
			}
		} else {
			var disposition *backend.WorkerProviderError
			if !errors.As(err, &disposition) || disposition.Code != "provider_unavailable" {
				t.Fatal("uncertain request treated as a definite refusal", stage, result, err)
			}
		}
	}
}

func TestWorkerProviderReceiptSeparatesIntentFromConfirmedProjection(t *testing.T) {
	_, _, p, id := workerProviderFixture(t)
	snapshot, err := p.snapshot(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	opID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	receipt := codexproviders.RequestReceipt{Target: "openai", Worker: &snapshot.key, Session: "example", ExpectedRevision: 7, SourceModel: "model-1", SourceReasoningEffort: "high"}
	snapshot.state.Receipts = map[string]codexproviders.RequestReceipt{opID: receipt}
	snapshot.state.Operation = &codexproviders.Operation{ID: opID, Phase: "waiting"}
	result, err := p.operation(context.Background(), id, opID, snapshot)
	if err != nil || result.State != "waiting" || result.Applied != nil || result.Requested.ExpectedRevision != workerProviderRevision(snapshot.key, 7, "model-1", "high") || result.Requested.Model != nil || result.Requested.ReasoningEffort != nil {
		t.Fatal(result, err)
	}
	snapshot.state.Operation.Phase = "applied"
	result, err = p.operation(context.Background(), id, opID, snapshot)
	if err != nil || result.State != "failed" || result.Reason != "operation_result_unavailable" || result.Applied != nil {
		t.Fatal("requested provider was presented as applied", result, err)
	}
	snapshot.view.ProviderID, snapshot.view.Inherited = "openai", false
	result, err = p.operation(context.Background(), id, opID, snapshot)
	if err != nil || result.State != "completed" || result.Applied == nil {
		t.Fatal(result, err)
	}
	snapshot.state.Operation.ID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	result, err = p.operation(context.Background(), id, opID, snapshot)
	if err != nil || result.Reason != "operation_superseded" || result.Applied != nil {
		t.Fatal("superseded result fabricated projection", result, err)
	}
	other := receipt
	key := *receipt.Worker
	key.Incarnation = strings.Repeat("b", 64)
	other.Worker = &key
	snapshot.state.Receipts[opID] = other
	if _, err := p.operation(context.Background(), id, opID, snapshot); err == nil {
		t.Fatal("receipt from another incarnation was admitted")
	}
}

func TestWorkerProviderDispatchDoesNotTakeConversationRuntimeLock(t *testing.T) {
	s, _, _, _ := workerProviderFixture(t)
	// An accepted host switch needs this exclusive lock. Resolution must remain
	// possible so both receipt reads and exact-ID recovery can reach the host.
	lock, err := session.LockRuntimeExclusiveContext(context.Background(), s.config.AuthorityDir, "example")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	ctx, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer stop()
	target, err := s.resolveConversation(ctx, conversation.ResolveRequest{ID: "example", Operation: "worker-provider", Method: http.MethodPost, Mutation: true})
	if err != nil || !target.Capabilities.WorkerProvider || target.WorkerProvider == nil || target.Release != nil {
		t.Fatal(target.Capabilities, err)
	}
}

func TestWorkerProviderHTTPHidesNativeIdentityAndRequiresTrustedOrigin(t *testing.T) {
	s, native, provider, id := workerProviderFixture(t)
	native.actual.Daybreak = "on"
	const alias = "/api/sessions/example/worker-provider"
	const canonical = "/codex/conversations/example/worker-provider"
	var selection backend.WorkerProviderState
	for _, path := range []string{canonical, alias} {
		response := workerProviderResponse{httptest.NewRecorder()}
		s.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &selection) != nil ||
			selection.ProviderID != "pool" || selection.Daybreak != "on" ||
			!reflect.DeepEqual(selection.Choices, []backend.ProviderChoice{
				{ID: "openai", Label: "Subscription"}, {ID: "pool", Label: "Pool"},
			}) {
			t.Fatal(response.Code, response.Body.String())
		}
		for _, private := range []string{s.config.Workspace, "thread-1", "baseURL", "tokenFile", "app-server.sock"} {
			if strings.Contains(response.Body.String(), private) {
				t.Fatal("worker selection exposed native routing", private)
			}
		}
	}
	response := workerProviderResponse{httptest.NewRecorder()}
	request := httptest.NewRequest(http.MethodPost, canonical, strings.NewReader(`{}`))
	request.Header.Set("Origin", "https://foreign.example.test")
	s.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatal("foreign provider change admitted", response.Code)
	}
	scoped := httptest.NewRequest(http.MethodGet, canonical, nil)
	scoped.Header.Set("X-Workspace-Conversation-Scope", strings.Repeat("a", 64))
	response = workerProviderResponse{httptest.NewRecorder()}
	s.Handler().ServeHTTP(response, scoped)
	if response.Code != http.StatusNotFound {
		t.Fatal("unproved native scope reached the ordinary provider", response.Code)
	}

	const operationID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	snapshot, err := provider.snapshot(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	state := snapshot.state
	state.Receipts = map[string]codexproviders.RequestReceipt{operationID: {
		Target: "openai", CatalogDigest: snapshot.catalog.Digest, Session: "example", Worker: &snapshot.key,
		SourceModel: selection.Model, SourceReasoningEffort: selection.ReasoningEffort,
	}}
	state.Operation = &codexproviders.Operation{ID: operationID, Target: "openai", CatalogDigest: snapshot.catalog.Digest, Phase: "waiting"}
	statePath, err := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName)
	if err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{filepath.Dir(statePath), filepath.Join(s.config.HostProfile, "bin")} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	stateJSON, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	// The production handler must reach the host exactly once for the selected
	// worker. A local fixture writes the host's waiting receipt.
	script := "#!/bin/sh\nset -eu\n" +
		"if [ \"$2\" = models ] && [ \"$4\" = openai ]; then\n" +
		"  printf '%s\\n' '[{\"model\":\"model-1\",\"supportedReasoningEfforts\":[{\"reasoningEffort\":\"high\"}]}]'\n  exit 0\nfi\n" +
		"[ \"$2\" = request ] && [ \"$4\" = openai ] && [ \"$5\" = " + operationID + " ] && [ \"$7\" = example ] && [ \"$9\" = lead ] || exit 2\n" +
		"[ ! -e '" + statePath + "' ]\numask 077\ncat > '" + statePath + "' <<'FIXTURE'\n" + string(stateJSON) + "\nFIXTURE\n"
	if err := os.WriteFile(filepath.Join(s.config.HostProfile, "bin", "workspace-host"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	read := httptest.NewRecorder()
	s.Handler().ServeHTTP(read, httptest.NewRequest(http.MethodGet, alias+"/models?providerId=openai", nil))
	var models []backend.Model
	if read.Code != http.StatusOK || json.Unmarshal(read.Body.Bytes(), &models) != nil ||
		len(models) != 1 || models[0].Model != selection.Model {
		t.Fatalf("provider model read: %d %s", read.Code, read.Body.String())
	}
	body := `{"operationId":"` + operationID + `","expectedRevision":"` + selection.Revision + `","providerId":"openai"}`
	for _, call := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, alias, body, http.StatusAccepted},
		{http.MethodGet, canonical + "/operation?operationId=" + operationID, "", http.StatusOK},
		{http.MethodPost, canonical, body, http.StatusAccepted},
	} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(call.method, call.path, strings.NewReader(call.body))
		request.Header.Set("Origin", s.config.BaseURL)
		s.Handler().ServeHTTP(response, request)
		var operation backend.WorkerProviderOperation
		if response.Code != call.status || json.Unmarshal(response.Body.Bytes(), &operation) != nil ||
			operation.OperationID != operationID || operation.State != "waiting" || operation.Applied != nil {
			t.Fatalf("%s %s: %d %s", call.method, call.path, response.Code, response.Body.String())
		}
	}
}

func TestWorkerProviderMixedWorkerReadsAndNewWorkerDefault(t *testing.T) {
	s, _, p, id := workerProviderFixture(t)
	ctx := context.Background()
	initial, err := p.snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := filepath.EvalSymlinks(s.config.HostProfile)
	if err != nil {
		t.Fatal(err)
	}
	s.config.PackageRoot = selected
	oldSocket, oldAuthorityDir := s.config.CodexSocket, s.config.AuthorityDir
	bindingRuntime := filepath.Join(t.TempDir(), s.config.WorkspaceName)
	s.config.CodexSocket = filepath.Join(bindingRuntime, "app-server.sock")
	s.config.AuthorityDir = filepath.Join(bindingRuntime, "authority")
	write := func(path string, value any) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(value)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	manifestPath := filepath.Join(s.config.Workspace, "work/example/portal.yml")
	data, _ := os.ReadFile(manifestPath)
	manifest := strings.Replace(strings.Replace(string(data), oldSocket, s.config.CodexSocket, 1), "schema: 1", "schema: 7", 1)
	manifest = strings.Replace(manifest, "  client_version:", "  binding_schema: 4\n  binding_origin_schema: 1\n  client_version:", 1)
	if err := os.WriteFile(manifestPath, []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(selected, "share/workspace-portal/runtime-contract.json"), map[string]int{"codexProviderBindingStateSchema": 4, "codexProviderForkTransitionPolicy": 2, "codexRuntimeAuthoritySchema": 4})
	authorityPath := filepath.Join(s.config.AuthorityDir, "example.json")
	data, _ = os.ReadFile(filepath.Join(oldAuthorityDir, "example.json"))
	var authority session.RuntimeAuthority
	_ = json.Unmarshal(data, &authority)
	authority.Schema, authority.CodexActiveThreadID, authority.CodexBindingRevision = 4, "thread-1", 1
	authority.CodexSocketPath = s.config.CodexSocket
	write(authorityPath, authority)
	memberKey := initial.key
	memberKey.Member, memberKey.OriginalThreadID = "implementer0", "member-origin"
	state := initial.state
	state.Socket = s.config.CodexSocket
	state.Schema, state.BindingRevision = 4, 1
	state.Bindings = map[string]codexproviders.SessionBinding{"example": {RootThreadID: "thread-1", Incarnation: initial.key.Incarnation, Revision: 1,
		Conversations: map[string]codexproviders.ConversationBinding{"thread-1": {Member: "lead", ThreadID: "thread-1", Provider: "pool"}, "member-origin": {Member: "implementer0", ThreadID: "member-origin", Provider: "openai"}}}}
	state.Workers = map[string]codexproviders.WorkerSelection{codexproviders.WorkerSelectionID(memberKey): {Key: memberKey, Provider: "openai"}}
	statePath, _ := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName)
	write(statePath, state)
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(ctx, "example", "thread-1", true, func(roster *teamruntime.Roster) error {
		roster.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Thread: "member-origin", State: "ready", Behavior: "general", Purpose: "general", Instructions: "Worker fixture.", Model: "model-1", Effort: "high", Access: "workspace_write", AddedAt: time.Now().UTC()}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]string{"lead": "pool", "implementer0": "openai"} {
		provider, err := s.providerForWorker("example", address)
		if err != nil || provider != want {
			t.Fatal(address, provider, err)
		}
	}
	member := codexWorkerProvider{server: s, slug: "example", address: "implementer0", identity: "example~implementer0"}
	view, err := member.ReadWorkerProvider(ctx, backend.Identity{ConversationID: member.identity})
	if err != nil || view.ProviderID != "openai" || view.Inherited || view.DefaultProviderID != "pool" {
		t.Fatal(view, err)
	}
	bin := filepath.Join(selected, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '[{\"model\":\"%s-model\"}]\\n' \"$4\"\n"
	if err := os.WriteFile(filepath.Join(bin, "workspace-host"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	models, err := s.modelsForWorker(ctx, "example", "implementer0")
	if err != nil || len(models) != 1 || models[0].Model != "openai-model" {
		t.Fatal(models, err)
	}
	// An individual lead choice cannot become the default used to add workers.
	delete(state.Workers, codexproviders.WorkerSelectionID(memberKey))
	state.Workers[codexproviders.WorkerSelectionID(initial.key)] = codexproviders.WorkerSelection{Key: initial.key, Provider: "openai"}
	binding := state.Bindings["example"]
	row := binding.Conversations["thread-1"]
	row.Provider = "openai"
	binding.Conversations["thread-1"] = row
	row = binding.Conversations["member-origin"]
	row.Provider = "pool"
	binding.Conversations["member-origin"] = row
	state.Bindings["example"] = binding
	write(statePath, state)
	models, err = s.modelsForSession(ctx, "example", "")
	if err != nil || len(models) != 1 || models[0].Model != "pool-model" {
		t.Fatal("new-worker default followed lead override", models, err)
	}
}

func TestWorkerProviderVersionReaderRequiresCompleteMatchingContract(t *testing.T) {
	for _, test := range []struct {
		binding, fork, authority, required int
		allowed                            bool
	}{
		{3, 1, 3, 3, true}, {4, 2, 4, 3, true}, {4, 2, 4, 4, true}, {3, 1, 3, 4, false},
		{4, 1, 4, 4, false}, {4, 2, 3, 4, false}, {3, 2, 4, 3, false},
	} {
		data, _ := json.Marshal(map[string]int{"codexProviderBindingStateSchema": test.binding, "codexProviderForkTransitionPolicy": test.fork, "codexRuntimeAuthoritySchema": test.authority})
		var contract map[string]json.RawMessage
		_ = json.Unmarshal(data, &contract)
		if supportsProviderContract(contract, test.required) != test.allowed {
			t.Fatal(test)
		}
	}
}

type workerConditionClient struct {
	*workspacecodex.Client
	writes []string
}

func (c *workerConditionClient) VerifyThread(context.Context, string, string) error { return nil }

func (c *workerConditionClient) UpdateThreadSettings(_ context.Context, id string, update codex.ThreadSettingsUpdate) (codex.ThreadSettings, error) {
	if update.DaybreakEnabled == nil || *update.DaybreakEnabled || update.Model != nil || update.ReasoningEffort != nil {
		return codex.ThreadSettings{}, errors.New("unexpected settings update")
	}
	c.writes = append(c.writes, id)
	return codex.ThreadSettings{Daybreak: "off", Model: "model-1", ReasoningEffort: "high"}, nil
}

func TestWorkerSettingsConditionFollowsOriginalRoster(t *testing.T) {
	s := newTestServer(t)
	prepareInteractiveConversation(t, s, "example")
	client := &workerConditionClient{Client: workspacecodex.NewWithOptions(s.config.CodexSocket, s.config.Workspace, codex.ClientOptions{})}
	t.Cleanup(client.Close)
	s.config.Codex = client
	summary, err := session.Find(s.config.Workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	observation, err := monitorViewIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	setMember := func(thread string) {
		t.Helper()
		_, err := store.Update(context.Background(), "example", "thread-1", true, func(r *teamruntime.Roster) error {
			r.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Thread: thread, State: "ready", Model: "model-1", Effort: "high", Behavior: "implementer", Access: "workspace_write", AddedAt: time.Now().UTC()}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	setMember("first-worker")
	check := func(target, condition string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/codex/conversations/"+target+"/settings", strings.NewReader(`{"daybreakEnabled":false}`))
		req.Header.Set("Origin", "https://workspace.example.test")
		req.Header.Set("X-Workspace-Worker-Condition", condition)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %d expected %d: %s", target, w.Code, want, w.Body)
		}
	}
	check("example", observation+"/thread-1", http.StatusOK)
	// Replace one address between the lead write and the next team write.
	setMember("replacement-worker")
	check("example~implementer0", observation+"/first-worker", http.StatusNotFound)
	check("example~implementer0", observation+"/replacement-worker", http.StatusOK)
	// Reuse the slug and root thread with a different tracking directory.
	dir := filepath.Join(s.config.Workspace, "work", "example")
	if err := os.Rename(dir, dir+"-retired"); err != nil {
		t.Fatal(err)
	}
	prepareInteractiveConversation(t, s, "example")
	check("example", observation+"/thread-1", http.StatusNotFound)
	if !reflect.DeepEqual(client.writes, []string{"thread-1", "replacement-worker"}) {
		t.Fatal(client.writes)
	}
}

type conditionalMessageTestClient struct {
	*browserContractCodex
	lookups, sends [][4]string
	binds          int
	generation     int
	queuedReceipt  bool
}

type conditionalMessageTestGeneration struct{}

func (c *conditionalMessageTestClient) GuardedSendRetry(thread string) func(context.Context) context.Context {
	c.binds++
	generation := c.binds
	return func(ctx context.Context) context.Context {
		return context.WithValue(ctx, conditionalMessageTestGeneration{}, generation)
	}
}

func (c *conditionalMessageTestClient) VerifyThread(ctx context.Context, thread, _ string) error {
	generation, ok := ctx.Value(conditionalMessageTestGeneration{}).(int)
	if thread != "root-child" || !ok || generation != c.binds {
		return errors.New("unexpected effective thread or connection generation")
	}
	c.generation = generation
	return nil
}

func (c *conditionalMessageTestClient) SendAttempted(_ context.Context, thread, message, id, action string) (bool, error) {
	c.lookups = append(c.lookups, [4]string{thread, message, id, action})
	return true, nil
}

func (c *conditionalMessageTestClient) Send(ctx context.Context, thread, message, id, action string) (codex.SendReceipt, error) {
	if c.generation == 0 || ctx.Value(conditionalMessageTestGeneration{}) != c.generation {
		return codex.SendReceipt{}, errors.New("guarded send changed connection generation")
	}
	c.sends = append(c.sends, [4]string{thread, message, id, action})
	if c.queuedReceipt {
		return codex.SendReceipt{QueuedSubmissionID: "queued-original", ClientUserMessageID: id}, nil
	}
	return codex.SendReceipt{TurnID: "turn-1", ClientUserMessageID: id}, nil
}

func TestWorkerMessageConditionRecoversOnlyCurrentLiveCodexThread(t *testing.T) {
	s, _, summary, _ := lifecycleBoundCaptureFixture(t)
	client := &conditionalMessageTestClient{browserContractCodex: &browserContractCodex{}}
	s.config.Codex = client
	s.config.VerifyThread = client.VerifyThread
	observation, err := monitorViewIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	const id = "00000000-0000-4000-8000-000000000003"
	const original = `{"message":"saved input","clientUserMessageId":"` + id + `"`
	const retry = original + `,"retry":true}`
	current := observation + "/root-child"
	call := func(method, operation, body string, status int, condition ...string) {
		t.Helper()
		r := httptest.NewRequest(method, "/codex/conversations/example/"+operation, strings.NewReader(body))
		r.Header.Set("Origin", s.config.BaseURL)
		for _, value := range condition {
			r.Header.Add("X-Workspace-Worker-Condition", value)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, operation, w.Code, status, w.Body)
		}
	}

	call(http.MethodPost, "message", original+`}`, http.StatusPreconditionFailed, current)
	call(http.MethodPost, "message", original+`,"retry":false}`, http.StatusPreconditionFailed, current)
	call(http.MethodPost, "message", original+`,"retry":true,"delivery":"steer"}`, http.StatusPreconditionFailed, current)
	call(http.MethodPost, "message", original+`,"retry":true,"actionContext":"plan"}`, http.StatusPreconditionFailed, current)
	call(http.MethodPost, "message", retry+` {}`, http.StatusPreconditionFailed, current)
	call(http.MethodPost, "message", retry, http.StatusPreconditionFailed, current, current)
	call(http.MethodGet, "message", "", http.StatusPreconditionFailed, current)
	call(http.MethodPost, "queue", retry, http.StatusPreconditionFailed, current)
	call(http.MethodPost, "message", retry, http.StatusNotFound, observation+"/thread-1")
	call(http.MethodPost, "message", retry, http.StatusNotFound, "stale/root-child")
	s.config.Codex = client.browserContractCodex
	call(http.MethodPost, "message", retry, http.StatusNotFound, current)
	s.config.Codex = client
	if len(client.lookups) != 0 || len(client.sends) != 0 {
		t.Fatal("an ineligible recovery reached the Codex client")
	}

	priorBinds := client.binds
	call(http.MethodPost, "message", retry, http.StatusAccepted, current)
	if client.binds != priorBinds+1 {
		t.Fatal("guarded recovery must bind exactly one connection generation")
	}
	wantSends := [][4]string{{"root-child", "saved input", id, ""}}
	if len(client.lookups) != 0 || !reflect.DeepEqual(client.sends, wantSends) {
		t.Fatalf("guarded recovery changed original input or repeated its preflight: lookups=%v sends=%v", client.lookups, client.sends)
	}

	// Prepare real fixture uploads so the retry must preserve their order and
	// the original upload binding before handing the attempt to Codex.
	ctx := context.Background()
	s.uploadStore.MinFreeBytes = 0
	files, err := s.sessionUploads(ctx, "example", "root-child", false)
	if err != nil {
		t.Fatal(err)
	}
	var attachmentIDs []string
	for _, fixture := range []struct{ id, name string }{
		{"00000000-0000-4000-8000-000000000010", "first.txt"},
		{"00000000-0000-4000-8000-000000000011", "second.txt"},
	} {
		file, err := files.Create(ctx, conversation.UploadRequest{ClientID: fixture.id, Name: fixture.name})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := files.Complete(ctx, file.ID); err != nil {
			t.Fatal(err)
		}
		attachmentIDs = append(attachmentIDs, file.ID)
	}
	const filesID = "00000000-0000-4000-8000-000000000004"
	withFiles := func(ids []string) string {
		body, err := json.Marshal(map[string]any{
			"message": "saved with files", "clientUserMessageId": filesID, "retry": true, "attachmentIds": ids,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	call(http.MethodPost, "message", withFiles(attachmentIDs), http.StatusConflict, current)
	if len(client.sends) != 1 {
		t.Fatal("receipt lookup reached Codex before the files were bound")
	}
	boundWire, err := files.Prepare(ctx, "send", filesID, "saved with files", attachmentIDs)
	if err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, "message", withFiles(attachmentIDs), http.StatusAccepted, current)
	if len(client.sends) != 2 || len(client.lookups) != 0 {
		t.Fatal("attachment recovery did not reach the original client once")
	}
	wire := client.sends[1][1]
	if wire != boundWire {
		t.Fatal("receipt lookup did not reuse the original wire prompt")
	}
	first, second := strings.Index(wire, "first.txt"), strings.Index(wire, "second.txt")
	if !strings.HasPrefix(wire, "saved with files") || first < 0 || second <= first {
		t.Fatalf("attachment recovery changed ordered input: %q", wire)
	}
	wantSends = append(wantSends, [4]string{"root-child", wire, filesID, ""})
	call(http.MethodPost, "message", withFiles([]string{attachmentIDs[1], attachmentIDs[0]}), http.StatusConflict, current)

	client.queuedReceipt = true
	call(http.MethodPost, "message", retry, http.StatusConflict, current)
	wantSends = append(wantSends, [4]string{"root-child", "saved input", id, ""})

	if err := s.recoveryStore().Update(ctx, "example", func(record *session.Recovery) error {
		record.ActiveThreads = []string{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, "message", retry, http.StatusNotFound, current)
	if len(client.lookups) != 0 || !reflect.DeepEqual(client.sends, wantSends) {
		t.Fatal("execution hold entered cold message recovery")
	}
}

func TestWorkerMessageManualRetryRetainsLookup(t *testing.T) {
	s := newTestServer(t)
	prepareInteractiveConversation(t, s, "example")
	client := &browserContractCodex{}
	s.config.Codex = client
	const id = "00000000-0000-4000-8000-000000000005"
	r := httptest.NewRequest(http.MethodPost, "/codex/conversations/example/message", strings.NewReader(
		`{"message":"saved input","clientUserMessageId":"`+id+`","retry":true}`))
	r.Header.Set("Origin", s.config.BaseURL)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusAccepted || client.sendRetryCount != 1 || client.sendCount != 1 || client.messageID != id {
		t.Fatalf("manual retry: status=%d lookups=%d sends=%d id=%q", w.Code, client.sendRetryCount, client.sendCount, client.messageID)
	}
}
