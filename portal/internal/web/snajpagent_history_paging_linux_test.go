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
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type privateProtectedPagingFixture struct {
	*protectedHistoryFixture
	checkpoint, send, goals, pair, selected, withdraw atomic.Bool
	withdrawSend                                      atomic.Bool
	expired                                           atomic.Bool
	observations, sendChecks                          atomic.Int32
	read                                              func(context.Context) error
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
			bound: bound, close: func() { f.livePins.Add(-1) }, recheck: check,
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
					return history.NativePage{Target: req.ref, Watermark: bound, NextBefore: cut, More: true, Rows: pair(cut, "c", "Latest")}, nil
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
				turn := strings.Repeat("a", 32)
				page.Rows = []history.Row{
					{ID: fmt.Sprintf("event/%d/input_received", req.initialSequence), Role: "user", Text: "Protected request", TurnID: turn, TurnStatus: "completed"},
					{ID: fmt.Sprintf("event/%d/tool_started", req.initialSequence+2), Role: "tool", Text: "Tool started", TurnID: turn, TurnStatus: "completed"},
					{ID: strings.Repeat("b", 32) + "/0", Role: "assistant", Text: "Protected final", TurnID: turn, TurnStatus: "completed"},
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
