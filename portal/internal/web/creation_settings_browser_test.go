package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestNewSessionSettingsBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run the Playwright creation settings regression")
	}
	server := creationSettingsTestServer(t)
	httpServer := httptest.NewUnstartedServer(nil)
	server.config.BaseURL = "https://" + httpServer.Listener.Addr().String()
	server.trustedOrigins = []string{server.config.BaseURL}
	handler := server.Handler()
	httpServer.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/session" {
			server.render(w, "session", pageData{Session: &session.Summary{
				Manifest: session.Manifest{Slug: "fixture", Sensitive: r.URL.Query().Get("sensitive") == "true"},
				Archived: r.URL.Query().Get("archived") == "true",
			}})
			return
		}
		handler.ServeHTTP(w, r)
	})
	httpServer.StartTLS()
	defer httpServer.Close()
	command := exec.Command("node", "creation_settings_browser_test.cjs", httpServer.URL)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("creation settings browser: %v\n%s", err, output)
	} else {
		t.Log(string(output))
	}
	server.operationMu.Lock()
	defer server.operationMu.Unlock()
	for _, provider := range []string{"", "pool", "openai"} {
		label := provider
		if label == "" {
			label = "inherited"
		}
		found := false
		for _, record := range server.preparations {
			if record.Snapshot != nil && record.Snapshot.Input.RawPrompt == "Unmocked provider admission: "+label && record.Snapshot.Input.Provider == provider && record.Snapshot.Input.Daybreak == (provider == "pool") {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("browser provider %q was not durably admitted", provider)
		}
	}

}

func creationSettingsTestTeams() *agentteams.Installed {
	return &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{
		CatalogDigest: strings.Repeat("a", 64), DefaultTeam: "lead_reviewed",
		Teams: map[string]agentteams.Team{
			"lead_reviewed": {Description: "Lead implements and reviewer reviews.", TeamDigest: strings.Repeat("b", 64), Roles: map[string]agentteams.Role{
				"team_lead": {Model: "model-lead", Effort: "xhigh", Purpose: "lead", Instructions: "Design and implement the work."},
				"reviewer":  {Model: "model-review", Effort: "xhigh", Behavior: "reviewer", Purpose: "review", Access: "read_only", Instructions: "Review the work."},
			}},
			"solo": {Description: "A single lead.", TeamDigest: strings.Repeat("c", 64), Roles: map[string]agentteams.Role{
				"team_lead": {Model: "model-solo", Effort: "high", Purpose: "lead", Instructions: "Own the work."},
			}},
		},
	}}
}

func creationSettingsTestServer(t *testing.T) *Server {
	server := newTestServer(t)
	server.installedTeams = creationSettingsTestTeams()
	providerTestCatalog(t, server, "http://127.0.0.1:1")
	server.config.Codex = &browserContractCodex{}
	if err := os.MkdirAll(filepath.Join(server.config.HostProfile, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	const discovery = `#!/bin/sh
if [ "$4" = pool ]; then
  echo '[{"model":"model-solo","supportedReasoningEfforts":[{"reasoningEffort":"high"}],"availableAccessPrograms":{"cyber":["daybreakBlue"]}}]'
else
  echo '[{"model":"model-solo","supportedReasoningEfforts":[{"reasoningEffort":"high"}]}]'
fi
`
	if err := os.WriteFile(filepath.Join(server.config.HostProfile, "bin", "workspace-host"), []byte(discovery), 0700); err != nil {
		t.Fatal(err)
	}
	// Admission is real; naming is held so no native session is created.
	server.config.SessionNamer = func(ctx context.Context, _ string, _ string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return server
}

func TestManagedNewSettingsBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run the Playwright creation settings regression")
	}
	original, _, runtime := managedNewFixture(t)
	web := httptest.NewUnstartedServer(nil)
	config := original.config
	config.BaseURL = "https://" + web.Listener.Addr().String()
	config.SnajpagentHistory = &SnajpagentHistoryServices{HostStateRoot: runtime.HostStateRoot,
		protected: &snajpagentProtectedHistoryServices{host: newSnajpagentCompositionPeer(), checkPair: func(context.Context) error { return nil }}}
	config.snajpagentWebNew = &snajpagentWebNew{runtime: runtime, gateway: "fixture-gateway"}
	original.Close()
	available := reopenManagedNewServer(t, config)
	missing := config
	missing.snajpagentWebNew = nil
	absent := reopenManagedNewServer(t, missing)
	changed := config
	renamed := *config.snajpagentWebNew
	renamed.gateway = "renamed-gateway"
	changed.snajpagentWebNew = &renamed
	replaced := reopenManagedNewServer(t, changed)
	handlers := map[string]http.Handler{"missing": absent.Handler(), "renamed": replaced.Handler()}
	handler := available.Handler()
	web.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/progress" {
			available.render(w, "creation", pageData{Preparation: &preparationStatus{
				RequestID: preparationTestID(1), Backend: snajpagentNewBackend, ReceiptID: strings.Repeat("f", 64),
				StartedAt: "2026-10-18T10:00:00Z",
			}})
			return
		}
		if selected := handlers[r.Header.Get("X-Fixture-Gateway")]; selected != nil {
			selected.ServeHTTP(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})
	web.StartTLS()
	defer web.Close()
	for _, mode := range []string{"unavailable", "models", "draft-pair", "catalog-old-success", "catalog-old-failure", "uploads", "progress", "progress-retry", "progress-room", "progress-transients"} {
		t.Run(mode, func(t *testing.T) {
			command := exec.Command("node", "creation_settings_browser_test.cjs", web.URL, "snajpagent-controls", mode)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("managed creation settings browser: %v\n%s", err, output)
			} else {
				t.Log(string(output))
			}
		})
	}
}

// Use the real mounted form and paired Go admission. Only the provider
// catalog and the launch effect are fixture-owned.
func TestManagedNewCatalogBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run the mounted New catalog regression")
	}
	for _, mode := range []string{"without-catalog", "fixed", "selectable"} {
		t.Run(mode, func(t *testing.T) {
			f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 2)
			server := httptest.NewUnstartedServer(nil)
			f.server.config.BaseURL = "https://" + server.Listener.Addr().String()
			f.server.config.Codex = &browserContractCodex{}
			catalog, err := f.server.config.SnajpagentNew.readProviderCatalog()
			if err != nil {
				t.Fatal(err)
			}
			catalog.Schema, catalog.InitialProvider = 1, "fixture-gateway"
			for i := range catalog.Providers {
				catalog.Providers[i].Label = catalog.Providers[i].ID
			}
			data, err := json.Marshal(catalog)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "codex-providers.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", path)
			host := f.useInstalledComposition(t, func(config *SnajpagentNewServices) {
				if mode == "fixed" {
					config.CheckTeam = func(ctx context.Context) error { return ctx.Err() }
				}
				if mode == "selectable" {
					menu := testSnajpagentSelectionMenu()
					gateway, err := catalog.Find(config.GatewayProvider)
					if err != nil {
						t.Fatal(err)
					}
					profile := &menu.Profiles[0]
					profile.HostProvider, profile.BaseURL, profile.KeyFile = gateway.ID, gateway.BaseURL, gateway.TokenFile
					profile.EndpointSHA256 = planDigest(gateway.BaseURL)
					profile.Models[0].ID = "fixture-model"
					menu.Initial.Model.ID = "fixture-model"
					config.SelectionMenu = &menu
					config.CheckProviderMenu = func(ctx context.Context) error { return ctx.Err() }
					config.CheckSubscriptionEnrollment = func(ctx context.Context) (EnrollmentState, error) {
						return EnrollmentValid, ctx.Err()
					}
					config.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
					config.CheckGoalPolicy = func(ctx context.Context) error { return ctx.Err() }
				}
			})
			s := f.server
			if mode != "without-catalog" {
				teams := creationSettingsTestTeams()
				teams.Catalog.SchemaVersion, teams.Catalog.ExecutionAccess = 6, "full_access"
				teams.Catalog.DefaultTeam = "delegated"
				teams.Catalog.Teams["delegated"] = teams.Catalog.Teams["lead_reviewed"]
				delete(teams.Catalog.Teams, "lead_reviewed")
				if packageRoot := os.Getenv("SNAJP_TEST_NEW_CATALOG_PACKAGE"); packageRoot != "" {
					installed, err := agentteams.LoadInstalled(packageRoot)
					if err != nil || !installed.Managed || !installed.Catalog.FullExecutionAccess() ||
						installed.Catalog.DefaultTeam != teams.Catalog.DefaultTeam {
						t.Fatalf("load the paired fixture catalog: %v", err)
					}
					teams = &installed
				}
				s.installedTeams = teams
			}
			s.uploadStore.MinFreeBytes = 0
			s.config.snajpagentWebNew.runtime.host = host.host
			s.config.snajpagentWebNew.runtime.PackageRoot = func(context.Context, string, string, bool) error {
				return sessionlaunch.ErrHeld
			}
			server.Config.Handler = s.Handler()
			server.StartTLS()
			defer server.Close()
			command := exec.CommandContext(t.Context(), "node", "creation_settings_browser_test.cjs", server.URL, "snajpagent-catalog", mode)
			output, err := command.Output()
			if err != nil {
				if failure, ok := err.(*exec.ExitError); ok {
					t.Fatalf("mounted New catalog: %v\n%s%s", err, output, failure.Stderr)
				}
				t.Fatal(err)
			}
			record, err := s.readManagedPreparation(strings.TrimSpace(string(output)))
			if err != nil {
				t.Fatal(err)
			}
			receipt := record.managedReceipt()
			if record.State != "handed_off" || record.Snapshot.Preset != nil ||
				record.Snapshot.Input.Team != (preparationValue{}) || record.Snapshot.Input.Catalog != (preparationValue{}) ||
				receipt.Request.HostProvider != "fixture-gateway" || receipt.Request.Profile != providerconfig.Gateway ||
				receipt.Request.Model != "fixture-model" || receipt.Request.Effort != "low" ||
				receipt.Request.Kind != "new" || receipt.Request.AutomaticGoal ||
				(receipt.Snajpagent.IRCControlVersion == 1) != (mode == "fixed") {
				t.Fatal("mounted New did not reserve the exact lead-only preparation")
			}
			// A caller cannot turn the dormant picks into a starting roster.
			for _, teamFields := range []string{"team", "catalogDigest"} {
				f.form.Set(teamFields, "")
				f.form.Set("clientRequestId", preparationTestID(2))
				response := f.request(t.Context())
				f.form.Del(teamFields)
				if response.Code != http.StatusBadRequest {
					t.Fatalf("unsupported starting preset field %s: %d", teamFields, response.Code)
				}
			}
		})
	}
}

// Exercise the browser contract on a rendered index. The backend package's
// checks own eligibility and admission, so this fixture only projects options.
func TestSnajpagentFullTeamNewBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run the Full team browser regression")
	}
	s := creationSettingsTestServer(t)
	rows := &agentTeamsPage{
		Managed: true, DefaultTeam: "delegated", CatalogDigest: strings.Repeat("a", 64),
		Teams: []agentTeamRow{
			{Name: "solo", Label: "Solo", MemberCount: 1, RoleSummary: "Lead"},
			{Name: "lead_reviewed", Label: "Lead and reviewer", MemberCount: 2},
			{Name: "delegated", Label: "Full team", MemberCount: 6, RoleSummary: "Lead and five specialists", LeadModel: "model-lead", LeadEffort: "high"},
			{Name: "delegated_4", Label: "Full team (4 implementers)", MemberCount: 8, RoleSummary: "Lead and seven specialists", LeadModel: "model-lead", LeadEffort: "xhigh"},
			{Name: "delegated_6", Label: "Full team (6 implementers)", MemberCount: 10, RoleSummary: "Lead and nine specialists", LeadModel: "model-lead", LeadEffort: "xhigh"},
		},
	}
	if packageRoot := os.Getenv("SNAJP_TEST_NEW_CATALOG_PACKAGE"); packageRoot != "" {
		installed, err := agentteams.LoadInstalled(packageRoot)
		if err != nil {
			t.Fatal(err)
		}
		s.installedTeams = &installed
		rows = s.agentTeamsPage()
	}
	presets := map[string][2]string{}
	for i := range rows.Teams {
		row := &rows.Teams[i]
		row.SnajpagentTeam = row.Name == "delegated" || strings.HasPrefix(row.Name, "delegated_")
		if row.SnajpagentTeam {
			presets[row.Name] = [2]string{row.LeadModel, row.LeadEffort}
		}
	}
	policy, err := json.Marshal(struct {
		Default string               `json:"default"`
		Digest  string               `json:"digest"`
		Presets map[string][2]string `json:"presets"`
	}{rows.DefaultTeam, rows.CatalogDigest, presets})
	if err != nil {
		t.Fatal(err)
	}
	directPair := presets["delegated_4"]
	providerOptions, err := json.Marshal(struct {
		DefaultProvider string                        `json:"defaultProvider"`
		Providers       []snajpagentNewProviderOption `json:"providers"`
	}{"codex-lb", []snajpagentNewProviderOption{
		{ID: "codex-lb", Label: "Development gateway"},
		{ID: "openai", Label: "Codex subscription", Daybreak: true, DefaultModel: directPair[0], DefaultEffort: directPair[1],
			Models: []backend.Model{{Model: directPair[0], DisplayName: directPair[0], IsDefault: true, DefaultReasoningEffort: directPair[1],
				SupportedReasoningEfforts: []backend.ReasoningEffortOption{{ReasoningEffort: directPair[1]}}}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(nil)
	s.config.BaseURL = "https://" + server.Listener.Addr().String()
	s.trustedOrigins = []string{s.config.BaseURL}
	s.uploadStore.MinFreeBytes = 0
	handler := s.Handler()
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wakeFixture := r.URL.Path == "/fixture/team-wake"
		if r.URL.Path == "/fixture/team-room" || wakeFixture {
			team := &teamManagementView{CanAdd: true, RosterRevision: 3, Rows: []teamMemberView{
				{Address: "lead", State: "ready", Stats: true},
			}}
			for _, address := range []string{"architect0", "implementer0", "implementer1", "implementer2", "implementer3", "observer0", "reviewer0"} {
				member := teamMemberView{
					Address: address, State: "ready", Stats: true, ProtectedHistory: true, Scope: strings.Repeat("c", 64),
				}
				if wakeFixture && address == "implementer0" {
					member.DirectKey = strings.Repeat("d", 64)
				}
				team.Rows = append(team.Rows, member)
			}
			s.render(w, "session", pageData{
				Session:        &session.Summary{Manifest: session.Manifest{Slug: "fixture"}},
				SessionBackend: "snajpagent", ConversationScope: strings.Repeat("a", 64),
				ProtectedLead: true, ProtectedTeam: true, MaxMessageBytes: session.MaxMessageBytes,
				TeamIRCAutomatic:  r.URL.Query().Get("legacy") == "",
				TeamIRCGeneration: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				TeamOperatorScope: strings.Repeat("b", 64),
				TeamView:          team,
				ProtectedActivity: wakeFixture, ProtectedStop: wakeFixture,
				ProtectedPaging: wakeFixture, ProtectedMemberSend: wakeFixture,
			})
			return
		}
		if r.URL.Path != "/fixture/full-team" {
			handler.ServeHTTP(w, r)
			return
		}
		view := *rows
		if r.Header.Get("X-Fixture-Team") == "unavailable" {
			view.Teams = append([]agentTeamRow(nil), rows.Teams...)
			for i := range view.Teams {
				view.Teams[i].SnajpagentTeam = false
			}
		}
		goals := r.Header.Get("X-Fixture-Goals")
		gateway := "fixture-gateway"
		if r.Header.Get("X-Fixture-New-Naming") == "enabled" {
			gateway = "codex-lb"
		}
		var directOptions string
		if r.Header.Get("X-Fixture-New-Naming") == "direct" {
			gateway, directOptions = "codex-lb", string(providerOptions)
			view.Teams = append([]agentTeamRow(nil), rows.Teams...)
			for i := range view.Teams {
				if view.Teams[i].SnajpagentTeam {
					view.Teams[i].SnajpagentProviderIDs = `["codex-lb"]`
					if view.Teams[i].Name == "delegated_4" {
						view.Teams[i].SnajpagentProviderIDs = `["codex-lb","openai"]`
					}
				}
			}
		}
		s.render(w, "index", pageData{
			AgentTeams: &view, SnajpagentGateway: gateway, SnajpagentProviderOptions: directOptions,
			CodexAutomaticGoalsSupported: true, SnajpagentAutomaticGoalsSupported: goals != "",
			SnajpagentFullGoalsSupported: goals == "full",
			CreationDate:                 "2026-12-16", MaxMessageBytes: session.MaxMessageBytes,
		})
	})
	server.StartTLS()
	defer server.Close()
	t.Run("new", func(t *testing.T) {
		command := exec.CommandContext(t.Context(), "node", "creation_settings_browser_test.cjs", server.URL, "snajpagent-full-team", string(policy))
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("Full team browser: %v\n%s", err, output)
		} else {
			t.Log(string(output))
		}
	})
	t.Run("statistics", func(t *testing.T) {
		command := exec.CommandContext(t.Context(), "node", "creation_settings_browser_test.cjs", server.URL, "snajpagent-team-statistics")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("Protected Team statistics browser: %v\n%s", err, output)
		} else {
			t.Log(string(output))
		}
	})
	t.Run("scheduled-wake", func(t *testing.T) {
		command := exec.CommandContext(t.Context(), "node", "creation_settings_browser_test.cjs", server.URL, "snajpagent-scheduled-wake")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("Protected Team scheduled wake browser: %v\n%s", err, output)
		} else {
			t.Log(string(output))
		}
	})
}

func TestStartingPresetBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run the starting preset regression")
	}
	s := creationSettingsTestServer(t)
	defer s.Close()
	s.uploadStore.MinFreeBytes = 0
	rows := s.agentTeamsPage()
	rows.DefaultTeam = "delegated"
	for i, id := range []string{"delegated", "delegated_4", "delegated_6"} {
		preset := teamruntime.Preset{Members: []teamruntime.MemberSpec{{Role: "architect", Model: "model-architect", Effort: "xhigh"}}}
		for range 2 * (i + 1) {
			preset.Members = append(preset.Members, teamruntime.MemberSpec{Role: "implementer", Model: "model-lead", Effort: "high"})
		}
		members := startingMemberSettings(preset)
		rows.Teams = append(rows.Teams, agentTeamRow{
			Name: id, Label: id, LeadModel: "model-lead", LeadEffort: "high", PiLeadModel: "model-lead", PiLeadEffort: "high",
			MemberCount: preset.MemberCount(), StartingMembers: members, PiStartingMembers: members,
			SnajpagentTeam: true, SnajpagentProviderIDs: `["codex-lb","openai"]`,
		})
	}
	const providerOptions = `{"defaultProvider":"codex-lb","providers":[
{"id":"codex-lb","label":"Gateway","standardLeadOverride":true,"defaultModel":"model-solo","defaultEffort":"high","models":[{"model":"model-lead","supportedReasoningEfforts":[{"reasoningEffort":"high"}]},{"model":"model-solo","supportedReasoningEfforts":[{"reasoningEffort":"high"}]}]},
{"id":"openai","label":"Codex subscription","daybreak":true,"standardLeadOverride":true,"piProviderDigest":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","defaultModel":"model-solo","defaultEffort":"high",
"standardFullTeamModels":[{"model":"model-lead","supportedReasoningEfforts":[{"reasoningEffort":"high"}]},{"model":"model-architect","supportedReasoningEfforts":[{"reasoningEffort":"xhigh"}]},{"model":"gpt-6-sol","supportedReasoningEfforts":[{"reasoningEffort":"xhigh"}]}],
"models":[{"model":"model-solo","supportedReasoningEfforts":[{"reasoningEffort":"high"}]},{"model":"gpt-6-sol","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"xhigh"}]},{"model":"model-override","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}],
"daybreakModels":[{"model":"gpt-6-sol","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"xhigh"}]},{"model":"model-override","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}],
"fullTeamModels":[{"model":"gpt-6-sol","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"xhigh"}]},{"model":"model-override","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}]}]}`
	server := httptest.NewUnstartedServer(nil)
	s.config.BaseURL = "https://" + server.Listener.Addr().String()
	s.trustedOrigins = []string{s.config.BaseURL}
	handler := s.Handler()
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/fixture/starting-preset" {
			handler.ServeHTTP(w, r)
			return
		}
		data := pageData{AgentTeams: rows, SnajpagentGateway: "codex-lb", SnajpagentProviderOptions: providerOptions,
			CreationDate: "2026-12-17", MaxMessageBytes: session.MaxMessageBytes, NewCodexProviderDefault: "codex-lb",
			DaybreakStartingModel: "gpt-6-sol"}
		data.PiCreation = &piCreationPage{Digest: strings.Repeat("a", 64), ProviderOptionsJSON: providerOptions}
		s.render(w, "index", data)
	})
	server.StartTLS()
	defer server.Close()
	command := exec.CommandContext(t.Context(), "node", "creation_settings_browser_test.cjs", server.URL, "starting-preset")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("starting preset browser: %v\n%s", err, output)
	}
}

func TestCodexDaybreakBlueBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run the starting preset regression")
	}
	s, _, helper, _ := bluePresetTestServer(t)
	s.config.WorkspaceName = "fixture"
	s.config.CodexDaybreakViewerCLI = func() string { return "/nix/store/fixture-viewer/bin/dev-session" }
	server := httptest.NewUnstartedServer(nil)
	s.config.BaseURL = "https://" + server.Listener.Addr().String()
	s.trustedOrigins = []string{s.config.BaseURL}
	if err := s.initUploads(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.uploadStore.MinFreeBytes = 0
	server.Config.Handler = s.Handler()
	server.StartTLS()
	defer server.Close()
	command := exec.CommandContext(t.Context(), "node", "creation_settings_browser_test.cjs", server.URL, "codex-blue-preset")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("Blue starting preset browser: %v\n%s", err, output)
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if len(s.preparations) != 1 {
		t.Fatalf("expected one durable preparation, got %d", len(s.preparations))
	}
	for _, record := range s.preparations {
		if record.Snapshot == nil || record.Snapshot.Input.DaybreakPreset != teamruntime.DaybreakBluePreset ||
			record.Snapshot.Input.Provider != "" || record.Snapshot.Preset.LeadModel != "fixture-override" ||
			record.Snapshot.Preset.Members[0].Model != "gpt-6-astra" {
			t.Fatal("admitted browser preparation changed the preset or ownership")
		}
	}
	if calls, err := os.ReadFile(helper + ".calls"); err != nil || string(calls) != "hit\n" {
		t.Fatalf("model discovery was not reused by the real POST: %q, %v", calls, err)
	}
}
