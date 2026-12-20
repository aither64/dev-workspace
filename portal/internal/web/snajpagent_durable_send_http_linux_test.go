package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	if response := call(http.MethodPost, "", scope, makeInput(id, "ordinary message", strings.Repeat("a", 64))); response.Code != 409 {
		t.Fatalf("stale selection was not rejected: %d %s", response.Code, response.Body)
	}
	if response := call(http.MethodGet, "/"+id, scope, ""); response.Code != 404 {
		t.Fatalf("stale selection acquired a durable ID: %d", response.Code)
	}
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
	// Ignore the first acknowledgement and recover via a fresh landing/grant.
	f.server.snajpagentHistory.retireHistoryGrant(f.grant)
	f.mountedRequest(t, landingPath, "", nil)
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
