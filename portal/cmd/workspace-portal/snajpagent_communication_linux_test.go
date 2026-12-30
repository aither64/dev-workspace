package main

import (
	"encoding/json"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func TestManagedCommunicationLeadOnly(t *testing.T) {
	config := portalweb.SnajpagentTeamConfig{}
	config.Scope.Workspace = "/workspace"
	tool := managedCommunicationTool(config, "/app")
	if tool.Name != "session_communication" || tool.Parameters["additionalProperties"] != false {
		t.Fatal(tool.Name, tool.Parameters)
	}
	var host supervisor.Observation
	host.Descriptor.Workspace = "/workspace"
	host.Descriptor.AppStorePath = "/app"
	for _, tc := range []struct{ member, payload string }{
		{"reviewer0", `{"action":"list"}`},
		{"lead", `{"action":"allow","exchangePair":"forged"}`},
		{"lead", `{"action":"send","grantId":"report"}`},
		{"lead", `{"action":"send","member":"lead"}`},
		{"lead", `{"action":"list"}`},
	} {
		got := tool.Call(t.Context(), host, supervisor.WorkerRequestRef{Member: tc.member}, ownerlaunch.Owner{}, json.RawMessage(tc.payload))
		if got.Status != "rejected" || got.Object != nil {
			t.Fatalf("unverified caller accepted %v", got)
		}
	}
}
