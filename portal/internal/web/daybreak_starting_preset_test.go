package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

const mappedPolicy = `{"schema":3,"model":"gpt-6-sol","codexPolicy":"roles1_gpt-6.2-sol_gpt-6.1-sol_gpt-6.3-astra_gpt-6-astra","offerCodex":true,"snajpagentPolicy":"roles1_gpt-6.2-sol_gpt-6.1-sol_gpt-6.3-astra_gpt-6-astra"}` + "\n"

func TestMappedDaybreakAdmission(t *testing.T) {
	s, marker, _, _ := bluePresetTestServer(t)
	writeDaybreakFixture(t, marker, mappedPolicy, 0600)
	writeDaybreakFixture(t, filepath.Join(s.config.PackageRoot, "share/dev-workspace/daybreak-starting-preset.json"), mappedPolicy, 0600)
	index := httptest.NewRecorder()
	s.Handler().ServeHTTP(index, httptest.NewRequest(http.MethodGet, "/", nil))
	for _, want := range []string{`data-direct-daybreak-lead-model="gpt-6.1-sol"`, `data-daybreak-blue-lead-model="gpt-6.1-sol"`, `data-codex-daybreak-policy="roles1_`} {
		if !strings.Contains(index.Body.String(), want) {
			t.Fatalf("missing %s", want)
		}
	}
	fields := url.Values{"team": {"lead_reviewed"}, "catalogDigest": {s.installedTeams.Catalog.CatalogDigest}, "daybreak": {"true"}, "daybreakPreset": {"roles1_gpt-6.2-sol_gpt-6.1-sol_gpt-6.3-astra_gpt-6-astra"}}
	if reply := postPreparation(t, s, preparationTestID(989), "Mapped request", "", fields); reply.Code != http.StatusAccepted {
		t.Fatalf("%d: %s", reply.Code, reply.Body.String())
	}
	fields.Set("daybreakPreset", teamruntime.DaybreakBluePreset)
	if reply := postPreparation(t, s, preparationTestID(990), "Stale request", "", fields); reply.Code != http.StatusConflict {
		t.Fatalf("stale policy: %d", reply.Code)
	}
}

const bluePresetMarker = `{"schema":2,"model":"gpt-6-sol","codexPolicy":"blue-v2","offerCodex":true}` + "\n"
const bluePresetModels = `[
  {"model":"gpt-6.2-sol","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"xhigh"}]},
  {"model":"gpt-6.1-sol","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"xhigh"}],"availableAccessPrograms":{"cyber":["daybreakBlue"],"daybreakAvailability":"available"}},
  {"model":"gpt-6-astra","supportedReasoningEfforts":[{"reasoningEffort":"xhigh"}],"availableAccessPrograms":{"cyber":["daybreakBlue"],"daybreakAvailability":"available"}},
  {"model":"gpt-6-sol","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"xhigh"}],"availableAccessPrograms":{"cyber":["daybreakRed"],"daybreakAvailability":"available"}},
  {"model":"fixture-override","supportedReasoningEfforts":[{"reasoningEffort":"medium"}],"availableAccessPrograms":{"cyber":["daybreakBlue"],"daybreakAvailability":"available"}}]`

func writeDaybreakFixture(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func bluePresetTestServer(t *testing.T) (*Server, string, string, func(string)) {
	t.Helper()
	s := creationSettingsTestServer(t)
	t.Cleanup(s.Close)
	s.uploadStore.MinFreeBytes = 0
	for _, team := range s.installedTeams.Catalog.Teams {
		lead := team.Roles["team_lead"]
		lead.Model = "gpt-6.2-sol"
		team.Roles["team_lead"] = lead
		if reviewer, ok := team.Roles["reviewer"]; ok {
			reviewer.Model = "gpt-6.3-astra"
			team.Roles["reviewer"] = reviewer
		}
	}
	s.config.PackageRoot = t.TempDir()
	s.config.CodexDaybreakPolicyRoot = t.TempDir()
	const relative = "share/dev-workspace/daybreak-starting-preset.json"
	legacy := filepath.Join(s.config.PackageRoot, relative)
	blue := filepath.Join(s.config.CodexDaybreakPolicyRoot, relative)
	writeDaybreakFixture(t, legacy, `{"schema":1,"model":"gpt-6-sol"}`+"\n", 0600)
	writeDaybreakFixture(t, blue, bluePresetMarker, 0600)
	catalogPath := codexproviders.CatalogPath()
	catalog, err := codexproviders.ReadCatalog(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	switchDefault := func(provider string) {
		t.Helper()
		catalog.InitialProvider = provider
		encoded, err := json.Marshal(catalog)
		if err != nil {
			t.Fatal(err)
		}
		writeDaybreakFixture(t, catalogPath, string(encoded), 0600)
	}
	switchDefault("openai")
	helper := filepath.Join(s.config.HostProfile, "bin", "workspace-host")
	writeDaybreakFixture(t, helper, `#!/bin/sh
[ "$4" = openai ] || exit 1
echo hit >> "$0.calls"
cat "$0.models"
`, 0700)
	writeDaybreakFixture(t, helper+".models", bluePresetModels, 0600)
	return s, blue, helper, switchDefault
}

func TestCodexNewBlueAdmissionAndRetainedReaders(t *testing.T) {
	s, marker, helper, switchDefault := bluePresetTestServer(t)
	index := httptest.NewRecorder()
	s.Handler().ServeHTTP(index, httptest.NewRequest(http.MethodGet, "/", nil))
	for _, want := range []string{`data-codex-daybreak-policy="blue-v2"`, `data-daybreak-starting-model="gpt-6-sol"`,
		`data-daybreak-blue-lead-model="gpt-6.1-sol"`, "gpt-6-astra", `data-lead-model="gpt-6.2-sol"`} {
		if index.Code != http.StatusOK || !strings.Contains(index.Body.String(), want) {
			t.Fatalf("bound policy or projection missing from New: %q", want)
		}
	}

	fields := func(team, provider string) url.Values {
		values := url.Values{"team": {team}, "catalogDigest": {s.installedTeams.Catalog.CatalogDigest},
			"daybreak": {"true"}, "daybreakPreset": {teamruntime.DaybreakBluePreset}}
		if provider != "" {
			values.Set("provider", provider)
		}
		return values
	}
	post := func(id int, values url.Values, code int) sessionPreparation {
		t.Helper()
		reply := postPreparation(t, s, preparationTestID(id), "Synthetic Blue request", "", values)
		if reply.Code != code {
			t.Fatalf("%d: status %d, want %d: %s", id, reply.Code, code, reply.Body.String())
		}
		s.operationMu.Lock()
		record, found := s.preparations[preparationTestID(id)]
		s.operationMu.Unlock()
		if found != (code == http.StatusAccepted) {
			t.Fatalf("%d: unexpected durable admission", id)
		}
		return record
	}
	fresh := fields("lead_reviewed", "")
	record := post(960, fresh, http.StatusAccepted)
	preset := record.Snapshot.Preset
	if record.Snapshot.Input.Provider != "" || preset.LeadModel != "gpt-6.1-sol" || preset.LeadEffort != "xhigh" ||
		len(preset.Members) != 1 || preset.Members[0].Model != "gpt-6-astra" || preset.Members[0].Effort != "xhigh" {
		t.Fatal("mixed settings or inherited provider changed")
	}
	solo := post(961, fields("solo", "openai"), http.StatusAccepted).Snapshot.Preset
	if solo.LeadModel != "gpt-6.1-sol" || solo.LeadEffort != "high" || len(solo.Members) != 0 {
		t.Fatal("Solo Blue settings changed")
	}
	override := fields("lead_reviewed", "openai")
	override.Set("model", "fixture-override")
	override.Set("effort", "medium")
	over := post(962, override, http.StatusAccepted).Snapshot.Preset
	if over.LeadModel != "fixture-override" || over.LeadEffort != "medium" || over.Members[0] != preset.Members[0] {
		t.Fatal("lead override changed other members")
	}
	redOverride := fields("lead_reviewed", "openai")
	redOverride.Set("model", "gpt-6-sol")
	redOverride.Set("effort", "high")
	post(963, redOverride, http.StatusConflict)
	crossed := fields("lead_reviewed", "openai")
	crossed.Set("backend", "pi")
	post(964, crossed, http.StatusBadRequest)
	post(965, fields("lead_reviewed", "pool"), http.StatusBadRequest)
	switchDefault("pool")
	post(966, fresh, http.StatusConflict)
	switchDefault("openai")

	for i, models := range []string{
		strings.Replace(bluePresetModels, `"daybreakBlue"`, `"daybreakRed"`, 1),
		strings.Replace(bluePresetModels, `"available"`, `"enrollmentRequired"`, 1),
		strings.Replace(bluePresetModels, `"xhigh"}],"availableAccessPrograms"`, `"low"}],"availableAccessPrograms"`, 1),
	} {
		s.codexLimitsMu.Lock()
		s.providerModels = nil
		s.codexLimitsMu.Unlock()
		writeDaybreakFixture(t, helper+".models", models, 0600)
		post(967+i, fresh, http.StatusConflict)
	}
	writeDaybreakFixture(t, helper+".models", bluePresetModels, 0600)
	s.codexLimitsMu.Lock()
	s.providerModels = nil
	s.codexLimitsMu.Unlock()
	withdrawn := strings.Replace(bluePresetMarker, `"offerCodex":true`, `"offerCodex":false`, 1)
	writeDaybreakFixture(t, marker, withdrawn, 0600)
	post(970, fresh, http.StatusConflict)
	legacy := fields("lead_reviewed", "openai")
	legacy.Set("daybreakPreset", "gpt-6-sol")
	gotLegacy := post(971, legacy, http.StatusAccepted).Snapshot.Preset
	if gotLegacy.LeadModel != "gpt-6-sol" || gotLegacy.Members[0].Model != "gpt-6-sol" {
		t.Fatal("legacy preparation changed")
	}
	stateRoot := filepath.Dir(filepath.Dir(s.operationStore.directory))
	target := PiDirectPackagePreflight{Target: s.config.CodexDaybreakPolicyRoot}
	inspect := func() error {
		_, err := target.InspectPreparations(t.Context(), stateRoot, []string{s.config.Workspace})
		return err
	}
	if err := inspect(); err != nil {
		t.Fatalf("reader-only package must admit both saved generations: %v", err)
	}
	target.Target = s.config.PackageRoot
	if err := inspect(); err == nil {
		t.Fatal("schema-1-only target accepted outstanding Blue work")
	}
	before, err := os.ReadFile(helper + ".calls")
	if err != nil {
		t.Fatal(err)
	}
	switchDefault("pool")
	replay := post(960, fresh, http.StatusAccepted)
	after, err := os.ReadFile(helper + ".calls")
	if err != nil || string(before) != string(after) || replay.ReceiptID != record.ReceiptID ||
		replay.SnapshotDigest != record.SnapshotDigest {
		t.Fatal("exact replay rechecked discovery or changed the accepted snapshot")
	}
}

func TestCodexNewFreezesOptionalDaybreakStartingPreset(t *testing.T) {
	server := creationSettingsTestServer(t)
	server.config.PackageRoot = t.TempDir()
	path := filepath.Join(server.config.PackageRoot, "share/dev-workspace/daybreak-starting-preset.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const policy = "{\"schema\":1,\"model\":\"fixture-model\"}\n"
	if err := os.WriteFile(path, []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	catalogPath := codexproviders.CatalogPath()
	catalog, err := codexproviders.ReadCatalog(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	catalog.InitialProvider = "openai"
	encoded, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalogPath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	models := filepath.Join(server.config.HostProfile, "bin", "workspace-host")
	const discovery = `#!/bin/sh
[ "$4" = openai ] || exit 1
echo '[{"model":"fixture-model","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"xhigh"}],"availableAccessPrograms":{"cyber":["daybreakBlue"]}},{"model":"manual-model","supportedReasoningEfforts":[{"reasoningEffort":"medium"}],"availableAccessPrograms":{"cyber":["daybreakRed"]}}]'
`
	if err := os.WriteFile(models, []byte(discovery), 0700); err != nil {
		t.Fatal(err)
	}
	fields := func(team, provider string) url.Values {
		values := url.Values{"team": {team}, "catalogDigest": {server.installedTeams.Catalog.CatalogDigest},
			"daybreak": {"true"}, "daybreakPreset": {"fixture-model"}}
		if provider != "" {
			values.Set("provider", provider)
		}
		return values
	}
	original := fields("lead_reviewed", "")
	for index, test := range []struct {
		fields     url.Values
		leadModel  string
		leadEffort string
		members    int
	}{
		{original, "fixture-model", "xhigh", 1},
		{fields("solo", "openai"), "fixture-model", "high", 0},
		{fields("lead_reviewed", "openai"), "manual-model", "medium", 1},
	} {
		id := preparationTestID(920 + index)
		if index == 2 {
			test.fields.Set("model", test.leadModel)
			test.fields.Set("effort", test.leadEffort)
		}
		reply := postPreparation(t, server, id, "Synthetic initial request", "", test.fields)
		if reply.Code != http.StatusAccepted {
			t.Fatalf("marked request: %d %s", reply.Code, reply.Body.String())
		}
		server.operationMu.Lock()
		record := server.preparations[id]
		server.operationMu.Unlock()
		preset := record.Snapshot.Preset
		if preset.LeadModel != test.leadModel || preset.LeadEffort != test.leadEffort ||
			len(preset.Members) != test.members || record.Snapshot.Input.DaybreakPreset != "fixture-model" ||
			preparationCreationRequest(record).Provider != test.fields.Get("provider") {
			t.Fatal("snapshot or inherited provider changed")
		}
		if test.members == 1 && (preset.Members[0].Model != "fixture-model" ||
			preset.Members[0].Effort != "xhigh" || preset.Members[0].Address != "reviewer0") {
			t.Fatal("lead override or projection changed the starting member's effort or address")
		}
		record.RequestID = preparationTestID(930 + index)
		record.State, record.Phase = "handed_off", "initializing"
		record.Base = fmt.Sprintf("frozen-%d", index)
		record.Slug = record.Snapshot.Input.Date + "-" + record.Base
		record.Epoch = strings.Repeat("d", 64)
		handoff := preparationCreationRequest(record)
		record.Handoff = &handoff
		if err := server.savePreparation(record); err != nil {
			t.Fatal(err)
		}
		receipt := creationReceipt{Schema: 3, Workspace: record.Workspace, Request: handoff, ReceiptID: record.ReceiptID,
			DeletionHistorySHA256: record.Epoch, DirectTeam: preset, Model: preset.LeadModel, Effort: preset.LeadEffort}
		wantRequiredProvider := ""
		if test.fields.Get("provider") == "" {
			wantRequiredProvider = "openai"
		}
		required, err := server.inheritedDaybreakStartingProvider(t.Context(), receipt)
		if err != nil || required != wantRequiredProvider || handoff.Provider != test.fields.Get("provider") {
			t.Fatalf("handoff provider = %q, requirement = %q, error = %v", handoff.Provider, required, err)
		}
		if wantRequiredProvider != "" {
			receipt.DeletionHistorySHA256 = strings.Repeat("e", 64)
			if _, err := server.inheritedDaybreakStartingProvider(t.Context(), receipt); !errors.Is(err, creationIdentityHeld) {
				t.Fatalf("creation from a different epoch inherited the subscription requirement: %v", err)
			}
		}
	}
	stateRoot := filepath.Dir(filepath.Dir(server.operationStore.directory))
	target := PiDirectPackagePreflight{Target: server.config.PackageRoot}
	checkTarget := func() error {
		_, err := target.InspectPreparations(t.Context(), stateRoot, []string{server.config.Workspace})
		return err
	}
	if err := checkTarget(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := checkTarget(); err == nil || !strings.Contains(err.Error(), "saved Daybreak starting preset") {
		t.Fatalf("incompatible target accepted: %v", err)
	}
	replayed := postPreparation(t, server, preparationTestID(920), "Synthetic initial request", "", original)
	if replayed.Code != http.StatusAccepted {
		t.Fatalf("existing request revalidated against changed policy: %d %s", replayed.Code, replayed.Body.String())
	}
	stale := postPreparation(t, server, preparationTestID(924), "Synthetic initial request", "", original)
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "preparation_daybreak_rejected") {
		t.Fatalf("stale fresh request: %d %s", stale.Code, stale.Body.String())
	}
}

func TestPairedDaybreakWriterOwnsDirectSelection(t *testing.T) {
	s, viewer, _, _ := bluePresetTestServer(t)
	writeDaybreakFixture(t, viewer, mappedPolicy, 0600)
	writer := t.TempDir()
	s.config.SnajpagentNew = &SnajpagentNewServices{PairedWriter: &SnajpagentPairedWriter{PackageRoot: writer}}
	legacy, err := s.directDaybreakStartingPolicy()
	if err != nil || legacy.DirectPreset() != "gpt-6-sol" {
		t.Fatalf("viewer changed retained writer: %v", err)
	}
	writeDaybreakFixture(t, filepath.Join(writer, "share/dev-workspace/daybreak-starting-preset.json"), mappedPolicy, 0600)
	policy, err := s.directDaybreakStartingPolicy()
	if err != nil || policy.DirectPreset() != "roles1_gpt-6.2-sol_gpt-6.1-sol_gpt-6.3-astra_gpt-6-astra" {
		t.Fatalf("writer did not supply the direct preset: %v", err)
	}
}
