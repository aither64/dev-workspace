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
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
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
	requirePage := func(t *testing.T, w *protectedHistoryResponse, wantOffer bool, text string) string {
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
	savedOffer := requirePage(t, f.mountedRequest(t, f.path, scope, nil), true, "Initial [masked]")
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
	// H services a read or a write at each idle poll. A fresh SV/1
	// hello takes two visits, SA/5 STATUS three and a receipt two.
	const visit = 16 * time.Millisecond
	var stepped bool
	f.native.readAttached = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (bool, error) {
		if owner != lead.custody.Owner {
			return false, errors.New("crossed STATUS owner")
		}
		statusReads.Add(1)
		if stepped {
			select {
			case <-time.After(3 * visit):
			case <-ctx.Done():
			}
		}
		return false, ctx.Err()
	}
	type newestResult struct {
		response *protectedHistoryResponse
		peers    []<-chan error
	}
	newest := func(stalled chan<- struct{}, afterHello func(context.Context) error) newestResult {
		t.Helper()
		var waits []<-chan error
		connect := f.native.connect
		defer func() { f.native.connect = connect }()
		f.native.connect = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (*sessionview.Client, func(context.Context) error, error) {
			client, peer, err := connect(ctx, dotdir, executable, owner, group)
			waits = append(waits, f.done)
			if afterHello != nil && len(waits) == 2 && err == nil {
				if err := afterHello(ctx); err != nil {
					_ = client.Close()
					return nil, nil, err
				}
			}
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
			if stepped && statusReads.Load() == before+1 {
				time.Sleep(2 * visit)
			}
			if err := w.reply(initialInputFrame{"type": "result", "id": wire.claim.RequestID, "status": "unknown"}); err != nil {
				if stepped && errors.Is(err, unix.EPIPE) {
					return nil // The route timed out and closed the passive request.
				}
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
	resolveStop := func() (bool, error) {
		// Exercise the real 200ms contention budget. Release the target
		// without running a native cancel or persisting a Stop.
		stopCtx := context.WithValue(ctx, snajpagentHistoryGrantKey{}, f.grant)
		stopCtx = context.WithValue(stopCtx, snajpagentHistoryWriteKey{},
			newSnajpagentHistoryTransport(&protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}))
		stopCtx = context.WithValue(stopCtx, snajpagentStopSelectorKey{}, strings.Repeat("6", 32))
		target, err := f.server.resolveSnajpagentWebStop(stopCtx, f.audience.receipt.Slug)
		if target.Release != nil {
			target.Release()
		}
		return target.Capabilities.Interrupt, err
	}
	t.Run("slow receipt yields destination to Stop", func(t *testing.T) {
		stalled := make(chan struct{})
		page := make(chan newestResult, 1)
		go func() { page <- newest(stalled, nil) }()
		select {
		case <-stalled:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case w := <-page:
			t.Fatalf("offer lookup did not stall: HTTP %d", w.response.Code)
		}
		admitted, err := resolveStop()
		requirePage(t, awaitNewest(t, <-page), false, "Initial [masked]")
		if err != nil || !admitted || stopAdmissions.Load() != 1 {
			t.Fatalf("stalled public receipt blocked Stop admission: %v, Stop policy checks=%d", err, stopAdmissions.Load())
		}
	})
	t.Run("unproved retained Stop still withholds the offer", func(t *testing.T) {
		ref := lead.audience.handle.Conversation
		directory, err := (stop.Store{Root: f.config.UserStateRoot}).RetainedDirectory(ref)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(directory, planDigest(ref.Session.Incarnation+"/"+ref.Incarnation)+".json")
		if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
		})
		requirePage(t, awaitNewest(t, newest(nil, nil)), false, "Initial [masked]")
	})
	t.Run("slow hello leaves destination free for Stop", func(t *testing.T) {
		observing, resume := make(chan struct{}), make(chan struct{})
		page := make(chan newestResult, 1)
		go func() {
			page <- newest(nil, func(ctx context.Context) error {
				close(observing)
				<-resume
				return ctx.Err()
			})
		}()
		select {
		case <-observing:
		case result := <-page:
			t.Fatalf("public Newest did not reach hello: HTTP %d", awaitNewest(t, result).Code)
		}
		priorStops := stopAdmissions.Load()
		admitted, err := resolveStop()
		close(resume)
		requirePage(t, awaitNewest(t, <-page), true, "Initial [masked]")
		if err != nil || !admitted || stopAdmissions.Load() != priorStops+1 {
			t.Fatalf("passive hello blocked Stop admission: %v", err)
		}
	})
	var newOffer string
	t.Run("slow STATE after successful proof yields destination to Stop", func(t *testing.T) {
		observing, resume := make(chan struct{}), make(chan struct{})
		page := make(chan newestResult, 1)
		observe := f.observeState
		priorStatus := statusReads.Load()
		f.observeState = func(state *sessionview.State) {
			observe(state)
			if statusReads.Load() == priorStatus+1 {
				close(observing)
				<-resume
			}
		}
		go func() { page <- newest(nil, nil) }()
		select {
		case <-observing:
		case result := <-page:
			close(resume)
			f.observeState = observe
			t.Fatalf("public Newest did not reach STATE after proof: HTTP %d", awaitNewest(t, result).Code)
		}
		priorStops := stopAdmissions.Load()
		admitted, err := resolveStop()
		close(resume)
		result := <-page
		f.observeState = observe
		newOffer = requirePage(t, awaitNewest(t, result), true, "Initial [masked]")
		if err != nil || !admitted || stopAdmissions.Load() != priorStops+1 {
			t.Fatalf("STATE after successful proof blocked Stop admission: %v", err)
		}
	})
	t.Run("idle native polling still offers Direct", func(t *testing.T) {
		stepped = true
		result := newest(nil, func(ctx context.Context) error {
			select {
			case <-time.After(2 * visit):
			case <-ctx.Done():
			}
			return ctx.Err()
		})
		response := awaitNewest(t, result)
		stepped = false
		newOffer = requirePage(t, response, true, "Initial [masked]")
	})
	if newOffer == "" {
		t.Fatal("public Newest did not produce the recovery selector")
	}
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
	requirePage(t, page, true, "Follow-up [masked]")
	if strings.Count(page.Body.String(), fmt.Sprintf("event/%d/input_received", event)) != 1 {
		t.Fatal("public History did not display the admitted input exactly once")
	}
}
