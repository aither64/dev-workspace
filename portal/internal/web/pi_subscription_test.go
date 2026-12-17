package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/piproviders"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func directPiConfigFixture(t *testing.T) piproviders.PackageConfiguration {
	t.Helper()
	catalog := piproviders.Catalog{Schema: 1,
		Providers: []piproviders.Provider{{ID: "openai", NativeID: "openai-codex", Label: "Codex subscription", RuntimeConfigRef: "builtin"}},
		Accounts:  []piproviders.Account{{Ref: "subscription", ProviderID: "openai", CredentialRef: "canonical", CredentialKey: "openai-codex", AuthKind: "oauth"}},
	}
	for _, model := range []string{"gpt-6-luna", "gpt-6.2-sol", "gpt-6.3-astra"} {
		catalog.Models = append(catalog.Models, piproviders.Model{Kind: "physical", ProviderID: "openai", ID: model, Label: model, ThinkingLevels: []string{"low", "high", "xhigh"}, Inputs: []string{"text", "image"}, Tools: true, EvidenceRef: "fixture"})
		catalog.Routes = append(catalog.Routes, piproviders.RouteGate{ProviderID: "openai", AccountRef: "subscription", ModelID: model, State: "available", ReasonCode: "fixture", EvidenceRef: "fixture"})
	}
	data, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err = piproviders.DecodeCatalog(data)
	if err != nil {
		t.Fatal(err)
	}
	return piproviders.PackageConfiguration{Catalog: catalog, Default: piproviders.Selection{
		Chain:      []piproviders.Target{{ProviderID: "openai", AccountRef: "subscription", ModelID: "gpt-6-luna", Thinking: "low"}},
		FallbackOn: []piproviders.FailureCategory{}, Subscription: "standard",
	}}
}

func TestPiDaybreakStartingPresetFreezesEveryRole(t *testing.T) {
	fixture := historicalPiTeamPreset()
	fixture.LeadModel = "gpt-6.2-sol"
	fixture.Members[0].Model = "gpt-6.3-astra"
	s := &Server{installedTeams: piCreationTeamCatalogFixture(t, fixture)}
	s.config.PackageRoot = t.TempDir()
	policyPath := filepath.Join(s.config.PackageRoot, "share", "dev-workspace", "daybreak-starting-preset.json")
	if err := os.MkdirAll(filepath.Dir(policyPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policyPath, []byte("{\"schema\":1,\"model\":\"gpt-6-sol\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	base, err := teamruntime.FindCatalogPreset(*s.installedTeams.Catalog, fixture.ID)
	if err != nil {
		t.Fatal(err)
	}
	standard, err := teamruntime.ProjectPiPreset(base)
	if err != nil || s.requirePiNewPreset(standard, "") != nil {
		t.Fatal("original Pi preset refused", err)
	}
	for _, mode := range []string{"standard", "daybreak"} {
		t.Run(mode, func(t *testing.T) {
			input := preparationInput{Backend: "pi", Provider: "openai", Team: preparationValue{true, standard.ID},
				Catalog: preparationValue{true, standard.CatalogDigest}}
			if mode == "daybreak" {
				input.Daybreak, input.DaybreakPreset = true, "gpt-6-sol"
			}
			preset, err := s.freezePreparationPreset(input)
			if err != nil {
				t.Fatal(err)
			}
			if preset.TeamDigest != standard.TeamDigest || preset.CatalogDigest != standard.CatalogDigest ||
				preset.LeadEffort != standard.LeadEffort {
				t.Fatal("starting preset changed catalog provenance or original lead effort")
			}
			if mode == "daybreak" {
				if preset.LeadModel != input.DaybreakPreset {
					t.Fatal("Daybreak did not project the original lead")
				}
				for i, member := range preset.Members {
					want := standard.Members[i]
					want.Model = input.DaybreakPreset
					if !reflect.DeepEqual(member, want) {
						t.Fatalf("Daybreak changed member policy beyond its model: %s", member.Address)
					}
				}
			}
			// A choice of lead settings must not rewrite provider or peer settings.
			input.Model, input.Effort = preparationValue{true, "gpt-6-luna"}, preparationValue{true, "low"}
			preset, err = s.freezePreparationPreset(input)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.requirePiNewPreset(*preset, input.DaybreakPreset); err != nil {
				t.Fatal("legitimate lead override refused", err)
			}
			if mode == "daybreak" && s.requirePiNewPreset(*preset, "") == nil {
				t.Fatal("model changes admitted without the frozen starting marker")
			}
			config := directPiConfigFixture(t)
			stockSol := config.Catalog.Models[0]
			stockSol.ID, stockSol.Label = "gpt-6-sol", "GPT-6-Sol"
			config.Catalog.Models = append(config.Catalog.Models, stockSol)
			route := config.Catalog.Routes[0]
			route.ModelID = stockSol.ID
			config.Catalog.Routes = append(config.Catalog.Routes, route)
			packageRoot := t.TempDir()
			writePiDirectPreflightPackage(t, packageRoot, config, 2)
			installed, err := piproviders.LoadInstalledDirect(packageRoot)
			if err != nil {
				t.Fatal("stock Sol required a physical descriptor override", err)
			}
			ref, _, _ := piProviderTeamFixture()
			composition, err := newPiProviderComposition(installed, ref.Workspace)
			if err != nil {
				t.Fatal(err)
			}
			if err := composition.validateStartingTargets("openai", *preset); err != nil {
				t.Fatal("valid starting tuples refused", err)
			}
			reserved := make([]session.PiReservedConversation, len(preset.Roles))
			for i, address := range preset.Roles {
				reserved[i] = session.PiReservedConversation{Address: address, Incarnation: strings.Repeat(string(rune('a'+i)), 64)}
			}
			policy, err := composition.initialPolicyWithMode(t.Context(), ref, reserved, *preset, mode)
			if err != nil {
				t.Fatal(err)
			}
			selection, err := session.FreezePiCreationSelection(installed.Catalog, policy, reserved)
			if err != nil {
				t.Fatal(err)
			}
			for i, member := range selection.Members {
				wantModel, wantEffort := preset.LeadModel, preset.LeadEffort
				if i > 0 {
					wantModel, wantEffort = preset.Members[i-1].Model, preset.Members[i-1].Effort
				}
				if member.Settings.Model != wantModel || member.Settings.Thinking != wantEffort ||
					member.Settings.Subscription != mode || member.Settings.AccountRef != "subscription" {
					t.Fatalf("incorrect frozen starting settings for %s", reserved[i].Address)
				}
			}
			preset.Members[0].Effort = "ultra"
			if err := composition.validateStartingTargets("openai", *preset); err == nil {
				t.Fatal("unsupported member effort was accepted")
			}
			if err := s.requirePiNewPreset(*preset, input.DaybreakPreset); err == nil {
				t.Fatal("changed member policy accepted against its source preset")
			}
		})
	}
}

func TestPiSubscriptionFreezesRosterAndConsent(t *testing.T) {
	_, receipt, _ := newPiCreationFixtureWithPreset(t, "example", historicalPiTeamPreset())
	ref, reserved, preset := piProviderTeamFixture()
	ref.Workspace, ref.Slug, ref.Incarnation = receipt.Workspace, receipt.Request.Slug, receipt.Pi.SessionIncarnation
	preset.LeadModel, preset.LeadEffort = "gpt-6.2-sol", "high"
	preset.Members[0].Model, preset.Members[0].Effort = "gpt-6.3-astra", "xhigh"
	configuration := directPiConfigFixture(t)
	composition, err := newPiProviderComposition(configuration, ref.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	input := preparationInput{Backend: "pi", Provider: "openai", PiProviderDigest: piPreparationProviderDigest(composition.preparationProvider()),
		RawPrompt: "synthetic input", Team: preparationValue{true, preset.ID}, Catalog: preparationValue{true, preset.CatalogDigest},
		Model: preparationValue{true, preset.LeadModel}, Effort: preparationValue{true, preset.LeadEffort},
	}
	var policyDigests []string
	for _, daybreak := range []bool{false, true} {
		input.Daybreak = daybreak
		frozen, err := freezePiPreparationProvider(input, &preset, composition)
		if err != nil || frozen.Default.Subscription != "standard" {
			t.Fatalf("freeze direct request: %+v (%v)", frozen, err)
		}
		mode := piRequestedSubscription(input.Provider, input.Daybreak)
		policy, err := composition.initialPolicyWithMode(context.Background(), ref, reserved, preset, mode)
		if err != nil {
			t.Fatal(err)
		}
		selection, err := session.FreezePiCreationSelection(configuration.Catalog, policy, reserved)
		if err != nil {
			t.Fatal(err)
		}
		selection.SubscriptionAccountProof = strings.Repeat("a", 64)
		policyDigests = append(policyDigests, selection.Members[0].PolicyDigest)
		receipt.DirectTeam, receipt.Request.directTeam = &preset, &preset
		receipt.Request.Provider, receipt.Request.Daybreak = input.Provider, daybreak
		receipt.Model, receipt.Effort = preset.LeadModel, preset.LeadEffort
		receipt.Pi.Provider, receipt.Pi.Selection, receipt.Pi.Conversations = "openai-codex", selection, reserved
		intent, err := receipt.piIntent()
		if err != nil || intent.Validate(configuration.Catalog) != nil ||
			intent.ProviderSelection.SubscriptionAccountProof != selection.SubscriptionAccountProof {
			t.Fatalf("frozen role policy or account proof refused: %v", err)
		}
		got, err := piSubscriptionRequirements(intent)
		want := []piruntime.SubscriptionRequirement{{Model: "gpt-6.2-sol", Thinking: "high"}, {Model: "gpt-6.3-astra", Thinking: "xhigh"}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("lead requirements = %v, want %v (%v)", got, want, err)
		}
		for _, member := range intent.ProviderSelection.Members {
			if member.Settings.Subscription != mode || member.Settings.AccountRef != "subscription" {
				t.Fatalf("frozen member settings changed: %+v", member.Settings)
			}
		}
		data, _ := json.Marshal(receipt)
		var raw map[string]json.RawMessage
		_ = json.Unmarshal(data, &raw)
		if err := validatePiCreationReceiptShape(raw); err != nil {
			t.Fatal(err)
		}
		receipt.Request.Daybreak = !daybreak
		data, _ = json.Marshal(receipt)
		_ = json.Unmarshal(data, &raw)
		if err := validatePiCreationReceiptShape(raw); err == nil {
			t.Fatal("changed consent was accepted on replay")
		}
	}
	if policyDigests[0] == policyDigests[1] {
		t.Fatal("direct and Daybreak share a policy digest")
	}
	preset.Members[0].Effort = "max"
	if _, err := freezePiPreparationProvider(input, &preset, composition); err == nil || !strings.Contains(err.Error(), "implementer0") {
		t.Fatalf("unsupported starting role was not explained: %v", err)
	}
	input.PiProviderDigest = strings.Repeat("f", 64)
	if _, err := freezePiPreparationProvider(input, &preset, composition); !errors.Is(err, errPreparationPiStale) {
		t.Fatalf("changed catalog digest accepted: %v", err)
	}
}

func TestPiSubscriptionReplacementRefusesAddAndRestoreBeforeEffects(t *testing.T) {
	s, receipt, native := newPiCreationFixtureWithPreset(t, "example", historicalPiTeamPreset())
	ref, reserved, preset := piProviderTeamFixture()
	ref.Workspace, ref.Slug, ref.Incarnation = receipt.Workspace, receipt.Request.Slug, receipt.Pi.SessionIncarnation
	preset.LeadModel, preset.LeadEffort = "gpt-6.2-sol", "high"
	preset.Members[0].Model, preset.Members[0].Effort = "gpt-6.3-astra", "xhigh"
	configuration := directPiConfigFixture(t)
	composition, err := newPiProviderComposition(configuration, ref.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	s.config.PiCreation.providers = composition
	s.config.PiCreation.directProviders = composition
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	s.config.PiCreation.AuthDirectory = directory
	writeAccount := func(account string) {
		t.Helper()
		claims := `{"https://api.openai.com/auth":{"chatgpt_account_id":"` + account + `"}}`
		token := "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".AA"
		data := `{"openai-codex":{"type":"oauth","access":"` + token + `","refresh":"synthetic","expires":1}}`
		if err := os.WriteFile(filepath.Join(directory, "auth.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeAccount("original-fixture")
	proof, err := s.readPiSubscriptionAccountProof()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := composition.initialPolicy(context.Background(), ref, reserved, preset)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := session.FreezePiCreationSelection(configuration.Catalog, policy, reserved)
	if err != nil {
		t.Fatal(err)
	}
	selection.SubscriptionAccountProof = proof
	receipt.DirectTeam, receipt.Request.directTeam = &preset, &preset
	receipt.Request.Provider = "openai"
	receipt.Model, receipt.Effort = preset.LeadModel, preset.LeadEffort
	receipt.Pi.Provider, receipt.Pi.Selection, receipt.Pi.Conversations = "openai-codex", selection, reserved
	intent, err := receipt.piIntent()
	if err != nil {
		t.Fatal(err)
	}
	if err := writePiCreationRecord(s.creationEvidencePath(receipt)+".request", intent, intent.RecordLimit()); err != nil {
		t.Fatal(err)
	}
	native.start = &piruntime.StartRequest{Session: ref, DirectSubscription: true, SubscriptionAccountProof: proof}
	runtime := &piLifecycleFixture{piCreationRuntimeFixture: native}
	capture := session.PiLifecycleCapture{Binding: intent.Binding()}
	if got, err := s.piRestoreSubscriptionAccount(context.Background(), runtime, capture, true); err != nil || got != proof {
		t.Fatal("original recovery proof refused", err)
	}
	writeAccount("replacement-fixture")
	if _, err := s.piRestoreSubscriptionAccount(context.Background(), runtime, capture, true); !errors.Is(err, piruntime.ErrHeld) {
		t.Fatal("restore accepted a replacement account", err)
	}
	request := teamRequestBody{Role: "implementer", Model: "gpt-6.3-astra", Effort: "xhigh"}
	member, err := s.newPiAddition(context.Background(), piSessionAdmission{intent: intent}, nil, request, nil)
	if !errors.Is(err, piruntime.ErrHeld) || member.Addition != nil {
		t.Fatal("Add reached reservation with a replacement account", err)
	}
}

func TestPiSubscriptionRequiresLocalOAuthEnrollment(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	s := &Server{config: Config{PiCreation: &PiCreationServices{AuthDirectory: directory}}}
	if s.requirePiSubscriptionAccount(false, "") != nil || s.requirePiSubscriptionAccount(true, "") == nil {
		t.Fatal("incorrect local enrollment gate")
	}
	path := filepath.Join(directory, "auth.json")
	token := func(account, version string) string {
		claims := `{"https://api.openai.com/auth":{"chatgpt_account_id":"` + account + `"},"synthetic_version":"` + version + `"}`
		return "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".AA"
	}
	write := func(wire string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(wire), 0600); err != nil {
			t.Fatal(err)
		}
	}
	enroll := func(account, version string) {
		t.Helper()
		write(`{"openai-codex":{"type":"oauth","access":"` + token(account, version) + `","refresh":"synthetic","expires":1}}`)
	}
	for _, wire := range []string{
		`{"openai":{"type":"api_key","key":"synthetic"}}`,
		`{"openai-codex":{"type":"api_key","key":"synthetic"}}`,
		`{"openai-codex":{"type":"oauth","access":"synthetic","refresh":"synthetic","expires":1}}`,
		`{"openai-codex":{"type":"oauth","access":"` + token("fixture-account", "initial") + `","refresh":"synthetic","expires":1,"expires":2}}`,
	} {
		write(wire)
		if _, err := s.readPiSubscriptionAccountProof(); err == nil {
			t.Fatal("incorrect enrollment accepted")
		}
	}
	enroll("fixture-account", "initial")
	proof, err := s.readPiSubscriptionAccountProof()
	if err != nil || !piruntime.ValidSubscriptionAccountProof(proof) {
		t.Fatal("synthetic original account refused")
	}
	enroll("fixture-account", "refresh")
	if err := s.requirePiSubscriptionAccount(true, proof); err != nil {
		t.Fatal("same-account refresh refused", err)
	}
	enroll("replacement-account", "refresh")
	if err := s.requirePiSubscriptionAccount(true, proof); !errors.Is(err, piruntime.ErrHeld) {
		t.Fatal("replacement account accepted", err)
	}
	if err := s.requirePiSubscriptionAccount(false, ""); err != nil {
		t.Fatal("gateway unexpectedly depended on subscription", err)
	}
	if err := s.requirePiSubscriptionAccount(true, ""); !errors.Is(err, piruntime.ErrHeld) {
		t.Fatal("a prior direct record was rebound to the current account")
	}
}

func TestPiSubscriptionPrivateProofKeepsPublicDigest(t *testing.T) {
	configuration := directPiConfigFixture(t)
	composition, err := newPiProviderComposition(configuration, "/fixture")
	if err != nil {
		t.Fatal(err)
	}
	a := composition.preparationProvider()
	b := a
	b.SubscriptionAccountProof = strings.Repeat("a", 64)
	if piPreparationProviderDigest(a) != piPreparationProviderDigest(b) || preparationDigest(a) == preparationDigest(b) {
		t.Fatal("account proof escaped public scope or was omitted from private digest")
	}
}

func TestPiSubscriptionInstalledCatalogAndPhysicalModelPair(t *testing.T) {
	root := t.TempDir()
	config := directPiConfigFixture(t)
	catalogPath := filepath.Join(root, piproviders.InstalledDirectConfigurationPath)
	modelsPath := filepath.Join(root, piruntime.InstalledDirectModelsPath)
	if err := os.MkdirAll(filepath.Dir(catalogPath), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path string, value []byte) {
		t.Helper()
		if err := os.WriteFile(path, value, 0444); err != nil {
			t.Fatal(err)
		}
	}
	catalogJSON, _ := json.Marshal(struct {
		Schema  int                   `json:"schema"`
		Catalog piproviders.Catalog   `json:"catalog"`
		Default piproviders.Selection `json:"default"`
	}{1, config.Catalog, config.Default})
	write(catalogPath, catalogJSON)
	if _, err := piproviders.LoadInstalledDirect(root); err == nil {
		t.Fatal("companion catalog worked without a physical model file")
	}
	entry := func(id string, contextWindow int) map[string]any {
		return map[string]any{"id": id, "name": id, "reasoning": true, "contextWindow": contextWindow,
			"input": []string{"text", "image"}, "samplingParams": map[string]bool{"parallel_tool_calls": false},
			"thinkingLevelMap": map[string]any{"off": nil, "minimal": nil, "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max"},
		}
	}
	models := []map[string]any{entry("gpt-6.2-sol", 500000), entry("gpt-6.3-astra", 272000)}
	provider := map[string]any{"api": piruntime.DirectModelAPI, "baseUrl": piruntime.DirectModelBaseURL, "models": models}
	saveModels := func() {
		t.Helper()
		wire, _ := json.Marshal(map[string]any{"providers": map[string]any{"openai-codex": provider}})
		if err := os.Remove(modelsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		write(modelsPath, wire)
	}
	saveModels()
	installed, err := piproviders.LoadInstalledDirect(root)
	if err != nil || installed.Catalog.Digest != config.Catalog.Digest {
		t.Fatalf("exact direct catalog failed: %v", err)
	}
	if _, err := piproviders.LoadInstalled(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("companion substituted for the legacy catalog: %v", err)
	}
	t.Run("retained later addition", func(t *testing.T) {
		ref, reserved, preset := piProviderTeamFixture()
		preset.LeadModel, preset.LeadEffort = "gpt-6.2-sol", "high"
		preset.Members[0].Model, preset.Members[0].Effort = "gpt-6.3-astra", "xhigh"
		composition, err := newPiProviderComposition(installed, ref.Workspace)
		if err != nil {
			t.Fatal(err)
		}
		policy, err := composition.initialPolicy(context.Background(), ref, reserved, preset)
		if err != nil {
			t.Fatal(err)
		}
		policy.Overrides = policy.Overrides[1:]
		pick := reserved[1]
		resolved, err := piproviders.Resolve(installed.Catalog, policy, piproviders.MemberKey{Address: pick.Address, Incarnation: pick.Incarnation}, 1)
		if err != nil {
			t.Fatal(err)
		}
		x := resolved.Settings
		member := teamruntime.PiRosterMember{Address: pick.Address, Incarnation: pick.Incarnation, Addition: &teamruntime.PiAdditionReservation{
			PackageRoot: root, ProviderCatalogDigest: installed.Catalog.Digest, Policy: policy,
			Selection: session.PiCreationMemberSelection{Address: pick.Address, Incarnation: pick.Incarnation, Source: resolved.Source, PolicyDigest: resolved.PolicyDigest,
				Settings: session.PiCreationSettings{Provider: x.Provider, AccountRef: x.AccountRef, Model: x.Model, Thinking: x.Thinking, PolicyRevision: x.PolicyRevision, Revision: x.Revision, Subscription: x.Subscription}},
		}}
		for _, mode := range []string{"standard", "daybreak"} {
			intent := session.PiCreationIntent{Schema: 4, ProviderSelection: session.PiCreationSelection{Members: []session.PiCreationMemberSelection{
				{Settings: session.PiCreationSettings{Provider: x.Provider, AccountRef: x.AccountRef, Subscription: mode}},
			}}}
			if err := validatePiAdditionSelection(intent, member); err != nil {
				t.Fatalf("standard addition replay refused under %s: %v", mode, err)
			}
			member.Addition.Policy.Default.Selection.Subscription = "daybreak"
			if err := validatePiAdditionSelection(intent, member); err == nil {
				t.Fatal("addition replay accepted a changed default mode")
			}
			member.Addition.Policy.Default.Selection.Subscription = "standard"
			member.Addition.Policy.Overrides[0].Value.Selection.Subscription = "daybreak"
			if err := validatePiAdditionSelection(intent, member); err == nil {
				t.Fatal("addition replay accepted a changed override mode")
			}
			member.Addition.Policy.Overrides[0].Value.Selection.Subscription = "standard"
		}
	})
	models[0]["maxTokens"] = 128000
	saveModels()
	if _, err := piproviders.LoadInstalledDirect(root); err == nil {
		t.Fatal("unproved maxTokens accepted")
	}
	delete(models[0], "maxTokens")
	provider["baseUrl"] = "https://example.invalid"
	saveModels()
	if _, err := piproviders.LoadInstalledDirect(root); err == nil {
		t.Fatal("noncanonical subscription endpoint accepted")
	}
}

func TestPiSubscriptionNewReturnsRevisableRefusalBeforeAcceptance(t *testing.T) {
	s := newTestServer(t)
	preset := piCreationSoloPreset()
	s.installedTeams = piCreationTeamCatalogFixture(t, preset)
	fields := url.Values{
		"backend": {"pi"}, "provider": {"openai"}, "daybreak": {"true"},
		"team": {"solo"}, "catalogDigest": {preset.CatalogDigest},
		"model": {preset.LeadModel}, "effort": {preset.LeadEffort},
		"piProviderDigest": {strings.Repeat("a", 64)},
	}
	id := preparationTestID(920)
	response := postPreparation(t, s, id, "native synthetic input", "pi-subscription", fields)
	if response.Code != http.StatusConflict {
		t.Fatalf("Pi provider refusal = %d, want 409: %s", response.Code, response.Body)
	}
	var result map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result["requestId"] != id || result["code"] != "preparation_provider_rejected" {
		t.Fatalf("Pi draft did not receive an exact pre-acceptance refusal: %v (%v)", result, err)
	}
	if len(s.preparations) != 0 || len(s.creations) != 0 {
		t.Fatal("provider refusal published a request")
	}
}

func TestPiSubscriptionLaterAddUsesStandardAndExactOriginalAccount(t *testing.T) {
	gateway := session.PiCreationSettings{Provider: "openai", AccountRef: "gateway"}
	direct := session.PiCreationSettings{Provider: "openai-codex", AccountRef: "subscription", Subscription: "standard"}
	lead := session.PiCreationMemberSelection{Settings: gateway}
	intent := session.PiCreationIntent{Schema: 4, ProviderSelection: session.PiCreationSelection{Members: []session.PiCreationMemberSelection{lead}}}
	if !piAdditionMatchesSubscription(intent, gateway) || piAdditionMatchesSubscription(intent, direct) {
		t.Fatal("legacy Add accepted a new subscription mode")
	}
	for _, mode := range []string{"standard", "daybreak"} {
		intent.ProviderSelection.Members[0].Settings = direct
		intent.ProviderSelection.Members[0].Settings.Subscription = mode
		if !piAdditionMatchesSubscription(intent, direct) {
			t.Fatalf("standard direct Add or its exact replay refused for %s", mode)
		}
		for _, changed := range []session.PiCreationSettings{
			gateway,
			{Provider: "openai-codex", AccountRef: "subscription", Subscription: "daybreak"},
			{Provider: "openai-codex", AccountRef: "another-account", Subscription: "standard"},
		} {
			if piAdditionMatchesSubscription(intent, changed) {
				t.Fatalf("changed Add account or mode accepted under %s", mode)
			}
		}
	}
}
