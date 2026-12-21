package web

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

type privateProtectedPagingFixture struct {
	*protectedHistoryFixture
	checkpoint, send, goals, pair, selected, withdraw atomic.Bool
	working, emptyWorking, failed                     atomic.Bool
	withdrawSend                                      atomic.Bool
	expired                                           atomic.Bool
	observations, sendChecks                          atomic.Int32
	read                                              func(context.Context) error
	observeState                                      func(*sessionview.State)
}

func newPrivateProtectedPagingFixture(t *testing.T, baseURL string) *privateProtectedPagingFixture {
	t.Helper()
	return newPrivateProtectedPagingFixtureWithPeer(t, baseURL, newSnajpagentCompositionPeer())
}

func newPrivateProtectedPagingFixtureWithPeer(t *testing.T, baseURL string, peer *snajpagentCompositionPeer) *privateProtectedPagingFixture {
	t.Helper()
	f := &privateProtectedPagingFixture{protectedHistoryFixture: newProtectedHistoryFixtureWithPeer(t, false, false, true, peer, "fixture-gateway")}
	if baseURL != "" {
		f.config.BaseURL = baseURL
	}
	f.pair.Store(true)
	services := f.config.SnajpagentHistory.protected
	services.paging = true
	services.requireCommittedLead = true
	services.admitSend = func(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody, _ snajpagentFrontierSelection) error {
		f.sendChecks.Add(1)
		if !f.send.Load() || scope != f.audience.receipt || lead.Owner != f.host.owner ||
			lead.Input.Sequence != f.initialSeq || lead.Input.RequestID != f.initialID {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	services.open = func(ctx context.Context, _ *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
		f.opens.Add(1)
		if !req.paging || req.owner != f.host.owner || req.ref != f.audience.handle.Conversation ||
			req.initialID != f.initialID || req.initialSequence != f.initialSeq {
			t.Error("paging opened a different original scope")
			return snajpagentPinnedHistory{}, history.ErrSourceLost
		}
		cut := f.initialSeq + 9
		frozen := history.Watermark{Sequence: cut + 8, End: 4096, SHA256: snajpagentHistoryTestDigest}
		bound := frozen
		if f.checkpoint.Load() {
			bound = history.Watermark{Sequence: frozen.Sequence + 1, End: 4160, SHA256: strings.Repeat("c", 64)}
		}
		f.livePins.Add(1)
		check := func(ctx context.Context) error {
			f.rechecks.Add(1)
			if f.withdraw.Load() {
				f.pair.Store(false)
			}
			return ctx.Err()
		}
		return snajpagentPinnedHistory{
			bound: bound, close: func() { f.livePins.Add(-1) }, recheck: check, active: f.working.Load(),
			snapshot: ownerlaunch.JournalSnapshot{
				Owner: req.owner, Directory: ownerlaunch.JournalFileID{Device: 1, Inode: 2},
				Journal:  ownerlaunch.JournalFileID{Device: 1, Inode: 3},
				Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256,
			},
			observe: func(ctx context.Context) (sessionview.State, error) {
				f.observations.Add(1)
				if f.withdrawSend.Load() {
					f.send.Store(false)
				}
				state := sessionview.State{
					Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256, ManagedNewOffV1: true,
					Provider: "codex-lb", Model: "gpt-6", Effort: "high",
					ActiveGoals: sessionview.ActiveGoals{Owner: sessionview.Identity{
						SessionID: req.owner.SessionID, InstanceID: req.owner.InstanceID,
					}},
				}
				if f.selected.Load() {
					state.ManagedNewOffV1 = false
					state.ManagedNewSelectV1 = true
					state.SettingsRevision = strings.Repeat("d", 64)
					state.ProtectedDirectRevision = state.SettingsRevision
				}
				if f.goals.Load() {
					state.ActiveGoals.ActiveGoalCount = 1
				}
				if f.observeState != nil {
					f.observeState(&state)
				}
				return state, check(ctx)
			},
			source: protectedHistorySourceFunc(func(ctx context.Context, read history.PageRequest) (history.NativePage, error) {
				f.reads.Add(1)
				if f.read != nil {
					if err := f.read(ctx); err != nil {
						return history.NativePage{}, err
					}
				}
				pair := func(input uint64, response, label string) []history.Row {
					rows := []history.Row{
						{ID: fmt.Sprintf("event/%d/input_received", input), Role: "user", Text: label + " prompt [masked]"},
						{ID: strings.Repeat(response, 32) + "/0", Role: "assistant", Text: label + " answer [masked]"},
					}
					if req.turns {
						for i := range rows {
							rows[i].TurnID = strings.Repeat(response, 32)
							rows[i].TurnStatus = "completed"
						}
					}
					return rows
				}
				switch {
				case read.Target != req.ref:
					return history.NativePage{}, history.ErrSourceLost
				case read.Before == bound.Sequence+1 && read.Watermark == bound:
					if f.emptyWorking.Load() && f.working.Load() {
						return history.NativePage{Target: req.ref, Watermark: bound}, nil
					}
					rows := pair(cut, "c", "Latest")
					if f.failed.Load() {
						rows = rows[:1]
						rows[0].TurnStatus = "failed"
					}
					return history.NativePage{Target: req.ref, Watermark: bound, NextBefore: cut, More: true, Rows: rows}, nil
				case read.Before == cut && (read.Watermark == frozen || read.Watermark == bound):
					if f.expired.Load() {
						return history.NativePage{}, history.ErrBoundExpired
					}
					return history.NativePage{Target: req.ref, Watermark: read.Watermark, Rows: pair(f.initialSeq, "b", "Original")}, nil
				default:
					t.Error("paging helper did not receive the exact cursor bound and cut")
					return history.NativePage{}, history.ErrInvalidPage
				}
			}),
		}, ctx.Err()
	}
	f.openMounted(t, func(ctx context.Context) error {
		if !f.pair.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}, func(ctx context.Context) error { return ctx.Err() })
	return f
}

func newSelectableProtectedPagingFixture(t *testing.T, peer *snajpagentCompositionPeer) (*privateProtectedPagingFixture, *providerconfig.LaunchMenu) {
	t.Helper()
	peer.selectable = true
	menu := testSnajpagentSelectionMenu()
	var config []byte
	peer.configureRetained = func(receipt *snajpagentCreationReceipt, spec *sessionlaunch.Spec) {
		request := receipt.Request
		menu.Profiles[0].HostProvider = request.HostProvider
		menu.Profiles[0].Models = []providerconfig.LaunchModel{{ID: request.Model, Efforts: []string{request.Effort}}}
		menu.Initial = providerconfig.Selection{Profile: request.Profile, Model: providerconfig.Model{ID: request.Model, Effort: request.Effort}}
		prepared, err := providerconfig.PrepareSelectable(selectableProviderConfig(menu), menu)
		if err != nil {
			t.Fatal(err)
		}
		config = prepared.INI
		receipt.Snajpagent.ConfigDigest = planDigest(string(config))
		spec.Worker.ConfigDigest = receipt.Snajpagent.ConfigDigest
	}
	f := newPrivateProtectedPagingFixtureWithPeer(t, "", peer)
	services := f.server.snajpagentHistory.services.protected
	services.selectionMenu, services.authDirectory = &menu, t.TempDir()
	lead, err := f.server.openProtectedHistoryLead(t.Context(), f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	custody := lead.custody
	lead.release()
	writeProtectedHistoryWorkerLaunch(t, custody, services.authDirectory, config)
	if _, err := f.server.snajpagentSelectionLaunch(t.Context(), custody, lead.receipt, nil); err != nil {
		t.Fatalf("fixture did not admit its exact selectable launch: %v", err)
	}
	return f, &menu
}

func writeProtectedHistoryWorkerLaunch(t *testing.T, custody sessionlaunch.LeadCustody, authDirectory string, config []byte) {
	t.Helper()
	// Supply the canonical retained supervisor record and exact INI. The
	// mounted reader still reopens them through ReadWorkerLaunch.
	binding := struct {
		supervisor.Observation `json:"host"`
		InstanceDirectory      string `json:"instance_directory"`
		Executable             string `json:"executable"`
		AuthDirectory          string `json:"auth_directory,omitempty"`
		EnvironmentDigest      string `json:"environment_digest"`
	}{
		Observation: custody.Supervisor, InstanceDirectory: custody.Spec.InstanceDirectory,
		Executable:    filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent"),
		AuthDirectory: authDirectory, EnvironmentDigest: planDigest("fixture environment"),
	}
	record, err := json.Marshal(struct {
		Schema        int                      `json:"schema"`
		Binding       any                      `json:"binding"`
		Request       supervisor.WorkerRequest `json:"request"`
		State         supervisor.WorkerState   `json:"state"`
		Owner         ownerlaunch.Owner        `json:"owner"`
		PreviousOwner ownerlaunch.Owner        `json:"previous_owner"`
	}{Schema: 1, Binding: binding, Request: custody.Spec.Worker, State: supervisor.WorkerReady, Owner: custody.Owner})
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(custody.Spec.InstanceDirectory, "members", "lead")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"worker-launch.json": append(record, '\n'), "config-" + custody.Spec.Worker.ID + ".ini": config,
	} {
		if err := os.WriteFile(filepath.Join(directory, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSnajpagentSelectableHistoryWithoutSendOffer(t *testing.T) {
	f, _ := newSelectableProtectedPagingFixture(t, newSnajpagentCompositionPeer())
	f.selected.Store(true)
	f.send.Store(true)
	scope := f.mountedLanding(t)
	for _, step := range []struct {
		name                               string
		active, offer, admitSend, withdraw bool
		model, revision                    string
		wantPage, wantSend                 bool
	}{
		{name: "busy", active: true, model: "subscription-model", wantPage: true},
		{name: "idle without offer", model: "subscription-model", wantPage: true},
		{name: "idle with offer", offer: true, admitSend: true, model: "subscription-model", wantPage: true, wantSend: true},
		{name: "send withdrawn", offer: true, admitSend: true, model: "subscription-model", wantPage: true},
		{name: "foreign tuple without offer", model: "unconfigured-model"},
		{name: "busy with an offer", active: true, offer: true, model: "subscription-model"},
		{name: "mismatched revision", model: "subscription-model", revision: strings.Repeat("e", 64)},
		{name: "read withdrawn after pin", model: "subscription-model", withdraw: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			f.observeState = func(state *sessionview.State) {
				state.Provider, state.Model, state.Effort = string(providerconfig.Subscription), step.model, "high"
				state.ProtectedDirectRevision = step.revision
				if step.offer {
					state.ProtectedDirectRevision = state.SettingsRevision
				}
				state.Active = step.active
				if step.active {
					state.ActiveTurnID = strings.Repeat("a", 32)
					state.ActiveGoals.TurnID = state.ActiveTurnID
				}
			}
			f.send.Store(step.wantSend)
			f.withdraw.Store(step.withdraw)
			beforeChecks := f.sendChecks.Load()
			result := f.mountedRequest(t, f.path, scope, nil)
			frontier := result.Header().Get(snajpagentSendFrontierHeader)
			body := result.Body.String()
			if (result.Code == http.StatusOK) != step.wantPage ||
				strings.Contains(body, "Latest answer [masked]") != step.wantPage ||
				(frontier != "") != step.wantSend || step.wantSend && !messageDigestPattern.MatchString(frontier) {
				t.Fatalf("page %d, frontier present=%t: %s", result.Code, frontier != "", body)
			}
			checks := int32(0)
			if step.admitSend {
				checks = 1
			}
			if f.sendChecks.Load()-beforeChecks != checks {
				t.Fatal("unexpected Send authority check")
			}
		})
	}
}

func TestSnajpagentProtectedHistoryPrivatePaging(t *testing.T) {
	f := newPrivateProtectedPagingFixture(t, "")
	scope := f.mountedLanding(t)
	assertPage := func(w *protectedHistoryResponse, expected string, send bool) backend.TranscriptPage {
		t.Helper()
		var page backend.TranscriptPage
		frontier := w.Header().Get(snajpagentSendFrontierHeader)
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil ||
			len(page.Entries) != 2 || page.Entries[1].Text != expected+" answer [masked]" ||
			(send && !messageDigestPattern.MatchString(frontier)) || (!send && frontier != "") {
			t.Fatalf("private page: %d %s (frontier present=%t)", w.Code, w.Body, frontier != "")
		}
		return page
	}
	read := func(query string) *protectedHistoryResponse { return f.mountedRequest(t, f.path+query, scope, nil) }
	denied := read("")
	assertPage(denied, "Latest", false)
	if f.opens.Load() != 1 || f.reads.Load() != 1 || f.rechecks.Load() != 1 || f.observations.Load() != 1 ||
		f.sendChecks.Load() != 1 || f.host.inspections.Load() != 2 {
		t.Fatal("Newer page performed extra pin, helper, action or host work")
	}
	f.send.Store(true)
	f.goals.Store(true)
	assertPage(read(""), "Latest", false)
	f.goals.Store(false)
	first := read("")
	p := assertPage(first, "Latest", true)
	if !p.HasOlder || p.OlderCursor == nil {
		t.Fatal("newest private page lacks shared cursor")
	}
	token := first.Header().Get(snajpagentSendFrontierHeader)
	if next := read("").Header().Get(snajpagentSendFrontierHeader); next != token {
		t.Fatal("same admitted bound did not retain the same per-response selection")
	}
	f.checkpoint.Store(true)
	moved := read("")
	assertPage(moved, "Latest", true)
	if moved.Header().Get(snajpagentSendFrontierHeader) == token {
		t.Fatal("checkpoint-only bound change was not reflected in selection")
	}
	checks := f.sendChecks.Load()
	query := "?cursor=" + url.QueryEscape(string(*p.OlderCursor))
	assertPage(read(query), "Original", false)
	if f.sendChecks.Load() != checks {
		t.Fatal("Older requested Send admission")
	}
	f.withdrawSend.Store(true)
	assertPage(read(""), "Latest", false)
	f.withdrawSend.Store(false)
	f.send.Store(true)
	if w := read(query + "&cursor=duplicate"); w.Code != http.StatusBadRequest || w.Header().Get(snajpagentSendFrontierHeader) != "" {
		t.Fatalf("duplicate cursor = %d %s", w.Code, w.Body)
	}
	f.expired.Store(true)
	if w := read(query); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "transcript_cursor_expired") ||
		w.Header().Get(snajpagentSendFrontierHeader) != "" {
		t.Fatalf("evicted older bound = %d %s", w.Code, w.Body)
	}
	f.read = func(context.Context) error { return history.ErrHelperUnavailable }
	if w := read(""); w.Code == http.StatusOK || w.Header().Get(snajpagentSendFrontierHeader) != "" || strings.Contains(w.Body.String(), "[masked]") {
		t.Fatalf("helper progress published a page: %d %s", w.Code, w.Body)
	}
	f.read = nil
	f.withdraw.Store(true)
	if w := read(""); w.Code == http.StatusOK || w.Header().Get(snajpagentSendFrontierHeader) != "" || strings.Contains(w.Body.String(), "[masked]") {
		t.Fatalf("post-pin withdrawal published history: %d %s", w.Code, w.Body)
	}
	if w := read(""); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation_scope_retired") {
		t.Fatalf("withdrawn grant remained usable: %d %s", w.Code, w.Body)
	}
	f.withdraw.Store(false)
	f.pair.Store(true)
	replacement := f.mountedLanding(t)
	if replacement == scope {
		t.Fatal("replacement reused the withdrawn scope")
	}
	before := f.reads.Load()
	w := f.mountedRequest(t, f.path+query, replacement, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "transcript_reset_required") ||
		w.Header().Get(snajpagentSendFrontierHeader) != "" || f.reads.Load() != before {
		t.Fatalf("cursor from withdrawn scope reached the helper: %d %s", w.Code, w.Body)
	}
}

func TestSnajpagentProtectedWorkingHistoryAndIdleFrontier(t *testing.T) {
	f := newPrivateProtectedPagingFixture(t, "")
	services := f.server.snajpagentHistory.services.protected
	services.turns = true
	services.openReader = func(ctx context.Context, writer string) (string, error) {
		if writer != filepath.Join(f.config.PackageRoot, "bin", "snajpagent") {
			t.Error("passive reader selected a different writer")
			return "", sessionlaunch.ErrHeld
		}
		return filepath.Join(f.config.PackageRoot, "bin", "passive-reader"), ctx.Err()
	}
	scope := f.mountedLanding(t)
	read := func(query, status string, wantRows int, wantSend bool) backend.TranscriptPage {
		t.Helper()
		w := f.mountedRequest(t, f.path+query, scope, nil)
		var page backend.TranscriptPage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil ||
			page.Status != status || len(page.Entries) != wantRows ||
			(w.Header().Get(snajpagentSendFrontierHeader) != "") != wantSend ||
			w.Header().Get(snajpagentPlanSameHeader) != "" || w.Header().Get(snajpagentPlanTransferHeader) != "" {
			t.Fatalf("history status %d, page state %q, wanted %q", w.Code, page.Status, status)
		}
		return page
	}
	f.send.Store(true)
	f.working.Store(true)
	f.emptyWorking.Store(true)
	first := read("", "active", 0, false)
	if first.HasOlder {
		t.Fatal("an empty proved active prefix published unexpected pagination")
	}
	f.emptyWorking.Store(false)
	working := read("", "active", 2, false)
	if f.sendChecks.Load() != 0 || f.observations.Load() != 0 || working.OlderCursor == nil {
		t.Fatal("working history reached idle Send admission or lost its cursor")
	}
	f.working.Store(false)
	f.checkpoint.Store(true)
	read("", "idle", 2, true)
	read("?cursor="+url.QueryEscape(string(*working.OlderCursor)), "idle", 2, false)
	if f.sendChecks.Load() != 1 {
		t.Fatal("older history reached idle Send admission")
	}
	f.failed.Store(true)
	failed := read("", "idle", 1, true)
	if failed.Entries[0].Kind != "userMessage" || failed.Entries[0].TurnStatus != "failed" {
		t.Fatalf("failed Direct input was replaced or lost: %+v", failed.Entries)
	}
	read("?cursor="+url.QueryEscape(string(*failed.OlderCursor)), "idle", 2, false)
	if f.sendChecks.Load() != 2 {
		t.Fatal("the failed group changed the Send admission budget")
	}
	f.read = func(context.Context) error { return history.ErrProtectedCoverage }
	w := f.mountedRequest(t, f.path, scope, nil)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get(snajpagentSendFrontierHeader) != "" ||
		strings.Contains(w.Body.String(), "[masked]") {
		t.Fatalf("missing closed coverage was published: status %d", w.Code)
	}
}

func TestSnajpagentProtectedHistoryPrivatePagingFlushAndCancel(t *testing.T) {
	f := newPrivateProtectedPagingFixture(t, "")
	f.send.Store(true)
	scope := f.mountedLanding(t)
	client, pipe := startProtectedHistoryHTTP(t, f.protectedHistoryFixture, 0, nil)
	awaitProtectedHistorySignal(t, pipe.writing)
	assertProtectedHistoryTransportFence(t, f.protectedHistoryFixture)
	response, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(data), "Latest answer [masked]") ||
		!messageDigestPattern.MatchString(response.Header.Get(snajpagentSendFrontierHeader)) {
		t.Fatalf("bounded read did not publish its own selection: %d %s %v", response.StatusCode, data, err)
	}
	// Closing the response joins the transport and its publication locks.
	awaitProtectedHistorySignal(t, pipe.closed)
	entered := make(chan struct{})
	f.read = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan struct{})
	w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	go func() {
		defer close(finished)
		defer func() {
			if caught := recover(); caught != nil && caught != http.ErrAbortHandler {
				panic(caught)
			}
		}()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, f.config.BaseURL+f.path, nil)
		req.Header.Set(snajpagentConversationScopeHeader, scope)
		f.server.Handler().ServeHTTP(w, req)
	}()
	awaitProtectedHistorySignal(t, entered)
	cancel()
	awaitProtectedHistorySignal(t, finished)
	if w.Header().Get(snajpagentSendFrontierHeader) != "" || strings.Contains(w.Body.String(), "[masked]") || f.livePins.Load() != 0 {
		t.Fatal("cancelled page retained a pin or published evidence")
	}
}

func TestSnajpagentProtectedHistoryPrivatePagingBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run the mounted paging regression")
	}
	web := httptest.NewUnstartedServer(nil)
	f := newPrivateProtectedPagingFixture(t, "https://"+web.Listener.Addr().String())
	f.send.Store(true)
	web.Config.Handler = f.server.Handler()
	web.StartTLS()
	defer web.Close()
	cmd := exec.CommandContext(t.Context(), "node", "paging_browser_live_test.cjs", web.URL, f.audience.receipt.Slug)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("protected mounted paging: %v\n%s", err, output)
	} else {
		t.Log(string(output))
	}
	if f.reads.Load() < 2 || f.observations.Load() == 0 || f.host.started != 1 || f.host.workersStarted != 1 {
		t.Fatal("mounted paging failed to observe protected pages without additional starts")
	}
}

func TestSnajpagentProtectedHistoryNegotiatedTurnsBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run mounted coding-turn paging")
	}
	web := httptest.NewUnstartedServer(nil)
	f := newPrivateProtectedPagingFixture(t, "https://"+web.Listener.Addr().String())
	services := f.server.snajpagentHistory.services.protected
	services.turns = true
	open := services.open
	var newest, earlier atomic.Int32
	services.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
		if !req.turns || !messageDigestPattern.MatchString(req.policyRevision) {
			return snajpagentPinnedHistory{}, history.ErrSourceLost
		}
		pin, err := open(ctx, pool, req)
		if err != nil {
			return pin, err
		}
		pin.source = protectedHistorySourceFunc(func(_ context.Context, read history.PageRequest) (history.NativePage, error) {
			page := history.NativePage{Target: req.ref, Watermark: pin.bound}
			if read.Target != req.ref || read.Watermark != pin.bound {
				return history.NativePage{}, history.ErrSourceLost
			}
			cut := req.initialSequence + 9
			switch read.Before {
			case pin.bound.Sequence + 1:
				newest.Add(1)
				page.More, page.NextBefore = true, cut
				page.Rows = []history.Row{}
			case cut:
				earlier.Add(1)
				turn, failed := strings.Repeat("a", 32), strings.Repeat("c", 32)
				page.Rows = []history.Row{
					{ID: fmt.Sprintf("event/%d/input_received", req.initialSequence), Role: "user", Text: "Protected request", TurnID: turn, TurnStatus: "completed"},
					{ID: strings.Repeat("b", 32) + "/0", Role: "assistant", Text: "Protected final", TurnID: turn, TurnStatus: "completed"},
					{ID: fmt.Sprintf("event/%d/input_received", req.initialSequence+4), Role: "user", Text: "Failed request [masked]", TurnID: failed, TurnStatus: "failed"},
					{ID: fmt.Sprintf("event/%d/tool_started", req.initialSequence+5), Role: "tool", Text: "Tool started", TurnID: failed, TurnStatus: "failed"},
					{ID: fmt.Sprintf("event/%d/tool_finished", req.initialSequence+6), Role: "tool", Text: "Tool finished", TurnID: failed, TurnStatus: "failed"},
				}
			default:
				return history.NativePage{}, history.ErrSourceLost
			}
			return page, nil
		})
		return pin, nil
	}
	web.Config.Handler = f.server.Handler()
	web.StartTLS()
	defer web.Close()
	cmd := exec.CommandContext(t.Context(), "node", "paging_browser_live_test.cjs", web.URL, f.audience.receipt.Slug, "turns")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mounted coding-turn paging: %v\n%s", err, output)
	} else {
		t.Log(string(output))
	}
	if newest.Load() == 0 || earlier.Load() != 1 || f.host.started != 1 || f.host.workersStarted != 1 {
		t.Fatal("coding-turn paging did not read the selected pages passively")
	}
}
