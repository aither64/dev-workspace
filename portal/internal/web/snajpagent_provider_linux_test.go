//go:build linux

package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func testSnajpagentSelectionMenu() providerconfig.LaunchMenu {
	profile := func(host string, native providerconfig.ProfileID, endpoint, protocol, model string) providerconfig.LaunchProfile {
		digest := sha256.Sum256([]byte(endpoint))
		return providerconfig.LaunchProfile{
			HostProvider: host, Label: host, Native: native, BaseURL: endpoint, Protocol: protocol,
			EndpointSHA256: hex.EncodeToString(digest[:]),
			Models:         []providerconfig.LaunchModel{{ID: model, Efforts: []string{"low", "high"}}},
		}
	}
	gateway := profile("approved-gateway", providerconfig.Gateway, "https://gateway.invalid/v1",
		providerconfig.ProtocolResponses, "gateway-model")
	gateway.KeyFile = "/run/credentials/gateway"
	return providerconfig.LaunchMenu{
		AuthorityRevision: strings.Repeat("a", 64),
		Initial: providerconfig.Selection{Profile: providerconfig.Gateway,
			Model: providerconfig.Model{ID: "gateway-model", Effort: "low"}},
		Profiles: []providerconfig.LaunchProfile{
			gateway,
			profile("openai", providerconfig.Subscription, "https://chatgpt.com/backend-api/codex",
				providerconfig.ProtocolCodex, "subscription-model"),
		},
	}
}

func TestSnajpagentSelectableLaunchMapsCurrentPrimaryForSend(t *testing.T) {
	menu := testSnajpagentSelectionMenu()
	prepared, err := providerconfig.PrepareSelectable(selectableProviderConfig(menu), menu.Clone())
	if err != nil {
		t.Fatal(err)
	}
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("1", 32), InstanceID: strings.Repeat("2", 32)}
	launch := &primaryselection.SelectionLaunch{
		Catalog: selectionCatalog(menu, owner, prepared.INI),
		Initial: sessionview.PrimarySettings{Provider: string(providerconfig.Gateway), Model: "gateway-model", Effort: "low"},
	}
	lead := &snajpagentHistoryLead{selectionLaunch: launch, selection: snajpagentFrontierSelection{
		HostProvider: "approved-gateway", Provider: string(providerconfig.Gateway), Model: "gateway-model", Effort: "low",
		ConfigDigest: strings.Repeat("b", 64), AuthorityRevision: launch.Catalog.AuthorityRevision,
		CatalogRevision: launch.Catalog.Revision, Selectable: true,
	}}
	revision := strings.Repeat("c", 64)
	state := sessionview.State{
		ManagedNewSelectV1: true, SettingsRevision: revision, ProtectedDirectRevision: revision,
		Provider: string(providerconfig.Subscription), Model: "subscription-model", Effort: "high",
	}
	selected, err := currentSnajpagentSelection(lead, state)
	if err != nil || selected.HostProvider != "openai" || selected.Provider != string(providerconfig.Subscription) ||
		selected.Model != "subscription-model" || selected.Effort != "high" || !validSnajpagentFrontierSelection(selected) {
		t.Fatalf("current selected Send projection = %+v, %v", selected, err)
	}
	state.ProtectedDirectRevision = ""
	if _, err := currentSnajpagentSelection(lead, state); err == nil {
		t.Fatal("Send accepted a valid selection without a guarded offer")
	}
	if _, err := currentSnajpagentSelection(lead, sessionview.State{
		ManagedNewSelectV1: true, SettingsRevision: revision, ProtectedDirectRevision: revision,
		Provider: string(providerconfig.Subscription), Model: "other", Effort: "high",
	}); err == nil {
		t.Fatal("accepted a native tuple outside the frozen launch menu")
	}
}

func TestSnajpagentFixedPrimarySelectionKeepsOriginalRoute(t *testing.T) {
	menu := testSnajpagentSelectionMenu()
	menu.Profiles[0].Models = append(menu.Profiles[0].Models, providerconfig.LaunchModel{
		ID: "subscription-model", Efforts: []string{"high"},
	})
	for _, profile := range []providerconfig.ProfileID{providerconfig.Gateway, providerconfig.Subscription} {
		t.Run(string(profile), func(t *testing.T) {
			original := menu.Clone()
			original.Initial.Profile = profile
			projected := teamPrimaryMenu(original, false)
			if len(projected.Profiles) != 1 || projected.Profiles[0].Native != profile ||
				len(original.Profiles[1].Models[0].Efforts) != 2 {
				t.Fatal("fixed settings changed the original menu or offered another profile")
			}
			model := projected.Profiles[0].Models[0].ID
			worker := supervisor.WorkerRequest{FixedPrimarySelection: true,
				NativeDirect: profile == providerconfig.Subscription, NativeTeamFallback: profile == providerconfig.Gateway}
			state := sessionview.State{ManagedNewOffV1: true, SettingsRevision: strings.Repeat("c", 64),
				Provider: string(profile), Model: model, Effort: "high"}
			lead := &snajpagentHistoryLead{
				selectionLaunch: &primaryselection.SelectionLaunch{Catalog: selectionCatalog(projected, ownerlaunch.Owner{}, nil)},
				selection:       snajpagentFrontierSelection{ConfigDigest: strings.Repeat("b", 64), NativeDirect: worker.NativeDirect},
			}
			lead.custody.Spec.Worker = worker
			current, err := currentSnajpagentSelection(lead, state)
			if err != nil || current.Selectable || current.Provider != string(profile) ||
				current.Model != model || current.Effort != "high" || !validSnajpagentFrontierSelection(current) ||
				!archiveProviderAt(state, worker, &projected, providerconfig.Model{}) {
				t.Fatalf("fixed selection not admitted on the original route: %+v, %v", current, err)
			}
			if worker.NativeDirect {
				state.Effort = "low"
			} else {
				state.Provider = string(providerconfig.Subscription)
			}
			if _, err := currentSnajpagentSelection(lead, state); err == nil ||
				archiveProviderAt(state, worker, &projected, providerconfig.Model{}) {
				t.Fatal("admitted a tuple outside the retained primary and private route intersection")
			}
		})
	}
}

func TestSnajpagentAcceptedProviderCommitsSelectableBytes(t *testing.T) {
	menu := testSnajpagentSelectionMenu()
	menu.Fallback = &providerconfig.SubscriptionFallback{
		Model: providerconfig.Model{ID: "subscription-model", Effort: "high"}, Daybreak: true,
	}
	config := selectableProviderConfig(menu)
	prepared, err := providerconfig.PrepareSelectable(config, menu.Clone())
	if err != nil {
		t.Fatal(err)
	}
	receipt := snajpagentCreationReceipt{Request: snajpagentNewRequest{
		HostProvider: menu.Profiles[0].HostProvider, Profile: menu.Initial.Profile,
		Model: menu.Initial.Model.ID, Effort: menu.Initial.Model.Effort,
	}, Snajpagent: snajpagentCreationIdentity{ConfigDigest: planDigest(string(prepared.INI))}}
	got, err := snajpagentAcceptedProvider(config, receipt, &menu)
	if err != nil || string(got) != string(prepared.INI) {
		t.Fatalf("selectable accepted bytes differ: %v", err)
	}
	if strings.Contains(string(got), "[model-alias ") ||
		strings.Count(string(got), "fallback_model = ") != 1 || strings.Count(string(got), "fallback_daybreak = true") != 1 {
		t.Fatal("selectable launch must use literal models and a single frozen fallback")
	}
	receipt.Snajpagent.IRCControlVersion = 1
	receipt.Snajpagent.LeadIncarnation = strings.Repeat("b", 64)
	ircINI := snajpagentTeamIRCConfig(prepared.INI, receipt.Snajpagent.LeadIncarnation)
	receipt.Snajpagent.ConfigDigest = planDigest(string(ircINI))
	if got, err := snajpagentAcceptedProvider(config, receipt, &menu); err != nil || string(got) != string(ircINI) {
		t.Fatalf("selectable IRC accepted bytes differ: %v", err)
	}
	receipt.Snajpagent.IRCControlVersion = 0
	if _, err := snajpagentAcceptedProvider(config, receipt, &menu); err == nil {
		t.Fatal("omitting the frozen IRC stanza matched the original digest")
	}
	receipt.Snajpagent.ConfigDigest = planDigest(string(prepared.INI))
	changed := menu.Clone()
	changed.Profiles[0].Models[0].Efforts = []string{"low"}
	if _, err := snajpagentAcceptedProvider(config, receipt, &changed); err == nil {
		t.Fatal("accepted changed selectable bytes under the original receipt")
	}
}

func TestSnajpagentProviderPOSTUsesRequestLocalPublisher(t *testing.T) {
	f := newProtectedHistoryFixture(t, false, false)
	menu := testSnajpagentSelectionMenu()
	history := *f.config.SnajpagentHistory
	protected := *history.protected
	protected.selectionMenu = &menu
	history.protected = &protected
	f.config.SnajpagentHistory = &history
	f.openMounted(t, func(ctx context.Context) error { return ctx.Err() }, func(ctx context.Context) error { return ctx.Err() })
	scope := f.mountedLanding(t)
	body := `{"operationId":"11111111-1111-4111-8111-111111111111","expectedRevision":"` +
		strings.Repeat("a", 64) + `","providerId":"approved-gateway"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		f.config.BaseURL+"/codex/conversations/"+f.audience.receipt.Slug+"/worker-provider", strings.NewReader(body))
	req.Header.Set("Origin", f.config.BaseURL)
	req.Header.Set(snajpagentConversationScopeHeader, scope)
	response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	f.server.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusServiceUnavailable ||
		!strings.Contains(response.Body.String(), `"code":"provider_unavailable"`) {
		t.Fatalf("provider POST did not reach the request-local publisher: %d %s", response.Code, response.Body)
	}
	if f.server.snajpagentHistory.provider == nil {
		t.Fatal("request-local provider handler was not installed")
	}
}

func TestSnajpagentTeamProviderFollowsCommittedSelection(t *testing.T) {
	menu := testSnajpagentSelectionMenu()
	menu.Profiles[0].Models = append(menu.Profiles[0].Models, providerconfig.LaunchModel{
		ID: "subscription-model", Efforts: []string{"high"},
	})
	prepared, err := providerconfig.PrepareSelectable(selectableProviderConfig(menu), menu)
	if err != nil {
		t.Fatal(err)
	}
	projected := teamPrimaryMenu(menu, true)
	if len(projected.Profiles) != 2 || len(projected.Profiles[1].Models[0].Efforts) != 1 ||
		projected.Profiles[1].Models[0].Efforts[0] != "high" || len(menu.Profiles[1].Models[0].Efforts) != 2 {
		t.Fatal("subscription projection must keep only common efforts without modifying the launch")
	}
	launch := &primaryselection.SelectionLaunch{Catalog: selectionCatalog(projected, ownerlaunch.Owner{}, prepared.INI)}
	for _, direct := range []bool{false, true} {
		worker := supervisor.WorkerRequest{Member: "lead", FixedPrimarySelection: true,
			NativeDirect: direct, PrimaryDaybreak: direct, NativeTeamFallback: !direct, ConfigDigest: launch.Catalog.Revision}
		lead := &snajpagentHistoryLead{selectionLaunch: launch, publicLaunchConfig: prepared.INI,
			selection: snajpagentFrontierSelection{ConfigDigest: worker.ConfigDigest, NativeDirect: direct, PrimaryDaybreak: direct}}
		lead.custody.Spec.Worker = worker
		lead.receipt.Request.Profile = providerconfig.Gateway
		lead.receipt.Request.HostProvider = menu.Profiles[0].HostProvider
		state := sessionview.State{ManagedNewOffV1: true, SettingsRevision: strings.Repeat("c", 64),
			Provider: string(providerconfig.Subscription), Model: "subscription-model", Effort: "high"}
		selected, err := currentSnajpagentSelection(lead, state)
		if err != nil || !selected.NativeDirect || selected.PrimaryDaybreak != direct ||
			selected.HostProvider != "openai" || !validSnajpagentFrontierSelection(selected) ||
			!archiveProviderAt(state, worker, &projected, providerconfig.Model{}) {
			t.Fatalf("subscription: %+v %v", selected, err)
		}
		if !direct {
			saved := savedSnajpagentComposerSelection(selected)
			if lead.publicSteerSelection(saved) || admittedTeamDirect(lead.custody, selected) {
				t.Fatal("unmarked gateway exposed subscription")
			}
			lead.publicTeamProvider = true
			if !lead.publicSteerSelection(saved) {
				t.Fatal("lost verified subscription Steer")
			}
			saved.Effort = "low"
			if lead.publicSteerSelection(saved) {
				t.Fatal("accepted effort absent from gateway")
			}
		}
		state.Provider, state.Model, state.Effort = string(providerconfig.Gateway), "gateway-model", "low"
		selected, err = currentSnajpagentSelection(lead, state)
		if err != nil || selected.NativeDirect || selected.PrimaryDaybreak ||
			selected.HostProvider != menu.Profiles[0].HostProvider || !validSnajpagentFrontierSelection(selected) ||
			!archiveProviderAt(state, worker, &projected, providerconfig.Model{}) {
			t.Fatalf("gateway: %+v %v", selected, err)
		}
	}
}
