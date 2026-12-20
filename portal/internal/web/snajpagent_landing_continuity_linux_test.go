package web

import (
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestSnajpagentLandingContinuity(t *testing.T) {
	audience := snajpagentHistoryAudience{receiptSHA256: "receipt", policyRevision: "policy"}
	audience.handle.Generation = "owner"
	page := pageData{ConversationScope: "old scope", protectedTeamContinuity: "ready seats", ProtectedSend: true}
	original := snajpagentLandingContinuity(audience, &page)
	page.ConversationScope = "fresh scope"
	if got := snajpagentLandingContinuity(audience, &page); got != original {
		t.Fatal("process-local scope changed the continuity marker")
	}
	for _, changed := range []pageData{
		{ProtectedSend: true, protectedTeamContinuity: "different seats"},
		{ProtectedSend: false, protectedTeamContinuity: "ready seats"},
	} {
		if got := snajpagentLandingContinuity(audience, &changed); got == original {
			t.Fatal("changed seats or permissions preserved the continuity marker")
		}
	}
	audience.handle.Generation = "replacement owner"
	if got := snajpagentLandingContinuity(audience, &page); got == original {
		t.Fatal("replacement owner preserved the continuity marker")
	}
}

func TestSnajpagentLandingLegacyOriginalPreviousPrimary(t *testing.T) {
	installed := &SnajpagentNewServices{PreviousPrimaryWriter: &SnajpagentPairedWriter{PackageRoot: "/previous"}}
	original := sessionlaunch.LeadCustody{
		Phase: sessionlaunch.InputProved,
		Spec: sessionlaunch.Spec{
			Descriptor: supervisor.Descriptor{AppStorePath: "/previous"},
			Worker:     supervisor.WorkerRequest{Action: supervisor.WorkerStart},
		},
	}
	if !originalSnajpagentPreviousPrimary(installed, original) {
		t.Fatal("original previous primary was held")
	}
	for name, change := range map[string]func(*sessionlaunch.LeadCustody){
		"different writer": func(c *sessionlaunch.LeadCustody) { c.Spec.Descriptor.AppStorePath = "/current" },
		"replacement":      func(c *sessionlaunch.LeadCustody) { c.Spec.Descriptor.ReplacesRequestID = "prior" },
		"resume":           func(c *sessionlaunch.LeadCustody) { c.Spec.Worker.Action = supervisor.WorkerResume },
		"fork":             func(c *sessionlaunch.LeadCustody) { c.Phase = sessionlaunch.ForkProved },
	} {
		t.Run(name, func(t *testing.T) {
			changed := original
			change(&changed)
			if originalSnajpagentPreviousPrimary(installed, changed) {
				t.Fatal("nonoriginal custody admitted")
			}
		})
	}
}
