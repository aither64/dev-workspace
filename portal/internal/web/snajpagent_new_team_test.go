package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func managedFullTeamFixture(size int) teamruntime.Preset {
	id := "delegated"
	if size > 1 {
		id = fmt.Sprintf("delegated_%d", size)
	}
	preset := teamruntime.Preset{
		ID: id, Name: "Full team", Description: "Development", CatalogDigest: strings.Repeat("a", 64),
		TeamDigest: strings.Repeat("b", 64), LeadModel: "gpt-6", LeadEffort: "high", LeadInstructions: "Coordinate the work.",
		Roles: []string{"lead"},
	}
	add := func(address, role, behavior, purpose, access string) {
		preset.Roles = append(preset.Roles, address)
		preset.Members = append(preset.Members, teamruntime.MemberSpec{Address: address, Role: role, Behavior: behavior,
			Purpose: purpose, Access: access, Model: "gpt-6", Effort: "xhigh", Instructions: "Follow the assigned role."})
	}
	add("architect0", "architect", "designer", "design", "workspace_write")
	for i := 0; i < size; i++ {
		add(fmt.Sprintf("implementer%d", i), "implementer", "implementer", "implementation", "workspace_write")
	}
	add("reviewer0", "reviewer", "reviewer", "review", "read_only")
	return preset
}

func TestManagedFullTeamNewFreezesRolesAndReplaysExactCandidate(t *testing.T) {
	for _, size := range []int{1, 6} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			preset := managedFullTeamFixture(size)
			team, err := freezeSnajpagentNewTeam(preset, nil)
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := freezeSnajpagentNewTeam(preset, team)
			if err != nil || !reflect.DeepEqual(reopened, team) {
				t.Fatalf("same selection changed its slots: %v", err)
			}
			last, addID, found := reopened.member(fmt.Sprintf("implementer%d", size-1))
			if !found || last.Effort != "xhigh" || !validPreparationID(addID) {
				t.Fatalf("last implementer lost settings: %v %q %v", last, addID, found)
			}
			reviewer, _, found := reopened.member("reviewer0")
			if !found || reviewer.Access != "read_only" || reviewer.Instructions == "" {
				t.Fatalf("saved review policy changed: %+v", reviewer)
			}
			changed := preset
			changed.TeamDigest = strings.Repeat("c", 64)
			if _, err := freezeSnajpagentNewTeam(changed, team); !errors.Is(err, sessionlaunch.ErrConflict) {
				t.Fatalf("accepted changed catalog semantics: %v", err)
			}
		})
	}
}

func TestManagedFullTeamNewPreparationAndReceipt(t *testing.T) {
	team, err := freezeSnajpagentNewTeam(managedFullTeamFixture(2), nil)
	if err != nil {
		t.Fatal(err)
	}
	const prompt = "Review the existing workspace."
	source := snajpagentNewFixture()
	source.Snajpagent.IRCControlVersion = 2
	added := preparationInput{
		Backend: snajpagentNewBackend, Provider: "fixture-gateway",
		Date: "2026-12-11", CustomName: "example", RawPrompt: prompt, Attachments: []string{},
		Team: preparationValue{true, team.Preset.ID}, Catalog: preparationValue{true, team.Preset.CatalogDigest},
		Model: preparationValue{true, team.Preset.LeadModel}, Effort: preparationValue{true, team.Preset.LeadEffort},
	}
	build := func(input preparationInput, preset *snajpagentNewTeam) sessionPreparation {
		schema := managedNewInputVersion(input)
		snapshot := &preparationSnapshot{Input: input, Goal: prompt, ManagedTeam: preset}
		return sessionPreparation{
			Schema: schema, InputVersion: schema, Workspace: source.Workspace, Slug: source.Request.Slug, RequestID: source.Request.PreparationID,
			ReceiptID: source.ReceiptID, Epoch: source.DeletionHistorySHA256, Attempt: 1, State: "handed_off", Phase: "initializing",
			Base: input.CustomName, NamingOutcome: "custom", StartedAt: source.AcceptedAt, UpdatedAt: source.AcceptedAt,
			InputDigest: versionedPreparationDigest(input, schema), SnapshotDigest: preparationDigest(snapshot), Snapshot: snapshot,
			Managed: &managedNewReservation{WorkspaceName: source.WorkspaceName, Package: "/pkg", HostStateRoot: "/host",
				Profile: source.Request.Profile, Identity: source.Snajpagent, OperationID: source.Request.InitialInput.OperationID},
		}
	}
	full := build(added, team)
	if err := validatePreparation(full, source.Workspace); err != nil {
		t.Fatal(err)
	}
	soloInput := added
	soloInput.Team, soloInput.Catalog = preparationValue{}, preparationValue{}
	solo := build(soloInput, nil)
	solo.Managed.Identity.IRCControlVersion = 1
	if err := validatePreparation(solo, source.Workspace); err != nil {
		t.Fatal(err)
	}
	soloReceipt, fullReceipt := solo.managedReceipt(), full.managedReceipt()
	soloBytes, err := soloReceipt.encode()
	if err != nil || soloReceipt.Schema != snajpagentNewReceiptSchema || bytes.Contains(soloBytes, []byte(`"team"`)) {
		t.Fatalf("solo encoding changed: %s (%v)", soloBytes, err)
	}
	a, err := soloReceipt.managedCommitment()
	if err != nil {
		t.Fatal(err)
	}
	b, err := fullReceipt.managedCommitment()
	if err != nil || a != b || !reflect.DeepEqual(soloReceipt.Request.InitialInput, fullReceipt.Request.InitialInput) {
		t.Fatal("team selection changed the original native input")
	}
	data, err := fullReceipt.encode()
	if err != nil || fullReceipt.Schema != snajpagentTeamNewReceiptSchema {
		t.Fatalf("preset receipt missing: %v", err)
	}
	reopened, err := decodeSnajpagentCreationReceipt(data, source.WorkspaceName, source.Workspace, full.Slug)
	if err != nil || !reopened.sameRequest(fullReceipt) {
		t.Fatalf("retained receipt did not reopen: %v", err)
	}
	assertHolds := func(data []byte) {
		t.Helper()
		if _, err := decodeSnajpagentCreationReceipt(data, source.WorkspaceName, source.Workspace, full.Slug); err == nil {
			t.Errorf("accepted changed Full Team receipt")
		}
	}
	assertHolds(bytes.Replace(data, []byte(`"schema":9`), []byte(`"schema":6`), 1))
	assertHolds(bytes.Replace(data, []byte(`"addIds":`), []byte(`"unexpected":true,"addIds":`), 1))
	assertHolds(bytes.Replace(data, []byte(team.AddIDs[1]), []byte(team.AddIDs[0]), 1))
	for _, change := range []preparationInput{
		func() preparationInput { v := added; v.Catalog = preparationValue{}; return v }(),
		func() preparationInput { v := added; v.Catalog.Value = strings.Repeat("e", 64); return v }(),
		func() preparationInput { v := added; v.Model.Value = "substituted"; return v }(),
	} {
		if err := validatePreparation(build(change, team), source.Workspace); err == nil {
			t.Errorf("accepted changed catalog/model input: %+v", change)
		}
	}
	if data, err := json.Marshal(full); err != nil || len(data) > maxPreparationBytes {
		t.Fatalf("snapshot exceeded the retained bound: %v", err)
	}
}

func TestManagedFullTeamNewLeadUsesExactRoomAndContext(t *testing.T) {
	team, err := freezeSnajpagentNewTeam(managedFullTeamFixture(2), nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt := snajpagentNewFixture()
	receipt.Schema = snajpagentTeamNewReceiptSchema
	receipt.Request.Team = team
	receipt.Snajpagent.IRCControlVersion = 2
	spec := newSnajpagentLaunchSpec(receipt, snajpagentNewRuntime{installedWeb: true})
	worker := spec.Worker
	contextInstructions := func(packet string) string {
		t.Helper()
		var context struct {
			Instructions string `json:"instructions"`
		}
		if err := json.Unmarshal([]byte(packet), &context); err != nil {
			t.Fatal(err)
		}
		return context.Instructions
	}
	if !matchesSnajpagentNewTeamWorker(worker, team) || worker.ManagedNewV1 == "" ||
		worker.HostToolSHA256 != "" || !strings.Contains(worker.HostContext, "architect0") ||
		!strings.Contains(worker.HostContext, "implementer1") ||
		!strings.Contains(worker.HostContext, snajpagentContactLeadInstructions) ||
		!strings.Contains(contextInstructions(worker.HostContext), snajpagentFullRoomInstructions) {
		t.Fatal("held lead lacks its exact input proof and ordered role context")
	}
	memberInstructions := team.Preset.Members[0].Instructions
	memberPacket, memberDigest, err := team.memberContext(memberInstructions)
	if err != nil || strings.Contains(memberPacket, "peer_session") ||
		!strings.Contains(contextInstructions(memberPacket), snajpagentFullRoomInstructions) {
		t.Fatal("unexpected communication guidance in peer context")
	}
	old := *team
	previous, previousDigest, err := team.renderContext(team.Preset.LeadInstructions+"\n\n"+legacyContactLeadInstructions, true)
	if err != nil || !strings.Contains(worker.HostContext, "host_session_communication") || len(snajpagentContactLeadInstructions) > len(legacyContactLeadInstructions) {
		t.Fatal("missing portal guidance")
	}
	old.LeadContextSHA256 = previousDigest
	if packet, room, err := old.leadContext(); err != nil || !room || packet != previous {
		t.Fatal("previous room instructions changed")
	}
	oldLead, oldDigest, err := supervisor.TeamHostContext(team.Preset.LeadInstructions+"\n\n"+legacyContactLeadInstructions, team.addresses())
	if err != nil || oldDigest == team.LeadContextSHA256 {
		t.Fatal("fresh lead reused the older instructions")
	}
	old.LeadContextSHA256 = oldDigest
	receipt.Request.Team = &old
	oldWorker := newSnajpagentLaunchSpec(receipt, snajpagentNewRuntime{installedWeb: true}).Worker
	rawOldMember, oldMemberDigest, err := supervisor.TeamHostContext(memberInstructions, old.addresses())
	if err != nil {
		t.Fatal(err)
	}
	oldMember, digest, err := old.memberContext(memberInstructions)
	if err != nil || oldWorker.HostContext != oldLead || oldMember != rawOldMember ||
		digest != oldMemberDigest || memberDigest == oldMemberDigest ||
		!matchesSnajpagentNewTeamWorker(oldWorker, &old) || matchesSnajpagentNewTeamWorker(oldWorker, team) {
		t.Fatal("retained receipt did not select its exact old context for both seats")
	}
	old.LeadContextSHA256 = strings.Repeat("0", 64)
	if _, _, err := old.memberContext(memberInstructions); err == nil {
		t.Fatal("unknown lead digest admitted a member context")
	}
	receipt.Request.Team = team
	crossed := worker
	crossed.HostContext = strings.ReplaceAll(crossed.HostContext, "implementer1", "substituted")
	if matchesSnajpagentNewTeamWorker(crossed, team) || matchesSnajpagentNewTeamWorker(worker, nil) {
		t.Fatal("accepted substituted or legacy context")
	}
	config := providerconfig.Config{
		GatewayBaseURL: "http://127.0.0.1:8080/v1", GatewayKeyFile: "/keys/gateway",
		Primary: providerconfig.Selection{
			Profile: providerconfig.Gateway,
			Model:   providerconfig.Model{ID: receipt.Request.Model, Effort: receipt.Request.Effort},
		},
		GatewayExactTokenCountOff: true,
	}
	ini, err := prepareSnajpagentFullIRCConfig(config, "lead")
	if err != nil || !bytes.HasSuffix(ini, []byte("\n[irc]\nroom_name = #team\nmodel_nick = lead\noperator_nick = operator_lead\n")) {
		t.Fatalf("fixed lead IRC config: %v", err)
	}
	if _, err := prepareSnajpagentFullIRCConfig(config, strings.Repeat("x", 22)); err == nil {
		t.Fatal("accepted an address whose operator nickname exceeds capacity")
	}
	if _, err := snajpagentAcceptedProvider(config, receipt, nil); err == nil {
		t.Fatal("accepted Full Team without its exact saved configuration")
	}
	receipt.Snajpagent.ConfigDigest = planDigest(string(ini))
	accepted, err := snajpagentAcceptedProvider(config, receipt, nil)
	if err != nil || !bytes.Equal(accepted, ini) {
		t.Fatalf("retained Full Team config was not byte-equivalent: %v", err)
	}
}

func TestManagedFullTeamNewOccupancyRecognizesOnlySavedPrefix(t *testing.T) {
	team, err := freezeSnajpagentNewTeam(managedFullTeamFixture(2), nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt := snajpagentNewFixture()
	receipt.Request.Team = team
	binding := session.BackendBinding{
		Backend: snajpagentNewBackend, CreationReceiptID: receipt.ReceiptID, State: "ready",
		BackendContract: receipt.Snajpagent.BackendContract, SessionIncarnation: receipt.Snajpagent.SessionIncarnation,
	}
	binding.Conversations = append(binding.Conversations, session.BackendConversation{
		Address: "lead", Incarnation: receipt.Snajpagent.LeadIncarnation,
	})
	slot := creationSlot{managed: &receipt}
	if !slot.matchesBinding(binding) {
		t.Fatal("original lead binding was refused")
	}
	for i, member := range team.Preset.Members {
		binding.Conversations = append(binding.Conversations, session.BackendConversation{Address: member.Address})
		if !slot.matchesBinding(binding) {
			t.Fatalf("refused exact persisted Full team prefix ending at %d", i)
		}
	}
	binding.Conversations[1], binding.Conversations[2] = binding.Conversations[2], binding.Conversations[1]
	if slot.matchesBinding(binding) {
		t.Fatal("accepted a different startup order")
	}
	binding.Conversations[1], binding.Conversations[2] = binding.Conversations[2], binding.Conversations[1]
	receipt.Request.Team = nil
	if slot.matchesBinding(binding) {
		t.Fatal("accepted a Full team extension for a solo receipt")
	}
}

func TestManagedFullTeamNewChecksEveryGatewayPairWithOneDiscovery(t *testing.T) {
	workspace, profile := t.TempDir(), t.TempDir()
	bin := filepath.Join(profile, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(workspace, "calls")
	t.Setenv("SNAJP_TEST_MODEL_CALLS", calls)
	const inventory = `[{"model":"gpt-6","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"xhigh"}]}]`
	helper := "#!/bin/sh\n" +
		"test \"$*\" = 'provider models example fixture-gateway' || exit 1\n" +
		"printf 'discovery\\n' >> \"$SNAJP_TEST_MODEL_CALLS\"\n" +
		"printf '%s\\n' '" + inventory + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "workspace-host"), []byte(helper), 0700); err != nil {
		t.Fatal(err)
	}
	preset := managedFullTeamFixture(2)
	preset.Members[len(preset.Members)-1].Effort = "low"
	team, err := freezeSnajpagentNewTeam(preset, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := Server{config: Config{HostProfile: profile, Workspace: workspace, WorkspaceName: "example"}}
	request := snajpagentNewRequest{HostProvider: "fixture-gateway", Model: preset.LeadModel, Effort: preset.LeadEffort, Team: team}
	if err := s.readSnajpagentNewModelMembership(t.Context(), request); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("unsupported final role did not hold admission: %v", err)
	}
	request.Team.Preset.Members[len(preset.Members)-1].Effort = "xhigh"
	if err := s.readSnajpagentNewModelMembership(t.Context(), request); err != nil {
		t.Fatalf("supported team was refused: %v", err)
	}
	log, err := os.ReadFile(calls)
	if err != nil || string(log) != "discovery\ndiscovery\n" {
		t.Fatalf("one model query per admission: %q, %v", log, err)
	}
}

func fullFallbackTestMenu(config providerconfig.Config, provider string) providerconfig.LaunchMenu {
	menu := testSnajpagentSelectionMenu()
	menu.Initial = config.Primary
	gateway := &menu.Profiles[0]
	gateway.HostProvider, gateway.BaseURL, gateway.KeyFile = provider, config.GatewayBaseURL, config.GatewayKeyFile
	gateway.EndpointSHA256 = planDigest(gateway.BaseURL)
	gateway.Models = []providerconfig.LaunchModel{{ID: config.Primary.Model.ID, Efforts: []string{"high", "xhigh"}}}
	menu.Profiles[1].Models = []providerconfig.LaunchModel{{ID: "gpt-6-luna", Efforts: []string{"low"}}}
	menu.Fallback = &providerconfig.SubscriptionFallback{Model: providerconfig.Model{ID: "gpt-6-luna", Effort: "low"}, Daybreak: true}
	return menu
}

func TestManagedFullFallbackRendersExactRoleAndRetainsKeyOnly(t *testing.T) {
	receipt := snajpagentNewFixture()
	receipt.Snajpagent.IRCControlVersion = 2
	receipt.Request.HostProvider = "fixture-gateway"
	receipt.Request.Effort = "high"
	config := providerconfig.Config{
		GatewayBaseURL: "https://gateway.invalid/v1", GatewayKeyFile: "/keys/gateway",
		GatewayExactTokenCountOff: true,
		Primary: providerconfig.Selection{Profile: providerconfig.Gateway,
			Model: providerconfig.Model{ID: receipt.Request.Model, Effort: receipt.Request.Effort}},
	}
	menu := fullFallbackTestMenu(config, receipt.Request.HostProvider)
	original := menu.Clone()
	fixed, err := prepareSnajpagentFullIRCConfig(config, "lead")
	if err != nil {
		t.Fatal(err)
	}
	receipt.Snajpagent.ConfigDigest = planDigest(string(fixed))
	if ini, err := snajpagentAcceptedProvider(config, receipt, &menu); err != nil || !bytes.Equal(ini, fixed) {
		t.Fatalf("adding a menu changed the exact fixed owner: %v", err)
	}

	lead, err := prepareSnajpagentFullFallbackConfig(config, "lead", &menu)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Snajpagent.ConfigDigest = planDigest(string(lead))
	receipt.Snajpagent.NativeTeamFallback = true
	if ini, err := snajpagentAcceptedProvider(config, receipt, &menu); err != nil || !bytes.Equal(ini, lead) {
		t.Fatalf("could not reconstruct exact mixed lead: %v", err)
	}
	config.Primary.Model.Effort = "xhigh"
	peer, err := prepareSnajpagentFullFallbackConfig(config, "implementer0", &menu)
	if err != nil || !bytes.Contains(peer, []byte("reasoning_effort = xhigh\n")) ||
		!bytes.Contains(peer, []byte(`fallback_model = codex/"gpt-6-luna"/"low"`)) ||
		!bytes.Contains(peer, []byte("fallback_daybreak = true\n")) ||
		!bytes.HasSuffix(peer, []byte("model_nick = implementer0\noperator_nick = operator_implementer0\n")) ||
		bytes.Count(peer, []byte("exact_token_count = false\n")) != 2 || !reflect.DeepEqual(menu, original) {
		t.Fatalf("role-specific mixed config was not frozen correctly: %v", err)
	}
	config.Primary.Model.Effort = "low"
	if _, err := prepareSnajpagentFullFallbackConfig(config, "implementer0", &menu); err == nil {
		t.Fatal("an unlisted role model/effort was admitted")
	}
	config.Primary.Model.Effort = "high"
	if _, err := snajpagentAcceptedProvider(config, receipt, nil); err == nil {
		t.Fatal("mixed receipt fell back to the fixed gateway config")
	}
	menu.AuthorityRevision = strings.Repeat("c", 64)
	if _, err := snajpagentAcceptedProvider(config, receipt, &menu); err == nil {
		t.Fatal("mixed receipt accepted a replaced menu authority")
	}
}

func TestManagedOriginalEffortFallbackBindsLeadAndPeer(t *testing.T) {
	fixture := snajpagentNewFixture()
	fixture.Request.Effort = "high"
	config := providerconfig.Config{
		GatewayBaseURL: "https://gateway.invalid/v1", GatewayKeyFile: "/keys/gateway",
		GatewayExactTokenCountOff: true,
		Primary: providerconfig.Selection{Profile: providerconfig.Gateway,
			Model: providerconfig.Model{ID: fixture.Request.Model, Effort: "high"}},
	}
	legacy := fullFallbackTestMenu(config, "fixture-gateway")
	fresh := legacy.Clone()
	fresh.AuthorityRevision = planDigest("separate root fallback authority")
	fresh.FallbackOriginalEffort = true
	fresh.Fallback.Model = providerconfig.Model{ID: "gpt-6-sol"}
	fresh.Profiles[1].Models = append(fresh.Profiles[1].Models, providerconfig.LaunchModel{ID: "gpt-6-sol", Efforts: []string{"high", "xhigh"}})
	original := fresh.Clone()
	for _, test := range []struct{ address, effort string }{{"lead", "high"}, {"architect0", "xhigh"}} {
		worker := config
		worker.Primary.Model.Effort = test.effort
		ini, err := prepareSnajpagentFullRoleConfig(worker, test.address, snajpagentCreationIdentity{
			NativeTeamFallback: true, OriginalEffortFallback: true,
		}, &fresh)
		if err != nil || !bytes.Contains(ini, []byte(`fallback_model = codex/"gpt-6-sol"/"`+test.effort+`"`)) {
			t.Fatalf("%s did not get its original fallback effort: %v", test.address, err)
		}
	}
	fixture.Snajpagent.OriginalEffortFallback = true
	fixture.Request.Effort, config.Primary.Model.Effort = "xhigh", "xhigh"
	solo, err := prepareSnajpagentLeadConfig(config, fixture.Snajpagent, &fresh)
	if err != nil || !bytes.Contains(solo, []byte(`fallback_model = codex/"gpt-6-sol"/"xhigh"`)) || !reflect.DeepEqual(fresh, original) {
		t.Fatalf("manual Solo effort or immutable menu lost: %v", err)
	}
	fixture.Snajpagent.ConfigDigest = planDigest(string(solo))
	selected, err := snajpagentSelectableOrigin(&fresh, fixture)
	if err != nil || selected.Initial.Model.Effort != "xhigh" {
		t.Fatalf("original retained Solo launch resolution: %v", err)
	}
	if ini, err := snajpagentAcceptedProvider(selectableProviderConfig(selected), fixture, &selected); err != nil || !bytes.Equal(ini, solo) {
		t.Fatalf("retained Solo original config changed: %v", err)
	}
	if _, err := snajpagentAcceptedProvider(config, fixture, &legacy); err == nil {
		t.Fatal("fresh origin admitted the legacy fallback menu")
	}
	unsupported := fresh.Clone()
	unsupported.Profiles[1].Models[1].Efforts = []string{"high"}
	if _, err := prepareSnajpagentLeadConfig(config, fixture.Snajpagent, &unsupported); err == nil {
		t.Fatal("gateway xhigh silently downgraded to another fallback effort")
	}
}
