package monitoroperation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
)

type launchFixtureClient struct {
	t                                                        *testing.T
	store                                                    *Store
	opID                                                     string
	project                                                  string
	thread                                                   string
	creates, starts, bootstraps, verifies, sends, reconciles int
	lostStart, lostBootstrap, hiddenThread, lostSend         bool
	lostProject, hiddenReceipt, missingBootstrap, refuseSend bool
	projectKeys                                              []string
	accepted                                                 bool
	metadataFault, nativeProvider                            string
	freshUtility                                             bool
	materializationErr                                       error
	activations, materializationChecks                       int
	receiptOverride                                          *codex.SendReceipt
}

func (f *launchFixtureClient) CreateProject(_ context.Context, name, key string) (codex.ProjectMetadata, error) {
	f.creates++
	f.projectKeys = append(f.projectKeys, key)
	f.project = key
	if f.lostProject {
		return codex.ProjectMetadata{}, errors.New("lost project response")
	}
	return codex.ProjectMetadata{ID: key, Name: name}, nil
}
func (f *launchFixtureClient) ReadProject(_ context.Context, id string) (codex.ProjectMetadata, error) {
	return codex.ProjectMetadata{ID: id, Name: "monitor " + f.opID}, nil
}
func (f *launchFixtureClient) ListThreads(context.Context, codex.ThreadListOptions) ([]codex.ThreadMetadata, *string, error) {
	if f.hiddenThread {
		return nil, nil, nil
	}
	m, _ := f.ReadThreadMetadata(context.Background(), f.thread, false)
	return []codex.ThreadMetadata{m}, nil, nil
}
func (f *launchFixtureClient) StartThreadWithSettings(_ context.Context, cwd string, _ map[string]string, settings codex.ThreadSettings) (string, error) {
	f.starts++
	f.thread = fmt.Sprintf("utility-%d", f.starts)
	op := f.durable()
	if !op.Launch.CreateAttempted || op.Launch.ProjectID != settings.ProjectID || settings.Model != "gpt-6-luna" || settings.ReasoningEffort != "low" || settings.Policy.ApprovalPolicy != "never" {
		f.t.Fatal("start preceded durable intent or changed utility policy")
	}
	if f.lostStart {
		return "", errors.New("lost start response")
	}
	return f.thread, nil
}
func (f *launchFixtureClient) ReadThreadMetadata(_ context.Context, id string, _ bool) (codex.ThreadMetadata, error) {
	if f.metadataFault == "hidden" {
		return codex.ThreadMetadata{}, errors.New("native metadata hidden")
	}
	provider := f.durable().Owner.Provider
	if f.nativeProvider != "" {
		provider = f.nativeProvider
	}
	metadata := codex.ThreadMetadata{ID: id, Cwd: f.store.workspace + "/work/monitor-test", ProjectID: &f.project, ModelProvider: provider, Source: "vscode"}
	switch f.metadataFault {
	case "project":
		project := "other-project"
		metadata.ProjectID = &project
	case "missing-project":
		metadata.ProjectID = nil
	case "fork":
		metadata.ForkedFromID = "other-thread"
	}
	return metadata, nil
}
func (f *launchFixtureClient) HeadlessThreadMaterialized(context.Context, string, string, string) (bool, error) {
	f.materializationChecks++
	return !f.freshUtility, f.materializationErr
}
func (f *launchFixtureClient) BootstrapHeadlessThread(context.Context, string, string, string, string) error {
	f.bootstraps++
	if !f.durable().Launch.BootstrapAttempted {
		f.t.Fatal("bootstrap preceded durable intent")
	}
	if f.lostBootstrap {
		return errors.New("lost bootstrap response")
	}
	return nil
}
func (f *launchFixtureClient) VerifyHeadlessBootstrap(context.Context, string, string, string, string) error {
	f.verifies++
	if f.missingBootstrap {
		return errors.New("bootstrap marker unavailable")
	}
	return nil
}
func (f *launchFixtureClient) SendWithOptions(_ context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, error) {
	f.sends++
	op := f.durable()
	if op.Launch.ActivatedEpoch != op.Owner.SocketEpoch || op.Launch.State != "submitting" || op.Launch.ThreadID != thread {
		f.t.Fatal("send preceded durable exact activation")
	}
	if f.refuseSend {
		return codex.SendReceipt{}, &codex.MessageNotSentError{Err: errors.New("native refusal with private output")}
	}
	f.accepted = true
	if f.lostSend {
		return codex.SendReceipt{}, &codex.UnknownSendOutcomeError{Err: errors.New("lost send response")}
	}
	return codex.SendReceipt{ClientUserMessageID: id, TurnID: "utility-turn"}, nil
}
func (f *launchFixtureClient) ReconcileSendWithOptions(_ context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, bool, error) {
	f.reconciles++
	op := f.durable()
	if thread != op.Launch.ThreadID || text != op.Launch.Envelope || id != op.Launch.MessageID ||
		action != "monitor-launch:"+op.ID || !reflect.DeepEqual(options, op.Launch.Options) {
		f.t.Fatal("reconciliation changed the exact assignment")
	}
	if f.hiddenReceipt {
		return codex.SendReceipt{}, false, &codex.UnknownSendOutcomeError{Err: errors.New("receipt not yet visible")}
	}
	if f.receiptOverride != nil {
		return *f.receiptOverride, true, nil
	}
	if !f.accepted {
		return codex.SendReceipt{}, false, nil
	}
	return codex.SendReceipt{ClientUserMessageID: id, TurnID: "utility-turn"}, true, nil
}
func (f *launchFixtureClient) durable() Operation {
	path, _ := f.store.path(f.opID)
	op, err := f.store.read(path)
	if err != nil {
		f.t.Fatal(err)
	}
	return op
}

func operationFixture(t *testing.T) (*Service, *launchFixtureClient, StartRequest, *Owner) {
	t.Helper()
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	owner := &Owner{Slug: "monitor-test", RootThreadID: "lead", Incarnation: "incarnation", OriginTurnID: "origin", Socket: store.workspace + "/native.sock", SocketEpoch: "epoch", RuntimeSchema: 1}
	req := StartRequest{ID: strings.Repeat("1", 32), Brief: "Run only the exact check", Source: Source{Kind: "local", Argv: []string{"check", "--exact"}, Cwd: store.workspace, InputIdentity: "inputs", Revision: "revision", InvocationID: strings.Repeat("1", 32)}}
	f := &launchFixtureClient{t: t, store: store, opID: req.ID}
	s := &Service{Store: store, Client: f,
		StartUtility: func(ctx context.Context, op Operation, environment map[string]string, settings codex.ThreadSettings) (string, error) {
			return f.StartThreadWithSettings(ctx, op.Workspace+"/work/"+op.Owner.Slug, environment, settings)
		},
		SendUtility: func(ctx context.Context, op Operation) (codex.SendReceipt, error) {
			return f.SendWithOptions(ctx, op.Launch.ThreadID, op.Launch.Envelope, op.Launch.MessageID, "monitor-launch:"+op.ID, op.Launch.Options)
		}, ResolveLead: func(_ context.Context, caller string) (Owner, error) {
			if caller != owner.RootThreadID {
				return Owner{}, errors.New("wrong caller")
			}
			return *owner, nil
		}, Resolve: func(string) (Owner, error) { return *owner, nil }, LockSession: func(context.Context, string) (func(), error) { return func() {}, nil }, Policy: func(context.Context, Owner) (UtilityPolicy, error) {
			return UtilityPolicy{PackageRoot: store.workspace, CatalogDigest: strings.Repeat("a", 64), NativeName: "native-watcher", Model: "gpt-6-luna", Effort: "low", Instructions: "Observe only", Sandbox: "danger-full-access", ApprovalPolicy: "never", MaxConcurrent: 1}, nil
		}, Admit: func(context.Context, Owner) error { return nil }, Activate: func(context.Context, Owner, string) error { f.activations++; return nil }, CheckResolution: func(context.Context, Operation) error { return nil }}
	return s, f, req, owner
}

func TestBoundMonitorOwnerCodecPreservesLegacyAndRejectsMalformedTargets(t *testing.T) {
	service, _, request, owner := operationFixture(t)
	owner.RuntimeSchema = 3
	owner.LeadThreadID = "current-child"
	service.ResolveLead = func(_ context.Context, caller string) (Owner, error) {
		if caller != owner.LeadTarget() {
			return Owner{}, errors.New("wrong current caller")
		}
		return *owner, nil
	}
	op, err := service.Start(context.Background(), "current-child", request)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	var saved Operation
	if err := json.Unmarshal(data, &saved); err != nil || saved.Owner.LeadTarget() != "current-child" || saved.Owner.RootThreadID != "lead" {
		t.Fatal("bound owner roundtrip", saved.Owner, err)
	}
	for _, fault := range []string{"missing", "empty", "legacy-present", "foreign-field"} {
		t.Run(fault, func(t *testing.T) {
			b, _ := json.Marshal(op.Owner)
			var fields map[string]any
			_ = json.Unmarshal(b, &fields)
			switch fault {
			case "missing":
				delete(fields, "leadThreadId")
			case "empty":
				fields["leadThreadId"] = ""
			case "legacy-present":
				fields["runtimeSchema"] = 1
			case "foreign-field":
				fields["unexpected"] = true
			}
			b, _ = json.Marshal(fields)
			var owner Owner
			if err := json.Unmarshal(b, &owner); err == nil {
				t.Fatal("malformed owner accepted", fault)
			}
		})
	}
	legacy := op.Owner
	legacy.RuntimeSchema = 1
	legacy.LeadThreadID = ""
	b, _ := json.Marshal(legacy)
	var old Owner
	if err := json.Unmarshal(b, &old); err != nil || old.LeadTarget() != legacy.RootThreadID {
		t.Fatal("legacy target changed", old, err)
	}
	// The actual predecessor's strict owner shape cannot consume the added field.
	type predecessorOwner struct {
		Slug          string `json:"slug"`
		RootThreadID  string `json:"rootThreadId"`
		Incarnation   string `json:"incarnation"`
		OriginTurnID  string `json:"originTurnId"`
		Socket        string `json:"socket"`
		SocketEpoch   string `json:"socketEpoch"`
		Provider      string `json:"provider,omitempty"`
		RuntimeSchema int    `json:"runtimeSchema"`
	}
	bound, _ := json.Marshal(op.Owner)
	decoder := json.NewDecoder(bytes.NewReader(bound))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(new(predecessorOwner)); err == nil {
		t.Fatal("old strict owner read bound record")
	}
	tx, err := service.Store.Lock(context.Background(), op.ID)
	if err != nil {
		t.Fatal(err)
	}
	tx.Operation.Owner.LeadThreadID = "replacement-child"
	if err := tx.Save(); err == nil {
		t.Fatal("saved target mutated")
	}
	tx.Close()
	*owner = op.Owner
	owner.LeadThreadID = "later-child"
	if _, err := service.Start(context.Background(), "later-child", request); err == nil {
		t.Fatal("current child reused older saved target")
	}
	if _, err := service.Cancel(context.Background(), "later-child", op.ID); err == nil {
		t.Fatal("current child canceled older saved target")
	}
	if _, err := service.ResolveEffects(context.Background(), "later-child", ResolutionRequest{OperationID: op.ID, ResolutionID: strings.Repeat("2", 32), Evidence: []string{"exact-proof"}, Detail: "effects known"}); err == nil {
		t.Fatal("current child resolved older saved target")
	}
}

func TestOperationLaunchRecoversLostAcknowledgementsWithFrozenIdentity(t *testing.T) {
	for _, stage := range []string{"project", "start", "bootstrap", "send"} {
		t.Run(stage, func(t *testing.T) {
			s, f, req, _ := operationFixture(t)
			f.lostStart = stage == "start"
			f.lostProject = stage == "project"
			f.lostBootstrap = stage == "bootstrap"
			f.lostSend, f.hiddenReceipt = stage == "send", stage == "send"
			first, err := s.Start(context.Background(), "lead", req)
			if stage == "start" && err != nil {
				t.Fatal(err)
			}
			if stage != "start" && err == nil {
				t.Fatal("expected uncertain acknowledgement")
			}
			if first.ID != req.ID {
				t.Fatal("lost operation identity")
			}
			// A package selection change must not replace the saved utility policy.
			s.Policy = func(context.Context, Owner) (UtilityPolicy, error) {
				t.Fatal("retry resolved a new policy")
				return UtilityPolicy{}, nil
			}
			f.lostStart, f.lostBootstrap, f.lostSend, f.hiddenReceipt = false, false, false, false
			f.lostProject = false
			op, err := s.Start(context.Background(), "lead", req)
			if err != nil {
				t.Fatal(err)
			}
			if op.Launch.Receipt == nil || op.Launch.Receipt.TurnID != "utility-turn" || f.starts != 1 || f.bootstraps != 1 || f.sends != 1 {
				t.Fatalf("repeated launch effects: %#v starts=%d bootstraps=%d sends=%d", op.Launch, f.starts, f.bootstraps, f.sends)
			}
			if len(f.projectKeys) == 2 && f.projectKeys[0] != f.projectKeys[1] {
				t.Fatal("lost project acknowledgement allocated another idempotency key")
			}
		})
	}
}

func TestOperationUnknownStartRetainsCapacityAndNeverRepeats(t *testing.T) {
	s, f, req, _ := operationFixture(t)
	f.lostStart, f.hiddenThread = true, true
	for i := 0; i < 2; i++ {
		if _, err := s.Start(context.Background(), "lead", req); err == nil {
			t.Fatal("unknown start accepted")
		}
	}
	if f.starts != 1 || f.sends != 0 {
		t.Fatal("unknown start was repeated")
	}
	status, err := s.Status(context.Background(), "lead", req.ID)
	if err != nil || status.Launch.Detail == "" || f.starts != 1 || f.bootstraps != 0 || f.sends != 0 {
		t.Fatal("uncertain status hid its record or repeated work")
	}
	req.ID = strings.Repeat("2", 32)
	req.Source.InvocationID = req.ID
	if _, err := s.Start(context.Background(), "lead", req); err == nil {
		t.Fatal("uncertain utility released concurrency")
	}
	view, err := s.Store.Inventory(context.Background(), "monitor-test", "lead")
	if err != nil || len(view.Unresolved) != 1 {
		t.Fatalf("missing uncertain inventory: %#v %v", view, err)
	}
}

func TestOperationReportsAreCallerBoundAndSlotsImmutable(t *testing.T) {
	s, f, req, _ := operationFixture(t)
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	exit := 0
	report := ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &exit, Evidence: []string{"log/exact"}}
	if _, err := s.Report(context.Background(), "lead", report); err == nil {
		t.Fatal("root impersonated utility")
	}
	if _, err := s.Report(context.Background(), "foreign-utility", report); err == nil {
		t.Fatal("unknown utility accepted")
	}
	first, err := s.Report(context.Background(), op.Launch.ThreadID, report)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Report(context.Background(), op.Launch.ThreadID, report)
	if err != nil || !reflect.DeepEqual(first.Events, again.Events) {
		t.Fatal("same report did not retain its event")
	}
	report.Evidence = []string{"changed"}
	if _, err := s.Report(context.Background(), op.Launch.ThreadID, report); err == nil {
		t.Fatal("conflicting slot accepted")
	}
	if f.sends != 1 {
		t.Fatal("report executed another command")
	}
	// A final report alone does not prove the utility has stopped.
	req.ID = strings.Repeat("3", 32)
	req.Source.InvocationID = req.ID
	if _, err := s.Start(context.Background(), "lead", req); err == nil {
		t.Fatal("report alone released native capacity")
	}
}

func TestOperationCanceledStatusReconcilesWithoutNewEffects(t *testing.T) {
	s, f, req, _ := operationFixture(t)
	f.lostSend, f.hiddenReceipt = true, true
	if _, err := s.Start(context.Background(), "lead", req); err == nil {
		t.Fatal("lost send reply accepted")
	}
	if _, err := s.Cancel(context.Background(), "lead", req.ID); err != nil {
		t.Fatal(err)
	}
	f.hiddenReceipt = false
	op, err := s.Status(context.Background(), "lead", req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if op.Launch.Receipt == nil || op.CanceledAt == nil || f.starts != 1 || f.bootstraps != 1 || f.sends != 1 {
		t.Fatal("canceled status reran native effects or lost proof")
	}
}

func TestOperationResolutionRequiresProofAndPreservesOutcome(t *testing.T) {
	s, f, req, owner := operationFixture(t)
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	op, err = s.Report(context.Background(), op.Launch.ThreadID, ReportRequest{Slot: "terminal", Outcome: "incomplete", Detail: "Command effects remain unknown", StillRunning: "exact process identity"})
	if err != nil {
		t.Fatal(err)
	}
	result := ResolutionRequest{OperationID: req.ID, ResolutionID: strings.Repeat("4", 32), Evidence: []string{"exact-process-exit-proof"}, Detail: "Original command is accounted for"}
	if _, err := s.ResolveEffects(context.Background(), "foreign", result); err == nil {
		t.Fatal("wrong owner resolved operation")
	}
	s.CheckResolution = func(context.Context, Operation) error { return errors.New("native still active or receipt unknown") }
	if _, err := s.ResolveEffects(context.Background(), "lead", result); err == nil {
		t.Fatal("resolution bypassed native proof")
	}
	s.CheckResolution = func(context.Context, Operation) error { return nil }
	resolved, err := s.ResolveEffects(context.Background(), "lead", result)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Resolution == nil || HasUnresolvedEffects(resolved) || resolved.Events[0].Report.Detail != op.Events[0].Report.Detail || !reflect.DeepEqual(resolved.Launch.Receipt, op.Launch.Receipt) {
		t.Fatal("resolution changed original outcome/receipt")
	}
	again, err := s.ResolveEffects(context.Background(), "lead", result)
	if err != nil || !reflect.DeepEqual(again.Resolution, resolved.Resolution) {
		t.Fatal("resolution retry changed immutable acknowledgement")
	}
	result.Detail = "different"
	if _, err := s.ResolveEffects(context.Background(), "lead", result); err == nil {
		t.Fatal("conflicting resolution accepted")
	}
	owner.Incarnation = "replacement"
	if _, err := s.ResolveEffects(context.Background(), "lead", result); err == nil {
		t.Fatal("replacement incarnation resolved original")
	}
	if f.sends != 1 || f.starts != 1 {
		t.Fatal("resolution caused native effects")
	}
}

func TestOperationStoreRejectsMutationAndKeepsArchivingOwnership(t *testing.T) {
	s, _, req, _ := operationFixture(t)
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.Store.Lock(context.Background(), req.ID)
	if err != nil {
		t.Fatal(err)
	}
	tx.Operation.Source.Revision = "different"
	if err := tx.Save(); err == nil {
		t.Fatal("immutable source changed")
	}
	tx.Close()
	op2, err := s.Store.Get(context.Background(), req.ID)
	if err != nil || op2.Source.Revision != op.Source.Revision {
		t.Fatal("closing transaction committed an unvalidated mutation")
	}
	tx, _ = s.Store.Lock(context.Background(), req.ID)
	tx.Operation.Disposition = "archiving"
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	view, err := s.Store.Inventory(context.Background(), op.Owner.Slug, op.Owner.RootThreadID)
	if err != nil || len(view.Threads) != 1 || len(view.Unresolved) == 0 {
		t.Fatalf("archiving hid ownership: %#v %v", view, err)
	}
	path, _ := s.Store.path(req.ID)
	valid, _ := json.Marshal(op2)
	duplicate := strings.Replace(string(valid), `"schema":1`, `"schema":1,"schema":1`, 1)
	if err := os.WriteFile(path, []byte(duplicate), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Get(context.Background(), req.ID); err == nil {
		t.Fatal("duplicate state ownership keys accepted")
	}
	if err := os.WriteFile(path, []byte(`{"schema":99}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Inventory(context.Background(), op.Owner.Slug, op.Owner.RootThreadID); err == nil {
		t.Fatal("malformed state became an empty inventory")
	}
}

func TestOperationTerminalCompletionSupersedesEscalationEffects(t *testing.T) {
	s, _, req, _ := operationFixture(t)
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	if err := AddEvent(&op, ReportRequest{Slot: "escalation", Outcome: "incomplete", Detail: "Slow check", StillRunning: "run-attempt-1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !HasUnresolvedEffects(op) {
		t.Fatal("live escalation lost effects fence")
	}
	exit := 1
	if err := AddEvent(&op, ReportRequest{Slot: "terminal", Outcome: "failed", ExitStatus: &exit}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if HasUnresolvedEffects(op) {
		t.Fatal("historical escalation blocks authoritative terminal result")
	}
}

func TestOperationAdmissionDoesNotWaitForUnrelatedNativeTransaction(t *testing.T) {
	s, _, req, _ := operationFixture(t)
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.Store.Lock(context.Background(), op.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	other := cloneOperation(op)
	other.ID = strings.Repeat("5", 32)
	other.Source.InvocationID = other.ID
	other.Owner.Slug = "another-monitor"
	other.RequestDigest = digest(StartRequest{ID: other.ID, Brief: other.Brief, Source: other.Source, CancellationScope: other.CancellationScope})
	other.Launch = initialLaunch(other, s.Store.sourceCommand(other))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := s.Store.reserve(ctx, other); err != nil {
		t.Fatalf("workspace admission waited for unrelated operation RPC: %v", err)
	}
}

func TestLocalLaunchFitsRetainedEnvelopeLimit(t *testing.T) {
	// This large request fit the previous package's 40 KiB envelope.
	id := strings.Repeat("a", 32)
	arg := strings.Repeat("x", 4096)
	op := Operation{ID: id, Brief: strings.Repeat("b", 20000), CancellationScope: strings.Repeat("c", 2400),
		Source: Source{Kind: "local", InvocationID: id, Cwd: "/workspace/project", InputIdentity: "input", Revision: "rev",
			Argv: []string{"fixture-check", arg, arg, arg, arg[:2000]}}}
	if err := ValidateStart(StartRequest{id, op.Brief, op.Source, op.CancellationScope}); err != nil {
		t.Fatal(err)
	}
	if size := len(initialLaunch(op, strings.Repeat("x", 300)).Envelope); size > 40*1024 {
		t.Fatalf("launch exceeds retained limit at %d bytes", size)
	}
}

func TestLocalLaunchAssignsExecutionWithoutTreatingReceiptAsCommandProof(t *testing.T) {
	s, f, req, _ := operationFixture(t)
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	for _, instruction := range []string{"Run Source.argv exactly once in Source.cwd", "it does not start the source command for you", "Do not poll monitor_operation status", "Reports must omit id, operationId", "canceled before command launch", "nonzero exit", "shell syntax error"} {
		if !strings.Contains(op.Launch.Envelope, instruction) {
			t.Fatalf("missing utility contract: %s", instruction)
		}
	}
	if strings.Contains(op.Launch.BootstrapMarker, "starts no verification command") {
		t.Fatal("bootstrap still contradicts the launch assignment")
	}
	if !HasUnresolvedEffects(op) || op.Launch.TerminatedAt != nil || len(op.Events) != 0 {
		t.Fatal("accepted utility turn was treated as source execution proof")
	}
	// A retry must preserve the original envelope, marker and receipt, including
	// retained pre-fix prompts. It cannot submit a replacement command turn.
	op.Launch.Envelope = "Retained historical monitor-only instruction"
	op.Launch.BootstrapMarker = "Historical bootstrap marker"
	data, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	path, err := s.Store.path(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	again, err := s.Start(context.Background(), "lead", req)
	if err != nil || again.Launch.Envelope != "Retained historical monitor-only instruction" || again.Launch.BootstrapMarker != "Historical bootstrap marker" || f.sends != 1 || f.starts != 1 {
		t.Fatal("retry rewrote or relaunched accepted work", err)
	}
	ci := op
	ci.Source = Source{Kind: "ci", Provider: "github", Repository: "owner/repo", WorkflowID: "1", RunID: "2", RunAttempt: 1, Commit: "sha"}
	if envelope := initialLaunch(ci, "").Envelope; strings.Contains(envelope, "Run Source.argv") || !strings.Contains(envelope, "Never start or rerun CI") {
		t.Fatal("retained native CI gained local execution instructions")
	}
}
