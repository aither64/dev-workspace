package web

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type goalControllerFixture struct {
	*planDeliveryClient
	goal                 *codex.Goal
	writes               []codex.GoalSetParams
	reads, clears, stops int
}

func (c *goalControllerFixture) GetGoal(_ context.Context, thread string) (*codex.Goal, error) {
	c.reads++
	if c.goal == nil {
		return nil, nil
	}
	copy := *c.goal
	return &copy, nil
}
func (c *goalControllerFixture) SetGoal(_ context.Context, thread string, p codex.GoalSetParams) (codex.Goal, error) {
	c.writes = append(c.writes, p)
	if p.Objective != nil {
		c.goal.Objective = *p.Objective
	}
	if p.Status != nil {
		c.goal.Status = *p.Status
	}
	return *c.goal, nil
}
func (c *goalControllerFixture) ClearGoal(context.Context, string, codex.GoalMutationOrigin) (bool, error) {
	c.clears++
	c.goal = nil
	return true, nil
}
func (c *goalControllerFixture) StopGoal(context.Context, string) (codex.GoalStopResult, error) {
	c.stops++
	return codex.GoalStopResult{GoalPaused: true, Idle: true}, nil
}
func (c *goalControllerFixture) ActiveTurnID(context.Context, string) (string, error) { return "", nil }

func TestScopedGoalPendingPreferenceAllowsReadsAndSafetyOnly(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	installGoalBinding(t, f)
	budget := int64(800)
	native := &goalControllerFixture{planDeliveryClient: f.client, goal: &codex.Goal{ThreadID: "thread-1", Objective: "Original", Status: codex.GoalActive, TokenBudget: &budget, TokensUsed: 100, CreatedAt: 1, UpdatedAt: 1}}
	f.s.config.Codex = native
	scope, err := workspacecodex.GoalPolicyScope(f.s.config.Workspace, "example", "thread-1", "thread-1", f.s.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	store := userstate.GoalPolicyStore{Root: f.s.config.UserStateRoot, Workspace: f.s.config.Workspace}
	if err := store.Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: false, Pending: true}); err != nil {
		t.Fatal(err)
	}
	c := scopedGoalClient{server: f.s, scope: scope, reader: native, writer: native, stopper: native, turns: native}
	if _, err := c.GetGoal(context.Background(), "thread-1"); err != nil || native.reads != 1 {
		t.Fatal("pending blocked passive read", err)
	}
	objective := "Changed"
	active := codex.GoalActive
	for _, p := range []codex.GoalSetParams{{Objective: &objective, Origin: codex.GoalOriginUser}, {Status: &active, Origin: codex.GoalOriginUser}} {
		if _, err := c.SetGoal(context.Background(), "thread-1", p); !errors.Is(err, userstate.ErrGoalPolicyPending) {
			t.Fatal("pending admitted new work", err)
		}
	}
	paused := codex.GoalPaused
	if _, err := c.SetGoal(context.Background(), "thread-1", codex.GoalSetParams{Status: &paused, Origin: codex.GoalOriginUser}); err != nil {
		t.Fatal("pending blocked pause", err)
	}
	if _, err := c.StopGoal(context.Background(), "thread-1"); err != nil {
		t.Fatal("pending blocked Stop", err)
	}
	if _, err := c.ClearGoal(context.Background(), "thread-1", codex.GoalOriginUser); err != nil {
		t.Fatal("pending blocked Clear", err)
	}
	if len(native.writes) != 1 || native.clears != 1 || native.stops != 1 {
		t.Fatal("unexpected pending effects")
	}
	if _, err := c.GetGoal(context.Background(), "foreign"); err == nil {
		t.Fatal("scoped goal reader accepted browser thread")
	}
}

func TestGoalControlsSurviveExecutionHold(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	f.s.config.RecoverSessions = true
	goal := &codex.Goal{ThreadID: "thread-1", Objective: "Continue work", Status: codex.GoalBlocked, CreatedAt: 1, UpdatedAt: 1}
	native := &goalControllerFixture{planDeliveryClient: f.client, goal: goal}
	f.s.config.Codex = native
	ctx := context.Background()
	store := f.s.recoveryStore()
	if err := store.Update(ctx, "example", func(r *session.Recovery) error {
		r.ActiveThreads = []string{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	page := retryRequest(f.s, ctx, "GET", "/example/", "")
	for _, attr := range []string{`data-execution-held="true"`, `data-goal-write="true"`, `id="goal-set"`} {
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), attr) {
			t.Fatalf("held lead page (%d) missing %s", page.Code, attr)
		}
	}
	body, _ := json.Marshal(map[string]any{"action": "resume", "expectedGoal": goal})
	resume := func() *httptest.ResponseRecorder {
		return retryRequest(f.s, ctx, "POST", "/api/sessions/example/goal", string(body))
	}
	if w := resume(); w.Code != http.StatusForbidden || len(native.writes) != 0 {
		t.Fatal("held goal must reject Resume", w.Code, w.Body.String(), native.writes)
	}
	if err := store.Set(ctx, "example", "thread-1", f.socket, true, true); err != nil {
		t.Fatal(err)
	}
	if w := resume(); w.Code != http.StatusOK || len(native.writes) != 1 || goal.Status != codex.GoalActive {
		t.Fatal("explicit Resume after recovery", w.Code, w.Body.String(), native.writes)
	}
}

func TestScopedGoalHTTPUsesSelectedLeadAndTrustedOrigin(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	native := &goalControllerFixture{planDeliveryClient: f.client, goal: &codex.Goal{ThreadID: "thread-1", Objective: "Original", Status: codex.GoalActive, CreatedAt: 1, UpdatedAt: 1}}
	f.s.config.Codex = native
	w := retryRequest(f.s, context.Background(), "GET", "/codex/conversations/example/goal", "")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var snapshot struct {
		ThreadID string      `json:"threadId"`
		Goal     *codex.Goal `json:"goal"`
	}
	if json.Unmarshal(w.Body.Bytes(), &snapshot) != nil || snapshot.ThreadID != "thread-1" || snapshot.Goal == nil || native.reads != 1 {
		t.Fatal("wrong selected lead snapshot", w.Body.String())
	}
	body, _ := json.Marshal(map[string]any{"action": "edit", "expectedGoal": snapshot.Goal, "objective": "Follow-up"})
	w = retryRequest(f.s, context.Background(), "POST", "/codex/conversations/example/goal", string(body))
	if w.Code != 200 || len(native.writes) != 1 || native.writes[0].Origin != codex.GoalOriginUser || native.writes[0].Status != nil || native.writes[0].TokenBudget.Present {
		t.Fatal("manual edit changed provenance/status/budget", w.Code, w.Body.String(), native.writes)
	}
	// The native goal API exists only through the supplied exact scoped wrapper;
	// the optional capability constructor does not change required Client methods.
	_ = conversation.CodexGoalOperations(native, native, native, native)
}

func TestScopedGoalOrdinaryLeadClientUsesSessionAPI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node is required from the repository Nix environment", err)
	}
	f := newPlanDeliveryFixture(t)
	native := &goalControllerFixture{planDeliveryClient: f.client, goal: &codex.Goal{ThreadID: "thread-1", Objective: "Original", Status: codex.GoalPaused, CreatedAt: 1, UpdatedAt: 1}}
	f.s.config.Codex = native
	moduleDirectory := t.TempDir()
	// Use the shipped shared module and portal adapter with the ordinary lead's
	// conversationPath. Component tests that mount a view directly miss this route.
	for _, name := range []string{"conversation.js", "goal-ui.js", "uploads.js", "sync.js", "refresh.js", "questions.js", "citations.js", "retry.js", "retry_activity.js", "delivery_retry.js", "deliveries.js"} {
		response := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/codex/assets/"+name, nil))
		if response.Code != http.StatusOK {
			t.Fatal("shipped goal client dependency unavailable", name, response.Code)
		}
		if name == "conversation.js" {
			name = "conversation.mjs"
		}
		if err := os.WriteFile(filepath.Join(moduleDirectory, name), response.Body.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	httpServer := httptest.NewServer(f.s.Handler())
	defer httpServer.Close()
	command := exec.Command(node, "--input-type=module", "-e", `
import assert from "node:assert/strict";
import {createRequire} from "node:module";
import {pathToFileURL} from "node:url";
const {createSessionClient} = createRequire(process.cwd() + "/browser_contract_test.cjs")("./static/app.js");
const [baseURL, origin, modulePath] = process.argv.slice(1);
const {createConversationClient} = await import(pathToFileURL(modulePath));
const paths = [];
const fetchRequest = (path, options = {}) => {
  paths.push([options.method || "GET", path]);
  return fetch(new URL(path, baseURL), {...options, headers: {Origin: origin, ...(options.headers || {})}});
};
const conversation = createConversationClient({id: "example", basePath: "/codex",
  conversationPath: "/api/sessions/example", fetch: fetchRequest});
const client = createSessionClient("example", () => {throw new Error("unexpected portal-only operation");}, conversation);
const original = await client.goal();
assert.equal(original.threadId, "thread-1");
assert.equal(original.goal.objective, "Original");
const edited = await client.mutateGoal({action: "edit", expectedGoal: original.goal, objective: "Ordinary lead follow-up"});
assert.equal(edited.goal.objective, "Ordinary lead follow-up");
assert.equal(edited.goal.status, "paused");
const cleared = await client.mutateGoal({action: "clear", expectedGoal: edited.goal});
assert.deepEqual(cleared, {threadId: "thread-1", goal: null});
assert.deepEqual(await client.goal(), cleared);
await assert.rejects(client.mutateGoal({action: "edit", expectedGoal: edited.goal, objective: "Must not recreate"}),
  error => error.status === 409 && error.code === "goal_conflict");
const foreign = createConversationClient({id: "example", basePath: "/codex", conversationPath: "/api/sessions/example",
  fetch: (path, options = {}) => fetch(new URL(path, baseURL), {...options, headers: {Origin: "https://foreign.invalid", ...(options.headers || {})}})});
await assert.rejects(foreign.mutateGoal({action: "edit", expectedGoal: edited.goal, objective: "Foreign"}),
  error => error.status === 403);
assert.deepEqual(paths.map(([method]) => method), ["GET", "POST", "POST", "GET", "POST"]);
assert(paths.every(([, path]) => path === "/api/sessions/example/goal"));
console.log("Ordinary shipped lead client: scoped goal GET/POST, explicit null, conflict and origin refusal passed.");
`, httpServer.URL, f.s.config.BaseURL, filepath.Join(moduleDirectory, "conversation.mjs"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("ordinary lead goal client: %v\n%s", err, output)
	} else {
		t.Log(string(output))
	}
	if native.goal != nil || len(native.writes) != 1 || native.writes[0].Origin != codex.GoalOriginUser || native.writes[0].Status != nil || native.writes[0].TokenBudget.Present || native.clears != 1 || native.stops != 0 {
		t.Fatal("legacy goal routing bypassed scoped mutation/refusal semantics", native.goal, native.writes, native.clears, native.stops)
	}
}

// Real DW delivery must release its runtime SH after the submission receipt,
// while the model turn remains active. The native MCP callback can then take EX.
func TestGoalCallbackRuntimeEXAvailableAfterRealSendAcceptance(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	response := f.request(context.Background(), planDeliveryID, "plan-turn", "same")
	if response.Code != 202 {
		t.Fatal(response.Code, response.Body.String())
	}
	turn, err := f.client.ActiveTurnID(context.Background(), "thread-1")
	if err != nil || turn != "implementation" {
		t.Fatal("fixture did not retain an active native turn", turn, err)
	}
	lock, err := session.LockRuntimeExclusive(f.s.config.AuthorityDir, "example")
	if err != nil {
		t.Fatal("Send retained runtime SH across active model turn", err)
	}
	defer lock.Close()
}

type heldGoalController struct {
	*goalControllerFixture
	entered, release chan struct{}
	holdStop         bool
}

func (f *heldGoalController) ClearGoal(ctx context.Context, id string, origin codex.GoalMutationOrigin) (bool, error) {
	close(f.entered)
	<-f.release
	return f.goalControllerFixture.ClearGoal(ctx, id, origin)
}
func (f *heldGoalController) StopGoal(ctx context.Context, id string) (codex.GoalStopResult, error) {
	close(f.entered)
	<-f.release
	return f.goalControllerFixture.StopGoal(ctx, id)
}
func TestGoalCallbackEXSerializesWithActualClearAndStopHTTP(t *testing.T) {
	for _, action := range []string{"clear", "stop"} {
		t.Run(action, func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			native := &heldGoalController{goalControllerFixture: &goalControllerFixture{planDeliveryClient: f.client, goal: &codex.Goal{ThreadID: "thread-1", Objective: "Current", Status: codex.GoalActive, CreatedAt: 1, UpdatedAt: 1}}, entered: make(chan struct{}), release: make(chan struct{})}
			f.s.config.Codex = native
			body, _ := json.Marshal(map[string]any{"action": "clear", "expectedGoal": native.goal})
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				if action == "stop" {
					done <- retryRequest(f.s, context.Background(), "POST", "/codex/conversations/example/interrupt", `{}`)
				} else {
					done <- retryRequest(f.s, context.Background(), "POST", "/codex/conversations/example/goal", string(body))
				}
			}()
			select {
			case <-native.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("manual mutation did not reach native operation")
			}
			if lock, err := session.LockRuntimeExclusive(f.s.config.AuthorityDir, "example"); err == nil {
				lock.Close()
				t.Error("callback EX overlapped manual runtime SH")
			}
			close(native.release)
			response := <-done
			if response.Code != 200 && !(action == "stop" && response.Code == 202) {
				t.Fatal(response.Code, response.Body.String())
			}
			lock, err := session.LockRuntimeExclusive(f.s.config.AuthorityDir, "example")
			if err != nil {
				t.Fatal("manual mutation leaked runtime SH", err)
			}
			defer lock.Close()
			if action == "clear" {
				if _, err := workspacecodex.MaintainGoalObjective(context.Background(), native, "thread-1", workspacecodex.GoalReconciliation{Action: "extend", ExpectedObjective: "Current", ExpectedCreatedAt: 1, ExpectedStatus: codex.GoalActive, Objective: "Follow up"}, func() error { return nil }); err == nil || len(native.writes) != 0 {
					t.Fatal("post-clear callback recreated goal", err, native.writes)
				}
			} else if native.stops != 1 {
				t.Fatal("Stop wrapper bypassed workspace cancellation")
			}
		})
	}
}

func installGoalBinding(t *testing.T, f *planDeliveryFixture) {
	t.Helper()
	name := filepath.Base(filepath.Dir(f.socket))
	catalog := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(catalog, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
	state := codexproviders.State{Schema: 3, Workspace: name, Root: f.s.config.Workspace, Socket: f.socket, Active: "openai", BindingRevision: 1, Bindings: map[string]codexproviders.SessionBinding{"example": {RootThreadID: "thread-1", Incarnation: strings.Repeat("a", 64), Revision: 1, Conversations: map[string]codexproviders.ConversationBinding{"thread-1": {Member: "lead", ThreadID: "thread-1", Provider: "openai"}}}}}
	path, err := codexproviders.StatePath(f.s.config.UserStateRoot, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(state)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}
