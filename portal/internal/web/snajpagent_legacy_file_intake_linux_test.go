package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentDurableHeadExcludesLegacyFilesHTTP(t *testing.T) {
	for _, phase := range []string{"waiting", "raced reservation", "raced issue", "release unconfirmed", "same ID"} {
		t.Run(phase, func(t *testing.T) {
			testSnajpagentDurableHeadExcludesLegacyFilesHTTP(t, phase)
		})
	}
}

func testSnajpagentDurableHeadExcludesLegacyFilesHTTP(t *testing.T, phase string) {
	t.Helper()
	ctx := t.Context()
	peer := newSnajpagentCompositionPeer()
	peer.owner.PID = int32(os.Getpid())
	f := newProtectedDirectHTTPFixtureWithPeer(t, true, peer)
	f.reopenPaired(t, GatewayTurnsWrite)
	s := f.server
	installed := s.config.SnajpagentNew
	pairedAttachmentFixture(t, f)
	installed.PairedWriter = s.config.SnajpagentNew.PairedWriter
	s.config.SnajpagentNew = installed
	services := s.snajpagentHistory.services.protected
	services.turns = true
	installed.DurableSend, installed.GatewayTurns = true, GatewayTurnsWrite
	installed.CheckOperator = context.Context.Err
	installed.PairedWriter.AllowsDirectReadmission = true
	installed.PairedWriter.CheckDirectUpload = context.Context.Err
	installed.PairedWriter.CheckFileRecovery = context.Context.Err
	installed.PairedWriter.CheckFileDownload = context.Context.Err
	// Exercise the real durable POST but leave its due work undispatched.
	s.snajpagentDurableSendWake = make(chan struct{}, 1)
	store, err := s.openSnajpagentDurableStore(ctx, s.inputDeliveryDatabaseGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.WithoutCancel(ctx))
	if err := store.InitializeIntake(ctx); err != nil {
		t.Fatal(err)
	}
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	f.grant, _ = s.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if landing.Code != http.StatusOK || f.grant == nil ||
		!strings.Contains(landing.Body.String(), `data-durable-delivery="2"`) {
		t.Fatalf("private landing did not offer the durable inbox: %d", landing.Code)
	}
	scope := f.grant.scope
	base := f.config.BaseURL + "/codex/conversations/" + f.audience.receipt.Slug
	call := func(method, url, body string) *protectedHistoryResponse {
		req := httptest.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
		req.Header.Set("Origin", f.config.BaseURL)
		req.Header.Set(snajpagentConversationScopeHeader, scope)
		if method == http.MethodGet {
			req.Body = http.NoBody
		}
		if method == http.MethodPatch {
			req.Header.Set("Upload-Offset", "0")
			req.Header.Set("Upload-Checksum", planDigest(body))
		}
		w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		s.Handler().ServeHTTP(&protectedDirectHTTPResponse{w}, req)
		return w
	}
	var collection backend.DeliveryCollectionV2
	inbox := call(http.MethodGet, base+"/deliveries", "")
	if inbox.Code != http.StatusOK || json.Unmarshal(inbox.Body.Bytes(), &collection) != nil || !collection.CanEnqueue {
		t.Fatalf("durable inbox not writable: %d %s", inbox.Code, inbox.Body)
	}
	const attempted = "7e3ed09b-9e48-4936-b063-9bb4ed3af9fd"
	const final = "6714a298-d58a-4914-8e38-87fe9f2608d6"
	intakeID := "9fd5c31f-ae45-4fef-a0c9-d4977f38879d"
	if phase == "same ID" {
		intakeID = attempted
	}
	ref := f.audience.handle.Conversation
	intakeKey := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: intakeID}
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session, Member: ref.Member,
		Conversation: ref.Incarnation, ExternalID: attempted}
	admit := func() error {
		data, err := json.Marshal(backend.DeliveryRequestV2{
			Version: 2, ClientUserMessageID: intakeID, Message: "Durable head",
			Selection: collection.Selection, Mode: backend.DeliverySend,
		})
		if err != nil {
			return err
		}
		w := call(http.MethodPost, base+"/deliveries", string(data))
		var admitted backend.DeliveryStatusV2
		if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &admitted) != nil ||
			admitted.ClientUserMessageID != intakeID || admitted.State != backend.DeliveryQueued {
			return fmt.Errorf("durable POST failed: %d %s", w.Code, w.Body)
		}
		return nil
	}

	const payload = "Original file."
	uploadsURL := f.config.BaseURL + "/uploads/s-" + f.audience.receipt.Slug
	fresh := call(http.MethodPost, uploadsURL, fmt.Sprintf(`{"clientId":"00000000-0000-4000-8000-000000000057","name":"readme.txt","size":%d}`, len(payload)))
	var file conversation.Upload
	if fresh.Code != http.StatusCreated || json.Unmarshal(fresh.Body.Bytes(), &file) != nil || file.ID == "" {
		t.Fatalf("create staged fixture: %d %s", fresh.Code, fresh.Body)
	}
	fileURL := uploadsURL + "/" + file.ID
	if w := call(http.MethodPatch, fileURL, payload); w.Code != http.StatusOK {
		t.Fatalf("append staged fixture: %d", w.Code)
	}
	if w := call(http.MethodPost, fileURL, ""); w.Code != http.StatusOK {
		t.Fatalf("complete staged fixture: %d", w.Code)
	}
	filePath := filepath.Join(s.uploadStore.Directory, "files", file.ID, "file.txt")
	catalogPath := filepath.Join(s.uploadStore.Directory, "catalog.json")
	claimState := func(id string) string {
		t.Helper()
		data, err := os.ReadFile(catalogPath)
		if err != nil {
			t.Fatal(err)
		}
		var catalog struct {
			Submissions map[string]struct{ Kind, Attempt, State string }
		}
		if err := json.Unmarshal(data, &catalog); err != nil {
			t.Fatal(err)
		}
		for _, sub := range catalog.Submissions {
			if sub.Kind == "send" && sub.Attempt == id {
				return sub.State
			}
		}
		return ""
	}
	frontier := f.newestFrontier(t, scope)
	catalogHeld := false
	if phase == "release unconfirmed" {
		installed.PairedWriter.CheckDirectUpload = func(ctx context.Context) error {
			if !catalogHeld && claimState(attempted) == "pending" {
				if err := os.Rename(catalogPath, catalogPath+".held"); err != nil {
					return err
				}
				catalogHeld = true
			}
			return ctx.Err()
		}
	}
	switch phase {
	case "waiting", "release unconfirmed", "same ID":
		if err := admit(); err != nil {
			t.Fatal(err)
		}
	case "raced issue":
		check := services.admitSend
		armed := true
		services.admitSend = func(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody, selection snajpagentFrontierSelection) error {
			if err := check(ctx, scope, lead, selection); err != nil || !armed {
				return err
			}
			row, err := store.Load(ctx, key)
			if errors.Is(err, inputdelivery.ErrNotFound) {
				return nil
			}
			if err != nil || row.Claim == nil || row.InputIssued || row.Retired {
				return fmt.Errorf("race did not see the exact unissued Direct reservation: %v", err)
			}
			armed = false
			return admit()
		}
	}
	f.peer = func(w *initialInputWirePeer) error {
		fixture := f.directFixture("")
		if err := fixture.bindWire(w); err != nil {
			return err
		}
		lookup, err := w.read()
		id, _ := lookup["id"].(string)
		if err != nil || len(lookup) != 2 || lookup["type"] != "receipt" || !snajpagentNativeID.MatchString(id) {
			return fmt.Errorf("expected pre-issue lookup: %v", err)
		}
		if phase == "raced reservation" {
			if err := admit(); err != nil {
				return err
			}
		}
		if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "unknown"}); err != nil {
			return err
		}
		fixture.claim.RequestID = id
		if phase == "raced issue" {
			if err := fixture.lookupMiss(w); err != nil {
				return err
			}
		}
		return w.closed()
	}
	post := func(id string, retry bool) *protectedHistoryResponse {
		return f.post(t, scope, frontier, fmt.Sprintf(`{"clientUserMessageId":%q,"message":"","attachmentIds":[%q],"retry":%t}`, id, file.ID, retry), nil, nil)
	}
	w := post(attempted, false)
	if f.done != nil {
		awaitInitialInputPeer(t, f.done)
	}
	var rejection struct {
		Code               string
		NotSent, Retryable bool
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rejection); err != nil {
		t.Fatalf("legacy reply: %d %s (%v)", w.Code, w.Body, err)
	}
	const releasedHeader = "X-Workspace-Send-Attachments"
	if phase == "release unconfirmed" {
		if !catalogHeld {
			t.Error("did not reach the post-binding release failure")
		} else if err := os.Rename(catalogPath+".held", catalogPath); err != nil {
			t.Fatal(err)
		}
	}
	if phase == "same ID" || phase == "release unconfirmed" {
		if w.Code != http.StatusConflict || rejection.Code != "message_delivery_unknown" || rejection.NotSent ||
			w.Header().Get(releasedHeader) != "" {
			t.Errorf("unproved release changed its ambiguous disposition: %d %s", w.Code, w.Body)
		}
		if state := claimState(attempted); state != "pending" {
			t.Errorf("unproved release changed the exact claim to %q", state)
		}
	} else {
		if w.Code != http.StatusServiceUnavailable || rejection.Code != "message_not_sent" ||
			!rejection.NotSent || rejection.Retryable || w.Header().Get(releasedHeader) != "released" ||
			w.Header().Get(snajpagentSendRenewalHeader) != "" || w.Header().Get(snajpagentInputEventHeader) != "" {
			t.Errorf("legacy refusal did not prove unissued file release: %d %s %v", w.Code, w.Body, w.Header())
		}
		if state := claimState(attempted); state != "cancelled" {
			t.Errorf("legacy upload claim retained state %q", state)
		}
	}
	row, err := store.LoadIntake(ctx, intakeKey)
	if err != nil || !row.Head || row.State != inputdelivery.ManagedIntakeQueued ||
		row.Attempt != 0 || row.Native != nil || row.Revision != 1 {
		t.Fatalf("legacy request changed or missed durable head: %+v %v", row, err)
	}
	provisional, err := store.Load(ctx, key)
	if phase == "raced issue" {
		if err != nil || provisional.Claim == nil || !provisional.Retired ||
			provisional.InputIssued || provisional.InputProof.State != "" {
			t.Errorf("losing reservation was not retired without issue: %+v %v", provisional, err)
		}
	} else if !errors.Is(err, inputdelivery.ErrNotFound) {
		t.Errorf("legacy request created a native claim: %v", err)
	}
	if phase == "same ID" || phase == "release unconfirmed" {
		return
	}
	wantContacts := int32(1)
	if phase == "waiting" {
		wantContacts = 0
	}
	if f.connects.Load() != wantContacts {
		t.Errorf("protected native contacts with pending head: got %d want %d", f.connects.Load(), wantContacts)
	}
	if actual, err := os.ReadFile(filePath); err != nil || string(actual) != payload {
		t.Fatalf("stored payload changed: %v", err)
	}

	won, err := store.RefuseIntake(ctx, row, context.Context.Err)
	if err != nil || !won {
		t.Fatalf("settle durable head: %t %v", won, err)
	}
	if phase == "waiting" {
		frontier = collection.Selection
	} else {
		frontier = f.newestFrontier(t, scope)
	}
	var proved snajpagentDirectFixture
	f.peer = func(w *initialInputWirePeer) error {
		wire, err := f.readAttachmentWire(final)
		if err != nil {
			return err
		}
		if original, err := f.readAttachmentWire(attempted); err != nil || original != wire {
			return fmt.Errorf("restored file changed the exact native prompt: %v", err)
		}
		proved, err = directAttachmentFixture(f, wire, filePath).acceptWebSubmit(w)
		return err // Lose the reply after exactly one original-wire frame.
	}
	w = post(final, false)
	awaitInitialInputPeer(t, f.done)
	key.ExternalID = final
	issued, err := store.Load(ctx, key)
	if w.Code != http.StatusConflict || w.Header().Get(releasedHeader) != "" || err != nil || !issued.InputIssued ||
		issued.Claim == nil || issued.Claim.RequestID != proved.claim.RequestID ||
		issued.InputProof.State != "" || claimState(final) != "pending" {
		t.Fatalf("restored file did not retain the single uncertain issue: %d %s, %+v %v", w.Code, w.Body, issued, err)
	}

	intakeID = "9c46378a-9781-4467-8744-2346417caf3f"
	if err := admit(); err != nil {
		t.Fatal(err)
	}
	f.peer = func(w *initialInputWirePeer) error {
		if err := w.exchange(initialInputFrame{"type": "receipt", "id": proved.claim.RequestID},
			proved.reply(sessionview.Committed, proved.intent.Frontier.Sequence+1, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	w = post(final, true)
	awaitInitialInputPeer(t, f.done)
	var received backend.SendReceipt
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &received) != nil ||
		received.ClientUserMessageID != final || w.Header().Get(releasedHeader) != "" || claimState(final) != "observed" {
		t.Fatalf("later durable head changed recovery of the original file input: %d %s", w.Code, w.Body)
	}
	issued, err = store.Load(ctx, key)
	if err != nil || !issued.InputIssued || issued.Claim == nil || issued.Claim.RequestID != proved.claim.RequestID ||
		issued.InputProof.State != inputdelivery.ManagedProofAccepted {
		t.Fatalf("one final file receipt not retained: %+v %v", issued, err)
	}
}
