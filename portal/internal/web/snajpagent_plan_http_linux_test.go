package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type planWitnessFixture struct {
	history.Source
	read func(context.Context, history.PageRequest) (history.NativePage, *history.ProtectedFinalAnswer, error)
}

func (s planWitnessFixture) ReadFinalPage(ctx context.Context, req history.PageRequest) (history.NativePage, *history.ProtectedFinalAnswer, error) {
	return s.read(ctx, req)
}

type protectedPlanHTTPFixture struct {
	*protectedDirectHTTPFixture
	answer     history.ProtectedFinalAnswer
	finalReads atomic.Int32
}

func newProtectedPlanHTTPFixture(t *testing.T, selectable bool, baseURL string) *protectedPlanHTTPFixture {
	t.Helper()
	host := newSnajpagentCompositionPeer()
	host.selectable = selectable
	f := &protectedPlanHTTPFixture{protectedDirectHTTPFixture: newProtectedDirectHTTPFixtureWithPeer(t, true, host)}
	if baseURL != "" {
		f.config.BaseURL = baseURL
	}
	f.selected.Store(selectable)
	f.reopenPaired(t, GatewayTurnsWrite)
	s := f.server
	services := s.snajpagentHistory.services.protected
	services.turns, services.selectedDirectBound = true, selectable
	installed := s.config.SnajpagentNew
	installed.ManagedSessionV1 = true
	installed.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
	f.answer = history.ProtectedFinalAnswer{TurnID: strings.Repeat("a", 32), ResponseID: strings.Repeat("b", 32),
		ItemID: strings.Repeat("c", 32), RowID: strings.Repeat("b", 32) + "/0", Text: "Keep the exact answer.\n"}
	open := services.open
	services.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
		pin, err := open(ctx, pool, req)
		if err != nil {
			return pin, err
		}
		base := pin.source
		pin.source = planWitnessFixture{Source: base, read: func(ctx context.Context, request history.PageRequest) (history.NativePage, *history.ProtectedFinalAnswer, error) {
			f.finalReads.Add(1)
			page, err := base.ReadHistoryPage(ctx, request)
			if err != nil {
				return page, nil, err
			}
			answer := f.answer
			page.Rows[1].ID, page.Rows[1].TurnID, page.Rows[1].Text = answer.RowID, answer.TurnID, answer.Text
			return page, &answer, nil
		}}
		return pin, nil
	}
	return f
}

func (f *protectedPlanHTTPFixture) planLanding(t *testing.T) string {
	t.Helper()
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if landing.Code != http.StatusOK || f.grant == nil || !strings.Contains(landing.Body.String(), `id="plan-select"`) ||
		!strings.Contains(landing.Body.String(), `/static/app.js?`) {
		t.Fatalf("protected Plan did not mount: %d", landing.Code)
	}
	return f.grant.scope
}

func (f *protectedPlanHTTPFixture) planPost(t *testing.T, grant, selector string, body implementPlanRequest) *protectedHistoryResponse {
	t.Helper()
	response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	f.server.Handler().ServeHTTP(&protectedDirectHTTPResponse{response}, f.planRequest(t, t.Context(), grant, selector, body))
	return response
}

func (f *protectedPlanHTTPFixture) planRequest(t *testing.T, ctx context.Context, grant, selector string, body implementPlanRequest) *http.Request {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if body.Action == "new" {
		var input map[string]json.RawMessage
		if err := json.Unmarshal(data, &input); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"team", "catalogDigest"} {
			if string(input[field]) == "null" {
				delete(input, field)
			}
		}
		data, err = json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, f.config.BaseURL+"/api/sessions/"+f.audience.receipt.Slug+"/implement-plan", strings.NewReader(string(data)))
	req.Header.Set("Origin", f.config.BaseURL)
	req.Header.Set(snajpagentConversationScopeHeader, grant)
	req.Header.Set(snajpagentPlanSelectionHeader, selector)
	return req
}

func TestProtectedPlanHTTPRecoversOriginalSelectionWithoutReadingLatest(t *testing.T) {
	f := newProtectedPlanHTTPFixture(t, true, "")
	s := f.server
	installed := s.config.SnajpagentNew
	installed.CheckPlanSame = installed.CheckOperator
	grant := f.planLanding(t)
	answer := &f.answer
	text := answer.Text
	const id = "11111111-1111-4111-8111-111111111112"
	newest := func() string {
		t.Helper()
		page := f.mountedRequest(t, f.path, grant, nil)
		selector := page.Header().Get(snajpagentPlanSameHeader)
		if page.Code != http.StatusOK || !messageDigestPattern.MatchString(selector) ||
			page.Header().Get(snajpagentPlanRowHeader) != answer.RowID || page.Header().Get(snajpagentPlanTransferHeader) != "" {
			t.Fatalf("protected Plan offer: %d %v %s", page.Code, page.Header(), page.Body)
		}
		return selector
	}
	post := func(selector, action, id, turn string) *protectedHistoryResponse {
		return f.planPost(t, grant, selector, implementPlanRequest{Action: action, PlanContextVersion: 2,
			PlanTurnID: turn, PlanSHA256: planDigest(text), ClientUserMessageID: id})
	}
	first := newest()
	wrongSource := f.planRequest(t, t.Context(), grant, first, implementPlanRequest{Action: "same", PlanContextVersion: 2,
		PlanTurnID: answer.TurnID, PlanSHA256: planDigest(text), ClientUserMessageID: id})
	wrongSource.URL.Path = "/api/sessions/missing/implement-plan"
	refused := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	s.Handler().ServeHTTP(&protectedDirectHTTPResponse{refused}, wrongSource)
	if refused.Code != http.StatusNotFound || f.connects.Load() != 0 {
		t.Fatalf("protected Plan scoped to a missing owner: %d %s", refused.Code, refused.Body)
	}
	oldTurn := answer.TurnID
	answer.TurnID, answer.ResponseID, answer.RowID = strings.Repeat("d", 32), strings.Repeat("e", 32), strings.Repeat("e", 32)+"/0"
	second := newest()
	if first == second || f.finalReads.Load() != 2 {
		t.Fatal("same text retained the previous proposal identity or history was read twice")
	}
	if stale := post(first, "same", id, oldTurn); stale.Code != http.StatusServiceUnavailable || f.connects.Load() != 0 {
		t.Fatalf("superseded Plan reached native: %d %s", stale.Code, stale.Body)
	}
	wire := f.directFixture(snajpagentImplementPlanText)
	f.peer = func(peer *initialInputWirePeer) error {
		proved, err := wire.acceptWebSubmit(peer)
		wire = proved
		return err
	}
	issued := post(second, "same", id, answer.TurnID)
	if f.done == nil {
		t.Fatalf("approved Plan did not reach its owner: %d %s", issued.Code, issued.Body)
	}
	awaitInitialInputPeer(t, f.done)
	if issued.Code != http.StatusConflict || wire.claim.RequestID == "" {
		t.Fatalf("lost approved Plan: %d %s", issued.Code, issued.Body)
	}
	installed.CheckPlanSame = nil
	issuedTurn, readCount := answer.TurnID, f.finalReads.Load()
	answer.TurnID = strings.Repeat("1", 32)
	f.peer = func(peer *initialInputWirePeer) error {
		if err := peer.exchange(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID},
			wire.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
			return err
		}
		return peer.closed()
	}
	retained := post(second, "recover", id, issuedTurn)
	awaitInitialInputPeer(t, f.done)
	if retained.Code != http.StatusAccepted || f.finalReads.Load() != readCount || f.connects.Load() != 2 {
		t.Fatalf("passive Plan recovery: %d %s, final reads %d/%d, contacts %d", retained.Code, retained.Body, f.finalReads.Load(), readCount, f.connects.Load())
	}
}

func (f *protectedPlanHTTPFixture) enablePlanTransfer(t *testing.T, run snajpagentNewRuntime) {
	t.Helper()
	s := f.server
	request := snajpagentNewFixture().Request
	request.HostProvider, request.Model, request.Effort = "fixture-gateway", "fixture-model", "low"
	credentials, _, _ := installedWorkerFixture(t, s, request)
	installed := s.config.SnajpagentNew
	installed.AuthDirectory, installed.readProviderCatalog = credentials.AuthDirectory, credentials.readProviderCatalog
	installed.CheckPlanTransfer = installed.CheckOperator
	// This scripted host uses the real paired handoff and worker. The separate
	// installed system-unit guard requires a production host controller.
	run.installedWeb = false
	s.bindInstalledPairedNew(&run, installed)
	s.config.EnableInternalSnajpagentCreation = true
	s.config.snajpagentWebNew = &snajpagentWebNew{gateway: installed.GatewayProvider, runtime: run}
}

func TestProtectedPlanHTTPTransferRetainsExactAcceptedDestination(t *testing.T) {
	t.Run("acknowledged", func(t *testing.T) { testProtectedPlanHTTPTransfer(t, false) })
	t.Run("browser disconnect after durable acceptance", func(t *testing.T) { testProtectedPlanHTTPTransfer(t, true) })
}

func testProtectedPlanHTTPTransfer(t *testing.T, disconnect bool) {
	t.Helper()
	f := newProtectedPlanHTTPFixture(t, false, "")
	s := f.server
	if err := os.Chmod(s.config.SnajpagentNew.HostStateRoot, 0700); err != nil {
		t.Fatal(err)
	}
	tracking := filepath.Join(s.config.PackageRoot, "libexec", "workspace-portal", "dev-session")
	if err := os.MkdirAll(filepath.Dir(tracking), 0700); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.Abs("../../../libexec/dev-session")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tracking, []byte("#!/bin/sh\nexec ruby "+strconv.Quote(source)+" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	const id = "11111111-1111-4111-8111-111111111113"
	child := newSnajpagentCompositionPeer()
	child.owner.SessionID, child.owner.InstanceID = strings.Repeat("7", 32), strings.Repeat("8", 32)
	var verifies atomic.Int32
	done := make(chan error, 1)
	f.enablePlanTransfer(t, snajpagentNewRuntime{
		host: child,
		PackageRoot: func(_ context.Context, root, app string, register bool) error {
			if register {
				return os.Symlink(app, root)
			}
			return nil
		},
		verifyOwner: func(_ context.Context, dotdir, _ string, owner ownerlaunch.Owner) error {
			if owner != child.owner {
				return sessionlaunch.ErrConflict
			}
			if verifies.Add(1) != 1 {
				return nil
			}
			record, err := s.readManagedPreparation(id)
			if err != nil {
				return err
			}
			participant := &pairedNewFixture{server: s, receipt: record.managedReceipt(), peer: child,
				prepared: snajpagentPreparedNew{Wire: record.Snapshot.Goal}}
			directory := filepath.Join(dotdir, "sessions", owner.SessionID)
			if err := os.MkdirAll(directory, 0700); err != nil {
				return err
			}
			startSnajpagentNewRuntimePeerConnections(t, directory, done, 2, func(w *initialInputWirePeer, index int) error {
				if index == 0 {
					return participant.submit(w, "committed")
				}
				return participant.passiveLookup(w, "committed")
			})
			return nil
		},
	})
	var snapshots atomic.Int32
	f.native.connect = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (*sessionview.Client, func(context.Context) error, error) {
		bound := f.directFixture("").intent.Frontier
		socket, proof := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
				"features": []string{"observe", sessionview.SnapshotReadyCapability},
			}); err != nil {
				return err
			}
			frame := initialInputFrame{"type": "snapshot_ready", "session": owner.SessionID, "instance": owner.InstanceID,
				"watermark": initialInputFrame{"seq": bound.Sequence, "end": bound.End, "sha256": bound.SHA256}}
			if err := w.expect(frame); err != nil {
				return err
			}
			frame["status"] = "ok"
			snapshots.Add(1)
			if err := w.reply(frame); err != nil {
				return err
			}
			return w.closed()
		})
		f.done = proof
		client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		return client, func(ctx context.Context) error { return ctx.Err() }, err
	}
	grant := f.planLanding(t)
	offer := f.mountedRequest(t, f.path, grant, nil)
	selector := offer.Header().Get(snajpagentPlanTransferHeader)
	if offer.Code != http.StatusOK || !messageDigestPattern.MatchString(selector) || offer.Header().Get(snajpagentPlanSameHeader) != "" {
		t.Fatalf("transfer-only offer: %d %v", offer.Code, offer.Header())
	}
	model, effort := "fixture-model", "low"
	body := implementPlanRequest{Action: "new", PlanContextVersion: 2, PlanTurnID: f.answer.TurnID, PlanSHA256: planDigest(f.answer.Text),
		ClientUserMessageID: id, Name: "transfer", CreationDate: "2026-12-11", Provider: "fixture-gateway", Model: &model, ReasoningEffort: &effort}
	retry := body
	retry.Action = "recover"
	if missing := f.planPost(t, grant, selector, retry); missing.Code != http.StatusServiceUnavailable || f.finalReads.Load() != 1 || f.done != nil {
		t.Fatalf("passive miss reached the source: %d %s, final pages %d", missing.Code, missing.Body, f.finalReads.Load())
	}
	var accepted *protectedHistoryResponse
	if disconnect {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var canceled atomic.Bool
		s.preparationSync = func(directory string) error {
			if err := syncPreparationDirectory(directory); err != nil {
				return err
			}
			if directory == s.preparationDirectory(false) && !canceled.Load() {
				if current, err := s.readManagedPreparation(id); err == nil && current.State == "handed_off" && canceled.CompareAndSwap(false, true) {
					cancel()
				}
			}
			return nil
		}
		response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		func() {
			defer func() {
				if err := recover(); err != nil && err != http.ErrAbortHandler {
					panic(err)
				}
			}()
			s.Handler().ServeHTTP(&protectedDirectHTTPResponse{response}, f.planRequest(t, ctx, grant, selector, body))
		}()
		if !canceled.Load() || response.Body.Len() != 0 {
			t.Fatalf("canceled transfer published an acknowledgment: %d %s", response.Code, response.Body)
		}
	} else {
		accepted = f.planPost(t, grant, selector, body)
		if accepted.Code != http.StatusAccepted {
			t.Fatalf("plan transfer: %d %s, final pages %d, snapshots %d", accepted.Code, accepted.Body, f.finalReads.Load(), snapshots.Load())
		}
	}
	if f.done != nil {
		awaitInitialInputPeer(t, f.done)
	}
	if f.done == nil {
		t.Fatal("accepted transfer did not reach the protected snapshot check")
	}
	s.operationWG.Wait()
	if verifies.Load() != 2 {
		t.Fatalf("accepted Plan: source snapshots %d, destination owner checks %d, effects %d/%d", snapshots.Load(), verifies.Load(), child.started, child.workersStarted)
	}
	awaitInitialInputPeer(t, done)
	record, err := s.readManagedPreparation(id)
	if err != nil {
		t.Fatal(err)
	}
	plan := record.managedReceipt().Request.Plan
	if record.managedReceipt().Schema != snajpagentPlanReceiptSchema || plan == nil || plan.Text != f.answer.Text ||
		record.Snapshot.Goal != planCreationGoal(f.audience.receipt.Slug, f.answer.Text) {
		t.Fatal("accepted transfer did not retain the exact plan and its separate wire")
	}
	binding, err := (session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).LoadRetained(record.Slug)
	if err != nil || binding.Revision != 3 || binding.State != "ready" {
		t.Fatalf("transfer did not prove the initial input: %+v %v", binding, err)
	}
	s.config.SnajpagentNew.CheckPlanTransfer = nil
	reads := f.finalReads.Load()
	f.answer.TurnID = strings.Repeat("e", 32)
	recovered := f.planPost(t, grant, selector, retry)
	if recovered.Code != http.StatusAccepted || !strings.Contains(recovered.Body.String(), `"requestId":"`+id+`"`) ||
		accepted != nil && recovered.Body.String() != accepted.Body.String() ||
		f.finalReads.Load() != reads || snapshots.Load() != 1 || child.workersStarted != 1 || child.started != 1 {
		t.Fatalf("passive destination recovery = %d %s, final pages %d/%d, snapshot calls %d", recovered.Code, recovered.Body, f.finalReads.Load(), reads, snapshots.Load())
	}
}

func TestProtectedPlanBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run mounted protected Plan controls")
	}
	web := httptest.NewUnstartedServer(nil)
	f := newProtectedPlanHTTPFixture(t, true, "https://"+web.Listener.Addr().String())
	f.enablePlanTransfer(t, snajpagentNewRuntime{})
	f.server.config.SnajpagentNew.CheckPlanSame = f.server.config.SnajpagentNew.CheckOperator
	web.Config.Handler = f.server.Handler()
	web.StartTLS()
	defer web.Close()
	cmd := exec.CommandContext(t.Context(), "node", "paging_browser_live_test.cjs", web.URL, f.audience.receipt.Slug, "plan")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mounted protected Plan: %v\n%s", err, output)
	}
}
