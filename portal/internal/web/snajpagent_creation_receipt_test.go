package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func snajpagentNewFixture() snajpagentCreationReceipt {
	input := snajpagentInitialInput{
		BrowserID: "44444444-4444-4444-8444-444444444444", OperationID: strings.Repeat("a", 32),
		Text:          "Review the existing workspace.\nKeep this input exact.",
		AttachmentIDs: []string{"55555555-5555-4555-8555-555555555555", "66666666-6666-4666-8666-666666666666"},
		WireSHA256:    planDigest("rendered initial wire with claimed attachments"),
	}
	input.PayloadDigest = input.digest()
	return snajpagentCreationReceipt{
		Schema: 6, WorkspaceName: "example", Workspace: "/workspace", ReceiptID: strings.Repeat("a", 64),
		DeletionHistorySHA256: strings.Repeat("b", 64), AcceptedAt: "2026-12-11T12:00:00Z",
		Request: snajpagentNewRequest{
			Kind: "new", Backend: "snajpagent", Slug: "2026-12-11-example",
			PreparationID: "77777777-7777-4777-8777-777777777777", PreparationDigest: strings.Repeat("c", 64),
			Sensitive: true, Profile: "codex-lb", Model: "gpt-6", Effort: "high", InitialInput: input,
		},
		Snajpagent: snajpagentCreationIdentity{
			BackendContract: 1, SessionIncarnation: strings.Repeat("d", 64), LeadIncarnation: strings.Repeat("e", 64),
			HostInstanceID: "11111111-1111-4111-8111-111111111111", HostRequestID: "22222222-2222-4222-8222-222222222222",
			WorkerRequestID: "33333333-3333-4333-8333-333333333333", ConfigDigest: strings.Repeat("f", 64),
		},
	}
}

func snajpagentForkFixture() snajpagentCreationReceipt {
	receipt := snajpagentNewFixture()
	seed := ownerlaunch.ForkSeed{
		Child: strings.Repeat("1", 32), Source: strings.Repeat("2", 32),
		Watermark: ownerlaunch.ForkWatermark{Sequence: 42, End: 8192, SHA256: strings.Repeat("3", 64)},
		Operation: strings.Repeat("4", 32), User: "inherited user", Assistant: "inherited assistant",
	}
	receipt.Schema = snajpagentForkReceiptSchema
	receipt.Request = snajpagentNewRequest{
		Kind: "fork", Backend: snajpagentNewBackend, Slug: "2026-12-11-fork", Sensitive: true,
		HostProvider: "fixture-gateway", Profile: "codex-lb", Model: "gpt-6", Effort: "high",
		Fork: &snajpagentForkRequest{
			SourceSlug: "2026-12-11-source", SourceReceiptID: strings.Repeat("5", 64),
			SourceDeletionHistorySHA256: strings.Repeat("6", 64), SourceSessionIncarnation: strings.Repeat("7", 64),
			SourceLeadIncarnation: strings.Repeat("8", 64), SourceConfigDigest: strings.Repeat("9", 64),
			SourceOwner: ownerlaunch.Owner{SessionID: seed.Source, InstanceID: strings.Repeat("a", 32), PID: 123,
				StartTicks: 456, BootID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"},
			SnapshotSHA256: history.ForkSnapshotSHA256(seed.User, seed.Assistant), Seed: seed,
		},
	}
	return receipt
}

func TestSnajpagentForkReceiptRoundTripHasNoInitialInput(t *testing.T) {
	receipt := snajpagentForkFixture()
	data, err := receipt.encode()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("initialInput")) || bytes.Contains(data, []byte("preparationId")) {
		t.Fatalf("Fork receipt retained New input fields: %s", data)
	}
	decoded, err := decodeSnajpagentCreationReceipt(data, receipt.WorkspaceName, receipt.Workspace, receipt.Request.Slug)
	if err != nil || !reflect.DeepEqual(decoded, receipt) || !receipt.sameRequest(decoded) {
		t.Fatalf("Fork receipt round trip = %+v, %v", decoded, err)
	}
	for _, mutate := range []func(*snajpagentCreationReceipt){
		func(r *snajpagentCreationReceipt) { r.Request.Fork.Seed.Assistant = "changed" },
		func(r *snajpagentCreationReceipt) { r.Request.Fork.SourceOwner.InstanceID = "" },
		func(r *snajpagentCreationReceipt) { r.Request.Fork.SourceDeletionHistorySHA256 = "" },
		func(r *snajpagentCreationReceipt) { r.Request.AutomaticGoal = true },
		func(r *snajpagentCreationReceipt) { r.Schema = snajpagentNewReceiptSchema },
	} {
		changed := snajpagentForkFixture()
		mutate(&changed)
		if _, err := changed.encode(); err == nil {
			t.Fatal("invalid Fork receipt encoded")
		}
	}
}

func TestSnajpagentForkReceiptUsesAcceptedIRCParent(t *testing.T) {
	s, _, parent, spec := snajpagentTextCompositionFixture(t)
	parent.Request.HostProvider = "fixture-gateway"
	catalog := codexproviders.Catalog{Providers: []codexproviders.Provider{{
		ID: parent.Request.HostProvider, Kind: "codex-lb", BaseURL: "https://gateway.invalid/v1", TokenFile: "/run/fixture/gateway",
	}}}
	s.config.SnajpagentNew = &SnajpagentNewServices{
		GatewayProvider: parent.Request.HostProvider, GatewayTurns: GatewayTurnsWrite, ManagedSessionV1: true,
		readProviderCatalog: func() (codexproviders.Catalog, error) { return catalog, nil },
	}
	config, err := s.installedSnajpagentSelection(parent.Request)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := providerconfig.Prepare(config)
	if err != nil {
		t.Fatal(err)
	}
	parent.Snajpagent.IRCControlVersion = 1
	parent.Snajpagent.ConfigDigest = planDigest(string(snajpagentTeamIRCConfig(prepared.INI, parent.Snajpagent.LeadIncarnation)))
	spec.Worker.ConfigDigest, spec.Worker.IRCControl = parent.Snajpagent.ConfigDigest, true
	seed := snajpagentForkFixture().Request.Fork.Seed
	owner := newSnajpagentCompositionPeer().owner
	source := snajpagentForkSource{
		scope: s.snajpagentHistoryScope(parent.Request.Slug), receipt: parent,
		custody: sessionlaunch.LeadCustody{Spec: spec, Owner: owner},
		snapshot: history.ForkSnapshot{
			User: seed.User, Assistant: seed.Assistant, SHA256: history.ForkSnapshotSHA256(seed.User, seed.Assistant),
			Watermark: history.Watermark{Sequence: seed.Watermark.Sequence, End: seed.Watermark.End, SHA256: seed.Watermark.SHA256},
		},
	}
	if _, err := parent.encode(); err != nil {
		t.Fatalf("invalid qualified parent fixture: %v", err)
	}
	form := snajpagentForkForm{Name: "child", CreationDate: "2026-12-11", Sensitive: true}
	child, childConfig, err := s.newSnajpagentForkReceipt(t.Context(), source, form)
	if err != nil {
		t.Fatalf("Fork from exact IRC-qualified parent held: %v", err)
	}
	wire, err := snajpagentAcceptedProvider(childConfig, child, nil)
	if err != nil || !bytes.Equal(wire, prepared.INI) || child.Snajpagent.IRCControlVersion != 0 ||
		child.Request.Fork.SourceConfigDigest != parent.Snajpagent.ConfigDigest ||
		child.Request.Fork.Seed.Source != owner.SessionID || child.Request.Fork.SnapshotSHA256 != source.snapshot.SHA256 {
		t.Fatalf("Fork lost its source or used the parent config for its child: %v", err)
	}
	fixed, err := providerconfig.PrepareFixedGateway(config)
	if err != nil {
		t.Fatal(err)
	}
	fixedDigest := planDigest(string(snajpagentTeamIRCConfig(fixed, parent.Snajpagent.LeadIncarnation)))
	fixedSource := source
	fixedSource.receipt.Snajpagent.ConfigDigest, fixedSource.custody.Spec.Worker.ConfigDigest = fixedDigest, fixedDigest
	child, childConfig, err = s.newSnajpagentForkReceipt(t.Context(), fixedSource, form)
	if err != nil {
		t.Fatalf("Fork from gateway-only IRC parent held: %v", err)
	}
	wire, err = snajpagentAcceptedProvider(childConfig, child, nil)
	if err != nil || !bytes.Equal(wire, prepared.INI) || child.Snajpagent.IRCControlVersion != 0 ||
		child.Request.Fork.SourceConfigDigest != fixedDigest {
		t.Fatalf("gateway-only parent changed the Fork child or lost its source commitment: %v", err)
	}
	for _, change := range []struct {
		name string
		edit func(*snajpagentForkSource)
	}{
		{"wrong held worker digest", func(source *snajpagentForkSource) {
			source.custody.Spec.Worker.ConfigDigest = planDigest(string(prepared.INI))
		}},
		{"wrong original receipt digest", func(source *snajpagentForkSource) {
			source.receipt.Snajpagent.ConfigDigest = planDigest(string(prepared.INI))
		}},
		{"different valid IRC worker digest", func(source *snajpagentForkSource) {
			source.custody.Spec.Worker.ConfigDigest = fixedDigest
		}},
		{"parent suffix omitted from both proofs", func(source *snajpagentForkSource) {
			source.receipt.Snajpagent.ConfigDigest = planDigest(string(prepared.INI))
			source.custody.Spec.Worker.ConfigDigest = source.receipt.Snajpagent.ConfigDigest
		}},
		{"installed provider changed", func(source *snajpagentForkSource) {
			catalog.Providers[0].BaseURL = "https://different.invalid/v1"
		}},
	} {
		t.Run(change.name, func(t *testing.T) {
			candidate := source
			change.edit(&candidate)
			if _, _, err := s.newSnajpagentForkReceipt(t.Context(), candidate, form); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("unproved parent config passed: %v", err)
			}
		})
	}
}

func TestSnajpagentForkHoldsSelectableParentBeforeGrant(t *testing.T) {
	peer := newSnajpagentCompositionPeer()
	peer.selectable = true
	f := newPrivateProtectedPagingFixtureWithPeer(t, "", peer)
	f.mountedLanding(t)
	f.server.snajpagentHistory.services.protected.admitForkTransfer = func(context.Context, SnajpagentReceiptScope, sessionlaunch.LeadCustody, snajpagentFrontierSelection) error {
		t.Error("selectable parent reached the Fork grant")
		return sessionlaunch.ErrHeld
	}
	if _, release, err := f.server.captureSnajpagentFork(t.Context(), f.grant, nil, false); release != nil || !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("selectable parent was not held before capture: %v", err)
	}
}

func TestSnajpagentGoalBearingForkReceiptPreservesQualifiedSeed(t *testing.T) {
	receipt := snajpagentForkFixture()
	receipt.Snajpagent.GoalPolicyV1 = true
	goals, err := ownerlaunch.NewForkGoals([]ownerlaunch.ForkGoal{{
		ID: strings.Repeat("d", 32), Status: "paused", Revision: 1, Objective: "Review the verified exchange",
	}})
	if err != nil {
		t.Fatal(err)
	}
	receipt.Request.Fork.Seed.GoalSetRevision = 1
	receipt.Request.Fork.Seed.Goals = goals
	data, err := receipt.encode()
	if err != nil {
		t.Fatal(err)
	}
	decode := func(raw []byte) (snajpagentCreationReceipt, error) {
		return decodeSnajpagentCreationReceipt(raw, receipt.WorkspaceName, receipt.Workspace, receipt.Request.Slug)
	}
	if decoded, err := decode(data); err != nil || !reflect.DeepEqual(decoded, receipt) {
		t.Fatalf("qualified goal seed did not round trip: %v", err)
	}
	for _, invalid := range [][]byte{
		bytes.Replace(data, []byte(`"goalPolicyV1":true`), []byte(`"goalPolicyV1":null`), 1),
		bytes.Replace(data, []byte(`"goal_set_revision":1,`), nil, 1),
		bytes.Replace(data, []byte(`,"goalPolicyV1":true`), nil, 1),
	} {
		if _, err := decode(invalid); bytes.Equal(data, invalid) || err == nil {
			t.Fatal("incomplete qualified goal seed was accepted")
		}
	}
}

func snajpagentPlanFixture() snajpagentCreationReceipt {
	receipt := snajpagentNewFixture()
	fork := snajpagentForkFixture().Request.Fork
	plan := snajpagentPlanRequest{
		SourceSlug: fork.SourceSlug, SourceReceiptID: fork.SourceReceiptID, SourceReceiptSHA256: strings.Repeat("3", 64),
		SourceDeletionHistorySHA256: fork.SourceDeletionHistorySHA256, SourceSessionIncarnation: fork.SourceSessionIncarnation,
		SourceLeadIncarnation: fork.SourceLeadIncarnation, SourceOwner: fork.SourceOwner, SourceSensitive: true,
		SourceSelection: snajpagentFrontierSelection{
			HostProvider: "fixture-gateway", Provider: "codex-lb", Model: "gpt-6", Effort: "high", ConfigDigest: fork.SourceConfigDigest,
		},
		Selector: strings.Repeat("1", 64), Watermark: fork.Seed.Watermark,
		TurnID: strings.Repeat("b", 32), ResponseID: strings.Repeat("c", 32), ItemID: strings.Repeat("d", 32),
		RowID: strings.Repeat("c", 32) + "/2", Text: " Keep the exact answer.\n\n",
	}
	plan.TextSHA256 = planDigest(plan.Text)
	receipt.Schema, receipt.Request.Kind, receipt.Request.Plan = snajpagentPlanReceiptSchema, "plan", &plan
	input := &receipt.Request.InitialInput
	input.Text, input.AttachmentIDs = planCreationGoal(plan.SourceSlug, plan.Text), []string{}
	input.PayloadDigest, input.WireSHA256 = input.digest(), planDigest(input.Text)
	return receipt
}

func TestSnajpagentPlanReceiptReopensWithoutSource(t *testing.T) {
	server := newTestServer(t)
	receipt := snajpagentPlanFixture()
	server.config.WorkspaceName = receipt.WorkspaceName
	receipt.Workspace = server.config.Workspace
	data, err := receipt.encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(server.creationDirectory(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(server.creationPath(receipt.Request.Slug), data, 0600); err != nil {
		t.Fatal(err)
	}
	slot, err := server.readCreationSlot(receipt.Request.Slug)
	if err != nil || slot.managed == nil || !receipt.sameRequest(*slot.managed) || !bytes.Equal(slot.raw, data) {
		t.Fatalf("plan slot did not reopen: %v", err)
	}
	commitment, err := slot.managed.managedCommitment()
	input := receipt.Request.InitialInput
	if err != nil || commitment != planDigest(input.OperationID+input.WireSHA256) {
		t.Fatalf("plan input commitment = %q, %v", commitment, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if validateCreationReceiptShape(fields) == nil {
		t.Fatal("ordinary receipt reader accepted the managed plan")
	}
}

func TestSnajpagentPlanReceiptRejectsOtherIntent(t *testing.T) {
	for _, mutate := range []func(*snajpagentCreationReceipt){
		func(r *snajpagentCreationReceipt) { r.Schema = snajpagentNewReceiptSchema },
		func(r *snajpagentCreationReceipt) { r.Request.Fork = snajpagentForkFixture().Request.Fork },
		func(r *snajpagentCreationReceipt) { r.Request.Plan = nil },
		func(r *snajpagentCreationReceipt) { r.Request.Sensitive = false },
		func(r *snajpagentCreationReceipt) { r.Request.InitialInput.WireSHA256 = planDigest("different wire") },
		func(r *snajpagentCreationReceipt) { r.Request.Plan.Text = strings.TrimSpace(r.Request.Plan.Text) },
		func(r *snajpagentCreationReceipt) { r.Request.Plan.RowID = strings.Repeat("a", 32) + "/2" },
	} {
		receipt := snajpagentPlanFixture()
		mutate(&receipt)
		if _, err := receipt.encode(); err == nil {
			t.Fatal("a different or partial Plan intent encoded")
		}
	}
	receipt := snajpagentPlanFixture()
	data, err := receipt.encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, mutated := range [][]byte{
		bytes.Replace(data, []byte(`"sourceSensitive":true`), []byte(`"sourceSensitive":null`), 1),
		bytes.Replace(data, []byte(`"Selectable":false`), []byte(`"Selectable":false,"unchecked":false`), 1),
	} {
		if bytes.Equal(data, mutated) {
			t.Fatal("fixture did not mutate")
		}
		if _, err := decodeSnajpagentCreationReceipt(mutated, receipt.WorkspaceName, receipt.Workspace, receipt.Request.Slug); err == nil {
			t.Fatal("malformed Plan source decoded")
		}
	}
}

func TestSnajpagentPlanPreparationFreezesOriginalTextAndInitialInput(t *testing.T) {
	receipt := snajpagentPlanFixture()
	plan := receipt.Request.Plan
	// The CLI keeps non-ASCII trailing whitespace. Only its strip boundary
	// applies to the destination text, and the original answer is unchanged.
	plan.Text = "Use the same full text.\u00a0"
	plan.TextSHA256 = planDigest(plan.Text)
	goal := planCreationGoal(plan.SourceSlug, plan.Text)
	input := preparationInput{
		Backend: snajpagentNewBackend, Sensitive: true, Plan: plan, RawPrompt: goal,
		CustomName: "example", Date: "2026-12-11", Provider: "fixture-gateway",
		Attachments: []string{},
		Model:       preparationValue{Present: true, Value: "gpt-6"}, Effort: preparationValue{Present: true, Value: "high"},
	}
	if wire, ok := managedNewInput(input); !ok || wire != goal {
		t.Fatal("derived plan input changed at preparation")
	}
	managed := managedNewReservation{
		WorkspaceName: receipt.WorkspaceName, Profile: receipt.Request.Profile, Identity: receipt.Snajpagent,
		OperationID: receipt.Request.InitialInput.OperationID,
	}
	record := sessionPreparation{
		Workspace: receipt.Workspace, Slug: receipt.Request.Slug, RequestID: receipt.Request.PreparationID,
		ReceiptID: receipt.ReceiptID, StartedAt: receipt.AcceptedAt, Epoch: receipt.DeletionHistorySHA256,
		Managed: &managed, Snapshot: &preparationSnapshot{Input: input, Goal: goal},
	}
	record.SnapshotDigest = preparationDigest(record.Snapshot)
	prepared := record.managedReceipt()
	if err := prepared.validate(record.Managed.WorkspaceName, record.Workspace, record.Slug); err != nil {
		t.Fatal(err)
	}
	if prepared.Schema != snajpagentPlanReceiptSchema || prepared.Request.Plan.Text != plan.Text ||
		prepared.Request.InitialInput.Text != goal || prepared.Request.InitialInput.WireSHA256 != planDigest(goal) {
		t.Fatal("preparation lost original source or derived input")
	}
	changed := input
	changed.RawPrompt += " altered"
	if _, ok := managedNewInput(changed); ok {
		t.Fatal("plan preparation accepted changed destination text")
	}
}

func TestSnajpagentForkIntentReopensOnlyExactSource(t *testing.T) {
	prior := snajpagentForkFixture()
	fork := prior.Request.Fork
	source := snajpagentForkSource{
		scope: SnajpagentReceiptScope{Slug: fork.SourceSlug}, receipt: snajpagentCreationReceipt{
			ReceiptID: fork.SourceReceiptID, DeletionHistorySHA256: fork.SourceDeletionHistorySHA256,
			Snajpagent: snajpagentCreationIdentity{SessionIncarnation: fork.SourceSessionIncarnation,
				LeadIncarnation: fork.SourceLeadIncarnation},
		},
		custody: sessionlaunch.LeadCustody{Owner: fork.SourceOwner,
			Spec: sessionlaunch.Spec{Worker: supervisor.WorkerRequest{ConfigDigest: fork.SourceConfigDigest}}},
		snapshot: history.ForkSnapshot{
			Conversation: agentbackend.ConversationRef{NativeID: fork.Seed.Source},
			Watermark: history.Watermark{Sequence: fork.Seed.Watermark.Sequence, End: fork.Seed.Watermark.End,
				SHA256: fork.Seed.Watermark.SHA256},
			User: fork.Seed.User, Assistant: fork.Seed.Assistant, SHA256: fork.SnapshotSHA256,
		},
	}
	candidate := prior
	candidate.ReceiptID = strings.Repeat("c", 64)
	candidate.Snajpagent.SessionIncarnation = strings.Repeat("d", 64)
	candidate.Request.Fork = new(snajpagentForkRequest)
	*candidate.Request.Fork = *fork
	candidate.Request.Fork.Seed.Child = strings.Repeat("e", 32)
	candidate.Request.Fork.Seed.Operation = strings.Repeat("f", 32)
	if !sameSnajpagentForkIntent(prior, candidate, source) {
		t.Fatal("exact passive retry did not retain the first Fork operation")
	}
	source.snapshot.SHA256 = strings.Repeat("0", 64)
	if sameSnajpagentForkIntent(prior, candidate, source) {
		t.Fatal("changed source snapshot reopened the retained Fork")
	}
}

func TestSnajpagentNewReceiptRoundTripAndLegacyRefusal(t *testing.T) {
	receipt := snajpagentNewFixture()
	data, err := receipt.encode()
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := decodeSnajpagentCreationReceipt(data, receipt.WorkspaceName, receipt.Workspace, receipt.Request.Slug)
	if err != nil || !receipt.sameRequest(replayed) || !reflect.DeepEqual(receipt, replayed) {
		t.Fatalf("receipt did not decode as accepted: %v", err)
	}
	again, err := replayed.encode()
	if err != nil || !bytes.Equal(data, again) {
		t.Fatalf("receipt encoding did not preserve the accepted record: %v", err)
	}
	var legacyRaw map[string]json.RawMessage
	if err := json.Unmarshal(data, &legacyRaw); err != nil {
		t.Fatal(err)
	}
	if err := validateCreationReceiptShape(legacyRaw); err == nil {
		t.Fatal("legacy creation reader accepted schema 6")
	}
	store := newTestServer(t)
	path := store.creationPath(receipt.Request.Slug)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.requireCodexSessionBackend(receipt.Request.Slug); !errors.Is(err, agentbackend.ErrUnsupportedBinding) {
		t.Fatalf("legacy Codex guard did not hold accepted New: %v", err)
	}
	for _, scope := range [][3]string{
		{"other", receipt.Workspace, receipt.Request.Slug},
		{receipt.WorkspaceName, "/other", receipt.Request.Slug},
		{receipt.WorkspaceName, receipt.Workspace, "another"},
	} {
		if _, err := decodeSnajpagentCreationReceipt(data, scope[0], scope[1], scope[2]); err == nil {
			t.Fatalf("accepted a different destination: %#v", scope)
		}
	}
}

func TestSnajpagentNewReceiptRejectsPartialOrForeignEvidence(t *testing.T) {
	receipt := snajpagentNewFixture()
	data, err := receipt.encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, from, to string
	}{
		{"unknown-schema", `"schema":6`, `"schema":7`},
		{"duplicate-schema", `"schema":6`, `"schema":6,"schema":6`},
		{"codex", `"backend":"snajpagent"`, `"backend":"codex"`},
		{"plan", `"kind":"new"`, `"kind":"plan"`},
		{"fork-provenance", `"kind":"new"`, `"kind":"new","source":"another"`},
		{"missing-goal-preference", `"automaticGoal":false,`, ""},
		{"null-goal-preference", `"automaticGoal":false`, `"automaticGoal":null`},
		{"case-alias", `"automaticGoal":false`, `"AutomaticGoal":false`},
		{"contract", `"backendContract":1`, `"backendContract":1.0`},
		{"native-id-in-receipt", `"backendContract":1`, `"backendContract":1,"nativeId":"unproved"`},
		{"browser-id", receipt.Request.InitialInput.BrowserID, strings.Repeat("b", 32)},
		{"native-id", `"operationId":"` + receipt.Request.InitialInput.OperationID + `"`, `"operationId":"` + receipt.Request.InitialInput.BrowserID + `"`},
		{"payload-digest", receipt.Request.InitialInput.PayloadDigest, strings.Repeat("0", 64)},
		{"wire-digest", receipt.Request.InitialInput.WireSHA256, "unproved"},
		{"unknown-profile", `"profile":"codex-lb"`, `"profile":"default"`},
		{"default-effort", `"effort":"high"`, `"effort":"default"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := bytes.Replace(data, []byte(tc.from), []byte(tc.to), 1)
			if bytes.Equal(data, mutated) {
				t.Fatal("fixture did not mutate")
			}
			if _, err := decodeSnajpagentCreationReceipt(mutated, receipt.WorkspaceName, receipt.Workspace, receipt.Request.Slug); err == nil {
				t.Fatal("invalid receipt decoded")
			}
		})
	}
}

func TestSnajpagentNewReceiptReplayPinsFrozenSelections(t *testing.T) {
	original := snajpagentNewFixture()
	same := snajpagentNewFixture()
	same.AcceptedAt = "2026-12-11T12:10:00Z"
	if !original.sameRequest(same) {
		t.Fatal("progress time changed accepted intent")
	}
	for _, change := range []func(*snajpagentCreationReceipt){
		func(r *snajpagentCreationReceipt) { r.Request.AutomaticGoal = true },
		func(r *snajpagentCreationReceipt) { r.Request.BrowserNotificationsEnabled = new(bool) },
		func(r *snajpagentCreationReceipt) { r.Request.Profile = "codex" },
		func(r *snajpagentCreationReceipt) { r.Request.Effort = "medium" },
		func(r *snajpagentCreationReceipt) { r.Snajpagent.WorkerRequestID = r.Snajpagent.HostRequestID },
		func(r *snajpagentCreationReceipt) { r.Request.InitialInput.OperationID = strings.Repeat("7", 32) },
		func(r *snajpagentCreationReceipt) { r.Request.InitialInput.WireSHA256 = planDigest("different wire") },
		func(r *snajpagentCreationReceipt) {
			input := &r.Request.InitialInput
			input.AttachmentIDs[0], input.AttachmentIDs[1] = input.AttachmentIDs[1], input.AttachmentIDs[0]
			input.PayloadDigest = input.digest()
		},
	} {
		other := snajpagentNewFixture()
		change(&other)
		if original.sameRequest(other) {
			t.Fatal("same request ID silently accepted changed immutable input")
		}
	}
}

func TestSnajpagentNewReceiptMatchesExactBoundInput(t *testing.T) {
	t.Run("New", func(t *testing.T) { testSnajpagentReceiptMatchesExactBoundInput(t, snajpagentNewFixture()) })
	t.Run("Plan", func(t *testing.T) { testSnajpagentReceiptMatchesExactBoundInput(t, snajpagentPlanFixture()) })
}

func testSnajpagentReceiptMatchesExactBoundInput(t *testing.T, receipt snajpagentCreationReceipt) {
	t.Helper()
	native, generation := strings.Repeat("1", 32), strings.Repeat("2", 32)
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: receipt.Workspace, Slug: receipt.Request.Slug, Incarnation: receipt.Snajpagent.SessionIncarnation},
		Backend: "snajpagent", Member: "lead", Incarnation: receipt.Snajpagent.LeadIncarnation, NativeID: native,
	}
	binding := session.BackendBinding{
		Schema: 1, Backend: "snajpagent", BackendContract: 1, Workspace: ref.Session.Workspace,
		Slug: ref.Session.Slug, SessionIncarnation: ref.Session.Incarnation, CreationReceiptID: receipt.ReceiptID,
		Revision: 2, State: "creating",
		Conversations: []session.BackendConversation{{Address: "lead", Incarnation: ref.Incarnation, State: "creating", NativeID: native}},
	}
	target := agentbackend.ExecutionHandle{Conversation: ref, Generation: generation}
	input := receipt.Request.InitialInput
	exact := snajpagentInitialInputObservation{Target: target, BrowserID: input.BrowserID, OperationID: input.OperationID,
		PayloadDigest: input.PayloadDigest, WireSHA256: input.WireSHA256}
	if !receipt.matchesInitialInput(binding, target, exact) {
		t.Fatal("proved lead could not join the accepted input before readiness")
	}
	for _, change := range []func(*snajpagentInitialInputObservation){
		func(o *snajpagentInitialInputObservation) { o.Target.Generation = strings.Repeat("3", 32) },
		func(o *snajpagentInitialInputObservation) { o.Target.Conversation.NativeID = strings.Repeat("4", 32) },
		func(o *snajpagentInitialInputObservation) { o.Target.Conversation.Session.Slug = "other" },
		func(o *snajpagentInitialInputObservation) {
			o.Target.Conversation.Incarnation = strings.Repeat("5", 64)
		},
		func(o *snajpagentInitialInputObservation) { o.BrowserID = "" },
		func(o *snajpagentInitialInputObservation) { o.OperationID = strings.Repeat("6", 32) },
		func(o *snajpagentInitialInputObservation) { o.PayloadDigest = strings.Repeat("7", 64) },
		func(o *snajpagentInitialInputObservation) { o.WireSHA256 = planDigest("wrong rendered input") },
	} {
		other := exact
		change(&other)
		if receipt.matchesInitialInput(binding, target, other) {
			t.Fatal("initial input matched different native or browser evidence")
		}
	}
	binding.Revision, binding.State, binding.Conversations[0].State = 3, "ready", "ready"
	if !receipt.matchesInitialInput(binding, target, exact) {
		t.Fatal("ready publication lost the exact admission join")
	}
	binding.CreationReceiptID = strings.Repeat("8", 64)
	if receipt.matchesInitialInput(binding, target, exact) {
		t.Fatal("joined a binding from a different receipt")
	}
}
