//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestManagedNewDirectProviderCommitsRoleAndConsent(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	input.Provider, input.Model.Value = "openai", "gpt-6-luna"
	request := snajpagentNewRequest{HostProvider: input.Provider, Profile: providerconfig.Subscription,
		Model: input.Model.Value, Effort: input.Effort.Value}
	installed, config, _ := installedWorkerFixture(t, s, request)
	installed.GatewayTurns, installed.ManagedSessionV1 = GatewayTurnsWrite, true
	allow := func(ctx context.Context) error { return ctx.Err() }
	installed.CheckTeam, installed.CheckNativeDirect, installed.CheckDirectProviderMenu = allow, allow, allow
	s.config.SnajpagentNew = installed
	s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}

	preset := managedFullTeamFixture(4)
	preset.LeadModel = "gpt-6.2-sol"
	for i := range preset.Members {
		preset.Members[i].Model = preset.LeadModel
	}
	preset.Members[0].Model = "gpt-6.3-astra"
	team, err := freezeSnajpagentNewTeam(preset, nil)
	if err != nil {
		t.Fatal(err)
	}
	gateway := fullFallbackTestMenu(config, installed.GatewayProvider)
	gateway.Initial.Profile = providerconfig.Gateway
	gateway.Initial.Model = providerconfig.Model{ID: preset.LeadModel, Effort: "high"}
	gateway.Profiles[0].Models = []providerconfig.LaunchModel{
		{ID: preset.LeadModel, Efforts: []string{"high", "xhigh"}},
		{ID: "gpt-6.3-astra", Efforts: []string{"xhigh"}},
	}
	direct := gateway.Clone()
	direct.Initial, direct.Fallback = config.Primary, nil
	direct.Profiles[1].Models = append(direct.Profiles[1].Models, direct.Profiles[0].Models...)
	installed.SelectionMenu, installed.DirectSelectionMenu = &gateway, &direct
	runtime.SelectionMenu = &direct
	var offer struct {
		DefaultProvider string                        `json:"defaultProvider"`
		Providers       []snajpagentNewProviderOption `json:"providers"`
	}
	if err := json.Unmarshal([]byte(s.snajpagentNewProviderOptions(t.Context(), installed.GatewayProvider)), &offer); err != nil ||
		offer.DefaultProvider != installed.GatewayProvider || len(offer.Providers) != 2 ||
		offer.Providers[0].Daybreak || !offer.Providers[1].Daybreak || offer.Providers[1].ID != "openai" ||
		offer.Providers[1].DefaultModel != "gpt-6-luna" || offer.Providers[1].DefaultEffort != "low" {
		t.Fatalf("direct New projection changed the default or consent: %v", err)
	}
	for _, tc := range []struct {
		name      string
		team      *snajpagentNewTeam
		daybreak  bool
		authority bool
		marker    bool
		fixed     bool
		badRole   bool
	}{
		{name: "Solo ordinary", authority: true, marker: true},
		{name: "Solo with Daybreak", daybreak: true, authority: true, marker: true},
		{name: "Full ordinary", team: team, authority: true, marker: true},
		{name: "Full with Daybreak", team: team, daybreak: true, authority: true, marker: true},
		{name: "qualified Full", team: team, daybreak: true, authority: true, marker: true, fixed: true},
		{name: "qualified package keeps Solo fixed", authority: true, marker: true, fixed: true},
		{name: "withdrawn companion", marker: true},
		{name: "missing marker", authority: true},
		{name: "missing private gateway role", team: team, daybreak: true, authority: true, marker: true, badRole: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installed.CheckNativeDirect, installed.CheckDirectProviderMenu = nil, nil
			installed.CheckFixedPrimarySelection = func(ctx context.Context, app string) (bool, error) {
				if app != runtime.AppStorePath {
					t.Fatal("looked up the qualification for another writer")
				}
				return tc.fixed, ctx.Err()
			}
			if tc.marker {
				installed.CheckNativeDirect = allow
			}
			if tc.authority {
				installed.CheckDirectProviderMenu = allow
			}
			menu := direct.Clone()
			installed.DirectSelectionMenu = &menu
			selected := input
			selected.Daybreak = tc.daybreak
			if tc.team != nil {
				selected.Team, selected.Catalog = preparationValue{true, preset.ID}, preparationValue{true, preset.CatalogDigest}
				selected.Model.Value, selected.Effort.Value = preset.LeadModel, preset.LeadEffort
			}
			if tc.badRole {
				menu.Profiles[0].Models = menu.Profiles[0].Models[:1]
			}
			version := managedNewInputVersion(selected)
			now := time.Now().UTC().Format(time.RFC3339Nano)
			record := sessionPreparation{
				Schema: version, InputVersion: version, Workspace: s.config.Workspace, RequestID: managedTestRequestID,
				InputDigest: versionedPreparationDigest(selected, version), Attempt: 1, State: "running", Phase: "reserving",
				StartedAt: now, UpdatedAt: now, Base: selected.CustomName, NamingOutcome: "custom",
				Slug: selected.Date + "-" + selected.CustomName, Epoch: strings.Repeat("a", 64),
				Snapshot: &preparationSnapshot{Input: selected, Goal: strings.TrimSpace(selected.RawPrompt), ManagedTeam: tc.team},
				Managed:  &managedNewReservation{WorkspaceName: s.config.WorkspaceName, Package: runtime.AppStorePath, HostStateRoot: runtime.HostStateRoot},
			}
			config, err := s.freezeManagedPreparation(t.Context(), &record, runtime.Provider)
			if !tc.marker || !tc.authority || tc.badRole {
				if !errors.Is(err, sessionlaunch.ErrHeld) || record.ReceiptID != "" {
					t.Fatalf("unsupported selection obtained a reservation: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			runtime.installedWeb = true
			receipt := record.managedReceipt()
			ini, err := s.installedSnajpagentProviderConfig(receipt)
			if err != nil || !bytes.Contains(ini, []byte("\nprovider = codex\nmodel = "+selected.Model.Value+"\n")) ||
				bytes.Contains(ini, []byte("fallback_model")) || bytes.Contains(ini, []byte("fallback_daybreak")) ||
				bytes.Contains(ini, []byte("primary_daybreak = true")) != tc.daybreak ||
				bytes.Index(ini, []byte("[provider codex-lb]")) < 0 ||
				bytes.Index(ini, []byte("[provider codex-lb]")) >= bytes.Index(ini, []byte("[provider codex]")) {
				t.Fatalf("direct render did not bind the exact selection: %v", err)
			}
			spec := newSnajpagentLaunchSpec(receipt, runtime)
			worker := spec.Worker
			if !worker.NativeDirect || worker.NativeTeamFallback || worker.AllowPrimarySelection || worker.PrimaryDaybreak != tc.daybreak ||
				worker.FixedPrimarySelection != (tc.team != nil && tc.fixed) ||
				worker.ConfigDigest != planDigest(string(ini)) || !s.installedSnajpagentNeedsEnrollment(receipt) {
				t.Fatal("unexpected direct launch projection")
			}
			lead := sessionlaunch.LeadCustody{Spec: spec}
			if worker.FixedPrimarySelection {
				projected, frozen, err := s.snajpagentFixedPrimaryMenu(t.Context(), lead, receipt)
				if err != nil || len(projected.Profiles) != 1 || projected.Profiles[0].Native != providerconfig.Subscription ||
					!bytes.Equal(frozen, ini) {
					t.Fatalf("fixed selection did not bind the accepted direct configuration: %v", err)
				}
				unmarked := receipt
				unmarked.Snajpagent.FixedPrimarySelection = false
				if _, _, err := s.snajpagentFixedPrimaryMenu(t.Context(), lead, unmarked); err == nil {
					t.Fatal("an installed marker retroactively qualified a retained receipt")
				}
			}
			data, err := receipt.encode()
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := decodeSnajpagentCreationReceipt(data, receipt.WorkspaceName, receipt.Workspace, record.Slug)
			if err != nil || newSnajpagentLaunchSpec(reopened, runtime).Worker != worker {
				t.Fatalf("saved direct receipt changed the launch: %v", err)
			}
			record.Snapshot.Input.Daybreak = !tc.daybreak
			record.InputDigest = versionedPreparationDigest(record.Snapshot.Input, record.InputVersion)
			record.SnapshotDigest = preparationDigest(record.Snapshot)
			if err := validateManagedNewPreparation(record); err == nil {
				t.Fatal("changed Daybreak consent passed receipt verification")
			}
			for _, invalid := range []string{"false", "null", "1"} {
				changed := bytes.Replace(data, []byte(`"nativeDirect":true`), []byte(`"nativeDirect":`+invalid), 1)
				if _, err := decodeSnajpagentCreationReceipt(changed, receipt.WorkspaceName, receipt.Workspace, record.Slug); err == nil {
					t.Fatalf("accepted noncanonical provider flag %s", invalid)
				}
			}
			// Installing the roles authority must not change Send, reopen,
			// or the worker INI for a receipt accepted on the old authority.
			expanded := menu.Clone()
			expanded.AuthorityRevision = strings.Repeat("e", 64)
			for i := range expanded.Profiles {
				expanded.Profiles[i].Models = append(expanded.Profiles[i].Models, providerconfig.LaunchModel{ID: "gpt-6.1-sol", Efforts: []string{"high", "xhigh"}})
			}
			installed.DirectRoleMenu = &expanded
			installed.CheckDirectRoleMenu = allow
			if err := s.checkSnajpagentFixedProvider(t.Context(), &snajpagentHistoryLead{custody: lead, receipt: reopened}); err != nil {
				t.Fatalf("retained Send held after adding a role menu: %v", err)
			}
			if retained, err := s.installedSnajpagentProviderConfig(reopened); err != nil || !bytes.Equal(retained, ini) {
				t.Fatalf("retained direct launch changed: %v", err)
			}
			saved, exact, err := retainedDirectLaunch(config, reopened, &expanded, ini)
			if err != nil || !bytes.Equal(exact, ini) || saved.AuthorityRevision != menu.AuthorityRevision ||
				snajpagentProfileAllowsModel(saved.Profiles[1], "gpt-6.1-sol", "high") {
				t.Fatalf("changed offers affected an existing Direct owner: %v", err)
			}
			if _, _, err := retainedDirectLaunch(config, reopened, &expanded, append(bytes.Clone(ini), 'x')); err == nil {
				t.Fatal("accepted a different worker configuration")
			}
			changed := expanded.Clone()
			changed.Profiles[0].KeyFile = "/run/other/gateway"
			if _, _, err := retainedDirectLaunch(config, reopened, &changed, ini); err == nil {
				t.Fatal("accepted a different gateway credential source")
			}
			reads := 0
			installed.ReadDirectProvider = func() (*providerconfig.LaunchMenu, error) {
				reads++
				return &expanded, nil
			}
			installed.CheckDirectProviderMenu = func(context.Context) error { return sessionlaunch.ErrHeld }
			if installed.checkSelectionMenu(t.Context(), reopened.Snajpagent) == nil ||
				s.checkSnajpagentFixedProvider(t.Context(), &snajpagentHistoryLead{custody: lead, receipt: reopened}) != nil {
				t.Fatal("changed offers must hold fresh admission only")
			}
			if reads != 1 {
				t.Fatalf("provider checks per Send = %d, want one", reads)
			}
			expanded.Profiles[0].KeyFile = changed.Profiles[0].KeyFile
			if installed.checkRunningProvider(t.Context(), reopened.Snajpagent) == nil || reads != 2 {
				t.Fatal("provider source change did not invalidate live admission")
			}
			installed.ReadDirectProvider = func() (*providerconfig.LaunchMenu, error) { return nil, sessionlaunch.ErrHeld }
			if installed.checkRunningProvider(t.Context(), reopened.Snajpagent) == nil {
				t.Fatal("withdrawn Direct access was ignored")
			}
			installed.ReadDirectProvider, installed.CheckDirectProviderMenu = nil, allow
			// This fixture has no host App Server. Direct admission must use
			// its frozen menu and the exact local pin, with the catalog left
			// to the native runtime.
			pin := &SnajpagentEnrollmentPin{Directory: sessionview.ManagedAuthDirectory{Inode: 42},
				Sample: func(context.Context) (EnrollmentState, error) { return EnrollmentValid, nil }, Recheck: allow}
			observed, err := s.authorizeInstalledSnajpagentProviderWithPin(t.Context(), receipt, allow, pin)
			if err != nil || config != observed {
				t.Fatalf("direct preflight used another provider: %v", err)
			}
			pin.Recheck = func(context.Context) error { return sessionlaunch.ErrHeld }
			if _, err := s.authorizeInstalledSnajpagentProviderWithPin(t.Context(), receipt, allow, pin); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("replacement enrollment directory passed admission: %v", err)
			}
			menu.AuthorityRevision = strings.Repeat("d", 64)
			if _, err := s.installedSnajpagentProviderConfig(receipt); !errors.Is(err, sessionlaunch.ErrConflict) {
				t.Fatalf("changed authority matched the original direct INI: %v", err)
			}
		})
	}
}

func TestManagedNewDirectWorkspaceModels(t *testing.T) {
	config := providerconfig.Config{GatewayBaseURL: "https://gateway.invalid/v1", GatewayKeyFile: "/keys/gateway",
		GatewayExactTokenCountOff: true, Primary: providerconfig.Selection{Profile: providerconfig.Gateway, Model: providerconfig.Model{ID: "first", Effort: "high"}}}
	gateway := fullFallbackTestMenu(config, "gateway")
	gateway.FallbackOriginalEffort = true
	gateway.Fallback.Model.Effort = ""
	gateway.Profiles[1].Models[0].Efforts = []string{"low", "high", "xhigh"}
	direct := gateway.Clone()
	direct.Fallback, direct.FallbackOriginalEffort = nil, false
	direct.Initial = providerconfig.Selection{Profile: providerconfig.Subscription, Model: providerconfig.Model{ID: "gpt-6-luna", Effort: "low"}}
	direct.Profiles[1].Models = append(direct.Profiles[1].Models, direct.Profiles[0].Models...)
	offers := direct.Clone()
	offers.Initial = gateway.Initial
	offers.AuthorityRevision = planDigest("current")
	for i := range offers.Profiles {
		offers.Profiles[i].Models = append(offers.Profiles[i].Models, providerconfig.LaunchModel{ID: "second", Efforts: []string{"low", "medium", "high", "xhigh", "max", "ultra"}})
	}
	installed := &SnajpagentNewServices{OriginalEffortFallbackMenu: &gateway, DirectSelectionMenu: &direct, ManagedSessionV1: true,
		WorkspaceModels: []*providerconfig.LaunchMenu{&offers}, CheckOriginalEffortFallbackMenu: func(context.Context) error { return nil }}
	for _, id := range []snajpagentCreationIdentity{
		{OriginalEffortFallback: true, NativeTeamFallback: true, IRCControlVersion: 2},
		{OriginalEffortFallback: true},
		{NativeDirect: true, IRCControlVersion: 2},
	} {
		r := snajpagentNewFixture()
		r.Snajpagent = id
		current := installed.providerMenu(id)
		base := installed.baseMenu(id)
		if current == nil || current.Validate() != nil || current.Initial != base.Initial || current.FallbackOriginalEffort != base.FallbackOriginalEffort {
			t.Fatal("original settings lost")
		}
		if !snajpagentProfileAllowsModel(current.Profiles[0], "second", "ultra") || snajpagentProfileAllowsModel(base.Profiles[0], "second", "ultra") {
			t.Fatal("offers leaked to an old launch")
		}
		for _, menu := range []*providerconfig.LaunchMenu{base, current} {
			cfg := config
			if id.NativeDirect {
				cfg.Primary.Profile = providerconfig.Subscription
			}
			r.Request.Profile, r.Request.Model, r.Request.Effort = cfg.Primary.Profile, cfg.Primary.Model.ID, cfg.Primary.Model.Effort
			ini, err := prepareSnajpagentLeadConfig(cfg, id, menu)
			if err != nil {
				t.Fatal(err)
			}
			r.Snajpagent.ConfigDigest = planDigest(string(ini))
			selected := installed.receiptMenu(r)
			if selected == nil || selected.AuthorityRevision != menu.AuthorityRevision {
				t.Fatal("reopened a launch with a different model list")
			}
			next := offers.Clone()
			next.AuthorityRevision = planDigest("next")
			next.Profiles[0].Models[0].Efforts = append(next.Profiles[0].Models[0].Efforts, "other")
			installed.WorkspaceModels = []*providerconfig.LaunchMenu{&next, &offers}
			if again := installed.receiptMenu(r); again == nil || again.AuthorityRevision != menu.AuthorityRevision || installed.providerMenu(id).AuthorityRevision != next.AuthorityRevision {
				t.Fatal("retained choices lost or offered for a new worker")
			}
			if id.NativeTeamFallback {
				next.Profiles[1].Models = next.Profiles[1].Models[1:]
				if next.Validate() != nil || installed.providerMenu(id) != nil || installed.receiptMenu(r) == nil {
					t.Fatal("expected only the retained list to cover the gateway fallback")
				}
				server := retainedFullComposerFixture(t).server
				services := server.config.SnajpagentNew
				services.CheckNativeTeam = context.Context.Err
				server.config.EnableInternalSnajpagentCreation = true
				server.config.snajpagentWebNew = nil
				server.composeInstalledSnajpagentWebNew()
				services.OriginalEffortFallbackMenu = &gateway
				services.CheckOriginalEffortFallbackMenu = context.Context.Err
				services.WorkspaceModels = installed.WorkspaceModels
				services.CheckWorkspaceModels = context.Context.Err
				if !server.snajpagentNewTeamRouteAvailable(t.Context(), r.Snajpagent) ||
					server.snajpagentNewTeamRouteAvailable(t.Context(), id) {
					t.Fatal("a new list without the gateway fallback must block only new starts")
				}
				services.CheckOriginalEffortFallbackMenu = nil
				if server.snajpagentNewTeamRouteAvailable(t.Context(), r.Snajpagent) {
					t.Fatal("retained list bypassed the original provider check")
				}
			}
			if id.NativeDirect {
				next.Profiles[1].Models = next.Profiles[1].Models[1:]
				installed.GatewayProvider = "gateway"
				installed.CheckNativeDirect, installed.CheckDirectProviderMenu = installed.CheckOriginalEffortFallbackMenu, installed.CheckOriginalEffortFallbackMenu
				if installed.providerMenu(id) != nil || installed.checkSelectionMenu(t.Context(), r.Snajpagent) != nil || installed.receiptMenu(r) == nil {
					t.Fatal("a new list without the Direct default blocked recovery")
				}
			}
			installed.WorkspaceModels = installed.WorkspaceModels[1:]
			if _, err := snajpagentAcceptedProvider(cfg, r, selected); err != nil {
				t.Fatal(err)
			}
		}
	}
	id := snajpagentCreationIdentity{OriginalEffortFallback: true}
	if installed.checkSelectionMenu(t.Context(), id) == nil {
		t.Fatal("new admission ignored withdrawn offers")
	}
	installed.CheckWorkspaceModels = func(context.Context) error { return nil }
	if err := installed.checkSelectionMenu(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	worker := supervisor.WorkerRequest{AllowPrimarySelection: true, ConfigDigest: planDigest("launch")}
	choice := snajpagentFrontierSelection{Selectable: true, ConfigDigest: worker.ConfigDigest, CatalogRevision: worker.ConfigDigest,
		AuthorityRevision: offers.AuthorityRevision, HostProvider: "openai", Provider: string(providerconfig.Subscription), Model: "second", Effort: "ultra"}
	if !installed.selectableSubscription(worker, choice) {
		t.Fatal("subscription Send rejected after an admitted change")
	}
	choice.CatalogRevision = planDigest("unrelated")
	if installed.selectableSubscription(worker, choice) {
		t.Fatal("another launch authorized Send")
	}
	choice.CatalogRevision = worker.ConfigDigest
	choice.AuthorityRevision = gateway.AuthorityRevision
	if installed.selectableSubscription(worker, choice) {
		t.Fatal("subscription model from a different menu authorized Send")
	}
	offers.Profiles[0].KeyFile = "/keys/other"
	if installed.providerMenu(id) != nil {
		t.Fatal("model offers changed a credential source")
	}
}
