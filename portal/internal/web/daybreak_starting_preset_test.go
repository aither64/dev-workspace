package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
)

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
