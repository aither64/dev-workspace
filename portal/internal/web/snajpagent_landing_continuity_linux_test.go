package web

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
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
	page.ProtectedSendLookupRenewal = true
	if got := snajpagentLandingContinuity(audience, &page); got != original {
		t.Fatal("renewal capability changed the owner's saved continuity marker")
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

func TestSnajpagentLandingRoomClosing(t *testing.T) {
	custody := sessionlaunch.LeadCustody{}
	custody.Owner.SessionID = strings.Repeat("a", 32)
	custody.Owner.InstanceID = strings.Repeat("b", 32)
	room := teamruntime.SnajpagentIRCRoom{
		State: "closing", Generation: strings.Repeat("c", 32),
		SupervisorSHA256: inputdelivery.Digest(custody.Supervisor.WorkerHost()),
		Owners: []teamruntime.SnajpagentIRCRoomOwner{{
			Address: "lead", Session: custody.Owner.SessionID, Instance: custody.Owner.InstanceID,
			WorkerSHA256: inputdelivery.Digest(custody.Worker),
		}},
	}
	for _, test := range []struct {
		name    string
		change  func(*teamruntime.SnajpagentIRCRoom)
		closing bool
		enabled bool
	}{
		{name: "closing", closing: true},
		{name: "enabled", enabled: true, change: func(r *teamruntime.SnajpagentIRCRoom) { r.State = "enabled" }},
		{name: "revoked", change: func(r *teamruntime.SnajpagentIRCRoom) { r.State = "revoked" }},
		{name: "wrong supervisor", change: func(r *teamruntime.SnajpagentIRCRoom) { r.SupervisorSHA256 = strings.Repeat("d", 64) }},
		{name: "wrong session", change: func(r *teamruntime.SnajpagentIRCRoom) { r.Owners[0].Session = strings.Repeat("d", 32) }},
		{name: "wrong instance", change: func(r *teamruntime.SnajpagentIRCRoom) { r.Owners[0].Instance = strings.Repeat("d", 32) }},
		{name: "wrong worker", change: func(r *teamruntime.SnajpagentIRCRoom) { r.Owners[0].WorkerSHA256 = strings.Repeat("d", 64) }},
		{name: "missing owner", change: func(r *teamruntime.SnajpagentIRCRoom) { r.Owners = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			current := room
			current.Owners = append([]teamruntime.SnajpagentIRCRoomOwner(nil), room.Owners...)
			if test.change != nil {
				test.change(&current)
			}
			var data pageData
			setSnajpagentRoomPage(&data, &current, custody)
			if data.TeamIRCClosing != test.closing || (data.TeamIRCGeneration != "") != test.enabled {
				t.Fatal("wrong closing indication or Room generation")
			}
		})
	}
	var data pageData
	setSnajpagentRoomPage(&data, nil, custody)
	if data.TeamIRCClosing || data.TeamIRCGeneration != "" {
		t.Fatal("missing Room supplied a closing indication or generation")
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

func TestSnajpagentLandingSendLookupRenewal(t *testing.T) {
	binding := regexp.MustCompile(`<meta name="protected-conversation-binding" content="([a-f0-9]{64})" data-scope="([a-f0-9]{64})"[^>]*>`)
	for _, mode := range []string{
		"primary H", "previous primary D", "retained overlap", "wrong store",
		"no lookup", "no composer", "no operator", "no Send",
	} {
		t.Run(mode, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			previous := mode == "previous primary D"
			enableSnajpagentSendLookupRenewal(f, previous)
			installed := f.server.config.SnajpagentNew
			services := f.server.snajpagentHistory.services.protected
			switch mode {
			case "retained overlap":
				installed.RetainedPairedWriter = installed.PairedWriter
			case "wrong store":
				services.storeVersion = 1
			case "no lookup":
				services.lookupSend = false
			case "no composer":
				services.turns = false
			case "no operator":
				installed.CheckOperator = func(context.Context) error { return sessionlaunch.ErrHeld }
			case "no Send":
				services.admitSend = nil
			}
			read := func(want bool) []string {
				t.Helper()
				w := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
				proof := binding.FindStringSubmatch(w.Body.String())
				if w.Code != http.StatusOK || len(proof) != 3 || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("protected landing unavailable: %d", w.Code)
				}
				if got := strings.Contains(proof[0], " data-send-lookup-renewal"); got != want {
					t.Fatalf("renewal marker = %t, want %t", got, want)
				}
				if got := strings.Contains(proof[0], " data-original-previous-primary"); got != previous {
					t.Fatalf("original D marker = %t, want %t", got, previous)
				}
				return proof
			}
			eligible := mode == "primary H" || previous
			first := read(eligible)
			if eligible {
				f.send.Store(false)
				denied := read(false)
				f.send.Store(true)
				regranted := read(true)
				if denied[1] != first[1] || denied[2] != first[2] ||
					regranted[1] != first[1] || regranted[2] != first[2] {
					t.Fatal("Send renewal changed the retained owner or grant")
				}
			}
			if f.connects.Load() != 0 || f.pins.Load() != 0 {
				t.Fatal("a landing contacted the native delivery endpoint")
			}
		})
	}
}
