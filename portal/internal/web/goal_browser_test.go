package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

type manualGoalController struct{ *goalControllerFixture }

func (c *manualGoalController) SetGoal(ctx context.Context, thread string, p codex.GoalSetParams) (codex.Goal, error) {
	if c.goal == nil {
		c.goal = &codex.Goal{ThreadID: thread, CreatedAt: 1, UpdatedAt: 1}
	}
	return c.goalControllerFixture.SetGoal(ctx, thread, p)
}

func TestGoalViewProjectionAndBrowser(t *testing.T) {
	server := newTestServer(t)
	defer server.Close()
	bound := newPlanDeliveryFixture(t, server)
	native := &manualGoalController{&goalControllerFixture{planDeliveryClient: bound.client}}
	server.config.Codex = native
	portal := server.Handler()
	goalHTTP := httptest.NewServer(portal)
	defer goalHTTP.Close()
	fixture := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/goal-index-fixture/" {
			server.render(w, "index", pageData{CodexAutomaticGoalsSupported: true, MaxMessageBytes: 16384, AgentTeams: server.agentTeamsPage()})
			return
		}
		if r.URL.Path != "/goal-fixture/" {
			portal.ServeHTTP(w, r)
			return
		}
		capable := r.URL.Query().Get("capable") == "true"
		writable := capable && r.URL.Query().Get("write") != "false"
		selectedMember, conversationID := "lead", "opaque:lead+fixture"
		if r.URL.Query().Get("root") == "true" {
			selectedMember, conversationID = "", "goal-fixture"
		}
		server.render(w, "session", pageData{
			Session:        &session.Summary{Manifest: session.Manifest{Slug: "goal-fixture"}, Lifecycle: "active", Interactive: true},
			SessionBackend: "codex", HasConversation: true, ConversationReady: true, ConversationInteractive: true,
			SelectedThreadID: "thread-1", SelectedMember: selectedMember, ConversationID: conversationID,
			GoalReadSupported: capable, GoalWriteSupported: writable, GoalPolicySupported: capable && r.URL.Query().Get("policy") != "false", MaxMessageBytes: 16384,
			CodexAutomaticGoalsSupported: capable,
			AgentTeams:                   server.agentTeamsPage(),
		})
	})
	for _, capable := range []string{"false", "true"} {
		response := httptest.NewRecorder()
		fixture.ServeHTTP(response, httptest.NewRequest("GET", "/goal-fixture/?capable="+capable, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("render goal fixture: %d %s", response.Code, response.Body.String())
		}
		for _, id := range []string{"goal-strip", "goal-dialog", "goal-policy", "goal-set", "goal-management-hint"} {
			if strings.Contains(response.Body.String(), `id="`+id+`"`) != (capable == "true") {
				t.Fatalf("unexpected %s markup for capable=%s", id, capable)
			}
		}
	}
	readOnly := httptest.NewRecorder()
	fixture.ServeHTTP(readOnly, httptest.NewRequest("GET", "/goal-fixture/?capable=true&write=false", nil))
	if readOnly.Code != http.StatusOK || strings.Contains(readOnly.Body.String(), `id="goal-set"`) || !strings.Contains(readOnly.Body.String(), `id="goal-strip"`) {
		t.Fatal("read-only goal page must omit creation control")
	}
	response := httptest.NewRecorder()
	fixture.ServeHTTP(response, httptest.NewRequest("GET", "/goal-fixture/?capable=true&policy=false", nil))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `id="goal-policy"`) || strings.Contains(response.Body.String(), `id="goal-management-hint"`) || !strings.Contains(response.Body.String(), `id="goal-strip"`) {
		t.Fatal("native goal view must remain independent of automatic-policy capability")
	}
	markup := response.Body.String()
	queue, set, mode := strings.Index(markup, `id="message-queue"`), strings.Index(markup, `id="goal-set"`), strings.Index(markup, `id="codex-mode"`)
	if queue < 0 || set <= queue || mode <= set || !strings.Contains(markup, `id="goal-set" type="button" class="quiet" aria-haspopup="dialog" aria-controls="goal-dialog" hidden disabled`) {
		t.Fatal("Set goal must use the existing composer action order and dialog semantics")
	}
	if strings.Contains(markup, "Usage covers the lead's native thread") || !strings.Contains(markup, `aria-describedby="goal-budget-default-hint"`) || !strings.Contains(markup, "A soft limit for the lead’s goal work. Team members’ usage is excluded.") || !strings.Contains(markup, "Use the configured limit, or no budget if none is configured.") {
		t.Fatal("optional goal budget must own its accounting help")
	}
	dialog := markup[strings.Index(markup, `<dialog id="goal-dialog"`):]
	dialog = dialog[:strings.Index(dialog, "</dialog>")]
	formStart, formEnd := strings.Index(dialog, `<form id="goal-edit-form"`), strings.Index(dialog, "</form>")
	if strings.Count(dialog, `class="dialog-actions"`) != 1 || strings.Contains(dialog[formStart:formEnd], "<button") || !strings.Contains(dialog[formEnd:], `id="goal-save" type="submit" form="goal-edit-form" hidden disabled`) {
		t.Fatal("goal editor must share one external footer with explicit form-associated Save")
	}
	if !strings.Contains(dialog, `value="default" selected>Default (recommended)`) || !strings.Contains(dialog, `value="custom">Custom`) || !strings.Contains(dialog, `id="goal-budget-custom" hidden`) {
		t.Fatal("goal budget must default to the configured native allowance")
	}
	automaticPage := httptest.NewRecorder()
	fixture.ServeHTTP(automaticPage, httptest.NewRequest("GET", "/goal-fixture/?capable=true", nil))
	if strings.Count(automaticPage.Body.String(), "Manage goals automatically") != 3 || !strings.Contains(automaticPage.Body.String(), "Set a goal here manually. To let the lead manage goals, use Settings → Automation.") {
		t.Fatal("session automatic-management labels must cover settings, fork and plan")
	}
	for _, capable := range []bool{false, true} {
		index := httptest.NewRecorder()
		server.render(index, "index", pageData{CodexAutomaticGoalsSupported: capable, AgentTeams: server.agentTeamsPage()})
		text := index.Body.String()
		if index.Code != http.StatusOK || strings.Contains(text, "Manage goals automatically") != capable {
			t.Fatal("new-session automatic-management label must retain its capability gate")
		}
		if capable && (strings.Index(text, `name="browserNotificationsEnabled"`) >= strings.Index(text, `name="automaticGoals"`) || strings.Index(text, `name="automaticGoals"`) >= strings.Index(text, "<details><summary>Options")) {
			t.Fatal("new-session automatic management must remain outside collapsed Options after notifications")
		}
	}
	args := []string{"--test", "goal_browser_test.cjs"}
	if os.Getenv("PORTAL_BROWSER_TEST") == "1" {
		browserServer := httptest.NewTLSServer(fixture)
		defer browserServer.Close()
		args = []string{"goal_browser_test.cjs", browserServer.URL}
	}
	command := exec.Command("node", args...)
	// Use the same shipped-module fixture pattern as the existing browser API
	// contract. The joined-read tests exercise the selected dependency's client.
	moduleDirectory := t.TempDir()
	for _, name := range []string{"conversation.js", "goal-ui.js", "uploads.js", "sync.js", "refresh.js", "questions.js", "citations.js", "retry.js", "retry_activity.js", "delivery_retry.js", "deliveries.js"} {
		response := httptest.NewRecorder()
		portal.ServeHTTP(response, httptest.NewRequest("GET", "/codex/assets/"+name, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("browser dependency %s: %d", name, response.Code)
		}
		if name == "conversation.js" {
			name = "conversation.mjs"
		}
		if err := os.WriteFile(filepath.Join(moduleDirectory, name), response.Body.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	command.Env = append(os.Environ(), "PORTAL_GOAL_CLIENT_MODULE="+filepath.Join(moduleDirectory, "conversation.mjs"),
		"PORTAL_GOAL_HTTP_ORIGIN="+goalHTTP.URL, "PORTAL_GOAL_TRUSTED_ORIGIN="+server.config.BaseURL)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("goal browser contracts: %v\n%s", err, output)
	} else {
		t.Log(string(output))
	}
	if len(native.writes) != 1 || native.goal == nil || native.goal.Objective != "Create through the ordinary lead route" || native.goal.Status != codex.GoalActive || native.writes[0].Origin != codex.GoalOriginUser || native.writes[0].TokenBudget.Present {
		t.Fatal("shipped manual creation did not reach exactly one scoped user/default-budget write", native.writes, native.goal)
	}
}

func TestProtectedSettingsAndGoalPlacement(t *testing.T) {
	s := newTestServer(t)
	portal := s.Handler()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/codex/conversations/parity-fixture/goal" &&
			r.URL.RawQuery == "view=directory&accounting=true&objective=auto" {
			// The mounted abort cases let this request reach the wire.
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "128")
			_, _ = w.Write([]byte("{"))
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
		if r.URL.Path != "/parity-fixture/" {
			portal.ServeHTTP(w, r)
			return
		}
		mode := r.URL.Query().Get("mode")
		goalFields := mode == "editable" || mode == "combined"
		data := pageData{
			Session:       &session.Summary{Manifest: session.Manifest{Slug: "parity-fixture"}, Lifecycle: "active"},
			ProtectedLead: true, ProtectedPaging: true, ProtectedNavigation: true, ProtectedActivity: true,
			SessionBackend: "snajpagent", ProtectedSend: true, ProtectedDirectKey: strings.Repeat("d", 64),
			ProtectedComposer: goalFields,
			ConversationScope: strings.Repeat("a", 64), MaxMessageBytes: session.MaxMessageBytes,
			GoalReadSupported: true, GoalWriteSupported: mode != "readonly", GoalPolicySupported: mode != "readonly",
			ProtectedGoalField: goalFields, ProtectedGoalAccounting: goalFields,
			ProtectedGoalObjectiveAuto: mode == "combined",
		}
		switch mode {
		case "editable":
			data.ProtectedProviderSettings, data.ProtectedProviderWrite = strings.Repeat("b", 64), true
			data.ProtectedTeam, data.TeamOperatorScope = true, strings.Repeat("c", 64)
			data.TeamView = &teamManagementView{Rows: []teamMemberView{{Address: "lead", Role: "lead", State: "ready"}}}
		case "readonly":
			data.ProtectedSettingsModel, data.ProtectedSettingsEffort = "fixed-model", "high"
		}
		s.render(w, "session", data)
	})
	for _, mode := range []string{"editable", "readonly", "policy"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/parity-fixture/?mode="+mode, nil))
		markup := w.Body.String()
		if w.Code != http.StatusOK || strings.Count(markup, `id="session-tab-settings"`) != 1 ||
			strings.Count(markup, `id="goal-strip"`) != 1 ||
			(strings.Count(markup, `id="goal-policy"`) == 1) != (mode != "readonly") ||
			(strings.Count(markup, `id="codex-settings-dialog"`) == 1) != (mode != "policy") ||
			(strings.Count(markup, `id="codex-settings-save"`) == 1) != (mode == "editable") {
			t.Fatalf("protected settings or goal headers are misplaced in %s mode", mode)
		}
	}
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		return
	}
	browser := httptest.NewTLSServer(handler)
	defer browser.Close()
	cmd := exec.CommandContext(t.Context(), "node", "--test-name-pattern=protected (Settings and goal placement|Goals open using one authorized read|Goals expanded rows)",
		"goal_browser_test.cjs", browser.URL)
	cmd.Env = append(os.Environ(), "PORTAL_PROTECTED_GOAL_FIXTURE=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("protected settings and goal browser check: %v\n%s", err, output)
	} else {
		t.Log(string(output))
	}
}
