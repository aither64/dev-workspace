package teamruntime

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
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
