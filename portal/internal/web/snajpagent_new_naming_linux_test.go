package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

func managedNameRequest(f *pairedNewSplitFixture, ctx context.Context) *http.Request {
	req := httptest.NewRequest(http.MethodPost, f.server.config.BaseURL+"/api/session-name", strings.NewReader(f.form.Encode())).WithContext(ctx)
	req.Header.Set("Origin", f.server.config.BaseURL)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	return req
}

func newManagedNamingFixture(t *testing.T) *pairedNewSplitFixture {
	t.Helper()
	f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 2)
	f.form.Set("name", "")
	f.server.config.SnajpagentNew.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
	return f
}

func managedNamingResponse(f *pairedNewSplitFixture, ctx context.Context) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(response, managedNameRequest(f, ctx))
	return response
}

func TestManagedNewNamingThenExactNamedHandoff(t *testing.T) {
	for _, tc := range []struct {
		name        string
		full, goals bool
	}{
		{name: "solo"},
		{name: "delegated_4", full: true},
		{name: "delegated_4_goals", full: true, goals: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			full := tc.full
			f := newManagedNamingFixture(t)
			s, ctx := f.server, t.Context()
			installed := s.config.SnajpagentNew
			enrollments := 0
			installed.CheckAttachmentUpload = func(ctx context.Context) error { return ctx.Err() }
			if full {
				preset := managedFullTeamFixture(4)
				lead := agentteams.Role{Model: f.form.Get("model"), Effort: f.form.Get("effort"), Purpose: "lead", Instructions: preset.LeadInstructions}
				roles := map[string]agentteams.Role{"team_lead": lead}
				for _, member := range preset.Members {
					roles[member.Role] = agentteams.Role{
						Model: lead.Model, Effort: lead.Effort, Behavior: member.Behavior, Purpose: member.Purpose,
						Instructions: member.Instructions, Access: member.Access,
					}
				}
				s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{
					SchemaVersion: 6, ExecutionAccess: "full_access", CatalogDigest: preset.CatalogDigest,
					Teams: map[string]agentteams.Team{preset.ID: {
						Description: preset.Description, TeamDigest: preset.TeamDigest, Mode: "development",
						MaxOpenAgents: len(preset.Members), Roles: roles, InitialMemberCounts: map[string]int{"implementer": 4},
						Lifecycle: agentteams.Lifecycle{Startup: "on_demand", Communication: "lead_mediated"},
					}},
				}}
				s.config.snajpagentWebNew.runtime.nativeTeamNew = true
				installed.CheckTeam, installed.CheckNativeTeam = installed.CheckOperator, installed.CheckOperator
				f.form.Set("team", preset.ID)
				f.form.Set("catalogDigest", preset.CatalogDigest)
			} else {
				config, err := s.installedSnajpagentSelection(snajpagentNewRequest{
					HostProvider: f.form.Get("provider"), Profile: providerconfig.Gateway,
					Model: f.form.Get("model"), Effort: f.form.Get("effort"),
				})
				if err != nil {
					t.Fatal(err)
				}
				menu := testSnajpagentSelectionMenu()
				menu.Initial = config.Primary
				gateway := &menu.Profiles[0]
				gateway.HostProvider, gateway.KeyFile = f.form.Get("provider"), config.GatewayKeyFile
				gateway.BaseURL, gateway.EndpointSHA256 = config.GatewayBaseURL, planDigest(config.GatewayBaseURL)
				gateway.Models = []providerconfig.LaunchModel{{ID: config.Primary.Model.ID, Efforts: []string{config.Primary.Model.Effort}}}
				installed.SelectionMenu, installed.CheckProviderMenu = &menu, installed.CheckOperator
				installed.CheckSubscriptionEnrollment = func(ctx context.Context) (EnrollmentState, error) {
					enrollments++
					return EnrollmentValid, ctx.Err()
				}
			}
			names := 0
			withdrawGoals := false
			s.config.SessionNamer = func(ctx context.Context, prompt, gateway string) (string, error) {
				names++
				if withdrawGoals {
					installed.CheckGoalPolicy = nil
				}
				if prompt != f.form.Get("goal") || gateway != f.form.Get("provider") {
					t.Error("naming received something other than the original text and admitted gateway")
				}
				transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_EX|unix.LOCK_NB)
				if err != nil {
					t.Errorf("inference retained transition SH: %v", err)
					return "", err
				}
				if transition == nil {
					t.Error("missing original transition lock")
				}
				unlock()
				if !s.operationMu.TryLock() {
					t.Error("inference retained the preparation mutex")
				} else {
					s.operationMu.Unlock()
				}
				if err := s.uploadCreationMu.Lock(ctx); err != nil {
					return "", err
				}
				s.uploadCreationMu.Unlock()
				return `{"name":"fixture-naming"}`, nil
			}
			f.form.Set("sensitive", "true")
			if !tc.goals {
				f.form.Set("uploadScope", preparationTestID(2))
				f.form.Add("attachmentIds", preparationTestID(3))
			}
			if full {
				wanted := f.form.Get("catalogDigest")
				f.form.Set("catalogDigest", strings.Repeat("c", 64))
				if status := managedNamingResponse(f, ctx).Code; status != http.StatusServiceUnavailable {
					t.Fatalf("stale Full selection returned %d", status)
				}
				f.form.Set("catalogDigest", wanted)
			} else {
				wanted := f.form.Get("effort")
				f.form.Set("effort", "high")
				if status := managedNamingResponse(f, ctx).Code; status != http.StatusServiceUnavailable {
					t.Fatalf("unavailable Solo initial pair returned %d", status)
				}
				f.form.Set("effort", wanted)
			}
			wantNames := 1
			if tc.goals {
				f.form.Set("automaticGoals", "true")
				installed.CheckGoalPolicy = installed.CheckOperator
				if status := managedNamingResponse(f, ctx).Code; status != http.StatusServiceUnavailable || names != 0 {
					t.Fatalf("Full goals without native qualification = %d, naming calls = %d", status, names)
				}
				installed.CheckNativeTeamGoals = installed.CheckOperator
				withdrawGoals = true
				if status := managedNamingResponse(f, ctx).Code; status != http.StatusServiceUnavailable || names != 1 {
					t.Fatalf("Full goals withdrawn during naming = %d, naming calls = %d", status, names)
				}
				withdrawGoals = false
				installed.CheckGoalPolicy = installed.CheckOperator
				wantNames++
			}
			unnamed := f.form.Encode()
			response := managedNamingResponse(f, ctx)
			var body map[string]string
			if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
				json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body) != 2 ||
				body["requestId"] != managedTestRequestID || body["name"] != "fixture-naming" {
				t.Fatalf("naming suggestion = %d %s", response.Code, response.Body.String())
			}
			if _, err := s.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) ||
				f.calls(t) != 0 || f.opens.Load() != 0 || f.roots.Load() != 0 || f.owners.Load() != 0 || enrollments != 0 {
				t.Fatalf("naming reserved or ran creation work: %v", err)
			}
			if status := f.request(ctx).Code; status != http.StatusBadRequest {
				t.Fatalf("blank name bypassed final creation admission: %d", status)
			}
			if !tc.goals {
				f.form.Del("attachmentIds")
				f.form.Set("uploadScope", "")
			}
			f.form.Set("name", body["name"])
			f.file(t, "fail-2") // Stop the worker at its existing offline discovery seam.
			if response := f.request(ctx); response.Code != http.StatusAccepted {
				t.Fatalf("named handoff = %d %s", response.Code, response.Body.String())
			}
			s.operationWG.Wait()
			record, err := s.readManagedPreparation(managedTestRequestID)
			if err != nil || record.Base != body["name"] || record.NamingOutcome != "custom" ||
				record.Slug != f.form.Get("creation_date")+"-"+body["name"] || !record.Snapshot.Input.Sensitive ||
				(record.Snapshot.ManagedTeam != nil) != full {
				t.Fatalf("named handoff changed the accepted request: %v", err)
			}
			if full && len(record.Snapshot.ManagedTeam.Preset.Members) != 6 {
				t.Fatal("the Full preset lost a member")
			}
			if tc.goals {
				if !record.Managed.Identity.GoalPolicyV1 || record.Snapshot.Input.AutomaticGoals == nil ||
					!*record.Snapshot.Input.AutomaticGoals || !record.managedReceipt().Request.AutomaticGoal {
					t.Fatal("named Full handoff lost automatic goals consent or capability")
				}
				f.form.Set("name", "")
				if f.form.Encode() != unnamed {
					t.Fatal("the named creation form changed a field other than the name")
				}
				f.form.Set("name", body["name"])
			}
			if !full && enrollments == 0 {
				t.Fatal("named selectable Solo skipped its ordinary enrollment proof")
			}
			// The named Full worker reaches its second model query. Selectable
			// Solo stops before it because this fixture has no worker pin.
			discoveries := 1
			if full {
				discoveries++
			}
			if f.calls(t) != discoveries {
				t.Fatalf("named handoff model queries = %d, want %d", f.calls(t), discoveries)
			}
			receipt, err := os.ReadFile(s.creationPath(record.Slug))
			if err != nil {
				t.Fatal(err)
			}
			if status := f.request(ctx).Code; status != http.StatusAccepted {
				t.Fatalf("exact named replay = %d", status)
			}
			f.form.Set("goal", "a different request")
			if status := f.request(ctx).Code; status != http.StatusConflict {
				t.Fatalf("changed body replay = %d", status)
			}
			f.form.Set("name", "")
			if status := managedNamingResponse(f, ctx).Code; status == http.StatusOK {
				t.Fatal("an already accepted request obtained another suggestion")
			}
			assertManagedNewFile(t, s.creationPath(record.Slug), receipt)
			if names != wantNames || f.calls(t) != discoveries || f.roots.Load() != 0 || f.owners.Load() != 0 {
				t.Fatalf("name=%d discovery=%d roots=%d owner=%d", names, f.calls(t), f.roots.Load(), f.owners.Load())
			}
		})
	}
}

func TestManagedNewDirectNamingThenExactNamedHandoff(t *testing.T) {
	t.Run("legacy unmarked Daybreak", func(t *testing.T) { testManagedNewDirectNamingThenExactNamedHandoff(t, true, false, false) })
	t.Run("role Daybreak preset", func(t *testing.T) { testManagedNewDirectNamingThenExactNamedHandoff(t, true, true, true) })
	t.Run("marked Daybreak preset", func(t *testing.T) { testManagedNewDirectNamingThenExactNamedHandoff(t, true, true, false) })
	t.Run("Standard direct lead override", func(t *testing.T) { testManagedNewDirectNamingThenExactNamedHandoff(t, false, false, false) })
}

func testManagedNewDirectNamingThenExactNamedHandoff(t *testing.T, daybreakEnabled, marked, mapped bool) {
	t.Helper()
	f := newManagedNamingFixture(t)
	s, ctx := f.server, t.Context()
	installed := s.config.SnajpagentNew
	allow := installed.CheckOperator
	installed.CheckTeam, installed.CheckNativeTeam = allow, allow
	installed.CheckNativeTeamGoals, installed.CheckGoalPolicy, installed.CheckNativeDirect = allow, allow, allow
	companionCurrent, newAuthorityCurrent := true, true
	installed.CheckDirectProviderMenu = func(ctx context.Context) error {
		if !companionCurrent {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}

	preset := managedFullTeamFixture(4)
	const sol, astra, luna, daybreak = "gpt-6.2-sol", "gpt-6.3-astra", "gpt-6-luna", "gpt-6-sol"
	roles := map[string]agentteams.Role{
		"team_lead": {Model: sol, Effort: "high", Purpose: "lead", Instructions: preset.LeadInstructions},
	}
	for _, member := range preset.Members {
		model := sol
		if member.Role == "architect" {
			model = astra
		}
		roles[member.Role] = agentteams.Role{
			Model: model, Effort: "xhigh", Behavior: member.Behavior, Purpose: member.Purpose,
			Instructions: member.Instructions, Access: member.Access,
		}
	}
	s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{
		SchemaVersion: 6, ExecutionAccess: "full_access", CatalogDigest: preset.CatalogDigest,
		Teams: map[string]agentteams.Team{preset.ID: {
			Description: preset.Description, TeamDigest: preset.TeamDigest, Mode: "development",
			MaxOpenAgents: len(preset.Members), Roles: roles, InitialMemberCounts: map[string]int{"implementer": 4},
			Lifecycle: agentteams.Lifecycle{Startup: "on_demand", Communication: "lead_mediated"},
		}},
	}}
	config, err := s.installedSnajpagentSelection(snajpagentNewRequest{
		HostProvider: installed.GatewayProvider, Profile: providerconfig.Gateway, Model: sol, Effort: "high",
	})
	if err != nil {
		t.Fatal(err)
	}
	menu := fullFallbackTestMenu(config, installed.GatewayProvider)
	fallbackMenu := menu.Clone()
	fallbackMenu.FallbackOriginalEffort = true
	fallbackMenu.Fallback.Model = providerconfig.Model{ID: daybreak}
	fallbackMenu.Profiles[1].Models = append(fallbackMenu.Profiles[1].Models, providerconfig.LaunchModel{ID: daybreak, Efforts: []string{"high", "xhigh"}})
	installed.OriginalEffortFallbackMenu = &fallbackMenu
	menu.Initial = providerconfig.Selection{Profile: providerconfig.Subscription, Model: providerconfig.Model{ID: luna, Effort: "low"}}
	installed.CheckOriginalEffortFallbackMenu = func(ctx context.Context) error {
		if !newAuthorityCurrent {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	menu.Fallback = nil
	menu.Profiles[0].Models = append(menu.Profiles[0].Models, providerconfig.LaunchModel{ID: astra, Efforts: []string{"xhigh"}})
	menu.Profiles[1].Models = append(menu.Profiles[1].Models, menu.Profiles[0].Models...)
	leadModel, leadEffort := sol, "high"
	if !daybreakEnabled {
		leadModel, leadEffort = astra, "xhigh"
	}
	const roleMarker = "roles1_gpt-6.2-sol_gpt-6.1-sol_gpt-6.3-astra_gpt-6-astra"
	legacyMenu := menu.Clone()
	if mapped {
		writeDaybreakFixture(t, filepath.Join(s.config.PackageRoot, "share/dev-workspace/daybreak-starting-preset.json"), mappedPolicy, 0600)
		for i := range menu.Profiles {
			menu.Profiles[i].Models = append(menu.Profiles[i].Models, providerconfig.LaunchModel{ID: "gpt-6.1-sol", Efforts: []string{"high", "xhigh"}}, providerconfig.LaunchModel{ID: "gpt-6-astra", Efforts: []string{"xhigh"}})
		}
		leadModel, leadEffort = "gpt-6.1-sol", "high"
		f.form.Set("daybreakPreset", roleMarker)
	} else if marked {
		markerDirectory := filepath.Join(s.config.PackageRoot, "share", "dev-workspace")
		if err := os.MkdirAll(markerDirectory, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(markerDirectory, "daybreak-starting-preset.json"), []byte("{\"schema\":1,\"model\":\"gpt-6-sol\"}\n"), 0444); err != nil {
			t.Fatal(err)
		}
		for i := range menu.Profiles {
			menu.Profiles[i].Models = append(menu.Profiles[i].Models, providerconfig.LaunchModel{ID: daybreak, Efforts: []string{"high", "xhigh"}})
		}
		leadModel, leadEffort = daybreak, "xhigh"
		f.form.Set("daybreakPreset", daybreak)
	}
	installed.DirectSelectionMenu = &menu
	if mapped {
		installed.DirectSelectionMenu = &legacyMenu
		installed.DirectRoleMenu = &menu
		installed.CheckDirectRoleMenu = allow
	}

	pinOpens, pinCloses, pinSamples := 0, 0, 0
	installed.OpenSubscriptionEnrollment = func(context.Context) (*SnajpagentEnrollmentPin, error) {
		pinOpens++
		return &SnajpagentEnrollmentPin{
			Directory: sessionview.ManagedAuthDirectory{Device: 1, Inode: 42},
			Sample: func(ctx context.Context) (EnrollmentState, error) {
				pinSamples++
				return EnrollmentValid, ctx.Err()
			},
			Recheck: allow,
			Close:   func() error { pinCloses++; return nil },
		}, nil
	}
	workerAttempts := 0
	runtime := &s.config.snajpagentWebNew.runtime
	openStore := runtime.openProvisionedDelivery
	s.bindInstalledPairedNew(runtime, installed)
	runtime.openProvisionedDelivery = openStore
	runtime.nativeTeamNew = true
	runtime.withDestinationLocks = func(context.Context, *os.File, snajpagentCreationReceipt, func(*session.RuntimeLock, *session.RuntimeLock) error) error {
		workerAttempts++
		return sessionlaunch.ErrHeld // Stop the disposable worker before it can act.
	}

	f.form.Set("provider", "openai")
	f.form.Set("model", leadModel)
	f.form.Set("effort", leadEffort)
	f.form.Set("team", preset.ID)
	f.form.Set("catalogDigest", preset.CatalogDigest)
	f.form.Set("sensitive", "true")
	f.form.Set("automaticGoals", "true")
	if daybreakEnabled {
		f.form.Set("daybreak", "true")
	}
	names := 0
	withdrawCompanion := false
	s.config.SessionNamer = func(_ context.Context, prompt, provider string) (string, error) {
		names++
		if provider != "openai" || prompt != f.form.Get("goal") {
			t.Error("direct naming changed the selected utility provider or original text")
		}
		if withdrawCompanion {
			companionCurrent = false
		}
		return `{"name":"direct-team"}`, nil
	}

	f.form.Set("effort", "low")
	rejected := http.StatusServiceUnavailable
	if marked {
		rejected = http.StatusConflict
	}
	if response := managedNamingResponse(f, ctx); response.Code != rejected || names != 0 {
		t.Fatalf("unsupported lead effort reached naming: status=%d calls=%d", response.Code, names)
	}
	f.form.Set("effort", leadEffort)
	if !daybreakEnabled {
		newAuthorityCurrent = false
		if option := testSnajpagentDirectOptions(t, s, ctx); option.StandardLeadOverride || len(option.StandardFullTeamModels) != 0 {
			t.Fatal("withdrawing the new companion left Standard overrides advertised")
		}
		if response := managedNamingResponse(f, ctx); response.Code != http.StatusServiceUnavailable || names != 0 {
			t.Fatalf("withdrawn Standard override authority reached naming: status=%d calls=%d", response.Code, names)
		}
		newAuthorityCurrent = true
		option := testSnajpagentDirectOptions(t, s, ctx)
		if !option.StandardLeadOverride || !slices.ContainsFunc(option.StandardFullTeamModels, func(model backend.Model) bool {
			return model.ID == astra && len(model.SupportedReasoningEfforts) == 1 && model.SupportedReasoningEfforts[0].ReasoningEffort == "xhigh"
		}) || slices.ContainsFunc(option.StandardFullTeamModels, func(model backend.Model) bool { return model.ID == luna }) {
			t.Fatal("Standard Full options did not match the paired model and effort authority")
		}
		privateRows := menu.Profiles[0].Models
		menu.Profiles[0].Models = privateRows[:len(privateRows)-1]
		if response := managedNamingResponse(f, ctx); response.Code != http.StatusServiceUnavailable || names != 0 {
			t.Fatalf("missing Standard private IRC pair reached naming: status=%d calls=%d", response.Code, names)
		}
		menu.Profiles[0].Models = privateRows
	} else if !marked {
		f.form.Set("model", astra)
		f.form.Set("effort", "xhigh")
		if response := managedNamingResponse(f, ctx); response.Code != http.StatusServiceUnavailable || names != 0 {
			t.Fatalf("legacy unmarked Daybreak override reached naming: status=%d calls=%d", response.Code, names)
		}
		f.form.Set("model", leadModel)
		f.form.Set("effort", leadEffort)
	}
	if marked {
		f.form.Set("model", sol)
		if response := managedNamingResponse(f, ctx); response.Code != http.StatusConflict || names != 0 {
			t.Fatalf("Standard-only lead reached naming: status=%d calls=%d", response.Code, names)
		}
		f.form.Set("model", leadModel)
		privateRows := menu.Profiles[0].Models
		menu.Profiles[0].Models = privateRows[:len(privateRows)-1]
		if response := managedNamingResponse(f, ctx); response.Code != http.StatusConflict || names != 0 {
			t.Fatalf("missing private IRC pair reached naming: status=%d calls=%d", response.Code, names)
		}
		menu.Profiles[0].Models = privateRows
	}
	withdrawCompanion = true
	if response := managedNamingResponse(f, ctx); response.Code != http.StatusServiceUnavailable || names != 1 {
		t.Fatalf("withdrawn direct companion returned a suggestion: status=%d calls=%d", response.Code, names)
	}
	withdrawCompanion, companionCurrent = false, true
	unnamed := f.form.Encode()
	response := managedNamingResponse(f, ctx)
	var suggestion map[string]string
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
		json.Unmarshal(response.Body.Bytes(), &suggestion) != nil || len(suggestion) != 2 ||
		suggestion["requestId"] != managedTestRequestID || suggestion["name"] != "direct-team" {
		t.Fatalf("direct naming = %d %s", response.Code, response.Body.String())
	}
	slug := f.form.Get("creation_date") + "-" + suggestion["name"]
	if _, err := s.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("naming reserved the request: %v", err)
	}
	if _, err := os.Lstat(s.creationPath(slug)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("naming published a creation receipt: %v", err)
	}
	if names != 2 || pinOpens != 0 || pinSamples != 0 || workerAttempts != 0 ||
		f.calls(t) != 0 || f.opens.Load() != 0 || f.roots.Load() != 0 || f.owners.Load() != 0 ||
		f.peer.prepared != 0 || f.peer.started != 0 || f.peer.workersStarted != 0 {
		t.Fatal("direct naming used native enrollment, model discovery or creation work")
	}

	f.form.Set("name", suggestion["name"])
	if !daybreakEnabled {
		privateRows := menu.Profiles[0].Models
		menu.Profiles[0].Models = privateRows[:len(privateRows)-1]
		if response := f.request(ctx); response.Code != http.StatusConflict || pinOpens != 0 || workerAttempts != 0 {
			t.Fatalf("unsupported Standard Full Create reached admission: status=%d opens=%d workers=%d", response.Code, pinOpens, workerAttempts)
		}
		menu.Profiles[0].Models = privateRows
	}
	if response := f.request(ctx); response.Code != http.StatusAccepted {
		t.Fatalf("named direct handoff = %d %s", response.Code, response.Body.String())
	}
	s.operationWG.Wait()
	record, err := s.readManagedPreparation(managedTestRequestID)
	if err != nil {
		t.Fatal(err)
	}
	receipt := record.managedReceipt()
	worker := newSnajpagentLaunchSpec(receipt, *runtime).Worker
	request := httptest.NewRequest(http.MethodPost, s.config.BaseURL+"/sessions", strings.NewReader(unnamed))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := request.ParseForm(); err != nil {
		t.Fatal(err)
	}
	_, suggestedInput, err := preparationFormWithFiles(request, true, true)
	if err != nil {
		t.Fatal(err)
	}
	suggestedInput.CustomName = suggestion["name"]
	if record.Slug != slug || record.InputDigest != versionedPreparationDigest(suggestedInput, record.InputVersion) ||
		receipt.Request.HostProvider != "openai" || receipt.Request.Profile != providerconfig.Subscription ||
		receipt.Request.Model != leadModel || receipt.Request.Effort != leadEffort || !receipt.Request.Sensitive || !receipt.Request.AutomaticGoal ||
		!worker.NativeDirect || worker.PrimaryDaybreak != daybreakEnabled || !worker.GoalPolicyV1 || worker.NativeTeamFallback || worker.AllowPrimarySelection {
		t.Fatal("named handoff changed the suggested request or lost provider and goal consent")
	}
	architectModel, implementerModel := astra, sol
	marker := ""
	if mapped {
		architectModel, implementerModel, marker = "gpt-6-astra", "gpt-6.1-sol", roleMarker
	} else if marked {
		architectModel, implementerModel, marker = daybreak, daybreak, daybreak
	}
	if team := receipt.Request.Team; team == nil || len(team.Preset.Members) != 6 || receipt.Snajpagent.DaybreakPreset != marker ||
		team.Preset.Members[0].Model != architectModel || team.Preset.Members[0].Effort != "xhigh" ||
		team.Preset.Members[4].Model != implementerModel || team.Preset.Members[4].Effort != "xhigh" {
		t.Fatal("named handoff changed the exact Full role choices")
	}
	source, err := teamruntime.FindCatalogPreset(*s.installedTeams.Catalog, preset.ID)
	if err != nil || !matchesSnajpagentRetainedFullPreset(&menu, source, receipt) {
		t.Fatal("Revive refused the exact saved lead and source roster")
	}
	if !daybreakEnabled {
		missingPrivatePair := menu.Clone()
		rows := missingPrivatePair.Profiles[0].Models
		missingPrivatePair.Profiles[0].Models = rows[:len(rows)-1]
		if matchesSnajpagentRetainedFullPreset(&missingPrivatePair, source, receipt) {
			t.Fatal("Revive accepted a lead missing its private gateway pair")
		}
		source.Members = slices.Clone(source.Members)
		source.Members[0].Effort = "high"
		if matchesSnajpagentRetainedFullPreset(&menu, source, receipt) {
			t.Fatal("Revive replaced a frozen Standard member's effort")
		}
	}
	if pinOpens == 0 || pinCloses != pinOpens || pinSamples == 0 || workerAttempts != 1 || f.calls(t) != 0 {
		t.Fatalf("named direct admission: opens=%d closes=%d samples=%d worker=%d model queries=%d",
			pinOpens, pinCloses, pinSamples, workerAttempts, f.calls(t))
	}
	raw, err := os.ReadFile(s.creationPath(slug))
	if err != nil {
		t.Fatal(err)
	}
	if mapped {
		writeDaybreakFixture(t, filepath.Join(s.config.PackageRoot, "share/dev-workspace/daybreak-starting-preset.json"), bluePresetMarker, 0600)
	}
	if response := f.request(ctx); response.Code != http.StatusAccepted {
		t.Fatalf("exact direct replay = %d %s", response.Code, response.Body.String())
	}
	f.form.Del("daybreakPreset")
	if marked {
		if response := f.request(ctx); response.Code != http.StatusConflict {
			t.Fatalf("removed Daybreak preset replay = %d %s", response.Code, response.Body.String())
		}
	}
	if daybreakEnabled {
		f.form.Del("daybreak")
	} else {
		f.form.Set("daybreak", "true")
	}
	if response := f.request(ctx); response.Code != http.StatusConflict {
		t.Fatalf("changed Daybreak consent replay = %d %s", response.Code, response.Body.String())
	}
	assertManagedNewFile(t, s.creationPath(slug), raw)
	if names != 2 || workerAttempts != 1 || f.calls(t) != 0 || f.roots.Load() != 0 ||
		f.peer.prepared != 0 || f.peer.started != 0 || f.peer.workersStarted != 0 {
		t.Fatal("replay repeated naming or worker dispatch")
	}
}

func testSnajpagentDirectOptions(t *testing.T, s *Server, ctx context.Context) snajpagentNewProviderOption {
	t.Helper()
	var options struct{ Providers []snajpagentNewProviderOption }
	if err := json.Unmarshal([]byte(s.snajpagentNewProviderOptions(ctx, s.config.SnajpagentNew.GatewayProvider)), &options); err != nil {
		t.Fatal(err)
	}
	for _, option := range options.Providers {
		if option.ID == "openai" {
			return option
		}
	}
	t.Fatal("direct provider missing from New options")
	return snajpagentNewProviderOption{}
}

func TestManagedNewNamingAdmissionAndCollisions(t *testing.T) {
	for _, test := range []struct {
		name  string
		edit  func(*testing.T, *pairedNewSplitFixture, string)
		want  int
		calls int
	}{
		{"missing name", func(t *testing.T, f *pairedNewSplitFixture, _ string) { f.form.Del("name") }, 400, 0},
		{"explicit name", func(t *testing.T, f *pairedNewSplitFixture, _ string) { f.form.Set("name", "Keep_This") }, 400, 0},
		{"files without text", func(t *testing.T, f *pairedNewSplitFixture, _ string) {
			f.form.Set("goal", "")
			f.form.Set("uploadScope", preparationTestID(2))
			f.form.Add("attachmentIds", preparationTestID(3))
		}, 400, 0},
		{"other gateway", func(t *testing.T, f *pairedNewSplitFixture, _ string) { f.form.Set("provider", "other") }, 503, 0},
		{"unavailable Full catalog", func(t *testing.T, f *pairedNewSplitFixture, _ string) {
			f.server.installedTeams = &agentteams.Installed{}
			f.form.Set("team", "delegated_4")
			f.form.Set("catalogDigest", strings.Repeat("a", 64))
		}, 503, 0},
		{"no operator", func(t *testing.T, f *pairedNewSplitFixture, _ string) {
			f.server.config.SnajpagentNew.CheckOperator = func(context.Context) error { return sessionlaunch.ErrHeld }
		}, 503, 0},
		{"read withdrawn", func(t *testing.T, f *pairedNewSplitFixture, _ string) { f.read.Store(false) }, 503, 0},
		{"switch exclusion", func(t *testing.T, f *pairedNewSplitFixture, _ string) {
			_, unlock, err := f.server.acquireTransitionContext(t.Context(), unix.LOCK_EX)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unlock)
		}, 503, 0},
		{"occupied and busy", func(t *testing.T, f *pairedNewSplitFixture, slug string) {
			if err := os.MkdirAll(filepath.Join(f.server.config.Workspace, "work", slug), 0700); err != nil {
				t.Fatal(err)
			}
			lock, err := session.LockRuntimeExclusive(f.server.config.AuthorityDir, slug)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
		}, 200, 1},
		{"busy without occupancy", func(t *testing.T, f *pairedNewSplitFixture, slug string) {
			lock, err := session.LockCreation(f.server.config.AuthorityDir, slug)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
		}, 503, 1},
		{"unreadable occupancy", func(t *testing.T, f *pairedNewSplitFixture, slug string) {
			path := f.server.creationPath(slug)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("damaged receipt"), 0600); err != nil {
				t.Fatal(err)
			}
		}, 503, 1},
		{"unavailable naming", nil, 503, 0},
		{"failed naming", nil, 503, 1},
		{"authority lost during naming", nil, 503, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newManagedNamingFixture(t)
			calls := 0
			if test.name != "unavailable naming" {
				f.server.config.SessionNamer = func(context.Context, string, string) (string, error) {
					calls++
					switch test.name {
					case "failed naming":
						return "", errors.New("private upstream error")
					case "authority lost during naming":
						f.read.Store(false)
					}
					return `{"name":"fixture-naming"}`, nil
				}
			}
			if test.edit != nil {
				test.edit(t, f, f.form.Get("creation_date")+"-fixture-naming")
			}
			response := managedNamingResponse(f, t.Context())
			if response.Code != test.want || calls != test.calls ||
				strings.Contains(response.Body.String(), "private upstream error") {
				t.Fatalf("response=%d naming operations=%d body=%s", response.Code, calls, response.Body.String())
			}
			if test.want == http.StatusOK && !strings.Contains(response.Body.String(), `"name":"fixture-naming-2"`) {
				t.Fatalf("positive occupancy did not advance to the next name: %s", response.Body.String())
			}
		})
	}
}

func TestManagedNewNamingCancellation(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		label := "request"
		if shutdown {
			label = "shutdown"
		}
		t.Run(label, func(t *testing.T) {
			f := newManagedNamingFixture(t)
			entered := make(chan struct{})
			f.server.config.SessionNamer = func(ctx context.Context, _, _ string) (string, error) {
				close(entered)
				<-ctx.Done()
				return "", ctx.Err()
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- managedNamingResponse(f, ctx) }()
			awaitPairedNewSplit(t, entered)
			if shutdown {
				closed := make(chan struct{}, 1)
				go func() { f.server.Close(); closed <- struct{}{} }()
				awaitPairedNewSplit(t, closed)
			} else {
				cancel()
			}
			if response := awaitPairedNewSplit(t, done); response.Code != http.StatusServiceUnavailable {
				t.Fatalf("canceled naming returned %d", response.Code)
			}
			if _, err := f.server.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("canceled naming retained a preparation: %v", err)
			}
		})
	}
}
