package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	workspacecodex "github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

type settingsRecoveryCodex struct {
	*recoveryTestCodex
	activated codex.ThreadSettings
}

type workerSettingsRecoveryCodex struct {
	*boundRecoveryTestCodex
	thread   string
	settings codex.ThreadSettings
	calls    int
}

func (c *workerSettingsRecoveryCodex) ActivateThreadWithSettings(_ context.Context, thread string, settings codex.ThreadSettings) error {
	c.thread, c.settings = thread, settings
	c.calls++
	return nil
}

func TestColdSettingsMixedWorkerHiddenModelActivation(t *testing.T) {
	for _, worker := range []string{"lead", "implementer0"} {
		for _, fault := range []string{"none", "model", "effort", "provider", "stale", "ineligible"} {
			if worker == "lead" && fault == "ineligible" {
				continue
			}
			t.Run(worker+"/"+fault, func(t *testing.T) {
				s, store, state, statePath := boundWorkerReaderFixture(t, 4, 4)
				c := &workerSettingsRecoveryCodex{boundRecoveryTestCodex: s.config.Codex.(*boundRecoveryTestCodex)}
				s.config.Codex = c
				catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
				if err != nil {
					t.Fatal(err)
				}
				catalog.InitialProvider = "pool"
				catalog.Providers = append(catalog.Providers, codexproviders.Provider{ID: "pool", Label: "Pool", Kind: "codex-lb", BaseURL: "http://127.0.0.1:1/v1", TokenFile: "/not-read-token"})
				writeWorkerReaderJSON(t, codexproviders.CatalogPath(), catalog)
				state.Active = "pool"
				binding := state.Bindings["example"]
				for original, row := range binding.Conversations {
					row.Provider = "pool"
					if row.Member == worker {
						row.Provider = "openai"
						key := codexproviders.BindingKey{Workspace: s.config.Workspace, Slug: "example", Incarnation: binding.Incarnation, RootThreadID: "thread-1", Member: worker, OriginalThreadID: original}
						state.Workers[codexproviders.WorkerSelectionID(key)] = codexproviders.WorkerSelection{Key: key, Provider: "openai"}
					}
					binding.Conversations[original] = row
				}
				state.Bindings["example"] = binding
				writeWorkerReaderJSON(t, statePath, state)
				effort, thread, address := "high", "root-child", ""
				if worker != "lead" {
					effort, thread, address = "xhigh", "member-child", worker
				}
				if _, err := store.Update(context.Background(), "example", "thread-1", false, func(r *teamruntime.Roster) error {
					r.Members[0].Model, r.Members[0].Effort = "gpt-daybreak-blue-latest", effort
					if worker != "lead" && fault == "ineligible" {
						now := time.Now().UTC()
						r.Members[0].State, r.Members[0].RemovedAt = "removed", &now
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if worker == "lead" {
					if err := s.saveThreadRecord("next-settings", thread, coldSettings{Slug: "example", Root: "thread-1", Thread: thread, Model: "gpt-daybreak-blue-latest", Effort: effort}); err != nil {
						t.Fatal(err)
					}
				}
				if fault == "stale" {
					thread = "thread-1"
					if worker != "lead" {
						thread = "member-origin"
					}
				}
				trace := filepath.Join(t.TempDir(), "model-arguments")
				models := `[{"model":"gpt-daybreak-blue-latest","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"xhigh"}]}]`
				if fault == "model" {
					models = `[{"model":"different-model"}]`
				}
				if fault == "effort" {
					models = `[{"model":"gpt-daybreak-blue-latest","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}]`
				}
				bin := filepath.Join(s.config.HostProfile, "bin")
				if err := os.MkdirAll(bin, 0700); err != nil {
					t.Fatal(err)
				}
				script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + trace + "'\n"
				if fault == "provider" {
					script += "exit 1\n"
				} else {
					script += "if [ \"$4\" = openai ] && [ \"$5\" = --include-hidden ]; then\ncat <<'MODELS'\n" + models + "\nMODELS\nelse\nprintf '%s\\n' '[{\"model\":\"pool-picker-only\"}]'\nfi\n"
				}
				if err := os.WriteFile(filepath.Join(bin, "workspace-host"), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				before, err := s.recoveryStore().Load("example")
				if err != nil {
					t.Fatal(err)
				}
				err = s.activateRecovery(context.Background(), "example", "thread-1", thread, address)
				if fault != "none" {
					if err == nil || c.calls != 0 {
						t.Fatal("invalid saved tuple reached activation", err, c.calls)
					}
					after, readErr := s.recoveryStore().Load("example")
					if readErr != nil || !reflect.DeepEqual(before, after) {
						t.Fatal("failed activation published a grant", readErr)
					}
					return
				}
				if err != nil || c.calls != 1 || c.thread != thread || c.settings.Model != "gpt-daybreak-blue-latest" || c.settings.ReasoningEffort != effort {
					t.Fatal("exact worker saved settings not activated", err, c.thread, c.settings)
				}
				arguments, err := os.ReadFile(trace)
				if err != nil || string(arguments) != "provider models registered openai --include-hidden\n" {
					t.Fatal("activation used a picker or session-default catalog", string(arguments), err)
				}
			})
		}
	}
}

func (c *settingsRecoveryCodex) ActivateThreadWithSettings(_ context.Context, thread string, settings codex.ThreadSettings) error {
	c.calls = append(c.calls, "activate-settings:"+thread)
	c.activated = settings
	return nil
}

func TestColdSettingsSurviveRestartAndApplyBeforeActivation(t *testing.T) {
	s, base := recoveryTestServer(t)
	c := &settingsRecoveryCodex{recoveryTestCodex: base}
	s.config.Codex = c
	s.config.VerifyThread = c.VerifyThread
	client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
	model, effort := "model-1", "high"
	result, err := client.UpdateThreadSettings(context.Background(), "thread-1", codex.ThreadSettingsUpdate{Model: &model, ReasoningEffort: &effort})
	if err != nil || result.Model != model || result.ReasoningEffort != effort {
		t.Fatal(result, err)
	}
	if len(c.calls) != 0 || !s.recoveryHeld("example", "thread-1") {
		t.Fatal("saving activated work", c.calls)
	}
	restarted := &Server{config: s.config, operationStore: s.operationStore}
	saved, err := restarted.coldSettings("example", "thread-1", "thread-1")
	if err != nil || saved == nil || saved.Effort != effort {
		t.Fatal("lost choice", saved, err)
	}
	if _, err := restarted.coldSettings("foreign", "thread-1", "thread-1"); err == nil {
		t.Fatal("accepted another session's settings")
	}
	if err := s.activateRecovery(context.Background(), "example", "thread-1", "thread-1", ""); err != nil {
		t.Fatal(err)
	}
	if c.activated.Model != model || c.activated.ReasoningEffort != effort || s.recoveryHeld("example", "thread-1") {
		t.Fatal("activation ignored choice", c.activated)
	}
	if saved, err := s.coldSettings("example", "thread-1", "thread-1"); err != nil || saved != nil {
		t.Fatal("applied choice remained pending", saved, err)
	}
}

func TestTeamStatsHeldSnapshotDoesNotLoadOrExtendTime(t *testing.T) {
	s, c := recoveryTestServer(t)
	snapshot := codex.ActivitySnapshot{ThreadID: "thread-1", CurrentState: "waiting", WorkingMS: 1234, WaitingMS: 2000, OpenWaitingMS: 500, SentMessages: 17, ReceivedMessages: 9, TotalToolCalls: 23}
	if err := s.saveThreadRecord("activity-final", "thread-1", snapshot); err != nil {
		t.Fatal(err)
	}
	summary, err := session.Find(s.config.Workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	s.teamStatsAPI(response, httptest.NewRequest("GET", "/api/sessions/example/team-stats", nil), summary)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"sentMessages":17`) || !strings.Contains(response.Body.String(), `"waitingMs":2500`) || !strings.Contains(response.Body.String(), `"state":"stopped"`) {
		t.Fatal(response.Body.String())
	}
	if len(c.calls) != 0 {
		t.Fatal("stats activated native work", c.calls)
	}
}

// The wrapper was resolved while held; Continue wins the mutation lock before
// Save. The saved pair must reach native defaults instead of becoming deferred.
func TestColdSettingsRecheckActivationBeforeSave(t *testing.T) {
	s, base := recoveryTestServer(t)
	c := &settingsRecoveryCodex{recoveryTestCodex: base}
	s.config.Codex, s.config.VerifyThread = c, c.VerifyThread
	prepareInteractiveConversation(t, s, "example")
	p := filepath.Join(s.config.Workspace, "work", "example", "portal.yml")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.ReplaceAll(string(data), "/run/dev-workspace-codex/app-server.sock", s.config.CodexSocket)), 0644); err != nil {
		t.Fatal(err)
	}
	writeWebRuntimeAuthority(t, s, "example")
	stale := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "thread-1"}
	if err := s.activateRecovery(context.Background(), "example", "thread-1", "thread-1", ""); err != nil {
		t.Fatal(err)
	}
	model, effort := "model-1", "high"
	if _, err := stale.UpdateThreadSettings(context.Background(), "thread-1", codex.ThreadSettingsUpdate{Model: &model, ReasoningEffort: &effort}); err != nil {
		t.Fatal(err)
	}
	if c.settings.Model != model || c.settings.ReasoningEffort != effort {
		t.Fatal("native defaults ignored save", c.settings)
	}
	if pending, err := s.coldSettings("example", "thread-1", "thread-1"); err != nil || pending != nil {
		t.Fatal("live save left deferred settings", pending, err)
	}
}

type boundMemberCodex struct {
	*workspacecodex.Client
	wrongMember bool
	updates     int
}

func (c *boundMemberCodex) VerifyThread(_ context.Context, thread, _ string) error {
	if c.wrongMember && thread == "member-thread" {
		return errors.New("thread cwd mismatch")
	}
	return nil
}
func (c *boundMemberCodex) ListModels(ctx context.Context) ([]codex.Model, error) {
	return (&browserContractCodex{}).ListModels(ctx)
}
func (c *boundMemberCodex) ListCollaborationModes(ctx context.Context) ([]codex.CollaborationMode, error) {
	return (&browserContractCodex{}).ListCollaborationModes(ctx)
}
func (c *boundMemberCodex) UpdateThreadSettings(context.Context, string, codex.ThreadSettingsUpdate) (codex.ThreadSettings, error) {
	c.updates++
	return codex.ThreadSettings{}, errors.New("stopped settings reached native client")
}
func stoppedMemberFixture(t *testing.T) (*Server, *boundMemberCodex, *teamruntime.Store) {
	t.Helper()
	s := newTestServer(t)
	prepareInteractiveConversation(t, s, "example")
	c := &boundMemberCodex{Client: workspacecodex.NewWithOptions(s.config.CodexSocket, s.config.Workspace, codex.ClientOptions{})}
	s.config.Codex, s.config.VerifyThread = c, c.VerifyThread
	// No live authority: the retained thread remains safe for cold settings.
	if err := os.Remove(filepath.Join(s.config.AuthorityDir, "example.json")); err != nil {
		t.Fatal(err)
	}
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Update(context.Background(), "example", "thread-1", true, func(roster *teamruntime.Roster) error {
		roster.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Thread: "member-thread", State: "ready", Model: "model-1", Effort: "medium", AddedAt: time.Now().UTC()}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, c, store
}
func TestColdSettingsStoppedMemberPageRefreshAndSave(t *testing.T) {
	s, c, store := stoppedMemberFixture(t)
	for _, path := range []string{"/example/?member=implementer0", "/api/sessions/example/details?member=implementer0"} {
		out := httptest.NewRecorder()
		s.Handler().ServeHTTP(out, httptest.NewRequest("GET", path, nil))
		if out.Code != 200 {
			t.Fatal(out.Body.String())
		}
		if strings.Contains(path, "details") {
			if !strings.Contains(out.Body.String(), `"readyMembers":["implementer0"]`) {
				t.Fatal(out.Body.String())
			}
		} else if !strings.Contains(out.Body.String(), `data-conversation-id="example~implementer0"`) {
			t.Fatal(out.Body.String())
		}
	}
	target, err := s.resolveConversation(context.Background(), conversation.ResolveRequest{ID: "example~implementer0", Operation: "settings", Mutation: true, Method: "POST"})
	if err != nil {
		t.Fatal("resolve stopped member", err)
	}
	target.Release()
	request := httptest.NewRequest("POST", "/codex/conversations/example~implementer0/settings", strings.NewReader(`{"model":"model-1","reasoningEffort":"high"}`))
	request.Header.Set("Origin", s.config.BaseURL)
	request.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	s.Handler().ServeHTTP(out, request)
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body.String())
	}
	roster, err := store.Load("example", "thread-1")
	if err != nil || roster.Members[0].Effort != "high" || c.updates != 0 {
		t.Fatal(roster, err, c.updates)
	}
}

func TestColdSettingsBoundMemberUsesCurrentChildAndOriginalRoster(t *testing.T) {
	s, c, store := stoppedMemberFixture(t)
	socket := filepath.Join(t.TempDir(), "registered", "app-server.sock")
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
	op, inc, digest := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", strings.Repeat("a", 64), strings.Repeat("c", 64)
	state := codexproviders.State{Schema: 3, Workspace: "registered", Root: s.config.Workspace, Socket: socket, Active: "openai", BindingRevision: 2, Bindings: map[string]codexproviders.SessionBinding{"example": {RootThreadID: "thread-1", Incarnation: inc, Revision: 2, Conversations: map[string]codexproviders.ConversationBinding{
		"thread-1": {Member: "lead", ThreadID: "root-child", Provider: "openai", OperationID: op, EvidenceDigest: digest}, "member-thread": {Member: "implementer0", ThreadID: "member-child", Provider: "openai", OperationID: op, EvidenceDigest: digest}}}}}
	authority := session.RuntimeAuthority{Schema: 3, State: "ready", Slug: "example", Workspace: s.config.Workspace, TmuxSocket: "/run/tmux.sock", TmuxSessionID: "$1", TmuxIdentity: inc, CodexThreadID: "thread-1", CodexActiveThreadID: "root-child", CodexBindingRevision: 2, CodexSocketPath: socket, CodexClientVersion: "0.172.0"}
	statePath, err := codexproviders.StatePath(s.config.UserStateRoot, "registered")
	if err != nil {
		t.Fatal(err)
	}
	for path, value := range map[string]any{statePath: state, filepath.Join(s.config.AuthorityDir, "example.json"): authority} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	client := recoveryConversationClient{Client: c, server: s, slug: "example", root: "thread-1", thread: "member-child", address: "implementer0"}
	mode := "plan"
	if _, err := client.UpdateThreadSettings(context.Background(), "member-child", codex.ThreadSettingsUpdate{CollaborationMode: &mode}); err != nil {
		t.Fatal(err)
	}
	roster, err := store.Load("example", "thread-1")
	if err != nil {
		t.Fatal(err)
	}
	if roster.Members[0].Thread != "member-thread" || roster.Members[0].Effort != "medium" || c.updates != 0 {
		t.Fatal("settings changed origin or activated native execution", roster, c.updates)
	}
	saved, err := s.coldSettings("example", "thread-1", "member-child")
	if err != nil || saved == nil || saved.Mode != "plan" {
		t.Fatal("current child settings were not saved", saved, err)
	}
	for _, fault := range []string{"ancestor", "wrong-member", "pending-original-input"} {
		t.Run(fault, func(t *testing.T) {
			current := client
			target := "member-child"
			if fault == "ancestor" {
				current.thread = "member-thread"
				target = current.thread
			}
			if fault == "wrong-member" {
				current.address = "reviewer0"
			}
			if fault == "pending-original-input" {
				if err := s.saveThreadRecord("next-settings", target, coldSettings{Slug: "example", Root: "thread-1", Thread: target, RequestID: "request", Epoch: "epoch"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := current.UpdateThreadSettings(context.Background(), target, codex.ThreadSettingsUpdate{CollaborationMode: &mode}); err == nil {
				t.Fatal("stale/unknown settings target accepted")
			}
		})
	}
}
func TestTeamStatsVerifyMemberDirectoryBeforeRead(t *testing.T) {
	s, c, _ := stoppedMemberFixture(t)
	c.wrongMember = true
	observer := &testActivityObserver{read: make(chan string, 4)}
	s.activity = &activityMonitor{server: s, observer: observer}
	summary, err := session.Find(s.config.Workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	out := httptest.NewRecorder()
	s.teamStatsAPI(out, httptest.NewRequest(http.MethodGet, "/api/sessions/example/team-stats", nil), summary)
	var payload struct {
		Members []teamActivity `json:"members"`
	}
	if err := json.Unmarshal(out.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	for _, row := range payload.Members {
		if row.Address == "implementer0" && row.Snapshot != nil {
			t.Fatal("read unverified member activity", row)
		}
	}
	if len(observer.read) != 1 {
		t.Fatal("wrong member reached activity provider", len(observer.read))
	}
}

type idleDaybreakCodex struct {
	*boundMemberCodex
	flags        map[string]string
	checkedModel string
}

func (c *idleDaybreakCodex) ReadThreadSettings(_ context.Context, thread string) (codex.ThreadSettings, error) {
	return codex.ThreadSettings{Model: "model-1", ReasoningEffort: "medium", Daybreak: c.flags[thread]}, nil
}

func (c *idleDaybreakCodex) UpdateThreadSettings(ctx context.Context, thread string, update codex.ThreadSettingsUpdate) (codex.ThreadSettings, error) {
	if update.DaybreakEnabled == nil || update.Model != nil || update.ReasoningEffort != nil || update.CollaborationMode != nil {
		return codex.ThreadSettings{}, errors.New("expected a metadata-only update")
	}
	if *update.DaybreakEnabled {
		c.checkedModel = update.DaybreakModel
		if update.DaybreakModel == "roster-only-model" {
			return codex.ThreadSettings{}, codex.ErrAccessProgramUnavailable
		}
	}
	c.updates++
	if *update.DaybreakEnabled {
		c.flags[thread] = "on"
	} else {
		c.flags[thread] = "off"
	}
	return c.ReadThreadSettings(ctx, thread)
}

func TestIdleRetainedWorkerDaybreakSettings(t *testing.T) {
	s, base, store := stoppedMemberFixture(t)
	s.config.RecoverSessions = true
	c := &idleDaybreakCodex{boundMemberCodex: base, flags: map[string]string{}}
	s.config.Codex = c
	ctx := context.Background()
	for target, thread := range map[string]string{"example": "thread-1", "example~implementer0": "member-thread"} {
		path := "/codex/conversations/" + target + "/settings"
		check := func(method, body, want string) {
			t.Helper()
			response := retryRequest(s, ctx, method, path, body)
			var settings codex.ThreadSettings
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &settings) != nil || settings.Model != "model-1" || settings.ReasoningEffort != "medium" || settings.Daybreak != want {
				t.Fatalf("%s %s: %d %s", method, path, response.Code, response.Body)
			}
			if !s.recoveryHeld("example", thread) {
				t.Fatal("reading or saving Daybreak activated the worker")
			}
		}
		check(http.MethodGet, "", "")
		check(http.MethodPost, `{"daybreakEnabled":true}`, "on")
		check(http.MethodGet, "", "on")
		check(http.MethodPost, `{"daybreakEnabled":false}`, "off")
		if target == "example~implementer0" {
			_, err := store.Update(ctx, "example", "thread-1", false, func(roster *teamruntime.Roster) error {
				roster.Members[0].Model = "roster-only-model"
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			response := retryRequest(s, ctx, http.MethodPost, path, `{"daybreakEnabled":true}`)
			if response.Code != http.StatusUnprocessableEntity {
				t.Fatalf("enabled an unsupported roster model: %d %s", response.Code, response.Body)
			}
			check(http.MethodPost, `{"daybreakEnabled":false}`, "off")
		}
		if err := s.saveThreadRecord("next-settings", thread, coldSettings{Slug: "example", Root: "thread-1", Thread: thread, Model: "next-model", Effort: "high"}); err != nil {
			t.Fatal(err)
		}
		if target == "example~implementer0" {
			if response := retryRequest(s, ctx, http.MethodPost, path, `{"daybreakEnabled":true}`); response.Code != http.StatusUnprocessableEntity || c.checkedModel != "roster-only-model" {
				t.Fatalf("deferred settings overrode the roster: %d %s", response.Code, c.checkedModel)
			}
			// A later CLI configure can supersede an earlier browser save.
			_, err := store.Update(ctx, "example", "thread-1", false, func(roster *teamruntime.Roster) error {
				roster.Members[0].Model = "new-roster-model"
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		wantModel := "next-model"
		if target == "example~implementer0" {
			wantModel = "new-roster-model"
		}
		check(http.MethodPost, `{"daybreakEnabled":true}`, "on")
		check(http.MethodGet, "", "on")
		if c.checkedModel != wantModel {
			t.Fatalf("checked %q, want %q", c.checkedModel, wantModel)
		}
		if pending, err := s.coldSettings("example", "thread-1", thread); err != nil || pending == nil || pending.Model != "next-model" || pending.Effort != "high" {
			t.Fatalf("lost pending settings: %+v, %v", pending, err)
		}
		if err := s.saveThreadRecord("next-settings", thread, coldSettings{Slug: "example", Root: "thread-1", Thread: thread, RequestID: "original", Epoch: "epoch"}); err != nil {
			t.Fatal(err)
		}
		if response := retryRequest(s, ctx, http.MethodPost, path, `{"daybreakEnabled":true}`); response.Code == http.StatusOK {
			t.Fatal("changed the setting of a pending original input")
		}
	}
	if c.updates != 7 {
		t.Fatalf("got %d metadata updates, want seven", c.updates)
	}
}
