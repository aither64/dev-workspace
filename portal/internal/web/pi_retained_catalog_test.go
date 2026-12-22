package web

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/piproviders"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

type piCatalogInitialFixture struct {
	*piCreationRuntimeFixture
	initial  piruntime.StartRequest
	original piruntime.RuntimeRef
	err      error
	reads    int
}

func (f *piCatalogInitialFixture) ReadInitialStart(_ context.Context, ref agentbackend.SessionRef, id string) (piruntime.StartRequest, piruntime.RuntimeRef, error) {
	f.reads++
	if ref != f.initial.Session || id != f.initial.RequestID {
		return piruntime.StartRequest{}, piruntime.RuntimeRef{}, piruntime.ErrScope
	}
	return f.initial, f.original, f.err
}

func TestPiReadyCatalogFrozenPackageProvenance(t *testing.T) {
	aRoot, bRoot := os.Getenv("PI_CATALOG_OLD"), os.Getenv("PI_CATALOG_NEW")
	if aRoot == "" || bRoot == "" {
		t.Skip("explicit immutable catalog fixture roots required")
	}
	a, err := piproviders.LoadInstalled(aRoot)
	if err != nil {
		t.Fatal(err)
	}
	b, err := piproviders.LoadInstalled(bRoot)
	if err != nil {
		t.Fatal(err)
	}
	if a.Catalog.Digest == b.Catalog.Digest {
		t.Fatal("retained-provider fixture requires distinct catalog digests")
	}
	ref := agentbackend.SessionRef{Workspace: "/fixture", Slug: "example", Incarnation: strings.Repeat("a", 64)}
	members := []session.PiReservedConversation{{Address: "lead", Incarnation: strings.Repeat("b", 64)}}
	policy := piproviders.Policy{Session: ref, Revision: 1, Default: piproviders.VersionedSelection{Revision: 1, Selection: a.Default}, Overrides: []piproviders.Override{}}
	policy.Default.Selection.FallbackOn = []piproviders.FailureCategory{}
	frozen, err := session.FreezePiCreationSelection(a.Catalog, policy, members)
	if err != nil {
		t.Fatal(err)
	}
	id := "11111111-1111-4111-8111-111111111111"
	lead := frozen.Members[0].Settings
	intent := session.PiCreationIntent{Schema: 4, Workspace: ref.Workspace, Slug: ref.Slug, Backend: agentbackend.Pi, BackendContract: 1, ReceiptID: strings.Repeat("c", 64), DeletionHistorySHA256: strings.Repeat("d", 64), SessionIncarnation: ref.Incarnation, Conversations: members, GoalSHA256: strings.Repeat("e", 64), Model: lead.Model, Effort: lead.Thinking, Provider: lead.Provider, ProviderSelection: frozen, InitialInputID: id,
		DirectTeam: session.PiCreationTeam{ID: "solo", Name: "Solo", Description: "Fixture", Roles: []string{"lead"}, CatalogDigest: strings.Repeat("f", 64), TeamDigest: strings.Repeat("1", 64), LeadModel: lead.Model, LeadEffort: lead.Thinking, Members: []session.PiCreationTeamMember{}}}
	if err := intent.Validate(a.Catalog); err != nil {
		t.Fatal(err)
	}
	journal := session.PiCreationJournal{PiCreationIntent: intent, State: "ready", NativeCreateStarted: true, NativeGeneration: strings.Repeat("2", 64), Native: &session.PiCreationNative{NativeID: "original", HistoryRef: strings.Repeat("3", 64)}}
	start := piruntime.StartRequest{Session: ref, BindingRevision: 1, RequestID: id, AppStorePath: aRoot}
	runtime := piruntime.RuntimeRef{Session: ref, RequestID: id, Generation: journal.NativeGeneration}
	for _, kind := range []string{"compatible", "same-catalog", "wrong-request", "foreign-session", "wrong-generation", "successor", "missing-ancestor", "missing-package", "malformed-package", "removed-input", "account", "route", "settings", "endpoint", "sampling", "missing-models", "incomplete"} {
		t.Run(kind, func(t *testing.T) {
			reader := &piCatalogInitialFixture{piCreationRuntimeFixture: &piCreationRuntimeFixture{}, initial: start, original: runtime}
			composition, err := newPiProviderComposition(b, ref.Workspace)
			if err != nil {
				t.Fatal(err)
			}
			s := &Server{config: Config{PackageRoot: bRoot, PiCreation: &PiCreationServices{Catalog: b.Catalog, Runtime: reader, providers: composition}}}
			j := journal
			switch kind {
			case "same-catalog":
				s.config.PiCreation.Catalog = a.Catalog
			case "wrong-request":
				reader.original.RequestID = "22222222-2222-4222-8222-222222222222"
			case "foreign-session":
				reader.original.Session.Incarnation = strings.Repeat("4", 64)
			case "wrong-generation":
				reader.original.Generation = strings.Repeat("4", 64)
			case "successor":
				reader.initial.ReplacesRequestID = id
			case "missing-ancestor":
				reader.err = piruntime.ErrConflict
			case "missing-package":
				reader.initial.AppStorePath = filepath.Join(t.TempDir(), "missing")
			case "malformed-package":
				reader.initial.AppStorePath = t.TempDir()
			case "incomplete":
				j.State = "creating"
			case "removed-input", "account", "route", "settings", "endpoint", "sampling", "missing-models":
				root := t.TempDir()
				dir := filepath.Join(root, "share/dev-workspace")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				provider, _ := os.ReadFile(filepath.Join(bRoot, "share/dev-workspace/pi-providers.json"))
				models, _ := os.ReadFile(filepath.Join(bRoot, "share/dev-workspace/pi-models.json"))
				originalModels := append([]byte{}, models...)
				if kind == "account" || kind == "route" || kind == "settings" {
					var configuration map[string]any
					if err := json.Unmarshal(provider, &configuration); err != nil {
						t.Fatal(err)
					}
					catalog := configuration["catalog"].(map[string]any)
					switch kind {
					case "account":
						catalog["accounts"].([]any)[0].(map[string]any)["ref"] = "different-account"
						for _, route := range catalog["routes"].([]any) {
							route.(map[string]any)["account_ref"] = "different-account"
						}
						configuration["default"].(map[string]any)["chain"].([]any)[0].(map[string]any)["account_ref"] = "different-account"
					case "route":
						catalog["routes"].([]any)[0].(map[string]any)["evidence_ref"] = "different-route-evidence"
					case "settings":
						catalog["models"].([]any)[0].(map[string]any)["thinking_levels"] = []string{"high", "off"}
						configuration["default"].(map[string]any)["chain"].([]any)[0].(map[string]any)["thinking"] = "off"
					}
					provider, err = json.Marshal(configuration)
					if err != nil {
						t.Fatal(err)
					}
				}
				if kind == "removed-input" {
					provider = []byte(strings.Replace(string(provider), `["text","image"]`, `["image"]`, 1))
				}
				if kind == "endpoint" || kind == "sampling" {
					var config struct {
						Providers map[string]map[string]any `json:"providers"`
					}
					if err := json.Unmarshal(models, &config); err != nil {
						t.Fatal(err)
					}
					if kind == "endpoint" {
						config.Providers["openai"]["baseUrl"] = config.Providers["openai"]["baseUrl"].(string) + "/incompatible"
					} else {
						original, err := piruntime.LoadInstalledModelConfiguration(aRoot)
						if err != nil || len(original.OverrideIDs) == 0 {
							t.Fatal("missing original sampling fixture", err)
						}
						overrides := config.Providers["openai"]["modelOverrides"].(map[string]any)
						sampling := overrides[original.OverrideIDs[0]].(map[string]any)["samplingParams"].(map[string]any)
						sampling["parallel_tool_calls"] = !sampling["parallel_tool_calls"].(bool)
					}
					models, err = json.Marshal(config)
					if err != nil {
						t.Fatal(err)
					}
				}
				if (kind == "endpoint" || kind == "sampling") && bytes.Equal(models, originalModels) {
					t.Fatal("model runtime negative fixture did not change its input")
				}
				if err := os.WriteFile(filepath.Join(dir, "pi-providers.json"), provider, 0600); err != nil {
					t.Fatal(err)
				}
				if kind != "missing-models" {
					if err := os.WriteFile(filepath.Join(dir, "pi-models.json"), models, 0600); err != nil {
						t.Fatal(err)
					}
				}
				current, err := piproviders.LoadInstalled(root)
				if err != nil {
					t.Fatal(err)
				}
				s.config.PackageRoot = root
				s.config.PiCreation.Catalog = current.Catalog
			}
			before, _ := json.Marshal(intent)
			err = s.validatePiReadyCatalog(context.Background(), intent, j)
			if (err == nil) != (kind == "compatible" || kind == "same-catalog") {
				t.Fatal(kind, err)
			}
			if kind == "same-catalog" && reader.reads != 0 {
				t.Fatal("same catalog gained provenance requirement")
			}
			after, _ := json.Marshal(intent)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("validator rewrote frozen intent")
			}
		})
	}
}

func TestPiReadyCatalogAllowsOnlyAdditiveCapabilitiesAndModelEvidence(t *testing.T) {
	a := piProviderPackageFixture(t)
	clone := func() piproviders.PackageConfiguration {
		data, _ := json.Marshal(a)
		var b piproviders.PackageConfiguration
		if err := json.Unmarshal(data, &b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	before, _ := json.Marshal(a)
	b := clone()
	b.Catalog.Digest = "different raw catalog identity"
	b.Catalog.Models[0].Inputs = []string{"image", "text"}
	b.Catalog.Models[0].EvidenceRef = "qualified-image"
	b.Catalog.Models[0].ThinkingLevels = append(b.Catalog.Models[0].ThinkingLevels, "max")
	if !piCatalogCapabilitiesCompatible(a, b) || piCatalogCapabilitiesCompatible(b, a) || !piCatalogCapabilitiesCompatible(a, a) {
		t.Fatal("metadata-only relation refused")
	}
	addition := clone()
	newModel := addition.Catalog.Models[0]
	newModel.ID = "gpt-6.2-sol"
	addition.Catalog.Models = append(addition.Catalog.Models, newModel)
	newRoute := addition.Catalog.Routes[0]
	newRoute.ModelID = newModel.ID
	addition.Catalog.Routes = append(addition.Catalog.Routes, newRoute)
	if !piCatalogCapabilitiesCompatible(a, addition) || piCatalogCapabilitiesCompatible(addition, a) {
		t.Fatal("additive model relation lost old capability boundary")
	}
	for _, test := range []struct {
		name   string
		change func(*piproviders.PackageConfiguration)
	}{
		{"schema", func(b *piproviders.PackageConfiguration) { b.Catalog.Schema++ }},
		{"provider", func(b *piproviders.PackageConfiguration) { b.Catalog.Providers[0].NativeID = "other" }},
		{"account", func(b *piproviders.PackageConfiguration) { b.Catalog.Accounts[0].CredentialKey = "other" }},
		{"model", func(b *piproviders.PackageConfiguration) { b.Catalog.Models[0].ID = "other" }},
		{"thinking", func(b *piproviders.PackageConfiguration) { b.Catalog.Models[0].ThinkingLevels = []string{"off"} }},
		{"removed-input", func(b *piproviders.PackageConfiguration) { b.Catalog.Models[0].Inputs = []string{"image"} }},
		{"tools", func(b *piproviders.PackageConfiguration) { b.Catalog.Models[0].Tools = false }},
		{"model-label", func(b *piproviders.PackageConfiguration) { b.Catalog.Models[0].Label = "other" }},
		{"route-state", func(b *piproviders.PackageConfiguration) { b.Catalog.Routes[0].State = "unverified" }},
		{"route-evidence", func(b *piproviders.PackageConfiguration) { b.Catalog.Routes[0].EvidenceRef = "other" }},
		{"default", func(b *piproviders.PackageConfiguration) { b.Default.Chain[0].Thinking = "off" }},
		{"fallback", func(b *piproviders.PackageConfiguration) { b.Default.FallbackOn = nil }},
		{"models", func(b *piproviders.PackageConfiguration) { b.Catalog.Models = b.Catalog.Models[1:] }},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := clone()
			test.change(&b)
			if piCatalogCapabilitiesCompatible(a, b) {
				t.Fatal("incompatible configuration admitted")
			}
		})
	}
	after, _ := json.Marshal(a)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("comparison mutated original policy/catalog")
	}
}

func TestPiRetainedModelCapabilitiesAllowOnlyAdditionalOverrides(t *testing.T) {
	old := `{"providers":{"openai":{"baseUrl":"https://fixture.test/v1","api":"openai-responses","modelOverrides":{"old":{"samplingParams":{"parallel_tool_calls":false}}},"models":[{"id":"physical","name":"Physical"}]}}}`
	added := strings.Replace(old, `"modelOverrides":{`, `"modelOverrides":{"new":{"samplingParams":{"parallel_tool_calls":false}},`, 1)
	before := []byte(old)
	if !piRetainedModelCapabilitiesCompatible(before, []byte(added)) || !piRetainedModelCapabilitiesCompatible(before, before) || piRetainedModelCapabilitiesCompatible([]byte(added), before) {
		t.Fatal("additive override boundary lost")
	}
	for name, value := range map[string]string{
		"sampling":        strings.Replace(added, `"old":{"samplingParams":{"parallel_tool_calls":false}}`, `"old":{"samplingParams":{"parallel_tool_calls":true}}`, 1),
		"endpoint":        strings.Replace(added, "fixture.test", "other.test", 1),
		"api":             strings.Replace(added, "openai-responses", "other", 1),
		"physical":        strings.Replace(added, `"name":"Physical"`, `"name":"Changed"`, 1),
		"removed":         strings.Replace(added, `,"old":{"samplingParams":{"parallel_tool_calls":false}}`, ``, 1),
		"absent-property": strings.Replace(old, `,"modelOverrides":{"old":{"samplingParams":{"parallel_tool_calls":false}}}`, ``, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if value == old || value == added {
				t.Fatal("negative fixture unchanged")
			}
			if piRetainedModelCapabilitiesCompatible(before, []byte(value)) {
				t.Fatal("changed native semantics accepted")
			}
			if name == "absent-property" && piRetainedModelCapabilitiesCompatible([]byte(value), before) {
				t.Fatal("implicit sampling semantics expanded")
			}
		})
	}
	if string(before) != old {
		t.Fatal("comparison mutated original bytes")
	}
}

func writePiDirectPreflightPackage(t *testing.T, root string, config piproviders.PackageConfiguration, version int) {
	t.Helper()
	write := func(relative string, value any) {
		t.Helper()
		path := filepath.Join(root, relative)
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
	write("share/dev-workspace/pi-initial-provider-selection.json", map[string]int{"schema": 1, "pi_initial_provider_selection": version})
	write(piproviders.InstalledDirectConfigurationPath, map[string]any{"schema": 1, "catalog": config.Catalog, "default": config.Default})
	models := []map[string]any{}
	for _, row := range config.Catalog.Models {
		if row.ID == "gpt-6-luna" || row.ID == "gpt-6-sol" {
			continue
		}
		models = append(models, map[string]any{"id": row.ID, "name": row.ID, "reasoning": true, "contextWindow": 272000,
			"input": []string{"text", "image"}, "samplingParams": map[string]bool{"parallel_tool_calls": false},
			"thinkingLevelMap": map[string]any{"off": nil, "minimal": nil, "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max"}})
	}
	write(piruntime.InstalledDirectModelsPath, map[string]any{"providers": map[string]any{"openai-codex": map[string]any{
		"api": piruntime.DirectModelAPI, "baseUrl": piruntime.DirectModelBaseURL, "models": models,
	}}})
}

func TestPiDirectPackagePreflightDaybreakPreparation(t *testing.T) {
	s := newTestServer(t)
	record := fixturePreparation(t, s, 921, "paused")
	source, teams := piRetainedLeadPackage(t, "workspace_write", "Fixture")
	target, _ := piRetainedLeadPackage(t, "workspace_write", "Fixture")
	config := directPiConfigFixture(t)
	sol, route := config.Catalog.Models[0], config.Catalog.Routes[0]
	sol.ID, sol.Label, route.ModelID = "gpt-6-sol", "GPT-6-Sol", "gpt-6-sol"
	config.Catalog.Models = append(config.Catalog.Models, sol)
	config.Catalog.Routes = append(config.Catalog.Routes, route)
	const policyPath = "share/dev-workspace/daybreak-starting-preset.json"
	for _, root := range []string{source, target} {
		writePiDirectPreflightPackage(t, root, config, 2)
		if err := os.WriteFile(filepath.Join(root, policyPath), []byte("{\"schema\":1,\"model\":\"gpt-6-sol\"}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	installed, err := piproviders.LoadInstalledDirect(source)
	if err != nil {
		t.Fatal(err)
	}
	composition, err := newPiProviderComposition(installed, s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	s.config.PackageRoot, s.installedTeams = source, teams
	input := record.Snapshot.Input
	input.Provider, input.Daybreak, input.DaybreakPreset = "openai", true, sol.ID
	input.Backend = "pi"
	input.Team, input.Catalog = preparationValue{true, "solo"}, preparationValue{true, teams.Catalog.CatalogDigest}
	input.Model, input.Effort = preparationValue{true, sol.ID}, preparationValue{true, "high"}
	input.PiProviderDigest = piPreparationProviderDigest(composition.preparationProvider())
	preset, err := s.freezePreparationPreset(input)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := freezePiPreparationProvider(input, preset, composition)
	if err != nil {
		t.Fatal(err)
	}
	provider.SubscriptionAccountProof = strings.Repeat("a", 64)
	record.Schema, record.InputVersion = 3, 3
	record.Snapshot.Input, record.Snapshot.Preset, record.Snapshot.Pi = input, preset, provider
	record.InputDigest = versionedPreparationDigest(input, record.InputVersion)
	record.SnapshotDigest = preparationDigest(record.Snapshot)
	s.operationMu.Lock()
	err = s.savePreparation(record)
	s.operationMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	inspect := func() ([]PiPreparationReference, error) {
		check := PiDirectPackagePreflight{Source: source, Target: target}
		return check.InspectPreparations(t.Context(), s.config.UserStateRoot, []string{s.config.Workspace})
	}
	want := []PiPreparationReference{{Workspace: s.config.Workspace, RequestID: record.RequestID, Schema: 3, Provider: "openai"}}
	if got, err := inspect(); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("matching target inventory = %v, %v", got, err)
	}
	if err := os.Remove(filepath.Join(target, policyPath)); err != nil {
		t.Fatal(err)
	}
	if _, err := inspect(); err == nil || !strings.Contains(err.Error(), "saved Daybreak starting preset") {
		t.Fatalf("target without the saved marker was accepted: %v", err)
	}
	t.Run("paired-mixed-inventory", func(t *testing.T) {
		assertPairedCodexPreparationInventory(t, s, source, want)
	})
}

func assertPairedCodexPreparationInventory(t *testing.T, s *Server, source string, want []PiPreparationReference) {
	t.Helper()
	viewer := t.TempDir()
	path := filepath.Join(viewer, "share/dev-workspace/daybreak-starting-preset.json")
	makeCodex := func(number int, team, marker string) sessionPreparation {
		t.Helper()
		record := fixturePreparation(t, s, number, "paused")
		input := record.Snapshot.Input
		input.Provider, input.Daybreak, input.DaybreakPreset = "openai", true, marker
		catalog := creationSettingsTestTeams().Catalog
		input.Team, input.Catalog = preparationValue{true, team}, preparationValue{true, catalog.CatalogDigest}
		preset, err := teamruntime.FindCatalogPreset(*catalog, team)
		if err != nil {
			t.Fatal(err)
		}
		preset.LeadModel = "gpt-6.2-sol"
		for i := range preset.Members {
			preset.Members[i].Model = "gpt-6.3-astra"
		}
		preset, err = teamruntime.ProjectDaybreakPreset(preset, marker)
		if err != nil {
			t.Fatal(err)
		}
		if team == "solo" {
			input.Model, input.Effort = preparationValue{true, preset.LeadModel}, preparationValue{true, preset.LeadEffort}
		}
		record.Snapshot.Input, record.Snapshot.Preset = input, &preset
		record.InputDigest = versionedPreparationDigest(input, record.InputVersion)
		record.SnapshotDigest = preparationDigest(record.Snapshot)
		return record
	}
	state, workspace, foreign := s.config.UserStateRoot, s.config.Workspace, t.TempDir()
	save := func(record sessionPreparation) string {
		t.Helper()
		if err := validatePreparation(record, record.Workspace); err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		destination := filepath.Join(userstate.WorkspaceDirectory(state, "portal", record.Workspace), "session-preparations", record.RequestID+".json")
		writeDaybreakFixture(t, destination, string(body), 0600)
		return destination
	}
	legacy := save(makeCodex(922, "lead_reviewed", "gpt-6-sol"))
	mixed := save(makeCodex(923, "lead_reviewed", teamruntime.DaybreakBluePreset))
	soloRecord := makeCodex(924, "solo", teamruntime.DaybreakBluePreset)
	solo := save(soloRecord)
	piPath := s.preparationPath(want[0].RequestID, false)
	before := map[string][]byte{}
	for _, file := range []string{legacy, mixed, solo, piPath} {
		var err error
		before[file], err = os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
	}
	inspect := func(marker string) ([]PiPreparationReference, error) {
		t.Helper()
		writeDaybreakFixture(t, path, marker, 0600)
		policy, err := teamruntime.LoadDaybreakStartingPolicy(viewer)
		if err != nil {
			t.Fatal(err)
		}
		check := PiDirectPackagePreflight{Source: source, Target: source,
			PairedCodexPolicy: &PairedCodexPreparationPolicy{Workspace: workspace, Policy: policy}}
		return check.InspectPreparations(t.Context(), state, []string{workspace, foreign})
	}
	withdraw := strings.Replace(bluePresetMarker, "true", "false", 1)
	for _, marker := range []string{bluePresetMarker, withdraw} {
		if got, err := inspect(marker); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("mixed pending inventory = %v, %v", got, err)
		}
	}
	ordinary := PiDirectPackagePreflight{Source: source, Target: viewer}
	if _, err := ordinary.InspectPreparations(t.Context(), state, []string{workspace}); err == nil || !strings.Contains(err.Error(), "retained Pi subscription") {
		t.Fatalf("using the viewer for both backends must fail Pi compatibility: %v", err)
	}
	scoped := soloRecord
	scoped.Workspace = foreign
	foreignPath := save(scoped)
	if _, err := inspect(withdraw); err == nil || !strings.Contains(err.Error(), "saved Daybreak starting preset") {
		t.Fatalf("paired policy was applied to another registered workspace: %v", err)
	}
	if err := os.Remove(foreignPath); err != nil {
		t.Fatal(err)
	}
	if _, err := inspect(strings.Replace(withdraw, "gpt-6-sol", "other-legacy-model", 1)); err == nil || !strings.Contains(err.Error(), "original Daybreak starting model") {
		t.Fatalf("legacy model drift was accepted: %v", err)
	}
	writeDaybreakFixture(t, filepath.Join(source, piruntime.InstalledDirectModelsPath), "incompatible Pi catalog", 0600)
	if _, err := inspect(withdraw); err == nil || !strings.Contains(err.Error(), "retained Pi subscription") {
		t.Fatalf("incompatible Pi accepted by paired inventory: %v", err)
	}
	for file, want := range before {
		if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("preflight changed preparation bytes: %v", err)
		}
	}
	for _, file := range []string{legacy, mixed, piPath} {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	const schemaOne = `{"schema":1,"model":"gpt-6-sol"}` + "\n"
	if _, err := inspect(schemaOne); err == nil || !strings.Contains(err.Error(), "saved Daybreak starting preset") {
		t.Fatalf("schema-1 viewer accepted sole explicit-lead Blue Solo: %v", err)
	}
	ordinary.Target = source
	if _, err := ordinary.InspectPreparations(t.Context(), state, []string{workspace}); err == nil || !strings.Contains(err.Error(), "saved Daybreak starting preset") {
		t.Fatalf("ordinary schema-1 target accepted sole explicit-lead Blue Solo: %v", err)
	}
}

func TestPiDirectPackagePreflightRetainedAndPending(t *testing.T) {
	source, teams := piRetainedLeadPackage(t, "workspace_write", "Fixture")
	writePiDirectPreflightPackage(t, source, directPiConfigFixture(t), 2)
	installed, err := piproviders.LoadInstalledDirect(source)
	if err != nil {
		t.Fatal(err)
	}
	preset, err := teamruntime.FindCatalogPreset(*teams.Catalog, "solo")
	if err != nil {
		t.Fatal(err)
	}
	preset, err = teamruntime.ProjectPiPreset(preset)
	if err != nil {
		t.Fatal(err)
	}
	preset.LeadModel, preset.LeadEffort = "gpt-6.3-astra", "xhigh"
	composition, err := newPiProviderComposition(installed, "")
	if err != nil {
		t.Fatal(err)
	}
	frozen := composition.preparationProvider()
	input := preparationInput{Backend: "pi", Provider: "openai", Daybreak: true,
		Team: preparationValue{true, preset.ID}, Catalog: preparationValue{true, preset.CatalogDigest},
		Model: preparationValue{true, preset.LeadModel}, Effort: preparationValue{true, preset.LeadEffort},
		PiProviderDigest: piPreparationProviderDigest(frozen)}
	frozen.SubscriptionAccountProof = strings.Repeat("a", 64)
	snapshot := preparationSnapshot{Input: input, Preset: &preset, Pi: &frozen}
	ref := agentbackend.SessionRef{Workspace: t.TempDir(), Slug: "example", Incarnation: strings.Repeat("b", 64)}
	composition.workspace = ref.Workspace
	reserved := []session.PiReservedConversation{{Address: "lead", Incarnation: strings.Repeat("c", 64)}}
	policy, err := composition.initialPolicyWithMode(t.Context(), ref, reserved, preset, "daybreak")
	if err != nil {
		t.Fatal(err)
	}
	selection, err := session.FreezePiCreationSelection(installed.Catalog, policy, reserved)
	if err != nil {
		t.Fatal(err)
	}
	var team session.PiCreationTeam
	raw, _ := json.Marshal(preset)
	if err := json.Unmarshal(raw, &team); err != nil {
		t.Fatal(err)
	}
	initial := piruntime.RuntimeRef{Session: ref, RequestID: "12345678-1234-4234-8234-123456789abc", Generation: strings.Repeat("d", 64)}
	intent := session.PiCreationIntent{Schema: 4, Workspace: ref.Workspace, Slug: ref.Slug, Backend: agentbackend.Pi, BackendContract: 1,
		ReceiptID: strings.Repeat("e", 64), DeletionHistorySHA256: strings.Repeat("f", 64), SessionIncarnation: ref.Incarnation, Conversations: reserved,
		GoalSHA256: strings.Repeat("1", 64), Model: preset.LeadModel, Effort: preset.LeadEffort, Provider: "openai-codex", ProviderSelection: selection,
		InitialInputID: initial.RequestID, DirectTeam: team}
	journal := session.PiCreationJournal{PiCreationIntent: intent, State: "ready", NativeCreateStarted: true,
		NativeGeneration: initial.Generation, Native: &session.PiCreationNative{NativeID: "fixture", HistoryRef: strings.Repeat("2", 64)}}
	path := piJournalPath(ref.Workspace, ref.Slug)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(journal)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	retained := piruntime.RetainedRuntimeState{Runtime: initial, AppStorePath: source, DirectOriginPackage: source, DirectOriginalStart: initial}

	for _, kind := range []string{"matching", "removed-selection", "changed-physical-model", "additive", "old-marker", "unknown-marker"} {
		t.Run(kind, func(t *testing.T) {
			target, _ := piRetainedLeadPackage(t, "workspace_write", "Fixture")
			candidate := directPiConfigFixture(t)
			version := 2
			switch kind {
			case "removed-selection":
				candidate.Catalog.Models = candidate.Catalog.Models[:2]
				candidate.Catalog.Routes = candidate.Catalog.Routes[:2]
			case "additive":
				row, route := candidate.Catalog.Models[2], candidate.Catalog.Routes[2]
				row.ID, route.ModelID = "fixture-added-model", "fixture-added-model"
				candidate.Catalog.Models = append(candidate.Catalog.Models, row)
				candidate.Catalog.Routes = append(candidate.Catalog.Routes, route)
			case "old-marker":
				version = 1
			case "unknown-marker":
				version = 3
			}
			writePiDirectPreflightPackage(t, target, candidate, version)
			if kind == "changed-physical-model" {
				path := filepath.Join(target, piruntime.InstalledDirectModelsPath)
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, bytes.ReplaceAll(data, []byte("272000"), []byte("300000")), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := piproviders.LoadInstalledDirect(target); err != nil {
				t.Fatal("candidate must still be a valid standalone package", err)
			}
			check := PiDirectPackagePreflight{Source: source, Target: target}
			if err := check.CheckRuntime(retained, nil); (err == nil) != (kind == "matching" || kind == "additive") {
				t.Fatalf("retained candidate compatibility: %v", err)
			}
			for _, accountProof := range []string{"", frozen.SubscriptionAccountProof} {
				candidateSnapshot, candidateProvider := snapshot, frozen
				candidateProvider.SubscriptionAccountProof = accountProof
				candidateSnapshot.Pi = &candidateProvider
				if err := check.checkPreparation(&candidateSnapshot); (err == nil) != (kind == "matching") {
					t.Fatalf("pending candidate compatibility: %v", err)
				}
			}
		})
	}
	for _, kind := range []string{"model", "effort"} {
		t.Run("successor-"+kind, func(t *testing.T) {
			configuration := directPiConfigFixture(t)
			effective := piruntime.EffectiveSettings{Subscription: "daybreak", Model: preset.LeadModel, Thinking: "max"}
			if kind == "model" {
				row, route := configuration.Catalog.Models[2], configuration.Catalog.Routes[2]
				row.ID, route.ModelID = "fixture-added-model", "fixture-added-model"
				configuration.Catalog.Models = append(configuration.Catalog.Models, row)
				configuration.Catalog.Routes = append(configuration.Catalog.Routes, route)
				effective.Model, effective.Thinking = row.ID, preset.LeadEffort
			} else {
				row := &configuration.Catalog.Models[2]
				row.ThinkingLevels = append(row.ThinkingLevels, effective.Thinking)
			}
			current := t.TempDir()
			writePiDirectPreflightPackage(t, current, configuration, 2)
			replacement := retained
			replacement.AppStorePath = current
			replacement.Runtime.RequestID = "12345678-1234-4234-8234-123456789abd"
			replacement.Runtime.Generation = strings.Repeat("3", 64)
			terminal := &session.PiLifecycleCapture{
				Runtime:  replacement.Runtime,
				Binding:  session.BackendBinding{Workspace: ref.Workspace, Slug: ref.Slug, SessionIncarnation: ref.Incarnation},
				Terminal: &piruntime.HostObservation{},
				Members: []piruntime.LifecycleMember{{
					Slot:     piruntime.LifecycleSlot{InitialSettings: piruntime.EffectiveSettings{Subscription: "daybreak", Model: preset.LeadModel, Thinking: preset.LeadEffort}},
					Settings: &effective,
				}},
			}
			for _, capture := range []*session.PiLifecycleCapture{nil, terminal} {
				compatible := PiDirectPackagePreflight{Source: current, Target: current}
				if err := compatible.CheckRuntime(replacement, capture); err != nil {
					t.Fatal("candidate covering the current package refused", err)
				}
				downgrade := PiDirectPackagePreflight{Source: current, Target: source}
				if err := downgrade.CheckRuntime(replacement, capture); err == nil {
					t.Errorf("candidate dropped a retained %s (terminal=%t)", kind, capture != nil)
				}
			}
			// A terminal capture is independent evidence of the saved settings.
			// Check it even when both package catalogs and the journal agree.
			compatible := PiDirectPackagePreflight{Source: source, Target: source}
			earlierPackage := replacement
			earlierPackage.AppStorePath = source
			if err := compatible.CheckRuntime(earlierPackage, terminal); err == nil {
				t.Errorf("terminal effective %s was ignored beside the journal", kind)
			}
		})
	}
	check := PiDirectPackagePreflight{Source: source, Target: source}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := check.CheckRuntime(retained, nil); err == nil {
		t.Fatal("retained runtime admitted without its original policy or exact terminal proof")
	}
	capture := session.PiLifecycleCapture{Runtime: initial, Binding: session.BackendBinding{
		Workspace: ref.Workspace, Slug: ref.Slug, SessionIncarnation: ref.Incarnation,
	}, Terminal: &piruntime.HostObservation{}, Members: []piruntime.LifecycleMember{{
		Slot: piruntime.LifecycleSlot{InitialSettings: piruntime.EffectiveSettings{Subscription: "daybreak", Model: preset.LeadModel, Thinking: preset.LeadEffort}},
	}}}
	if err := check.CheckRuntime(retained, &capture); err != nil {
		t.Fatal("exact stopped runtime rejected after journal retirement", err)
	}
	capture.Members[0].Settings = &piruntime.EffectiveSettings{Subscription: "daybreak", Model: preset.LeadModel, Thinking: "max"}
	if err := check.CheckRuntime(retained, &capture); err == nil {
		t.Fatal("terminal effective effort was ignored after journal retirement")
	}
}
