package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
)

func TestSnajpagentDurableSendHTTPCapacityAndRecentProof(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	f.server.config.SnajpagentNew = &SnajpagentNewServices{
		DurableSend: true, GatewayTurns: GatewayTurnsWrite,
		PairedWriter:  &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot, AllowsDirectReadmission: true},
		CheckOperator: context.Context.Err,
	}
	// Keep the worker disabled so the fixture controls the exact moment that
	// a native proof reaches the store ahead of the intake transition.
	f.server.snajpagentDurableSendWake = make(chan struct{}, 1)
	f.withStore(t, func(store *inputdelivery.ManagedStore) error { return store.InitializeIntake(t.Context()) })
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if f.grant == nil || landing.Code != http.StatusOK {
		t.Fatalf("no protected landing, status=%d", landing.Code)
	}
	scope := f.grant.scope
	path := f.config.BaseURL + "/codex/conversations/" + f.audience.receipt.Slug + "/deliveries"
	call := func(method, suffix, body string) *protectedHistoryResponse {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, path+suffix, strings.NewReader(body))
		req.Header.Set("Origin", f.config.BaseURL)
		req.Header.Set(snajpagentConversationScopeHeader, scope)
		if method != http.MethodPost {
			req.Body = http.NoBody
		}
		w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		f.server.Handler().ServeHTTP(&protectedDirectHTTPResponse{w}, req)
		return w
	}
	list := func() backend.DeliveryCollectionV2 {
		t.Helper()
		w := call(http.MethodGet, "", "")
		var result backend.DeliveryCollectionV2
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 {
			t.Fatalf("collection returned %d: %s (%v)", w.Code, w.Body, err)
		}
		return result
	}
	meta := list()
	id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012x", n) }
	post := func(id string, want int) backend.DeliveryStatusV2 {
		t.Helper()
		data, err := json.Marshal(backend.DeliveryRequestV2{
			Version: 2, ClientUserMessageID: id, Message: directHTTPText, Selection: meta.Selection, Mode: backend.DeliverySend,
		})
		if err != nil {
			t.Fatal(err)
		}
		w := call(http.MethodPost, "", string(data))
		if w.Code != want {
			t.Errorf("admission %s returned %d, want %d: %s", id, w.Code, want, w.Body)
		}
		var status backend.DeliveryStatusV2
		if want == 202 && w.Code == want {
			if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
				t.Fatal(err)
			}
		}
		if want == 429 && w.Code == want && !strings.Contains(w.Body.String(), "delivery_capacity") {
			t.Errorf("missing capacity disposition: %s", w.Body)
		}
		return status
	}
	drop := func(id string) {
		t.Helper()
		w := call(http.MethodDelete, "/"+id, "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"withdrawn"`) {
			t.Fatalf("Drop %s returned %d: %s", id, w.Code, w.Body)
		}
	}
	for i := 1; i <= 100; i++ {
		drop(id(i))
	}
	first := post(id(101), 202)
	for i := 102; i <= 120; i++ {
		post(id(i), 202)
	}
	full := list()
	if len(full.Entries) != 120 {
		t.Errorf("full collection has %d entries", len(full.Entries))
	}
	if repeat := post(id(101), 202); repeat.Sequence != first.Sequence || repeat.State != backend.DeliveryQueued {
		t.Errorf("duplicate changed at capacity: %+v", repeat)
	}
	drop(id(121))
	if tombstone := post(id(121), 202); tombstone.State != backend.DeliveryWithdrawn {
		t.Errorf("pre-POST Drop was lost at capacity: %+v", tombstone)
	}
	post(id(122), 429)
	if w := call(http.MethodGet, "/"+id(122), ""); w.Code != 404 {
		t.Errorf("capacity refusal acquired an ID: %d", w.Code)
	}
	drop(id(120))
	post(id(122), 202)

	wire := f.directFixture(directHTTPText)
	ref := f.audience.handle.Conversation
	key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: id(101)}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		ctx := t.Context()
		row, err := store.LoadIntake(ctx, key)
		if err != nil {
			return err
		}
		intent := snajpagentDirectIntent{Recipient: ref, BrowserID: inputdelivery.ManagedIntakeAttemptID(row),
			Text: row.Request.Message, Selection: row.Request.SelectionSHA256, Frontier: wire.intent.Frontier}
		delivery := snajpagentDirectDelivery{
			intent: intent, key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect,
				Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ExternalID: intent.BrowserID},
			access:          snajpagentDirectAccess{Owner: f.host.owner},
			admission:       SnajpagentReceiptAdmission{ExpectedReceiptID: row.Destination.ReceiptID, ExpectedReceiptSHA256: row.Destination.ReceiptSHA256},
			bindingRevision: row.Destination.BindingRevision,
		}
		admit := func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }
		attempt := delivery.reservation("9c2a91053b884692a2316ab1328d8e57", directFixtureGeneration)
		attempt.InputIssued = true
		if won, err := store.IssueIntake(ctx, row, attempt, admit); err != nil || !won {
			return fmt.Errorf("seed exact linked issue: won=%t %v", won, err)
		}
		proved := attempt
		proved.InputProof = inputdelivery.ManagedInputProof{State: inputdelivery.ManagedProofAccepted,
			RequestID: attempt.Claim.RequestID, Event: "input_received", Sequence: wire.intent.Frontier.Sequence + 1,
			Detail: json.RawMessage(`{}`)}
		if won, err := store.CAS(ctx, &attempt, proved, admit); err != nil || !won {
			return fmt.Errorf("persist linked proof without reconciliation: won=%t %v", won, err)
		}
		return nil
	})
	projected := list()
	var recent, outstanding int
	var found bool
	for _, row := range projected.Entries {
		switch row.State {
		case backend.DeliverySent, backend.DeliveryNotSent, backend.DeliveryWithdrawn:
			recent++
		default:
			outstanding++
		}
		if row.ClientUserMessageID == id(101) {
			found = row.State == backend.DeliverySent && row.Receipt != nil && row.Sequence == first.Sequence
		}
	}
	if recent != 100 || outstanding != 19 || !found {
		t.Fatalf("projected collection has recent=%d outstanding=%d linked accepted=%t", recent, outstanding, found)
	}
	if w := call(http.MethodGet, "/"+id(1), ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"withdrawn"`) {
		t.Fatalf("trimming recent status lost exact ID recovery: %d %s", w.Code, w.Body)
	}
}
