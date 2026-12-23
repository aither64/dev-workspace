package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func restartUpdateFixtureOperation(slug string) lifecycleOperation {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return lifecycleOperation{
		Slug: slug, Kind: restartUpdateKind, Managed: true, State: "running", Phase: "starting",
		StartedAt: now, UpdatedAt: now, Redirect: "/" + slug + "/", ReceiptID: strings.Repeat("a", 64),
		Attempt: 1, Options: lifecycleOperationOptions{
			JournalID: strings.Repeat("a", 64), TargetID: strings.Repeat("c", 64),
			SessionTargetID: strings.Repeat("d", 64), SourceVersion: "1.0", TargetVersion: "2.0",
		},
	}
}

func TestRestartUpdateStopIntentSurvivesPortalRestart(t *testing.T) {
	workspace, stateRoot := t.TempDir(), t.TempDir()
	store, err := newLifecycleOperationStore(workspace, stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	scope := SnajpagentReceiptScope{Workspace: workspace, UserStateRoot: stateRoot, WorkspaceName: "fixture", Slug: "example"}
	server := &Server{
		config:         Config{Workspace: workspace, WorkspaceName: scope.WorkspaceName, UserStateRoot: stateRoot},
		operationStore: store, operations: make(map[string]lifecycleOperation),
		operationRevisions: make(map[string]uint64),
	}
	op := restartUpdateFixtureOperation(scope.Slug)
	cut := strings.Repeat("a", 64)
	if err := store.restartUpdateStore().reserveOperation(op.Slug, op); err != nil {
		t.Fatal(err)
	}
	if err := server.replaceLifecycleOperationLocked(op.Slug, op); err != nil {
		t.Fatal(err)
	}
	if err := server.commitSnajpagentUpdateStop(t.Context(), op.Slug, op.Options.TargetID, strings.Repeat("e", 64), cut); err == nil {
		t.Fatal("foreign operation authorized Stop")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := server.commitSnajpagentUpdateStop(canceled, op.Slug, op.Options.TargetID, op.Options.JournalID, cut); err == nil {
		t.Fatal("canceled context authorized Stop")
	}
	// A failure before writing the exact journal cannot turn starting
	// into a possible physical issue.
	unwritable := *store
	unwritable.directory = t.TempDir() + "/not-a-directory"
	if err := os.WriteFile(unwritable.directory, nil, 0600); err != nil {
		t.Fatal(err)
	}
	server.operationStore = &unwritable
	if err := server.commitSnajpagentUpdateStop(t.Context(), op.Slug, op.Options.TargetID, op.Options.JournalID, cut); err == nil {
		t.Fatal("an unsuccessful receipt write returned admission")
	}
	server.operationStore = store
	accepted, present, err := readSnajpagentUpdateReceipt(scope)
	if err != nil || !present || accepted.Phase != "starting" || accepted.Options.JournalExpected ||
		accepted.Options.JournalEvidence != "" || !sameLifecycleOperation(server.operations[op.Slug], op) {
		t.Fatalf("read durable acceptance: %+v, %v, %v", accepted, present, err)
	}

	if err := server.commitSnajpagentUpdateStop(t.Context(), op.Slug, op.Options.TargetID, op.Options.JournalID, cut); err != nil {
		t.Fatal(err)
	}
	if err := server.commitSnajpagentUpdateStop(t.Context(), op.Slug, op.Options.TargetID, op.Options.JournalID, cut); err == nil {
		t.Fatal("durable Stop intent admitted a second live issue")
	}
	if err := server.commitSnajpagentUpdateStop(t.Context(), op.Slug, op.Options.TargetID,
		op.Options.JournalID, strings.Repeat("b", 64)); err == nil {
		t.Fatal("a different cut replaced the durable Stop evidence")
	}
	raw, found, err := readSnajpagentUpdateReceipt(scope)
	if err != nil || !found || raw.State != "running" || raw.Phase != "stopping" ||
		raw.Options.JournalEvidence != cut || !sameLifecycleRequest(raw, op) {
		t.Fatalf("Stop intent did not preserve the accepted identity: %+v, %v, %v", raw, found, err)
	}
	// Simulate a successful rename followed by an unacknowledged write.
	// The in-memory receipt still carries the original accepted phase.
	recovered, err := server.readRestartUpdateStopIntent(op)
	if err != nil || recovered.Options.JournalEvidence != cut || recovered.Phase != "stopping" ||
		!sameLifecycleRequest(recovered, op) {
		t.Fatalf("uncertain write lost the durable cut: %+v, %v", recovered, err)
	}
	recovered.Options.JournalEvidence = strings.Repeat("d", 64)
	if _, err := server.readRestartUpdateStopIntent(recovered); err == nil {
		t.Fatal("an in-memory digest overrode the durable cut")
	}
	restarted, err := store.restartUpdateStore().load()
	if err != nil {
		t.Fatal(err)
	}
	paused := restarted[scope.Slug]
	if paused.State != "paused" || paused.Phase != "stopping" || !paused.Options.JournalExpected ||
		paused.Options.JournalEvidence != cut || paused.UpdateRetryable || !sameLifecycleRequest(paused, op) {
		t.Fatalf("reopened request lost Stop intent or claimed recovery: %+v", paused)
	}

	// An interrupted old receipt remains readable and cannot gain approval
	// for any cut after the fact.
	legacy := raw
	legacy.Options.JournalEvidence = ""
	if err := store.restartUpdateStore().saveOperation(op.Slug, &legacy); err != nil {
		t.Fatal(err)
	}
	server.operations[op.Slug] = legacy
	if err := server.commitSnajpagentUpdateStop(t.Context(), op.Slug, op.Options.TargetID, op.Options.JournalID, cut); err == nil {
		t.Fatal("an old Stop receipt acquired new cut evidence")
	}
}

func TestRestartUpdateSeparateReceiptPreservesOrdinaryHistory(t *testing.T) {
	store, err := newLifecycleOperationStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	update := restartUpdateFixtureOperation("example")
	ordinary := lifecycleOperation{Slug: update.Slug, Kind: "archive", State: "complete", Phase: "complete",
		StartedAt: update.StartedAt, UpdatedAt: update.UpdatedAt, Redirect: "/",
		Options: lifecycleOperationOptions{Mode: "complete"}}
	if err := store.saveOperation(ordinary.Slug, &ordinary); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	updates := store.restartUpdateStore()
	for _, finished := range []bool{false, true} {
		if finished {
			update.State, update.Phase = "complete", "complete"
			update.Options.JournalExpected = true
			update.Options.JournalEvidence = strings.Repeat("b", 64)
		}
		if err := updates.saveOperation(update.Slug, &update); err != nil {
			t.Fatal(err)
		}
		after, err := os.ReadFile(store.path)
		records, loadErr := store.loadReadOnly()
		if err != nil || loadErr != nil || !bytes.Equal(before, after) ||
			len(records) != 1 || !sameLifecycleOperation(records[ordinary.Slug], ordinary) {
			t.Fatal("restart changed the ordinary lifecycle store")
		}
	}
	if err := updates.saveOperation(ordinary.Slug, &ordinary); err == nil {
		t.Fatal("restart store accepted an ordinary receipt")
	}
	if err := store.saveOperation(update.Slug, &update); err == nil {
		t.Fatal("ordinary store accepted a restart receipt")
	}
	update.State, update.Phase = "paused", "stopping"
	ordinary.State = "running"
	err = mergeRestartUpdateReceipts(map[string]lifecycleOperation{ordinary.Slug: ordinary},
		map[string]lifecycleOperation{update.Slug: update})
	if err == nil {
		t.Fatal("two unresolved lifecycle owners were admitted")
	}
}

func TestRestartUpdateStatusHoldsWithoutNativeCompletion(t *testing.T) {
	fixture := newArchiveFixture(t)
	s, scope := fixture.server, fixture.audience.receipt
	op := restartUpdateFixtureOperation(scope.Slug)
	op.State, op.Phase = "paused", "stopping"
	op.Options.JournalExpected = true
	op.Options.SessionTargetID = s.restartUpdateSessionTarget(scope.Slug)
	s.operationMu.Lock()
	err := s.replaceLifecycleOperationLocked(scope.Slug, op)
	s.operationMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	status := s.observeRestartUpdate(t.Context(), op)
	if status.State != "paused" || status.Phase != "stopping" || status.UpdateRetryable ||
		!sameLifecycleRequest(status, op) {
		t.Fatalf("status inferred completion without native publication: %+v", status)
	}
	s.operationMu.Lock()
	raw, present, err := s.currentRestartUpdateReceipt(scope.Slug)
	s.operationMu.Unlock()
	if err != nil || !present || raw.State != "paused" || !raw.Options.JournalExpected {
		t.Fatalf("status changed durable acceptance: %+v, %v, %v", raw, present, err)
	}
}

func TestRestartUpdateRouteRejectsForeignOriginAndUnprovedOperator(t *testing.T) {
	s := newTestServer(t)
	path := "/api/sessions/example/restart-update"
	for _, tc := range []struct {
		origin string
		code   int
	}{
		{"https://foreign.example", http.StatusForbidden},
		{s.config.BaseURL, http.StatusNotFound},
	} {
		req := httptest.NewRequest(http.MethodPost, s.config.BaseURL+path, strings.NewReader(
			`{"targetId":"`+strings.Repeat("a", 64)+`"}`))
		req.Header.Set("Origin", tc.origin)
		reply := httptest.NewRecorder()
		s.route(reply, req)
		if reply.Code != tc.code {
			t.Errorf("origin %q: got %d, want %d", tc.origin, reply.Code, tc.code)
		}
	}
	if _, err := os.Stat(s.operationStore.restartUpdateStore().path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused request created a restart receipt: %v", err)
	}
}

func TestRestartUpdateBlocksCompetingLifecycleAndDismissal(t *testing.T) {
	fixture := newTestServer(t)
	s := &Server{config: fixture.config, hostProfile: fixture.hostProfile,
		operationStore: fixture.operationStore, operationContext: t.Context(),
		operations: make(map[string]lifecycleOperation), operationRevisions: make(map[string]uint64)}
	op := restartUpdateFixtureOperation("example")
	op.State, op.Error = "paused", restartUpdateUnproved
	s.operationMu.Lock()
	err := s.replaceLifecycleOperationLocked(op.Slug, op)
	s.operationMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	file := s.operationStore.restartUpdateStore().path
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	archive := httptest.NewRecorder()
	s.startLifecycleOperation(t.Context(), archive, op.Slug, "archive", "/", nil, lifecycleOperationOptions{}, "")
	dismiss := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, s.config.BaseURL+"/api/sessions/"+op.Slug+"/operation",
		strings.NewReader(`{"receiptId":"`+op.ReceiptID+`"}`))
	s.dismissLifecycleOperation(dismiss, request, op.Slug)
	for _, tc := range []struct {
		reply *httptest.ResponseRecorder
		want  string
	}{
		{archive, "This session has an unfinished update."},
		{dismiss, "You can’t dismiss an unfinished update."},
	} {
		var body map[string]string
		if tc.reply.Code != http.StatusConflict || json.Unmarshal(tc.reply.Body.Bytes(), &body) != nil ||
			len(body) != 1 || body["error"] != tc.want {
			t.Fatalf("expected the exact Update conflict, got %d %s", tc.reply.Code, tc.reply.Body)
		}
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("competing actions changed the saved Update: %v", err)
	}
}

func TestRestartUpdatePossibleEffectsSurvivePortalRestart(t *testing.T) {
	workspace, stateRoot := t.TempDir(), t.TempDir()
	store, err := newLifecycleOperationStore(workspace, stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	scope := SnajpagentReceiptScope{Workspace: workspace, UserStateRoot: stateRoot, WorkspaceName: "fixture", Slug: "example"}
	server := &Server{
		config:         Config{Workspace: workspace, WorkspaceName: scope.WorkspaceName, UserStateRoot: stateRoot},
		operationStore: store, operations: make(map[string]lifecycleOperation),
		operationRevisions: make(map[string]uint64),
	}
	op := restartUpdateFixtureOperation(scope.Slug)
	if err := server.replaceLifecycleOperationLocked(op.Slug, op); err != nil {
		t.Fatal(err)
	}
	wrong := op
	wrong.Attempt++
	if err := server.recordSnajpagentInterruptPossibility(t.Context(), wrong); err == nil {
		t.Fatal("retry authorized an interruption")
	}
	if err := server.recordSnajpagentInterruptPossibility(t.Context(), op); err != nil {
		t.Fatal(err)
	}
	if err := server.recordSnajpagentInterruptPossibility(t.Context(), op); err == nil {
		t.Fatal("same attempt authorized a second interruption")
	}
	restarted, err := store.restartUpdateStore().load()
	paused := restarted[scope.Slug]
	if err != nil || paused.State != "paused" || paused.Phase != "starting" || paused.Options.JournalExpected ||
		!sameLifecycleRequest(paused, op) || paused.Error != errSnajpagentRestartInterrupted.Error() {
		t.Fatalf("reopened request lost possible effects or changed its authority: %+v, %v", paused, err)
	}
}

func TestRestartUpdateExpiresOnlyProvedUnissuedReceipt(t *testing.T) {
	now := time.Now().UTC()
	expired := restartUpdateFixtureOperation("fixture")
	expired.State, expired.UpdateRetryable = "paused", true
	expired.Error = errSnajpagentRestartInterrupted.Error()
	expired.StartedAt = now.Add(-snajpagentRestartGrace).Format(time.RFC3339Nano)
	for _, tc := range []struct {
		name   string
		change func(*lifecycleOperation)
		finish bool
	}{
		{name: "exact original boundary", finish: true},
		{name: "deadline has not elapsed", change: func(op *lifecycleOperation) {
			op.StartedAt = now.Add(-snajpagentRestartGrace + time.Nanosecond).Format(time.RFC3339Nano)
		}},
		{name: "natural grace", change: func(op *lifecycleOperation) { op.Error = "" }, finish: true},
		{name: "running worker owns receipt", change: func(op *lifecycleOperation) { op.State = "running" }},
		{name: "possible Stop issue", change: func(op *lifecycleOperation) {
			op.Phase, op.Options.JournalExpected = "stopping", true
			op.Options.JournalEvidence = strings.Repeat("e", 64)
		}},
		{name: "cut without starting proof", change: func(op *lifecycleOperation) {
			op.Options.JournalEvidence = strings.Repeat("e", 64)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := expired
			if tc.change != nil {
				tc.change(&op)
			}
			result, finished := expireSnajpagentRestartStarting(op, now)
			if finished != tc.finish {
				t.Fatalf("finished = %t", finished)
			}
			if !finished {
				if !sameLifecycleOperation(result, op) {
					t.Fatal("unproved expiry changed the receipt")
				}
			} else {
				wantError := op.Error
				if wantError == "" {
					wantError = restartUpdateExpired
				}
				if result.State != "failed" || result.Phase != "not_started" ||
					result.UpdateRetryable || result.Error != wantError || !sameLifecycleRequest(result, op) {
					t.Fatalf("expiry lost exact request or warning: %+v", result)
				}
			}
		})
	}
}

func TestRestartUpdateExpiryChecksDurableStopBeforeProjection(t *testing.T) {
	fixture := newArchiveFixture(t)
	s, scope := fixture.server, fixture.audience.receipt
	op := restartUpdateFixtureOperation(scope.Slug)
	op.State = "paused"
	op.Error = errSnajpagentRestartInterrupted.Error()
	op.Options.SessionTargetID = s.restartUpdateSessionTarget(scope.Slug)
	op.StartedAt = time.Now().Add(-snajpagentRestartGrace - time.Second).Format(time.RFC3339Nano)
	saved := op
	saved.Phase, saved.Options.JournalExpected = "stopping", true
	saved.Options.JournalEvidence = strings.Repeat("e", 64)
	// Model an accepted rename whose result did not reach the in-memory
	// starting projection. A status read must preserve the stronger cut.
	if err := s.operationStore.restartUpdateStore().saveOperation(op.Slug, &saved); err != nil {
		t.Fatal(err)
	}
	got := s.observeRestartUpdate(t.Context(), op)
	if got.Phase != saved.Phase || got.State != saved.State || got.Options.JournalEvidence != saved.Options.JournalEvidence ||
		got.Error != saved.Error {
		t.Fatalf("expiry overwrote uncertain Stop intent: %+v", got)
	}
}

func TestRestartUpdateStaleRetryAndStatusCannotExtendInterruptedGrace(t *testing.T) {
	for _, viaRetry := range []bool{false, true} {
		name := "status"
		if viaRetry {
			name = "retry"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newArchiveFixture(t)
			s, scope := fixture.server, fixture.audience.receipt
			s.config.SnajpagentNew = &SnajpagentNewServices{CheckOperator: func(ctx context.Context) error { return ctx.Err() }}
			op := restartUpdateFixtureOperation(scope.Slug)
			op.State, op.UpdateRetryable = "paused", true
			op.Error = errSnajpagentRestartInterrupted.Error()
			op.Options.SessionTargetID = s.restartUpdateSessionTarget(scope.Slug)
			op.StartedAt = time.Now().Add(-snajpagentRestartGrace - time.Second).Format(time.RFC3339Nano)
			s.operationMu.Lock()
			err := s.replaceLifecycleOperationLocked(scope.Slug, op)
			s.operationMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if viaRetry {
				current, exists, revision := s.captureLifecycleOperation(scope.Slug)
				reply := httptest.NewRecorder()
				s.acceptRestartUpdate(t.Context(), reply, scope.Slug, current, exists, revision, op.ReceiptID, op.Options, false, false)
				if reply.Code != http.StatusConflict || !strings.Contains(reply.Body.String(), op.Error) {
					t.Fatalf("stale retry = %d, %s", reply.Code, reply.Body.String())
				}
			} else if status := s.refreshRestartUpdateStatus(t.Context(), op); status.UpdateRetryable || status.Phase != "not_started" {
				t.Fatalf("status still offers Retry: %+v", status)
			}
			saved, found, err := readSnajpagentUpdateReceipt(scope)
			if err != nil || !found || saved.State != "failed" || saved.Phase != "not_started" || saved.Error != op.Error ||
				saved.UpdateRetryable || !sameLifecycleRequest(saved, op) {
				t.Fatalf("expiry reopened the worker or lost the warning: %+v, %v", saved, err)
			}
		})
	}
}

func TestRestartUpdateGoalNoticeDoesNotChangeRetainedReceipt(t *testing.T) {
	store, err := newLifecycleOperationStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{operationStore: store, operations: make(map[string]lifecycleOperation),
		operationRevisions: make(map[string]uint64)}
	op := restartUpdateFixtureOperation("example")
	op.State, op.Error = "paused", errSnajpagentRestartInterrupted.Error()
	if err := s.replaceLifecycleOperationLocked(op.Slug, op); err != nil {
		t.Fatal(err)
	}
	path := store.restartUpdateStore().path
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s.recordRestartUpdateGoalNotice(op, &snajpagentRestartGoal{expected: true})
	encoded, err := json.Marshal(s.restartUpdateStatusProjection(op))
	if err != nil || !bytes.Contains(encoded, []byte(`"goalResumeOutcome":"unconfirmed"`)) ||
		!bytes.Contains(encoded, []byte(snajpagentRestartPossibleEffects)) || bytes.Contains(encoded, []byte("stay paused")) {
		t.Fatalf("display projection = %s, %v", encoded, err)
	}
	s.recordRestartUpdateGoalNotice(op, &snajpagentRestartGoal{expected: true, resumed: true})
	encoded, err = json.Marshal(s.restartUpdateStatusProjection(op))
	if err != nil || !bytes.Contains(encoded, []byte(`"goalResumeOutcome":"resumed"`)) {
		t.Fatalf("committed display projection = %s, %v", encoded, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("notice changed the retained receipt: %v", err)
	}
	reopened, err := store.restartUpdateStore().loadReadOnly()
	if err != nil || !sameLifecycleOperation(reopened[op.Slug], op) {
		t.Fatalf("ordinary reader = %+v, %v", reopened, err)
	}
	cold := &Server{operations: reopened}
	if got, ok := cold.restartUpdateStatusProjection(op).(lifecycleOperation); !ok || !sameLifecycleOperation(got, op) {
		t.Fatalf("restart reconstructed a goal outcome: %+v", got)
	}
	retry := op
	retry.Attempt++
	if _, ok := s.restartUpdateStatusProjection(retry).(lifecycleOperation); !ok {
		t.Fatal("retry inherited a goal outcome")
	}
	crossed := op
	crossed.Options.JournalID = strings.Repeat("b", 64)
	if _, ok := s.restartUpdateStatusProjection(crossed).(lifecycleOperation); !ok {
		t.Fatal("crossed journal inherited a goal outcome")
	}
}

func TestRestartUpdateGoalUncertaintyRequiresExactInterruptedStop(t *testing.T) {
	op := restartUpdateFixtureOperation("example")
	op.State, op.Phase, op.Error = "paused", "stopping", errSnajpagentRestartInterrupted.Error()
	op.Options.JournalExpected, op.Options.JournalEvidence = true, strings.Repeat("b", 64)
	for _, tc := range []struct {
		name   string
		change func(*lifecycleOperation)
	}{
		{name: "natural", change: func(op *lifecycleOperation) { op.Error = "" }},
		{name: "pre-Stop", change: func(op *lifecycleOperation) {
			op.Phase, op.Options.JournalExpected, op.Options.JournalEvidence = "starting", false, ""
		}},
		{name: "unproved Stop", change: func(op *lifecycleOperation) { op.Options.JournalEvidence = "" }},
		{name: "ongoing", change: func(op *lifecycleOperation) { op.State = "running" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			change := op
			tc.change(&change)
			s := &Server{operations: map[string]lifecycleOperation{op.Slug: change}}
			if got, ok := s.restartUpdateStatusProjection(change).(lifecycleOperation); !ok || !sameLifecycleOperation(got, change) {
				t.Fatalf("unrelated status received goal uncertainty: %+v", got)
			}
		})
	}
	s := &Server{operations: map[string]lifecycleOperation{op.Slug: op}}
	s.recordRestartUpdateGoalNotice(op, &snajpagentRestartGoal{expected: true, resumed: true})
	op.State, op.Phase = "complete", "complete"
	replacement := op
	replacement.ReceiptID = strings.Repeat("c", 32)
	for _, tc := range []struct {
		name       string
		operations map[string]lifecycleOperation
		outcome    string
	}{
		{name: "current", operations: map[string]lifecycleOperation{op.Slug: op}, outcome: "resumed"},
		{name: "dismissed", outcome: "unconfirmed"},
		{name: "replaced", operations: map[string]lifecycleOperation{op.Slug: replacement}, outcome: "unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The status reader captured op before the current entry changed.
			s.operations = tc.operations
			got, ok := s.restartUpdateStatusProjection(op).(restartUpdateResponse)
			if !ok {
				t.Fatalf("captured status did not project the %q outcome", tc.outcome)
			}
			display := op
			display.Error = snajpagentRestartPossibleEffects
			if got.GoalResumeOutcome != tc.outcome || !sameLifecycleOperation(got.lifecycleOperation, display) {
				t.Fatalf("captured status = %+v, want %q with the possible-effects warning", got, tc.outcome)
			}
		})
	}
	other := op
	other.Attempt++
	s.operations = map[string]lifecycleOperation{op.Slug: other}
	if got, ok := s.restartUpdateStatusProjection(other).(restartUpdateResponse); !ok || got.GoalResumeOutcome != "unconfirmed" {
		t.Fatalf("stale notice crossed an attempt: %+v", got)
	}
}
