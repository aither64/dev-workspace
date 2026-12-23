package web

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func snajpagentCompositionFixture(t *testing.T) (*Server, snajpagentPreparedNew, snajpagentCreationReceipt, sessionlaunch.Spec) {
	t.Helper()
	s := newTestServer(t)
	s.config.EnableInternalSnajpagentCreation = true
	s.config.WorkspaceName = "example"
	s.config.TransitionLock = filepath.Join(t.TempDir(), "transition.lock")
	if err := os.WriteFile(s.config.TransitionLock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	s.config.CheckWorkspaceRegistration = func(_ context.Context, name, root string) error {
		if name != s.config.WorkspaceName || root != s.config.Workspace {
			t.Fatal("registry check used a different target")
		}
		return nil
	}
	selected, err := filepath.EvalSymlinks(s.config.HostProfile)
	if err != nil {
		t.Fatal(err)
	}
	s.config.PackageRoot = selected
	s.config.CodexSocket = filepath.Join(filepath.Dir(s.config.AuthorityDir), "codex.sock")
	s.config.RegistrationMarker = filepath.Join(filepath.Dir(s.config.CodexSocket), "registration.json")
	metadata := filepath.Join(selected, "share/dev-workspace/package.json")
	if err := os.MkdirAll(filepath.Dir(metadata), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metadata, []byte(`{"schema":1,"activationEnvironmentAliases":[],"routerSocket":"/run/test-router.sock","userNamespace":"dev-workspaces","agent_teams":{"managed":false}}`), 0600); err != nil {
		t.Fatal(err)
	}
	receipt := snajpagentNewFixture()
	receipt.Workspace = s.config.Workspace
	r, ids := &receipt.Request, receipt.Snajpagent
	receipt.DeletionHistorySHA256, err = session.CompletedRemovalHistory(receipt.Workspace, r.Slug, s.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	wire := "rendered initial wire with claimed attachments"
	snapshot := &preparationSnapshot{Goal: wire, Input: preparationInput{
		Backend: r.Backend, RawPrompt: r.InitialInput.Text, Date: "2026-12-11", CustomName: "example",
		Sensitive: r.Sensitive, Provider: string(r.Profile), Attachments: slices.Clone(r.InitialInput.AttachmentIDs),
		UploadScope: "88888888-8888-4888-8888-888888888888",
		Model:       preparationValue{Present: true, Value: r.Model}, Effort: preparationValue{Present: true, Value: r.Effort},
	}}
	r.PreparationDigest = preparationDigest(snapshot)
	prepared := snajpagentPreparedNew{Wire: wire, Preparation: sessionPreparation{
		Workspace: receipt.Workspace, RequestID: r.PreparationID, ReceiptID: receipt.ReceiptID, Slug: r.Slug,
		Epoch: receipt.DeletionHistorySHA256, State: "running", Phase: "reserving", InputVersion: 1,
		InputDigest: versionedPreparationDigest(snapshot.Input, 1), Snapshot: snapshot, SnapshotDigest: r.PreparationDigest,
	}}
	instance := filepath.Join(t.TempDir(), "instances", ids.HostInstanceID)
	spec := sessionlaunch.Spec{
		Descriptor: supervisor.Descriptor{Schema: 1, Workspace: receipt.Workspace, Slug: r.Slug, Incarnation: ids.SessionIncarnation,
			BindingRevision: 1, InstanceID: ids.HostInstanceID, RequestID: ids.HostRequestID, AppStorePath: "/nix/store/" + strings.Repeat("x", 32) + "-fixture"},
		Worker: supervisor.WorkerRequest{ID: ids.WorkerRequestID, Member: "lead", Action: supervisor.WorkerStart,
			WorkingDirectory: filepath.Join(receipt.Workspace, "work", r.Slug), Name: r.Slug, ConfigDigest: ids.ConfigDigest},
		ReceiptID: receipt.ReceiptID, LeadIncarnation: ids.LeadIncarnation, InitialOperationID: r.InitialInput.OperationID,
		InstanceDirectory: instance, PackageRoot: filepath.Join(instance, "requests", ids.HostRequestID, "package-root"), WorkspaceUID: 1000,
	}
	return s, prepared, receipt, spec
}

func snajpagentTextCompositionFixture(t *testing.T) (*Server, snajpagentPreparedNew, snajpagentCreationReceipt, sessionlaunch.Spec) {
	t.Helper()
	s, prepared, receipt, spec := snajpagentCompositionFixture(t)
	input := &receipt.Request.InitialInput
	input.AttachmentIDs = []string{}
	prepared.Wire = input.Text
	input.WireSHA256 = planDigest(prepared.Wire)
	input.PayloadDigest = input.digest()
	preparation := &prepared.Preparation
	preparation.Snapshot.Input.Attachments = []string{}
	preparation.Snapshot.Input.UploadScope = ""
	preparation.Snapshot.Goal = prepared.Wire
	preparation.InputDigest = versionedPreparationDigest(preparation.Snapshot.Input, preparation.InputVersion)
	preparation.SnapshotDigest = preparationDigest(preparation.Snapshot)
	receipt.Request.PreparationDigest = preparation.SnapshotDigest
	return s, prepared, receipt, spec
}

func TestSnajpagentCandidateAcceptanceAndColdLoad(t *testing.T) {
	ctx := context.Background()
	s, prepared, receipt, _ := snajpagentCompositionFixture(t)
	slug := receipt.Request.Slug
	accepted, err := s.acceptSnajpagentCreation(ctx, prepared, receipt)
	if err != nil || !reflect.DeepEqual(accepted, receipt) {
		t.Fatalf("accept: %v", err)
	}
	prior, data, err := s.readSnajpagentCreationReceipt(slug)
	if err != nil || !reflect.DeepEqual(prior, accepted) {
		t.Fatalf("read accepted receipt: %v", err)
	}
	path := s.creationPath(slug)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	receipt.AcceptedAt = "2026-12-12T12:00:00Z"
	replay, err := s.acceptSnajpagentCreation(ctx, prepared, receipt)
	if err != nil || !reflect.DeepEqual(replay, accepted) {
		t.Fatalf("replay did not preserve original accepted timestamp: %v", err)
	}
	receipt.Snajpagent.WorkerRequestID = receipt.Snajpagent.HostRequestID
	if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); !errors.Is(err, sessionlaunch.ErrConflict) {
		t.Fatalf("mismatched New replay: %v", err)
	}
	if err := s.publishSnajpagentCreationReceipt(receipt); !errors.Is(err, os.ErrExist) {
		t.Fatalf("first publication replaced an existing receipt: %v", err)
	}
	// Legacy preparers cannot hand the same accepted fields to a different
	// backend. Recompute the fixture digests to isolate this assertion.
	legacy := *prepared.Preparation.Snapshot
	legacy.Input.Backend = ""
	prepared.Preparation.Snapshot = &legacy
	prepared.Preparation.SnapshotDigest = preparationDigest(&legacy)
	prepared.Preparation.InputDigest = versionedPreparationDigest(legacy.Input, prepared.Preparation.InputVersion)
	receipt.Request.PreparationDigest = prepared.Preparation.SnapshotDigest
	if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); !errors.Is(err, sessionlaunch.ErrConflict) {
		t.Fatalf("reinterpreted a legacy preparation: %v", err)
	}

	config := s.config
	s.Close()
	config.EnableInternalSnajpagentCreation = false
	if ordinary, err := New(config); err == nil {
		ordinary.Close()
		t.Fatal("disabled startup accepted a schema-6 receipt")
	}
	config.EnableInternalSnajpagentCreation = true
	restarted, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	again, afterData, err := restarted.readSnajpagentCreationReceipt(slug)
	if err != nil || !reflect.DeepEqual(again, accepted) || !bytes.Equal(data, afterData) {
		t.Fatalf("cold startup changed accepted state: %v", err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("receipt was overwritten: %v", err)
	}
	bindings := session.BackendBindingStore{Root: config.UserStateRoot, Workspace: config.Workspace}
	if _, err := bindings.LoadRetained(slug); !errors.Is(err, agentbackend.ErrNotBound) {
		t.Fatalf("startup replayed effects: %v", err)
	}
	if len(restarted.creations) != 0 {
		t.Fatal("queued schema 6 in the legacy startup collection")
	}
}

func TestSnajpagentCandidateContinuationHoldsUntilExactInput(t *testing.T) {
	s, prepared, receipt, spec := snajpagentCompositionFixture(t)
	ctx := context.Background()
	if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); err != nil {
		t.Fatal(err)
	}
	peer := newSnajpagentCompositionPeer()
	check := s.config.CheckWorkspaceRegistration
	stale := errors.New("workspace was unregistered")
	s.config.CheckWorkspaceRegistration = func(context.Context, string, string) error { return stale }
	if _, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer); !errors.Is(err, stale) || peer.prepared != 0 {
		t.Fatalf("stale registration reached the host: %v", err)
	}
	s.config.CheckWorkspaceRegistration = check
	changed := spec
	changed.Worker.ConfigDigest = strings.Repeat("1", 64)
	if _, err := s.continueSnajpagentCreation(ctx, receipt, changed, peer, peer); !errors.Is(err, sessionlaunch.ErrConflict) || peer.prepared != 0 {
		t.Fatalf("changed accepted config reached the host: %v", err)
	}
	result, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer)
	if err != nil || result.Binding.State != "creating" || result.Binding.Revision != 2 || result.Lead != peer.owner ||
		peer.started != 1 || peer.workersStarted != 1 {
		t.Fatalf("launch did not retain the exact lead: %+v, %v", result.Binding, err)
	}
	config := s.config
	s.Close()
	s, err = New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	receipt, _, err = s.readSnajpagentCreationReceipt(receipt.Request.Slug)
	if err != nil {
		t.Fatal(err)
	}
	input := receipt.Request.InitialInput
	for _, change := range []struct {
		name string
		edit func(*snajpagentObservedInput)
	}{
		{"unknown", func(o *snajpagentObservedInput) { o.Native.Status = sessionview.Unknown }},
		{"wrong-event", func(o *snajpagentObservedInput) { o.Native.Event = "steering_added" }},
		{"different-wire", func(o *snajpagentObservedInput) { o.Observation.WireSHA256 = planDigest("unrendered prompt") }},
		{"different-browser-id", func(o *snajpagentObservedInput) { o.Observation.BrowserID = "" }},
		{"different-native-id", func(o *snajpagentObservedInput) { o.Native.RequestID = strings.Repeat("b", 32) }},
		{"different-owner", func(o *snajpagentObservedInput) { o.Owner.StartTicks++ }},
	} {
		t.Run(change.name, func(t *testing.T) {
			result, err := s.publishSnajpagentCreationReady(ctx, receipt, spec, peer, peer, func(_ context.Context, ref sessionlaunch.InitialInputRef) (snajpagentObservedInput, error) {
				o := compositionInputObservation(ref, input)
				change.edit(&o)
				return o, nil
			})
			if !errors.Is(err, sessionlaunch.ErrHeld) || result.Binding.Revision != 2 || result.Binding.State != "creating" {
				t.Fatalf("unproved original input published readiness: %+v, %v", result.Binding, err)
			}
		})
	}
	result, err = s.publishSnajpagentCreationReady(ctx, receipt, spec, peer, peer, func(_ context.Context, ref sessionlaunch.InitialInputRef) (snajpagentObservedInput, error) {
		return compositionInputObservation(ref, input), nil
	})
	if err != nil || result.Binding.Revision != 3 || result.Binding.State != "ready" || peer.started != 1 || peer.workersStarted != 1 {
		t.Fatalf("verified input did not publish once: %+v, %v", result.Binding, err)
	}
}

func compositionInputObservation(ref sessionlaunch.InitialInputRef, input snajpagentInitialInput) snajpagentObservedInput {
	return snajpagentObservedInput{
		Observation: snajpagentInitialInputObservation{
			Target:    agentbackend.ExecutionHandle{Conversation: ref.Conversation, Generation: ref.Owner.InstanceID},
			BrowserID: input.BrowserID, OperationID: input.OperationID, PayloadDigest: input.PayloadDigest, WireSHA256: input.WireSHA256,
		},
		Owner:  ref.Owner,
		Native: sessionview.Receipt{RequestID: ref.OperationID, Status: sessionview.Committed, Sequence: 123, Event: "input_received"},
	}
}

type snajpagentCompositionPeer struct {
	launchAppStorePath string
	selectable         bool
	configureRetained  func(*snajpagentCreationReceipt, *sessionlaunch.Spec)
	owner              ownerlaunch.Owner
	prepared           int
	started            int
	workersStarted     int
}

func newSnajpagentCompositionPeer() *snajpagentCompositionPeer {
	return &snajpagentCompositionPeer{owner: ownerlaunch.Owner{
		SessionID: strings.Repeat("3", 32), InstanceID: strings.Repeat("4", 32),
		PID: 456, StartTicks: 23456, BootID: "12345678-2222-4222-8222-123456789012",
	}}
}

func (p *snajpagentCompositionPeer) Prepare(d supervisor.Descriptor, _ string) (hostcontroller.RequestRef, error) {
	p.prepared++
	return compositionHostRequest(d), nil
}

func compositionHostRequest(d supervisor.Descriptor) hostcontroller.RequestRef {
	return hostcontroller.RequestRef{InstanceID: d.InstanceID, RequestID: d.RequestID, Digest: strings.Repeat("8", 64)}
}

func (p *snajpagentCompositionPeer) ValidateRequest(d supervisor.Descriptor, ref hostcontroller.RequestRef) error {
	if ref != compositionHostRequest(d) {
		return errors.New("different host request")
	}
	return nil
}

func (p *snajpagentCompositionPeer) Start(ctx context.Context, _ supervisor.Descriptor, ref hostcontroller.RequestRef, _ *hostcontroller.InvocationRef) (hostcontroller.HostObservation, error) {
	p.started++
	return p.Inspect(ctx, ref)
}

func (p *snajpagentCompositionPeer) Inspect(_ context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	return hostcontroller.HostObservation{InvocationRef: hostcontroller.InvocationRef{
		RequestRef: ref, BootID: p.owner.BootID, InvocationID: strings.Repeat("9", 32),
		ControlGroup: "/system.slice/workspace-snajpagent-session@" + ref.InstanceID + ".service",
	}, Outcome: hostcontroller.Running, MainPID: 123}, nil
}

func (p *snajpagentCompositionPeer) ObserveReady(_ context.Context, d supervisor.Descriptor, host hostcontroller.HostObservation, _ string, _ uint32) (supervisor.Observation, error) {
	return supervisor.Observation{Version: 1, Descriptor: d, Digest: host.Digest, BootID: host.BootID,
		InvocationID: host.InvocationID, ControlGroup: host.ControlGroup, PID: host.MainPID, PIDStart: "12345"}, nil
}

func (p *snajpagentCompositionPeer) StageWorker(host supervisor.Observation, req supervisor.WorkerRequest) (supervisor.WorkerRequestRef, error) {
	return supervisor.LeadStageRef(host, req)
}

func (p *snajpagentCompositionPeer) ExchangeWorker(_ context.Context, _ hostcontroller.HostObservation, ready supervisor.Observation, _ uint32, op supervisor.WorkerOperation, ref supervisor.WorkerRequestRef) (supervisor.WorkerWireReply, error) {
	if op == supervisor.WorkerWireStart {
		p.workersStarted++
	}
	return supervisor.WorkerWireReply{
		Request: supervisor.WorkerWireRequest{Version: supervisor.WorkerWireVersion, Operation: op, Host: ready.WorkerHost(), Worker: ref},
		Outcome: supervisor.WorkerFound, Receipt: &supervisor.WorkerReceipt{RequestID: ref.RequestID, State: supervisor.WorkerReady, Owner: p.owner},
	}, nil
}

func TestSnajpagentSavedWriterDispatch(t *testing.T) {
	ctx := context.Background()
	var checked string
	pair := func(app string) *SnajpagentPairedWriter {
		return &SnajpagentPairedWriter{PackageRoot: app, Check: func(context.Context) error {
			checked = app
			return nil
		}}
	}
	services := &SnajpagentNewServices{
		PairedWriter: pair("/successor"), SavedRWriter: pair("/R"), SavedNWriter: pair("/N"), SavedPrimaryWriter: pair("/H"),
		PreviousPrimaryWriter: pair("/D"), RetainedPairedWriter: pair("/B"),
	}
	s := &Server{config: Config{PackageRoot: "/A", SnajpagentNew: services}}
	for _, want := range []*SnajpagentPairedWriter{services.PairedWriter, services.SavedRWriter, services.SavedNWriter, services.SavedPrimaryWriter,
		services.PreviousPrimaryWriter, services.RetainedPairedWriter} {
		checked = ""
		if s.snajpagentPairedWriter(want.PackageRoot) != want || s.requireSnajpagentWriter(ctx, want.PackageRoot) != nil ||
			checked != want.PackageRoot {
			t.Fatalf("wrong owner check for %s: %s", want.PackageRoot, checked)
		}
	}
	checked = ""
	if services.wholeForkWriter() != services.PreviousPrimaryWriter || services.primaryPairedWriter("/B") != nil ||
		services.primaryPairedWriter("/A") != nil || s.requireSnajpagentWriter(ctx, "/other") == nil || checked != "" {
		t.Fatal("paired admission accepted a wrong app or moved Whole Fork")
	}
}
