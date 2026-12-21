package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func TestSnajpagentDurableSendHTTPAdmissionBeforeNative(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	operator := true
	f.server.config.SnajpagentNew = &SnajpagentNewServices{
		DurableSend: true, GatewayTurns: GatewayTurnsWrite,
		PairedWriter: &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot, AllowsDirectReadmission: true},
		CheckOperator: func(ctx context.Context) error {
			if !operator {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		},
	}
	// The production startup gate is separately tested by the worker.
	// Keep its wake channel but never launch a dispatcher in this test.
	f.server.snajpagentDurableSendWake = make(chan struct{}, 1)
	landingPath := "/" + f.audience.receipt.Slug + "/"
	landing := f.mountedRequest(t, landingPath, "", nil)
	if strings.Contains(landing.Body.String(), "data-durable-delivery") {
		t.Fatal("uninitialized store was advertised")
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error { return store.InitializeIntake(t.Context()) })
	landing = f.mountedRequest(t, landingPath, "", nil)
	f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if f.grant == nil || !strings.Contains(landing.Body.String(), `data-durable-delivery="2"`) {
		t.Fatalf("initialized local intake was not advertised, status=%d", landing.Code)
	}
	scope := f.grant.scope
	path := f.config.BaseURL + "/codex/conversations/" + f.audience.receipt.Slug + "/deliveries"
	call := func(method, suffix, token, body string) *protectedHistoryResponse {
		t.Helper()
		request := httptest.NewRequestWithContext(t.Context(), method, path+suffix, strings.NewReader(body))
		request.Header.Set("Origin", f.config.BaseURL)
		request.Header.Set(snajpagentConversationScopeHeader, token)
		if method != http.MethodPost {
			request.Body = http.NoBody
		}
		response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		f.server.Handler().ServeHTTP(&protectedDirectHTTPResponse{response}, request)
		return response
	}
	var collection backend.DeliveryCollectionV2
	response := call(http.MethodGet, "", scope, "")
	if err := json.Unmarshal(response.Body.Bytes(), &collection); err != nil || response.Code != 200 ||
		!collection.CanEnqueue || collection.Scope == scope || !strings.Contains(landing.Body.String(), `data-delivery-selection="`+collection.Selection+`"`) {
		t.Fatalf("unexpected intake metadata %d %v %v", response.Code, collection, err)
	}

	lead, err := f.server.openProtectedHistoryLead(t.Context(), f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	defer lead.release()
	unlock, err := lead.lockDeliveryDestination(t.Context(), f.server, lead.audience.handle.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	nativePins, nativeReads, nativeOpens, nativeConnections := f.pins.Load(), f.reads.Load(), f.opens.Load(), f.connects.Load()
	hostInspects, workerInspects := f.host.hostInspects.Load(), f.host.inspections.Load()
	id := "11111111-1111-4111-8111-111111111111"
	makeInput := func(id, text, selection string) string {
		body, err := json.Marshal(backend.DeliveryRequestV2{
			Version: 2, ClientUserMessageID: id, Message: text, Selection: selection, Mode: backend.DeliverySend,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	input := makeInput(id, "ordinary message", collection.Selection)
	response = call(http.MethodPost, "", scope, input)
	var first backend.DeliveryStatusV2
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil || response.Code != 202 ||
		first.State != backend.DeliveryQueued || first.Receipt != nil || first.ClientUserMessageID != id ||
		first.Scope != collection.Scope || strings.Contains(response.Body.String(), "ordinary message") {
		t.Fatalf("durable admission without native readiness failed: %d %s %v", response.Code, response.Body, err)
	}
	if response := call(http.MethodPost, "", scope, makeInput(id, "changed", collection.Selection)); response.Code != 409 {
		t.Fatalf("same ID changed request: %d", response.Code)
	}

	stopStore := stop.Store{Root: f.server.config.UserStateRoot}
	stopDir, err := stopStore.RetainedDirectory(lead.audience.handle.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stopDir, 0700); err != nil {
		t.Fatal(err)
	}
	stopFixture := f.directFixture(directHTTPText)
	stopFixture.deliveryClaimFixture.stopDir = stopDir
	stopPath := writeDeliveryClaimStop(t, stopFixture.deliveryClaimFixture, true)
	var changed backend.DeliveryCollectionV2
	response = call(http.MethodGet, "", scope, "")
	if err := json.Unmarshal(response.Body.Bytes(), &changed); err != nil || response.Code != 200 ||
		!changed.CanEnqueue || changed.Selection == collection.Selection {
		t.Fatalf("fixture did not prove a different local selector: %d %s", response.Code, response.Body)
	}
	checkStatus := func(response *protectedHistoryResponse, code int, want backend.DeliveryStatusV2) {
		t.Helper()
		var got backend.DeliveryStatusV2
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != code || got != want {
			t.Fatalf("unexpected delivery status: %d %s (want %d %+v)", response.Code, response.Body, code, want)
		}
	}
	// If original admission won, a stale retry recovers its unchanged row.
	checkStatus(call(http.MethodPost, "", scope, input), 202, first)
	if response := call(http.MethodPost, "", scope, makeInput(id, "ordinary message", changed.Selection)); response.Code != 409 {
		t.Fatalf("retry replaced the original selector: %d %s", response.Code, response.Body)
	}
	select {
	case <-f.server.snajpagentDurableSendWake:
	default:
		t.Fatal("fresh admission did not wake the worker")
	}
	// If refusal won, the same original POST remains refused after reversion.
	staleID := "33333333-3333-4333-8333-333333333333"
	stale := makeInput(staleID, "ordinary message", collection.Selection)
	response = call(http.MethodPost, "", scope, stale)
	var refused backend.DeliveryStatusV2
	if err := json.Unmarshal(response.Body.Bytes(), &refused); err != nil || response.Code != 202 ||
		refused.State != backend.DeliveryNotSent || refused.Mode != backend.DeliverySend || refused.Scope != collection.Scope ||
		refused.ClientUserMessageID != staleID || refused.Receipt != nil || refused.Sequence <= first.Sequence {
		t.Fatalf("stale retry did not record terminal no-issue: %d %s", response.Code, response.Body)
	}
	select {
	case <-f.server.snajpagentDurableSendWake:
		t.Fatal("stale refusal woke the worker")
	default:
	}
	ref := lead.audience.handle.Conversation
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		row, err := store.LoadIntake(t.Context(), inputdelivery.ManagedIntakeKey{
			Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: staleID,
		})
		if err != nil {
			return err
		}
		if row.State != inputdelivery.ManagedIntakeNotSent || row.Attempt != 0 || row.Head ||
			row.NextAttemptMS != 0 || row.Native != nil || row.Request == nil ||
			row.Request.SelectionSHA256 != collection.Selection || row.Request.Message != "ordinary message" {
			return fmt.Errorf("incorrect exact terminal refusal: %+v", row)
		}
		return nil
	})
	if err := os.Remove(stopPath); err != nil {
		t.Fatal(err)
	}
	var reverted backend.DeliveryCollectionV2
	response = call(http.MethodGet, "", scope, "")
	if err := json.Unmarshal(response.Body.Bytes(), &reverted); err != nil || response.Code != 200 ||
		reverted.Selection != collection.Selection {
		t.Fatalf("fixture did not restore the original selector: %d %s", response.Code, response.Body)
	}
	checkStatus(call(http.MethodPost, "", scope, stale), 202, refused)
	checkStatus(call(http.MethodDelete, "/"+staleID, scope, ""), 200, refused)
	if response := call(http.MethodPost, "", scope, makeInput(staleID, "changed", collection.Selection)); response.Code != 409 {
		t.Fatalf("terminal ID allowed replacement text: %d %s", response.Code, response.Body)
	}
	// Drop can win before the first admission and survives a delayed exact POST.
	droppedID := "22222222-2222-4222-8222-222222222222"
	for _, method := range []string{http.MethodDelete, http.MethodPost} {
		suffix, body, want := "/"+droppedID, "", 200
		if method == http.MethodPost {
			suffix, body, want = "", makeInput(droppedID, "ordinary message", collection.Selection), 202
		}
		response := call(method, suffix, scope, body)
		if response.Code != want || !strings.Contains(response.Body.String(), `"state":"withdrawn"`) {
			t.Fatalf("late POST resurrected a Drop tombstone: %d %s", response.Code, response.Body)
		}
	}
	// An unsettled Stop blocks fresh admission without revoking withdrawal.
	writeDeliveryClaimStop(t, stopFixture.deliveryClaimFixture, false)

	// Ignore the first acknowledgement and recover via a fresh landing/grant.
	f.server.snajpagentHistory.retireHistoryGrant(f.grant)
	landing = f.mountedRequest(t, landingPath, "", nil)
	if strings.Contains(landing.Body.String(), "data-delivery-selection") ||
		!strings.Contains(landing.Body.String(), `data-durable-delivery="2"`) {
		t.Fatal("fresh same-owner landing did not retain status without an enqueue selection")
	}
	f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if f.grant == nil || scope == f.grant.scope {
		t.Fatal("fixture did not obtain a new grant")
	}
	if response := call(http.MethodGet, "/"+id, scope, ""); response.Code != 404 {
		t.Fatalf("retired grant exposed durable status: %d", response.Code)
	}
	scope = f.grant.scope
	response = call(http.MethodGet, "/"+id, scope, "")
	var recovered backend.DeliveryStatusV2
	if err := json.Unmarshal(response.Body.Bytes(), &recovered); err != nil || response.Code != 200 || recovered != first {
		t.Fatalf("fresh grant did not recover exact immutable acknowledgement: %d %s %v", response.Code, response.Body, err)
	}
	checkStatus(call(http.MethodGet, "/"+staleID, scope, ""), 200, refused)
	checkStatus(call(http.MethodPost, "", scope, stale), 202, refused)
	checkStatus(call(http.MethodPost, "", scope, input), 202, first)
	heldID := "44444444-4444-4444-8444-444444444444"
	response = call(http.MethodPost, "", scope, makeInput(heldID, "ordinary message", collection.Selection))
	if response.Code != 503 || !strings.Contains(response.Body.String(), "delivery_unavailable") {
		t.Fatalf("unproved selection did not give a transient hold: %d %s", response.Code, response.Body)
	}
	if response := call(http.MethodGet, "/"+heldID, scope, ""); response.Code != 404 {
		t.Fatalf("unproved selection acquired a terminal ID: %d %s", response.Code, response.Body)
	}
	response = call(http.MethodGet, "", scope, "")
	var held backend.DeliveryCollectionV2
	if err := json.Unmarshal(response.Body.Bytes(), &held); err != nil || response.Code != 200 || held.CanEnqueue ||
		held.Selection != "" || !slices.Equal(held.Modes, []backend.DeliveryMode{backend.DeliverySend}) {
		t.Fatalf("collection confused enqueue readiness and write authority: %d %v %v", response.Code, held, err)
	}
	f.send.Store(false)
	if response := call(http.MethodDelete, "/"+id, scope, ""); response.Code != 403 {
		t.Fatalf("revoked write authority permitted withdrawal: %d %s", response.Code, response.Body)
	}
	f.send.Store(true)
	response = call(http.MethodDelete, "/"+id, scope, "")
	var withdrawn backend.DeliveryStatusV2
	if err := json.Unmarshal(response.Body.Bytes(), &withdrawn); err != nil || response.Code != 200 ||
		withdrawn.State != backend.DeliveryWithdrawn || withdrawn.Sequence != first.Sequence {
		t.Fatalf("exact queued Drop required an enqueue selection: %d %s %v", response.Code, response.Body, err)
	}

	operator = false
	if response := call(http.MethodGet, "", scope, ""); response.Code != 404 {
		t.Fatalf("operator denial exposed the inbox: %d", response.Code)
	}
	if response := call(http.MethodDelete, "/"+id, scope, ""); response.Code != 404 {
		t.Fatalf("operator denial permitted withdrawal: %d", response.Code)
	}
	if f.pins.Load() != nativePins || f.reads.Load() != nativeReads || f.opens.Load() != nativeOpens || f.connects.Load() != nativeConnections ||
		f.host.hostInspects.Load() != hostInspects || f.host.inspections.Load() != workerInspects {
		t.Fatal("intake or status performed a native readiness, History, or controller operation")
	}
}

func TestSnajpagentDurableSendHTTPFullRestart(t *testing.T) {
	for _, outcome := range []string{"slow owner", "settings superseded", "Stop superseded",
		"quiet pin hold", "pre-commit deadline", "post-commit deadline", "post-commit hold", "shutdown"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			const changedModel = "gpt-6-durable-fixture"
			f, _ := retainedFullComposerFixtureWithGoals(t, true, changedModel)
			s := f.server
			installed := s.config.SnajpagentNew
			installed.DurableSend = true
			installed.PairedWriter.AllowsDirectReadmission = true
			operator := true
			var operatorCalls atomic.Int32
			installed.CheckOperator = func(ctx context.Context) error {
				operatorCalls.Add(1)
				if !operator {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			}
			// Hold dispatch during the ACK and exercise restart discovery without
			// borrowing the old grant or issuing any subsequent browser request.
			s.snajpagentDurableSendWake = make(chan struct{}, 1)
			scope := f.audience.receipt
			teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
			if err != nil {
				t.Fatal(err)
			}
			bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
			original, err := bindings.LoadRetained(scope.Slug)
			if err != nil {
				t.Fatal(err)
			}
			member := teamruntime.SnajpagentRosterMember{
				Selection: teamruntime.MemberSpec{Role: "implementer", Address: "implementer0", Model: "gpt-6",
					Effort: "high", Behavior: "implementer", Access: "workspace_write"},
				AddID: "12345678-1234-4234-8234-123456789abc", Incarnation: planDigest("fixture seat"), AddedAt: time.Now().UTC(),
				PriorBindingRevision: original.Revision, GrantDigest: planDigest("fixture grant"), CatalogDigest: planDigest("fixture catalog"),
				PackageRoot: s.config.PackageRoot, ExecutionAccess: "full_access", ToolPolicyDigest: planDigest("fixture tool policy"),
				ConfigDigest: planDigest("fixture member config"),
			}
			added := teamruntime.NewSnajpagentRoster(original)
			added.Revision, added.Members = 1, []teamruntime.SnajpagentRosterMember{member}
			func() {
				runtime, err := session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, scope.Slug)
				if err != nil {
					t.Fatal(err)
				}
				defer runtime.Close()
				unlock, err := teams.LockOperation(ctx, scope.Slug)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				check := func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
					if ref != added.Scope() || id != original.CreationReceiptID {
						return sessionlaunch.ErrConflict
					}
					return ctx.Err()
				}
				if err := teams.CompleteSnajpagentRoster(ctx, bindings, original, nil, added, check,
					func(ctx context.Context, _ teamruntime.SnajpagentRosterMember) error { return ctx.Err() }); err != nil {
					t.Fatal(err)
				}
			}()

			lead, err := s.openProtectedHistoryLead(ctx, scope)
			if err != nil {
				t.Fatal(err)
			}
			goalScope := snajpagentGoalPreference(lead.receipt, lead.custody.Owner.SessionID)
			if err := s.snajpagentGoalStore().Save(userstate.GoalPolicy{Schema: 1, Scope: goalScope, Enabled: true}); err != nil {
				t.Fatal(err)
			}
			ref, owner := lead.audience.handle.Conversation, lead.custody.Owner
			if !lead.teamHeld || lead.binding.Revision != 4 || lead.originalBinding.Revision != 3 ||
				!lead.custody.Spec.Worker.FixedPrimarySelection || lead.receipt.Request.Team == nil {
				t.Fatal("fixture did not bind Full under different original and current Team revisions")
			}
			initial := sessionview.PrimarySettings{Provider: lead.selection.Provider, Model: lead.selection.Model, Effort: lead.selection.Effort}
			current := initial
			current.Model = changedModel
			wire := f.directFixture(directHTTPText)
			selectionScope := primaryselection.Scope{
				Session: ref.Session, DeletionEpoch: lead.audience.deletionEpoch, ReceiptID: lead.receipt.ReceiptID,
				ReceiptSHA256: lead.audience.receiptSHA256, LeadIncarnation: ref.Incarnation,
				NativeSessionID: owner.SessionID, BindingRevision: lead.originalBinding.Revision,
			}
			origin := primaryselection.Origin{
				Package: lead.custody.Spec.Descriptor.AppStorePath, Invocation: lead.custody.Running.InvocationRef,
				MainPID: lead.custody.Running.MainPID, Supervisor: lead.custody.Supervisor.WorkerHost(), Worker: lead.custody.Worker, Owner: owner,
			}
			hostProvider := lead.selection.HostProvider
			lead.release()

			const firstSelection = "8dd243a3-083d-4c54-ba42-eb5334a289eb"
			firstRevision := planDigest("first persisted selection")
			currentRevision := planDigest("current live selection")
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if err := store.InitializeIntake(ctx); err != nil {
					return err
				}
				return seedJoinedFullSelection(ctx, store, selectionScope, origin, hostProvider,
					firstSelection, initial, current, firstRevision, currentRevision, 8)
			})

			landing := f.mountedRequest(t, "/"+scope.Slug+"/", "", nil)
			grant, _ := s.snajpagentHistory.observedHistoryGrant(scope)
			if grant == nil || landing.Code != http.StatusOK || !strings.Contains(landing.Body.String(), "data-durable-delivery") {
				t.Fatalf("durable Full landing status %d, advertised=%t", landing.Code, strings.Contains(landing.Body.String(), "data-durable-delivery"))
			}
			call := func(method, suffix, body string) *protectedHistoryResponse {
				t.Helper()
				request := httptest.NewRequestWithContext(ctx, method,
					f.config.BaseURL+"/codex/conversations/"+scope.Slug+"/deliveries"+suffix, strings.NewReader(body))
				request.Header.Set("Origin", f.config.BaseURL)
				request.Header.Set(snajpagentConversationScopeHeader, grant.scope)
				if method != http.MethodPost {
					request.Body = http.NoBody
				}
				response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
				s.Handler().ServeHTTP(&protectedDirectHTTPResponse{response}, request)
				return response
			}
			var collection backend.DeliveryCollectionV2
			res := call(http.MethodGet, "", "")
			if err := json.Unmarshal(res.Body.Bytes(), &collection); err != nil || res.Code != http.StatusOK || !collection.CanEnqueue {
				t.Fatalf("Full intake collection = %d, %s", res.Code, res.Body)
			}
			request, err := json.Marshal(backend.DeliveryRequestV2{
				Version: 2, ClientUserMessageID: directHTTPBrowserID, Mode: backend.DeliverySend,
				Message: directHTTPText, Selection: collection.Selection,
			})
			if err != nil {
				t.Fatal(err)
			}
			var ack backend.DeliveryStatusV2
			res = call(http.MethodPost, "", string(request))
			if err := json.Unmarshal(res.Body.Bytes(), &ack); err != nil || res.Code != http.StatusAccepted ||
				ack.State != backend.DeliveryQueued || ack.Receipt != nil || f.pins.Load() != 0 || f.connects.Load() != 0 {
				t.Fatalf("POST did not acknowledge waiting before native work = %d, %s", res.Code, res.Body)
			}
			key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: directHTTPBrowserID}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				row, err := store.LoadIntake(ctx, key)
				if err != nil || row.Destination.BindingRevision != original.Revision || row.Attempt != 0 {
					return fmt.Errorf("HTTP saved the wrong binding or linked native work early: %v", err)
				}
				return nil
			})
			if outcome == "settings superseded" {
				next := current
				next.Effort = "xhigh"
				f.withStore(t, func(store *inputdelivery.ManagedStore) error {
					return seedJoinedFullSelection(ctx, store, selectionScope, origin, hostProvider,
						"1151df8d-9095-41a7-9657-4e51d39f0246", current, next, currentRevision, planDigest("later settings"), 10)
				})
				current = next
			}
			if outcome == "Stop superseded" {
				store := stop.Store{Root: f.config.UserStateRoot}
				dir, err := store.RetainedDirectory(ref)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				path := writeDeliveryClaimStop(t, deliveryClaimFixture{server: s, stopDir: dir, claim: wire.claim}, true)
				saved, err := store.Load(ref)
				if err != nil {
					t.Fatal(err)
				}
				bound := stop.Bound(wire.intent.Frontier)
				saved.Initial, saved.FinalIdle, saved.Pause.Receipt.Watermark = bound, bound, bound
				saved.Goals.GoalSetRevision = 1
				saved.Pause.Receipt.Request.GoalSetRevision = 1
				saved.Pause.Receipt.GoalSetRevision = 1
				raw, err := json.Marshal(saved)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}

			s.snajpagentHistory.retireHistoryGrant(grant)
			operator = false
			previousOperatorCalls := operatorCalls.Load()
			teamsConfig := s.installedTeams
			f.reopenPaired(t, GatewayTurnsWrite)
			s = f.server
			s.installedTeams, s.config.SnajpagentNew = teamsConfig, installed
			var logged bytes.Buffer
			s.config.Logger = log.New(&logged, "", 0)
			inspectBefore := f.host.hostInspects.Load()
			entered := make(chan struct{})
			f.host.inspect = func(ctx context.Context, n int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
				switch outcome {
				case "slow owner":
					return fresh, waitDurableFixtureInspect(ctx)
				case "pre-commit deadline":
					if n-inspectBefore == 2 {
						<-ctx.Done()
						return fresh, ctx.Err()
					}
				case "post-commit deadline":
					if n-inspectBefore == 3 {
						<-ctx.Done()
						return fresh, ctx.Err()
					}
				case "shutdown":
					close(entered)
					<-ctx.Done()
					return fresh, ctx.Err()
				case "post-commit hold":
					if n-inspectBefore == 3 {
						return fresh, errors.New("private fixture owner detail")
					}
				}
				return fresh, ctx.Err()
			}
			var auth unix.Stat_t
			if err := unix.Lstat(installed.AuthDirectory, &auth); err != nil {
				t.Fatal(err)
			}
			f.native.pin = func(ctx context.Context, dotdir, executable string, currentOwner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
				if outcome == "quiet pin hold" {
					return snajpagentDirectPin{}, fmt.Errorf("%w: private fixture pin detail", errSnajpagentDirectActivePin)
				}
				f.pins.Add(1)
				pin, err := f.config.SnajpagentHistory.protected.open(ctx, nil, snajpagentProtectedSourceRequest{
					dotdir: dotdir, executable: executable, cgroup: group, owner: currentOwner, ref: ref,
					initialID: f.initialID, initialSequence: f.initialSeq, paging: true,
				})
				if err != nil {
					return snajpagentDirectPin{}, err
				}
				observe := func(ctx context.Context) (sessionview.State, error) {
					state, err := pin.observe(ctx)
					state.Provider, state.Model, state.Effort = current.Provider, current.Model, current.Effort
					state.ManagedNewOffV1 = false
					state.GoalPolicy = sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive, Enabled: true, Generation: 1}
					state.ActiveGoals.GoalSetRevision = 1
					state.SettingsRevision = currentRevision
					state.AuthDirectory = sessionview.ManagedAuthDirectory{Device: uint64(auth.Dev), Inode: auth.Ino}
					return state, err
				}
				state, err := observe(ctx)
				if err != nil {
					pin.close()
					return snajpagentDirectPin{}, err
				}
				return snajpagentDirectPin{snapshot: pin.snapshot, initial: state, observe: observe, close: pin.close}, nil
			}
			postCommit := outcome == "post-commit hold" || outcome == "post-commit deadline"
			var submitted atomic.Int32
			var peerError atomic.Pointer[error]
			f.native.connect = func(ctx context.Context, _, _ string, got ownerlaunch.Owner, _ string) (*sessionview.Client, func(context.Context) error, error) {
				f.connects.Add(1)
				if (outcome != "slow owner" && outcome != "pre-commit deadline" && !postCommit) || got != owner {
					return nil, nil, errors.New("retired or mismatched Full admission reached native")
				}
				identity := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
				run := func(w *initialInputWirePeer) error {
					features := []string{"observe", "control", "receipts", sessionview.DirectSubmitCapability,
						sessionview.GoalReadCapability, sessionview.GoalPolicyCapability, sessionview.GoalMutateCapability}
					if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
						"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID, "features": features,
					}); err != nil {
						return err
					}
					bound := wire.intent.Frontier
					if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
						"schema": 4, "seq": bound.Sequence, "end": bound.End, "sha256": bound.SHA256,
						"active": false, "active_turn_id": nil, "active_goal_count": 0, "goal_set_revision": 1,
						sessionview.GoalPolicyMarker: initialInputFrame{
							"selectable": false, "policy_generation": 1, "enabled": true, "phase": "active",
						},
						"provider": current.Provider, "model": current.Model,
						"effort": current.Effort, "service_tier": "", "settings_revision": currentRevision,
						"managed_auth_directory_v1": initialInputFrame{"dev": fmt.Sprint(auth.Dev), "ino": fmt.Sprint(auth.Ino)},
					}}); err != nil {
						return err
					}
					if outcome == "pre-commit deadline" || postCommit {
						if err := wire.bindWire(w); err != nil {
							return err
						}
						if postCommit {
							frame, err := w.read()
							if err != nil {
								return err
							}
							id, _ := frame["id"].(string)
							if len(frame) != 2 || frame["type"] != "receipt" || !snajpagentNativeID.MatchString(id) {
								return errors.New("expected original receipt miss before issue")
							}
							if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "unknown"}); err != nil {
								return err
							}
						}
						return w.closed()
					}
					proved, err := acceptDurableWorkerDirect(w, wire)
					if err != nil {
						return err
					}
					submitted.Add(1)
					if err := w.reply(proved.reply(sessionview.Committed, bound.Sequence+1, "input_received")); err != nil {
						return err
					}
					return w.closed()
				}
				socket, _ := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
					err := run(w)
					if err != nil {
						peerError.Store(&err)
					}
					return err
				})
				client, err := sessionview.Dial(ctx, socket, identity)
				return client, context.Context.Err, err
			}
			if outcome == "shutdown" {
				if err := s.startSnajpagentDurableSend(ctx); err != nil {
					t.Fatal(err)
				}
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("worker did not enter the cancellable owner check")
				}
				s.Close()
				f.withStore(t, func(store *inputdelivery.ManagedStore) error {
					row, err := store.LoadIntake(ctx, key)
					if err != nil || row.State != inputdelivery.ManagedIntakeQueued || row.Attempt != 0 || f.connects.Load() != 0 {
						return fmt.Errorf("shutdown changed the unissued head: %v", err)
					}
					return nil
				})
				return
			}
			holds := map[string]struct {
				stage, check, outcome string
				state                 inputdelivery.ManagedIntakeState
				attempt               int64
			}{
				"quiet pin hold":       {"pin", "none", "held", inputdelivery.ManagedIntakeQueued, 0},
				"pre-commit deadline":  {"pre_commit", "inspect", "deadline", inputdelivery.ManagedIntakeQueued, 0},
				"post-commit deadline": {"post_commit", "inspect", "deadline", inputdelivery.ManagedIntakeDispatching, 1},
				"post-commit hold":     {"post_commit", "inspect", "held", inputdelivery.ManagedIntakeDispatching, 1},
			}
			if hold, ok := holds[outcome]; ok {
				f.withStore(t, func(store *inputdelivery.ManagedStore) error {
					row, err := store.LoadIntake(ctx, key)
					if err != nil {
						return err
					}
					pass := ctx
					if strings.HasSuffix(outcome, "deadline") {
						var cancel context.CancelFunc
						pass, cancel = context.WithTimeout(ctx, 600*time.Millisecond)
						defer cancel()
					}
					s.processSnajpagentDurableSend(pass, store, row)
					current, err := store.LoadIntake(ctx, key)
					if err != nil {
						return err
					}
					if current.State != hold.state || current.Attempt != hold.attempt || submitted.Load() != 0 ||
						(current.Native != nil) != (hold.attempt != 0) {
						return fmt.Errorf("unexpected held row state=%s attempt=%d frames=%d", current.State, current.Attempt, submitted.Load())
					}
					if current.Native != nil {
						linked, err := store.LoadIntakeAttempt(ctx, current)
						if err != nil || linked.InputProof.State != "" {
							return fmt.Errorf("post-commit failure invented native proof: %v", err)
						}
					}
					return nil
				})
				want := fmt.Sprintf("protected_durable_send_held stage=%s check=%s outcome=%s duration_ms=", hold.stage, hold.check, hold.outcome)
				if lines := logged.String(); strings.Count(lines, "protected_durable_send_held") != 1 || !strings.Contains(lines, want) ||
					strings.Contains(lines, "private fixture") || strings.Contains(lines, directHTTPText) ||
					strings.Contains(lines, scope.Slug) || strings.Contains(lines, key.ID) {
					t.Fatalf("unsafe or inaccurate worker hold diagnostic: %q", lines)
				}
				return
			}
			var nextKey inputdelivery.ManagedIntakeKey
			if outcome == "slow owner" {
				f.withStore(t, func(store *inputdelivery.ManagedStore) error {
					row, err := store.LoadIntake(ctx, key)
					if err != nil {
						return err
					}
					nextKey = row.Key
					nextKey.Session.Slug = "2026-12-21-independent-destination"
					dest := row.Destination
					dest.Handle.Conversation.Session = nextKey.Session
					_, err = store.AdmitIntake(ctx, nextKey, dest, *row.Request, context.Context.Err)
					return err
				})
			}
			if err := s.startSnajpagentDurableSend(ctx); err != nil {
				t.Fatal(err)
			}
			want, effects := inputdelivery.ManagedIntakeNotSent, int32(0)
			if outcome == "slow owner" {
				want, effects = inputdelivery.ManagedIntakeSent, 1
			}
			waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			independentProgress := nextKey == (inputdelivery.ManagedIntakeKey{})
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				for waitCtx.Err() == nil {
					if peerErr := peerError.Load(); peerErr != nil {
						return *peerErr
					}
					row, err := store.LoadIntake(waitCtx, key)
					if err != nil {
						return err
					}
					if !independentProgress && row.State == inputdelivery.ManagedIntakeQueued {
						next, err := store.LoadIntake(waitCtx, nextKey)
						if err != nil {
							return err
						}
						independentProgress = next.State == inputdelivery.ManagedIntakeQueued && next.Revision > 1 && next.Attempt == 0
					}
					if row.State == want {
						if row.Attempt != int64(effects) {
							return errors.New("unexpected number of native claims")
						}
						if effects != 0 {
							native, err := store.Load(waitCtx, row.AttemptKey())
							if err != nil || native.InputProof.State != inputdelivery.ManagedProofAccepted ||
								native.Intent.BindingRevision != original.Revision || native.Key.ExternalID == key.ID {
								return fmt.Errorf("accepted receipt not linked to its exact original binding and private ID: %v", err)
							}
						}
						return nil
					}
					select {
					case <-time.After(15 * time.Millisecond):
					case <-waitCtx.Done():
					}
				}
				return fmt.Errorf("Full job did not reach %s: %w", want, waitCtx.Err())
			})
			s.Close()
			if !independentProgress {
				t.Fatal("slow Full worker blocked the independent destination's due pass")
			}
			if inspections := f.host.hostInspects.Load() - inspectBefore; effects == 1 && inspections != 3 {
				t.Fatalf("fixed Full owner checks = %d, want initial, pre-CAS and post-CAS checks", inspections)
			}
			if operatorCalls.Load() != previousOperatorCalls || submitted.Load() != effects ||
				f.connects.Load() != effects {
				t.Fatalf("after restart operator calls=%d, native connections=%d, frames=%d", operatorCalls.Load()-previousOperatorCalls, f.connects.Load(), submitted.Load())
			}
		})
	}
}

// Encode saved original-owner selection evidence in the native v2 format.
// The production visitor, typed decoder and projection validate this record.
func seedJoinedFullSelection(ctx context.Context, store *inputdelivery.ManagedStore, scope primaryselection.Scope,
	origin primaryselection.Origin, provider, id string, before, next sessionview.PrimarySettings,
	priorRevision, nextRevision string, seq uint64,
) error {
	const authority, catalog = "fixture authority", "fixture catalog"
	choices := []backend.ProviderChoice{{ID: provider, Label: provider}}
	revision := func(value string, tuple sessionview.PrimarySettings) string {
		data, _ := json.Marshal(struct {
			Scope                                  primaryselection.Scope
			Origin                                 primaryselection.Origin
			Authority, Catalog, Revision, Provider string
			Tuple                                  sessionview.PrimarySettings
			Choices                                []backend.ProviderChoice
		}{scope, origin, authority, catalog, value, provider, tuple, choices})
		return planDigest(string(data))
	}
	request := sessionview.SelectPrimaryRequest{
		Owner:     sessionview.Identity{SessionID: origin.Owner.SessionID, InstanceID: origin.Owner.InstanceID},
		RequestID: planDigest(id)[:32], ExpectedSettingsRevision: priorRevision, Target: next,
	}
	source := primaryselection.Source{Provider: before.Provider, EndpointSHA256: planDigest("fixture gateway endpoint"), Protocol: "responses"}
	body, err := json.Marshal(struct {
		Schema            int                              `json:"schema"`
		Scope             primaryselection.Scope           `json:"scope"`
		Origin            primaryselection.Origin          `json:"origin"`
		Requested         backend.WorkerProviderChange     `json:"requested"`
		Observed          sessionview.PrimarySettings      `json:"observed"`
		Original          primaryselection.Source          `json:"original_source"`
		Selected          primaryselection.Source          `json:"selected_source"`
		OriginalChoice    string                           `json:"original_choice"`
		AuthorityRevision string                           `json:"authority_revision"`
		CatalogRevision   string                           `json:"catalog_revision"`
		Choices           []backend.ProviderChoice         `json:"choices"`
		Request           sessionview.SelectPrimaryRequest `json:"native_request"`
	}{1, scope, origin, backend.WorkerProviderChange{OperationID: id, ExpectedRevision: revision(priorRevision, before),
		ProviderID: &provider, Model: &next.Model, ReasoningEffort: &next.Effort}, before, source, source, provider,
		authority, catalog, choices, request})
	if err != nil {
		return err
	}
	record := inputdelivery.ManagedSelectionRecord{
		Key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedSelection, Session: scope.Session,
			Member: "lead", Conversation: scope.LeadIncarnation, ExternalID: id},
		Claim:  inputdelivery.ManagedClaim{SessionID: request.Owner.SessionID, InstanceID: request.Owner.InstanceID, RequestID: request.RequestID},
		Issued: body,
	}
	allow := func(inputdelivery.ManagedSelectionRecord) error { return nil }
	if won, err := store.ReserveSelection(ctx, record, allow); err != nil || !won {
		return fmt.Errorf("seed Settings issue: %v", err)
	}
	proof, err := json.Marshal(struct {
		State   string                           `json:"state"`
		Proof   sessionview.SelectPrimaryReceipt `json:"proof"`
		Applied backend.WorkerProviderState      `json:"applied"`
	}{"completed", sessionview.SelectPrimaryReceipt{
		Request: request, Status: sessionview.Committed, Applied: next, SettingsRevision: nextRevision,
		Boundary: sessionview.SelectionBoundary{Sequence: seq + 1, End: seq * 100, SHA256: planDigest("fixture selected cut")},
		Changed:  true, Sequence: seq, Event: "model_selection_changed",
	}, backend.WorkerProviderState{
		Revision: revision(nextRevision, next), ProviderID: provider, Model: next.Model, ReasoningEffort: next.Effort, Choices: choices,
	}})
	if err != nil {
		return err
	}
	if won, err := store.FinishSelection(ctx, record, proof, allow); err != nil || !won {
		return fmt.Errorf("seed Settings proof: %v", err)
	}
	return nil
}

func waitDurableFixtureInspect(ctx context.Context) error {
	timer := time.NewTimer(1800 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}
