//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestSnajpagentColdSourceReopensOnlyExactPrivateBytes(t *testing.T) {
	f := newArchiveFixture(t)
	scope := f.audience.receipt
	record := snajpagentColdSource{Schema: 1, Session: f.request.Creation.Session,
		ReceiptID: f.admitted.ExpectedReceiptID, ReceiptSHA256: f.admitted.ExpectedReceiptSHA256,
		DeliveriesSHA256: planDigest("settled fixture deliveries"),
		Source: sessionlaunch.ManagedColdResumeSource{
			Host: hostcontroller.ColdObservation{Predecessor: f.lead.Running.InvocationRef,
				CurrentBootID: "dfc8da99-6c8c-47b6-9ed8-7a8a10b1a670"},
			Cut: sessionlaunch.ManagedResumeCutProof{BindingRevision: f.lead.Binding.Revision,
				BindingSHA256: inputdelivery.Digest(f.lead.Binding), OriginSequence: f.lead.Input.Sequence,
				OriginOperation: f.lead.Input.RequestID,
				Lead:            sessionlaunch.SealedResumeWriter{Worker: f.worker, Journal: f.stopped, ReadySHA256: inputdelivery.Digest(f.lead)}},
		}}
	ctx := t.Context()
	link, err := publishSnajpagentColdSource(ctx, scope, record)
	if err != nil {
		t.Fatal(err)
	}
	if repeat, err := publishSnajpagentColdSource(ctx, scope, record); err != nil || repeat != link {
		t.Fatalf("exact cold source was not idempotent: %v", err)
	}
	loaded, err := readSnajpagentColdSource(ctx, scope, link)
	if err != nil || !reflect.DeepEqual(loaded, record) {
		t.Fatalf("exact cold source could not be reopened: %v", err)
	}
	modified := record
	modified.DeliveriesSHA256 = planDigest("substituted delivery evidence")
	if _, err := publishSnajpagentColdSource(ctx, scope, modified); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("different proof under the same operation: %v", err)
	}
	other := scope
	other.Slug = "2026-12-18-other"
	if _, err := readSnajpagentColdSource(ctx, other, link); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("crossed original scope: %v", err)
	}
	path := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace), "recovery", link.OperationID+".json")
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 || raw[len(raw)-1] != '\n' || planDigest(string(raw)) != link.SourceSHA256 {
		t.Fatal("cold link did not cover the exact source including final newline")
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	link.SourceSHA256 = planDigest(string(raw))
	if _, err := readSnajpagentColdSource(ctx, scope, link); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("noncanonical cold source was admitted: %v", err)
	}
}

func TestReleasedColdSourceBindsJoinedDesireAndCompletedArm(t *testing.T) {
	f := newArchiveFixture(t)
	scope := f.audience.receipt
	lead := f.lead
	creator := inputdelivery.Digest(lead.Supervisor.WorkerHost())
	record := snajpagentColdSource{Schema: 1, Session: f.request.Creation.Session,
		ReceiptID: f.admitted.ExpectedReceiptID, ReceiptSHA256: f.admitted.ExpectedReceiptSHA256,
		RosterSHA256: planDigest("roster"), DeliveriesSHA256: planDigest("deliveries"), TeamAttemptsSHA256: planDigest("team"),
		Released: &sessionlaunch.ManagedRecoveryResumeLink{
			OperationID: planDigest("operation"), SourceSHA256: planDigest("source"), StoppedSHA256: planDigest("stopped"),
		},
		Source: sessionlaunch.ManagedColdResumeSource{
			Host: hostcontroller.ColdObservation{Predecessor: lead.Running.InvocationRef,
				CurrentBootID: "dfc8da99-6c8c-47b6-9ed8-7a8a10b1a670"},
			Cut: sessionlaunch.ManagedResumeCutProof{BindingRevision: 17, BindingSHA256: planDigest("binding"),
				Lead:    sessionlaunch.SealedResumeWriter{Worker: f.worker, Journal: f.stopped, ReadySHA256: inputdelivery.Digest(lead)},
				Members: make([]sessionlaunch.SealedResumeWriter, 7),
				Completed: &sessionlaunch.ManagedResumeRecord{Phase: sessionlaunch.Ready, Request: sessionlaunch.ManagedResumeSpec{
					Spec: lead.Spec, Cohort: &sessionlaunch.ManagedResumeCohort{},
				}},
			},
		},
		Room: &teamruntime.SnajpagentIRCRoom{State: "closing", SupervisorSHA256: creator, RosterRevision: 14,
			Owners: make([]teamruntime.SnajpagentIRCRoomOwner, 8)},
		RoomRecovery: &teamruntime.SnajpagentIRCRoomRecovery{Epoch: 2, Desired: teamruntime.SnajpagentRoomDesired},
	}
	record.Source.Cut.Completed.Request.Spec.Descriptor = f.worker.Host.Descriptor
	record.Room.Generation = teamruntime.SnajpagentIRCRoomEpochGeneration(record.ReceiptID, creator, 2)
	record.RoomRecovery.PreviousGeneration = teamruntime.SnajpagentIRCRoomEpochGeneration(record.ReceiptID, creator, 1)
	raw, err := record.encode()
	var loaded snajpagentColdSource
	if err != nil || json.Unmarshal(raw, &loaded) != nil || !loaded.matches(scope, record.operationID()) ||
		!reflect.DeepEqual(record.frozenRoom(), loaded.frozenRoom()) {
		t.Fatalf("committed later joined desire did not survive the Cold source: %v", err)
	}
	for name, change := range map[string]func(*snajpagentColdSource){
		"missing desire":     func(r *snajpagentColdSource) { r.RoomRecovery = nil },
		"withdrawn":          func(r *snajpagentColdSource) { r.RoomRecovery.Desired = teamruntime.SnajpagentRoomWithdrawn },
		"crossed generation": func(r *snajpagentColdSource) { r.Room.Generation = planDigest("another")[:32] },
		"incomplete arm":     func(r *snajpagentColdSource) { r.Source.Cut.Completed.Phase = sessionlaunch.WorkerIssued },
		"same boot":          func(r *snajpagentColdSource) { r.Source.Host.CurrentBootID = r.Source.Host.Predecessor.BootID },
	} {
		t.Run(name, func(t *testing.T) {
			var bad snajpagentColdSource
			if err := json.Unmarshal(raw, &bad); err != nil {
				t.Fatal(err)
			}
			change(&bad)
			if bad.matches(scope, bad.operationID()) {
				t.Fatal("Cold source lost exact effective arm or aware desire")
			}
		})
	}
}

func TestSnajpagentUpdateSourceRequiresExactSchemaAndCustody(t *testing.T) {
	f := newArchiveFixture(t, "/nix/store/"+strings.Repeat("a", 32)+"-fixture")
	ctx, scope := t.Context(), f.audience.receipt
	target := "/nix/store/" + strings.Repeat("b", 32) + "-successor"
	source := sessionlaunch.ManagedUpdateResumeSource{
		SourceApp: f.lead.Spec.Descriptor.AppStorePath, TargetApp: target,
		Predecessor: f.lead.Running.InvocationRef,
		Cut: sessionlaunch.ManagedResumeCutProof{
			BindingRevision: f.lead.Binding.Revision, BindingSHA256: inputdelivery.Digest(f.lead.Binding),
			OriginSequence: f.lead.Input.Sequence, OriginOperation: f.lead.Input.RequestID,
			Lead: sessionlaunch.SealedResumeWriter{Worker: f.worker, Journal: f.stopped, ReadySHA256: inputdelivery.Digest(f.lead)},
		},
	}
	record := snajpagentColdSource{Schema: 2, Session: f.request.Creation.Session,
		ReceiptID: f.admitted.ExpectedReceiptID, ReceiptSHA256: f.admitted.ExpectedReceiptSHA256,
		DeliveriesSHA256: planDigest("settled fixture deliveries"),
		Update:           &source, UpdateOperationID: planDigest("exact update operation"), UpdateTargetID: planDigest("exact update target")}
	saved, err := publishSnajpagentColdSource(ctx, scope, record)
	if err != nil {
		t.Fatal(err)
	}
	link := sessionlaunch.ManagedUpdateResumeLink{OperationID: saved.OperationID, SourceSHA256: saved.SourceSHA256}
	if got, err := readSnajpagentUpdateSource(ctx, scope, link); err != nil || !reflect.DeepEqual(got, source) {
		t.Fatalf("exact update source refused: %v", err)
	}
	// Repeated reads must check the actual file but need not parse and
	// canonicalize the same update source on every pass through custody.
	raw, err := record.encode()
	if err != nil {
		t.Fatal(err)
	}
	var cache updateDecodeCache
	if _, err := cache.decode(raw, scope, link); err != nil {
		t.Fatal(err)
	}
	warm := testing.AllocsPerRun(25, func() {
		got, err := cache.decode(raw, scope, link)
		if err != nil || got.SourceApp != source.SourceApp {
			t.Fatal("warm source not loaded")
		}
	})
	cold := testing.AllocsPerRun(25, func() {
		if _, err := decodeSnajpagentTransferSource(raw, scope, link.OperationID, true); err != nil {
			t.Fatal(err)
		}
	})
	t.Logf("source allocations warm %.0f, cold %.0f", warm, cold)
	if warm*4 >= cold {
		t.Fatal("warm lookup repeated canonical decoding")
	}
	other := scope
	other.Slug = "different-scope"
	if _, err := cache.decode(raw, other, link); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatal("update shared across sessions")
	}
	path := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace), "recovery", link.OperationID+".json")
	changed := bytes.Clone(raw)
	changed[len(changed)-1] = ' '
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSnajpagentUpdateSource(ctx, scope, link); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatal("cached source hid changed bytes")
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSnajpagentColdSource(ctx, scope, saved); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("Cold reader accepted schema 2: %v", err)
	}
	crossed := link
	crossed.SourceSHA256 = planDigest("alternate source bytes")
	if _, err := readSnajpagentUpdateSource(ctx, scope, crossed); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("alternate digest accepted: %v", err)
	}
	for _, control := range []struct {
		name string
		edit func(*snajpagentColdSource)
	}{
		{"old schema", func(r *snajpagentColdSource) { r.Schema = 1 }},
		{"dual arm", func(r *snajpagentColdSource) { r.Source.Cut = r.Update.Cut }},
		{"mixed assisted evidence", func(r *snajpagentColdSource) {
			r.Released = &sessionlaunch.ManagedRecoveryResumeLink{OperationID: r.UpdateOperationID,
				SourceSHA256: planDigest("assisted source"), StoppedSHA256: planDigest("assisted stop")}
		}},
		{"same package", func(r *snajpagentColdSource) { r.Update.TargetApp = r.Update.SourceApp }},
		{"crossed predecessor", func(r *snajpagentColdSource) { r.Update.Predecessor.Digest = planDigest("other invocation") }},
		{"changed source bytes", func(r *snajpagentColdSource) { r.DeliveriesSHA256 = planDigest("other deliveries") }},
	} {
		t.Run(control.name, func(t *testing.T) {
			changed := record
			update := source
			changed.Update = &update
			control.edit(&changed)
			if _, err := publishSnajpagentColdSource(ctx, scope, changed); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("nonmatching source accepted: %v", err)
			}
		})
	}
}

func TestSnajpagentColdSourceTrace(t *testing.T) {
	const prefix = "snajpagent_cold_source stage=inspect_cold class="
	for _, tc := range []struct {
		name, stage   string
		cause, result error
		want          string
	}{
		{"unavailable", "inspect_cold", hostcontroller.ErrUnavailable, sessionlaunch.ErrHeld, prefix + "unavailable elapsed_ms=17\n"},
		{"typed deadline before masking", "inspect_cold", fmt.Errorf("private-canary: %w", context.DeadlineExceeded), sessionlaunch.ErrHeld, prefix + "deadline elapsed_ms=17\n"},
		{"opaque failure", "inspect_cold", errors.New("private-canary"), sessionlaunch.ErrHeld, prefix + "held elapsed_ms=17\n"},
		{"canceled", "inspect_cold", nil, context.Canceled, prefix + "canceled elapsed_ms=17\n"},
		{"success", "inspect_cold", nil, nil, ""},
		{"outside source proof", "", nil, sessionlaunch.ErrHeld, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			trace := snajpagentColdSourceTrace{stage: tc.stage, cause: tc.cause}
			trace.logFailure(log.New(&out, "", 0), 17*time.Millisecond, tc.result)
			if out.String() != tc.want {
				t.Fatal("unexpected fixed cold source diagnostic")
			}
			trace.logFailure(nil, 17*time.Millisecond, tc.result)
		})
	}
}

func TestSnajpagentColdRecoverySkipsOriginalSameBoot(t *testing.T) {
	f := newArchiveFixture(t)
	s := f.server
	var diagnostics bytes.Buffer
	s.config.Logger = log.New(&diagnostics, "", 0)
	s.config.SnajpagentNew = &SnajpagentNewServices{HostStateRoot: filepath.Dir(filepath.Dir(f.lead.Spec.InstanceDirectory)),
		HostHelper: "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-absent-fixture/bin/workspace-snajpagent-host"}
	ctx := t.Context()
	scope := f.audience.receipt
	a, err := openSnajpagentColdAdmission(ctx, scope, func(ctx context.Context) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	if err := s.continueSnajpagentCold(ctx, nil, a, f.lead.Running.BootID, func() {}); err != nil {
		t.Fatalf("same boot called the absent cold helper or attempted a transition: %v", err)
	}
	if diagnostics.Len() != 0 {
		t.Fatal("same boot emitted a cold source diagnostic")
	}
	path := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace), "recovery")
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("same boot created a cold recovery source: %v", err)
	}
}

func TestSnajpagentColdSweepHoldsExistingProviderReservation(t *testing.T) {
	f := managedProviderAdmissionFixture(t)
	s, scope := f.server, f.audience.receipt
	path, err := codexproviders.StatePath(scope.UserStateRoot, scope.WorkspaceName)
	if err != nil {
		t.Fatal(err)
	}
	catalog, _, err := s.providerState()
	if err != nil {
		t.Fatal(err)
	}
	state := codexproviders.State{Schema: 4, Workspace: scope.WorkspaceName, Root: scope.Workspace,
		Socket: s.config.CodexSocket, Active: "pool", BindingRevision: 1,
		Bindings: map[string]codexproviders.SessionBinding{}, Workers: map[string]codexproviders.WorkerSelection{},
		Operation: &codexproviders.Operation{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Target: "openai",
			CatalogDigest: catalog.Digest, Phase: "applying", Stage: "preparing", Blockers: []string{}}}
	writeWorkerReaderJSON(t, path, state)
	if _, _, err := s.providerState(); err != nil {
		t.Fatal(err)
	}
	const boot = "dfc8da99-6c8c-47b6-9ed8-7a8a10b1a670"
	if s.recoverSnajpagentRuntimeSession(t.Context(), scope.Slug, boot, time.Time{}, make(chan struct{}, 2)) {
		s.operationWG.Wait()
		t.Fatal("reserved workspace entered automatic managed recovery")
	}
}

func TestSnajpagentColdAdmissionHoldsUnfinishedBrowserLifecycleReceipt(t *testing.T) {
	f := newArchiveFixture(t)
	scope := f.audience.receipt
	ctx := t.Context()
	store, err := newLifecycleOperationStore(scope.Workspace, scope.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context) error { return ctx.Err() }
	admission, err := openSnajpagentColdAdmission(ctx, scope, check)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, tc := range []struct {
		name, slug, kind, state, mode string
		held                          bool
	}{
		{"running archive", scope.Slug, "archive", "running", "archived", true},
		{"paused delete", scope.Slug, "delete", "paused", "", true},
		{"failed delete", scope.Slug, "delete", "failed", "", true},
		{"complete archive", scope.Slug, "archive", "complete", "archived", false},
		{"running elsewhere", "2026-12-18-other", "archive", "running", "archived", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operation := lifecycleOperation{Slug: tc.slug, Kind: tc.kind, Managed: true, State: tc.state,
				Phase: "starting", StartedAt: now, UpdatedAt: now, Redirect: "/", ReceiptID: planDigest(tc.name),
				Options: lifecycleOperationOptions{Mode: tc.mode, JournalID: planDigest(tc.name + " journal")}}
			if err := store.save(map[string]lifecycleOperation{tc.slug: operation}); err != nil {
				t.Fatal(err)
			}
			if pending, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug); err != nil || pending != nil {
				t.Fatalf("expected a receipt before any CLI journal: %+v %v", pending, err)
			}
			if err := admission.check(t.Context()); (err != nil) != tc.held {
				t.Fatalf("cold recheck: held=%v, err=%v", tc.held, err)
			}
			if _, err := openSnajpagentColdAdmission(t.Context(), scope, check); (err != nil) != tc.held {
				t.Fatalf("cold open: held=%v, err=%v", tc.held, err)
			}
		})
	}
}

func TestSnajpagentColdAdmissionFencesSelectedRestartBeforeSource(t *testing.T) {
	f := newArchiveFixture(t)
	scope, ctx := f.audience.receipt, t.Context()
	check := func(ctx context.Context) error { return ctx.Err() }
	ordinary, err := openSnajpagentColdAdmission(ctx, scope, check)
	if err != nil {
		t.Fatal(err)
	}
	store, err := newLifecycleOperationStore(scope.Workspace, scope.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	store = store.restartUpdateStore()
	accepted := restartUpdateFixtureOperation(scope.Slug)
	if err := store.saveOperation(scope.Slug, &accepted); err != nil {
		t.Fatal(err)
	}
	if err := ordinary.check(ctx); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("reboot recovery recheck after acceptance: %v", err)
	}
	if _, err := openSnajpagentColdAdmission(ctx, scope, check); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("reboot recovery opened during acceptance: %v", err)
	}
	if _, err := openSnajpagentTransferAdmission(ctx, scope, strings.Repeat("f", 64), check); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("different restart borrowed the selected admission: %v", err)
	}
	selected, err := openSnajpagentTransferAdmission(ctx, scope, accepted.Options.JournalID, check)
	if err != nil {
		t.Fatalf("exact accepted restart held before source publication: %v", err)
	}
	accepted.State, accepted.Phase = "failed", "not_started"
	if err := store.saveOperation(scope.Slug, &accepted); err != nil {
		t.Fatal(err)
	}
	if err := selected.check(ctx); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("retired restart could still act: %v", err)
	}
	if err := ordinary.check(ctx); err != nil {
		t.Fatalf("pre-effect refusal blocked ordinary recovery: %v", err)
	}
}

// Exercise every reference in the wire structure, including future additions.
func TestUpdateSourceCopiesMutableFields(t *testing.T) {
	var source sessionlaunch.ManagedUpdateResumeSource
	var populate func(reflect.Value)
	populate = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				populate(v.Field(i))
			}
		case reflect.Pointer:
			v.Set(reflect.New(v.Type().Elem()))
			populate(v.Elem())
		case reflect.Slice:
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			populate(v.Index(0))
		case reflect.Map, reflect.Interface:
			t.Fatalf("new mutable field %v needs copy coverage", v.Type())
		}
	}
	populate(reflect.ValueOf(&source).Elem())
	got := copyUpdateSource(source)
	if !reflect.DeepEqual(got, source) {
		t.Fatal("copy lost data")
	}
	var check func(reflect.Value, reflect.Value)
	check = func(a, b reflect.Value) {
		switch a.Kind() {
		case reflect.Struct:
			for i := 0; i < a.NumField(); i++ {
				check(a.Field(i), b.Field(i))
			}
		case reflect.Pointer, reflect.Slice:
			if a.Pointer() == b.Pointer() {
				t.Fatalf("shared %v", a.Type())
			}
			if a.Kind() == reflect.Pointer {
				check(a.Elem(), b.Elem())
			} else {
				check(a.Index(0), b.Index(0))
			}
		}
	}
	check(reflect.ValueOf(source), reflect.ValueOf(got))
}
