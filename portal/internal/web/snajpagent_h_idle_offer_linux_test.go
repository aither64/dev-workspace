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
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

func TestSnajpagentPublicNewestRestoresIssuedEmptyHOffer(t *testing.T) {
	f, config := retainedFullComposerFixtureWithConfig(t)
	ctx := t.Context()
	services := f.server.snajpagentHistory.services.protected
	installed := f.server.config.SnajpagentNew
	installed.CheckOperator = context.Context.Err
	installed.PairedWriter.AllowsDirectReadmission = true
	services.turns = true
	var stopAdmissions atomic.Int32
	services.admitStop = func(ctx context.Context, _ SnajpagentReceiptScope, _ sessionlaunch.LeadCustody, _ snajpagentFrontierSelection) error {
		stopAdmissions.Add(1)
		return ctx.Err()
	}
	services.authDirectory = installed.AuthDirectory
	var auth unix.Stat_t
	if err := unix.Lstat(services.authDirectory, &auth); err != nil {
		t.Fatal(err)
	}
	authDirectory := sessionview.ManagedAuthDirectory{Device: uint64(auth.Dev), Inode: auth.Ino}
	if err := os.WriteFile(filepath.Join(services.authDirectory, "codex.json"), []byte("synthetic login"), 0600); err != nil {
		t.Fatal(err)
	}
	lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	lead.release()
	f.config.PackageRoot = lead.custody.Spec.Descriptor.AppStorePath
	writeProtectedHistoryWorkerLaunch(t, lead.custody, services.authDirectory, config)
	witness, err := json.Marshal(snajpagentPublicHistoryWitness{
		Schema: 1, AuthRevisionSHA256: planDigest("fixture auth"),
		OwnerSHA256: snajpagentPublicHistoryOwnerKey(lead.audience.handle.Conversation, lead.audience.receiptSHA256,
			lead.custody.Owner, lead.custody.Spec.Worker.ConfigDigest, services.authDirectory, authDirectory),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.server.config.AuthorityDir, snajpagentPublicHistoryWitnessName), append(witness, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	services.openReader = func(ctx context.Context, executable string) (string, error) {
		return executable, ctx.Err()
	}
	open := services.open
	services.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
		pinned, err := open(ctx, pool, req)
		pinned.authDirectory = authDirectory
		return pinned, err
	}
	f.observeState = func(state *sessionview.State) {
		state.AuthDirectory = authDirectory
		state.SettingsRevision = planDigest("fixture settings")
	}
	// Replace only the reader source. The production route still opens the
	// public inventory, checks launch files and witness, and publishes HTTP.
	services.openPublicDisplaySource = func(_ *history.HelperPool, admission history.PublicDisplayAdmission) (history.Source, error) {
		if admission.Conversation != f.audience.handle.Conversation || admission.InitialSequence != f.initialSeq ||
			admission.AuthDirectory != (ownerlaunch.JournalFileID{Device: authDirectory.Device, Inode: authDirectory.Inode}) {
			return nil, errors.New("unexpected public reader admission")
		}
		return protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
			rows := []history.Row{{ID: fmt.Sprintf("event/%d/input_received", f.initialSeq),
				Role: "user", Text: "Initial [masked]", Input: history.ProtectedTurnInput{Sequence: f.initialSeq}}}
			if f.checkpoint.Load() {
				rows = append(rows, history.Row{ID: fmt.Sprintf("event/%d/input_received", req.Watermark.Sequence),
					Role: "user", Text: "Follow-up [masked]", Input: history.ProtectedTurnInput{Sequence: req.Watermark.Sequence}})
			}
			return history.NativePage{Target: req.Target, Watermark: req.Watermark, Rows: rows}, nil
		}), nil
	}
	land := func() string {
		t.Helper()
		w := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
		f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
		if w.Code != http.StatusOK || f.grant == nil || !strings.Contains(w.Body.String(), "data-protected-composer") {
			t.Fatalf("protected landing = HTTP %d", w.Code)
		}
		return f.grant.scope
	}
	requirePage := func(w *protectedHistoryResponse, wantOffer bool, text string) string {
		t.Helper()
		offer := w.Header().Get(snajpagentSendFrontierHeader)
		if w.Code != http.StatusOK || w.Header().Get(snajpagentPublicHistoryHeader) != snajpagentPublicHistoryVersion ||
			w.flushes != 1 || !strings.Contains(w.Body.String(), text) || messageDigestPattern.MatchString(offer) != wantOffer ||
			!wantOffer && offer != "" {
			t.Fatalf("public Newest: HTTP %d projection=%q offer=%t flushes=%d, want offer=%t",
				w.Code, w.Header().Get(snajpagentPublicHistoryHeader), offer != "", w.flushes, wantOffer)
		}
		return offer
	}
	scope := land()
	savedOffer := requirePage(f.mountedRequest(t, f.path, scope, nil), true, "Initial [masked]")
	wire := f.directFixture(directHTTPText)
	wire.claim.RequestID = strings.Repeat("3", 32)
	delivery := snajpagentDirectDelivery{
		key: wire.key(), access: snajpagentDirectAccess{Owner: wire.claim.Owner},
		intent: snajpagentDirectIntent{Recipient: wire.claim.Recipient, BrowserID: directHTTPBrowserID,
			Text: wire.intent.Text, Selection: savedOffer, Frontier: wire.intent.Frontier},
		admission:       SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID, ExpectedReceiptSHA256: lead.audience.receiptSHA256},
		bindingRevision: lead.originalBinding.Revision,
	}
	reserved := delivery.reservation(wire.claim.RequestID, directFixtureGeneration-1)
	issued := reserved
	issued.InputIssued = true
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		admit := func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }
		if won, err := store.CAS(ctx, nil, reserved, admit); err != nil || !won {
			return fmt.Errorf("reserve original claim: %t, %v", won, err)
		}
		if won, err := store.CAS(ctx, &reserved, issued, admit); err != nil || !won {
			return fmt.Errorf("issue original claim: %t, %v", won, err)
		}
		return nil
	})
	f.server.snajpagentHistory.retireHistoryGrant(f.grant)
	scope = land()

	var statusReads atomic.Int32
	f.native.readAttached = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (bool, error) {
		if owner != lead.custody.Owner {
			return false, errors.New("crossed STATUS owner")
		}
		statusReads.Add(1)
		return false, ctx.Err()
	}
	type newestResult struct {
		response *protectedHistoryResponse
		peers    []<-chan error
	}
	newest := func(stalled chan<- struct{}) newestResult {
		t.Helper()
		var waits []<-chan error
		connect := f.native.connect
		defer func() { f.native.connect = connect }()
		f.native.connect = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (*sessionview.Client, func(context.Context) error, error) {
			client, peer, err := connect(ctx, dotdir, executable, owner, group)
			waits = append(waits, f.done)
			return client, peer, err
		}
		before := statusReads.Load()
		f.peer = func(w *initialInputWirePeer) error {
			if err := w.expect(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID}); err != nil {
				return err
			}
			if statusReads.Load() == before+1 && stalled != nil {
				close(stalled)
				return w.closed()
			}
			if err := w.reply(initialInputFrame{"type": "result", "id": wire.claim.RequestID, "status": "unknown"}); err != nil {
				return err
			}
			return w.closed()
		}
		w := f.mountedRequest(t, f.path, scope, nil)
		return newestResult{w, waits}
	}
	awaitNewest := func(t *testing.T, result newestResult) *protectedHistoryResponse {
		t.Helper()
		for _, done := range result.peers {
			awaitInitialInputPeer(t, done)
		}
		return result.response
	}
	t.Run("slow receipt yields destination to Stop", func(t *testing.T) {
		stalled := make(chan struct{})
		page := make(chan newestResult, 1)
		go func() { page <- newest(stalled) }()
		select {
		case <-stalled:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case w := <-page:
			t.Fatalf("offer lookup did not stall: HTTP %d", w.response.Code)
		}
		// Resolve Stop through its production 200ms contention budget. Release
		// the target without running a native cancel or persisting a Stop.
		stopCtx := context.WithValue(ctx, snajpagentHistoryGrantKey{}, f.grant)
		stopCtx = context.WithValue(stopCtx, snajpagentHistoryWriteKey{},
			newSnajpagentHistoryTransport(&protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}))
		stopCtx = context.WithValue(stopCtx, snajpagentStopSelectorKey{}, strings.Repeat("6", 32))
		target, err := f.server.resolveSnajpagentWebStop(stopCtx, f.audience.receipt.Slug)
		if target.Release != nil {
			target.Release()
		}
		requirePage(awaitNewest(t, <-page), false, "Initial [masked]")
		if err != nil || !target.Capabilities.Interrupt || stopAdmissions.Load() != 1 {
			t.Fatalf("stalled public receipt blocked Stop admission: %v, Stop policy checks=%d", err, stopAdmissions.Load())
		}
	})
	newOffer := requirePage(awaitNewest(t, newest(nil)), true, "Initial [masked]")
	if savedOffer == newOffer {
		t.Fatal("renewed scope reused the old selector")
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		row, err := store.Claimed(ctx, *issued.Claim)
		if err != nil || !reflect.DeepEqual(row, issued) {
			return fmt.Errorf("public reads changed the issued-empty row: %v", err)
		}
		return nil
	})
	f.peer = func(w *initialInputWirePeer) error {
		if err := wire.lookupMiss(w); err != nil {
			return err
		}
		return w.closed()
	}
	lookup := f.post(t, scope, savedOffer, directHTTPBody(true), func(req *http.Request) {
		req.Header.Set(snajpagentSendRenewalHeader, "1")
	}, nil)
	awaitInitialInputPeer(t, f.done)
	if lookup.Code != http.StatusServiceUnavailable || lookup.Header().Get(snajpagentSendRenewalHeader) != "direct" {
		t.Fatalf("exact original lookup = HTTP %d", lookup.Code)
	}
	event := wire.intent.Frontier.Sequence + 1
	f.peer = func(w *initialInputWirePeer) error {
		bound := wire.intent.Frontier
		if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
			"schema": 4, "seq": bound.Sequence, "end": bound.End, "sha256": bound.SHA256,
			"active": false, "managed_new_off_v1": 1, "provider": "codex-lb", "model": "gpt-6", "effort": "high",
			"service_tier": "", "settings_revision": planDigest("fixture settings"),
			"managed_auth_directory_v1": initialInputFrame{"dev": fmt.Sprint(authDirectory.Device), "ino": fmt.Sprint(authDirectory.Inode)},
		}}); err != nil {
			return err
		}
		if err := wire.bindWire(w); err != nil {
			return err
		}
		for range 3 {
			if err := wire.lookupMiss(w); err != nil {
				return err
			}
		}
		if err := w.exchange(wire.submit(), wire.reply(sessionview.Committed, event, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	sent := f.post(t, scope, newOffer, directHTTPBody(false), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if sent.Code != http.StatusAccepted || sent.Header().Get(snajpagentInputEventHeader) != fmt.Sprintf("event/%d/input_received", event) {
		t.Fatalf("original Send with the public Newest selector = HTTP %d", sent.Code)
	}
	f.peer = func(w *initialInputWirePeer) error {
		if err := w.exchange(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID},
			wire.reply(sessionview.Committed, event, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	duplicate := f.post(t, scope, newOffer, directHTTPBody(false), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if duplicate.Code != http.StatusAccepted || duplicate.Header().Get(snajpagentInputEventHeader) != sent.Header().Get(snajpagentInputEventHeader) {
		t.Fatalf("duplicate did not return the same input receipt: HTTP %d", duplicate.Code)
	}
	f.checkpoint.Store(true)
	page := f.mountedRequest(t, f.path, scope, nil)
	requirePage(page, true, "Follow-up [masked]")
	if strings.Count(page.Body.String(), fmt.Sprintf("event/%d/input_received", event)) != 1 {
		t.Fatal("public History did not display the admitted input exactly once")
	}
}
