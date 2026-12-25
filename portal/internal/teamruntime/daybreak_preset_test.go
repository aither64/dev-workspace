package teamruntime

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
)

func TestProjectDaybreakPresetPreservesSourceAndEffort(t *testing.T) {
	base := Preset{ID: "full", CatalogDigest: "catalog", TeamDigest: "team", LeadModel: "original-lead", LeadEffort: "high",
		Roles: []string{"lead", "architect0", "implementer0"},
		Members: []MemberSpec{
			{Address: "architect0", Model: "original-architect", Effort: "xhigh", Instructions: "Design.", Access: "workspace_write"},
			{Address: "implementer0", Model: "original-worker", Effort: "medium", Instructions: "Implement.", Access: "read_only"},
		}}
	projected, err := ProjectDaybreakPreset(base, "fixture-model")
	if err != nil {
		t.Fatal(err)
	}
	if projected.LeadModel != "fixture-model" || len(projected.Members) != 2 ||
		projected.Members[0].Model != "fixture-model" || projected.Members[1].Model != "fixture-model" {
		t.Fatal("Daybreak model was not applied to each initial worker")
	}
	projected.LeadModel = base.LeadModel
	for index := range projected.Members {
		projected.Members[index].Model = base.Members[index].Model
	}
	if !reflect.DeepEqual(projected, base) || base.Members[0].Model != "original-architect" ||
		base.Members[1].Model != "original-worker" {
		t.Fatal("projection altered the source or changed non-model settings")
	}
	projected.Roles[0] = "changed"
	if base.Roles[0] != "lead" {
		t.Fatal("role slice was shared with the source")
	}
}

func TestProjectDaybreakBluePreservesRosterAndEfforts(t *testing.T) {
	sol := MemberSpec{Role: "implementer", Model: "gpt-6.2-sol", Effort: "xhigh", Purpose: "implementation", Access: "workspace_write"}
	astra := MemberSpec{Role: "architect", Model: "gpt-6.3-astra", Effort: "xhigh", Purpose: "design", Access: "read_only"}
	reviewer := astra
	reviewer.Role, reviewer.Purpose = "reviewer", "review"
	for _, tt := range []struct {
		id, effort string
		members    []MemberSpec
	}{
		{"solo", "high", nil},
		{"lead_reviewed", "xhigh", []MemberSpec{reviewer, sol}},
		{"lead_designed", "xhigh", []MemberSpec{sol, sol}},
		{"delegated", "high", []MemberSpec{astra, sol, sol}},
		{"delegated_3", "high", []MemberSpec{astra, sol, sol, sol}},
		{"delegated_4", "high", []MemberSpec{astra, sol, sol, sol, sol}},
		{"delegated_6", "high", []MemberSpec{astra, sol, sol, sol, sol, sol, sol}},
	} {
		t.Run(tt.id, func(t *testing.T) {
			base := Preset{ID: tt.id, LeadModel: sol.Model, LeadEffort: tt.effort, Members: tt.members,
				LeadInstructions: "Lead.", CatalogDigest: "catalog", TeamDigest: "team", Roles: []string{"lead"}}
			projected, err := ProjectDaybreakPreset(base, DaybreakBluePreset)
			mapped, mapErr := ProjectDaybreakPreset(base, "roles1_gpt-6.2-sol_gpt-6.1-sol_gpt-6.3-astra_gpt-6-astra")
			if mapErr != nil || !reflect.DeepEqual(mapped, projected) {
				t.Fatalf("role mapping differs: %+v %v", mapped, mapErr)
			}
			if err != nil || projected.LeadModel != "gpt-6.1-sol" || len(projected.Members) != len(base.Members) {
				t.Fatalf("Blue lead projection: %#v, %v", projected, err)
			}
			projected.LeadModel = sol.Model
			for i, member := range projected.Members {
				want := "gpt-6.1-sol"
				if base.Members[i].Model == astra.Model {
					want = "gpt-6-astra"
				}
				if member.Model != want {
					t.Fatalf("%s model = %s, want %s", member.Role, member.Model, want)
				}
				projected.Members[i].Model = base.Members[i].Model
			}
			if !reflect.DeepEqual(projected, base) {
				t.Fatal("Blue projection changed the retained roster or effort")
			}
		})
	}
	for _, base := range []Preset{
		{LeadModel: "gpt-6.3-astra-preview"},
		{LeadModel: sol.Model, Members: []MemberSpec{{Model: "gpt-6-sol"}}},
	} {
		if _, err := ProjectDaybreakPreset(base, DaybreakBluePreset); err == nil {
			t.Fatal("unmapped source model accepted")
		}
	}
}

func TestDaybreakBlueValidationKeepsLegacyRed(t *testing.T) {
	lead := codex.ThreadSettings{Model: "gpt-6.1-sol", ReasoningEffort: "high"}
	member := MemberSpec{Address: "architect0", Model: "gpt-6-astra", Effort: "xhigh"}
	catalog := []codex.Model{
		{Model: lead.Model, SupportedReasoningEfforts: []codex.ReasoningEffortOption{{ReasoningEffort: "high"}},
			AvailableAccessPrograms: &codex.ModelAccessPrograms{Cyber: []string{"daybreakBlue"}, DaybreakAvailability: "available"}},
		{Model: member.Model, SupportedReasoningEfforts: []codex.ReasoningEffortOption{{ReasoningEffort: "xhigh"}},
			AvailableAccessPrograms: &codex.ModelAccessPrograms{Cyber: []string{"daybreakBlue"}, DaybreakAvailability: "available"}},
	}
	members := []MemberSpec{member}
	if err := ValidateDaybreakBlueWorkers(catalog, lead, members); err != nil {
		t.Fatal(err)
	}
	catalog[1].AvailableAccessPrograms.Cyber[0] = "daybreakRed"
	if err := ValidateDaybreakWorkers(catalog, lead, members); err != nil {
		t.Fatal(err)
	}
	for _, programs := range []codex.ModelAccessPrograms{
		{Cyber: []string{"daybreakRed"}, DaybreakAvailability: "available"},
		{Cyber: []string{"daybreakBlue"}, DaybreakAvailability: "enrollmentRequired"},
		{Cyber: []string{"daybreakBlue"}, DaybreakAvailability: ""},
	} {
		catalog[1].AvailableAccessPrograms = &programs
		if err := ValidateDaybreakBlueWorkers(catalog, lead, members); err == nil {
			t.Fatalf("unavailable program accepted: %#v", programs)
		}
	}
	catalog[1].AvailableAccessPrograms = catalog[0].AvailableAccessPrograms
	if err := ValidateDaybreakBlueWorkers(append(catalog, catalog[1]), lead, members); err == nil {
		t.Fatal("duplicate catalog model accepted")
	}
	members[0].Effort = "high"
	if err := ValidateDaybreakBlueWorkers(catalog, lead, members); err == nil {
		t.Fatal("unsupported effort accepted")
	}
}

func TestLoadDaybreakStartingPresetExactOptionalPolicy(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "share/dev-workspace/daybreak-starting-preset.json")
	if model, err := LoadDaybreakStartingPreset(root); model != "" || err != nil {
		t.Fatalf("absent policy = %q, %v", model, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ body, model string }{
		{"{\"schema\":1,\"model\":\"fixture-model\"}\n", "fixture-model"},
		{"{\"schema\":2,\"model\":\"fixture-model\"}\n", ""},
		{"{\"schema\":2,\"model\":\"gpt-6-sol\",\"codexPolicy\":\"blue-v2\",\"offerCodex\":false}\n", "gpt-6-sol"},
		{"{\"schema\":2,\"model\":\"gpt-6-sol\",\"codexPolicy\":\"blue-v2\",\"offerCodex\":true}\n", "gpt-6-sol"},
		{"{\"schema\":2,\"model\":\"gpt-6-sol\",\"codexPolicy\":\"blue-v2\"}\n", ""},
		{"{\"schema\":2,\"model\":\"gpt-6-sol\",\"codexPolicy\":\"blue-v2\",\"offerCodex\":false,\"offerCodex\":true}\n", ""},
		{"{\"schema\":2,\"model\":\"gpt-6-sol\",\"codexPolicy\":\"next\",\"offerCodex\":true}\n", ""},
		{"{\"schema\":1,\"model\":\"fixture-model\",\"model\":\"other\"}\n", ""},
		{"{\"schema\":1,\"model\":\"../invalid\"}\n", ""},
	} {
		if err := os.WriteFile(path, []byte(test.body), 0600); err != nil {
			t.Fatal(err)
		}
		if model, err := LoadDaybreakStartingPreset(root); model != test.model || (err == nil) != (test.model != "") {
			t.Fatalf("policy %q = %q, %v", test.body, model, err)
		}
	}
}

func TestDaybreakPolicyPerBackend(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "share/dev-workspace/daybreak-starting-preset.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	body := `{"schema":3,"model":"gpt-6-sol","codexPolicy":"roles1_a_b_c_d","offerCodex":true,"snajpagentPolicy":"roles1_a_e_c_d"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	policy, err := LoadDaybreakStartingPolicy(root)
	if err != nil || !policy.OffersBlue() || policy.Model != "gpt-6-sol" {
		t.Fatalf("policy: %+v %v", policy, err)
	}
	base := Preset{LeadModel: "a", Members: []MemberSpec{{Model: "c"}}}
	for marker, want := range map[string]string{policy.CodexPolicy: "b", policy.DirectPreset(): "e"} {
		preset, err := ProjectDaybreakPreset(base, marker)
		if err != nil || preset.LeadModel != want || preset.Members[0].Model != "d" {
			t.Fatalf("projection: %+v %v", preset, err)
		}
	}
	for _, bad := range []string{"roles1_a_b_c", "roles1_a_b_a_c", "roles1_a_b_._d", "roles1_a_b_x_d"} {
		if _, err := ProjectDaybreakPreset(base, bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestPairedStartingModelsKeepSource(t *testing.T) {
	lead := agentteams.Role{Purpose: "lead", Model: "old", Effort: "high", Instructions: "test"}
	team := agentteams.Team{TeamDigest: strings.Repeat("b", 64), Roles: map[string]agentteams.Role{"team_lead": lead}}
	catalog := agentteams.Catalog{DefaultTeam: "delegated", CatalogDigest: strings.Repeat("c", 64), Teams: map[string]agentteams.Team{"delegated": team}}
	before := pairedStartingModels
	t.Cleanup(func() { pairedStartingModels = before })
	pairedStartingModels = "roles1_old_new_astra_astra"
	current, err := FindCatalogPreset(catalog, "delegated")
	original, sourceErr := SourceCatalogPreset(catalog, "delegated")
	if err != nil || sourceErr != nil || current.LeadModel != "new" || original.LeadModel != "old" || current.CatalogDigest != original.CatalogDigest || current.TeamDigest != original.TeamDigest {
		t.Fatal("paired models changed the source policy", err, sourceErr)
	}
}
