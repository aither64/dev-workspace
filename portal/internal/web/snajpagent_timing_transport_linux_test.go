//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type timingPublicationWriter struct {
	http.ResponseWriter
	snajpagentHistoryTerminal
	fault       string
	afterFlush  func()
	beforeReset func()
	writes      int
	finalObject bool
}

func (w *timingPublicationWriter) Write(data []byte) (int, error) {
	w.writes++
	w.finalObject = bytes.HasSuffix(data, []byte("}\n"))
	switch {
	case w.writes == 1 && w.fault == "prefix":
		return 0, io.ErrClosedPipe
	case w.writes == 2 && w.fault == "suffix":
		return 1, nil
	default:
		return w.ResponseWriter.Write(data)
	}
}

func (w *timingPublicationWriter) FlushError() error {
	if w.fault == "flush" {
		return io.ErrClosedPipe
	}
	err := w.snajpagentHistoryTerminal.FlushError()
	if err == nil && w.afterFlush != nil {
		w.afterFlush()
	}
	return err
}

func (w *timingPublicationWriter) SetWriteDeadline(at time.Time) error {
	if at.IsZero() && w.beforeReset != nil {
		w.beforeReset()
	}
	return w.snajpagentHistoryTerminal.SetWriteDeadline(at)
}

type timingPublicationClient struct {
	net.Conn
	beforeClose <-chan struct{}
}

func (c timingPublicationClient) Close() error {
	<-c.beforeClose
	return c.Conn.Close()
}

func TestSnajpagentTimingTransportPublication(t *testing.T) {
	t.Run("lead/close_during_reset", testSnajpagentLeadTimingTransportCloseDuringReset)
	for _, path := range []string{"member", "team"} {
		t.Run(path, func(t *testing.T) {
			for _, test := range []struct {
				name, fault         string
				size                int
				close, closeOnReset bool
			}{
				{name: "small_open", size: 64},
				{name: "small_close", size: 64, close: true},
				{name: "large_open", size: 28000},
				{name: "large_close", size: 28000, close: true},
				{name: "close_during_reset", size: 28000, close: true, closeOnReset: true},
				{name: "final_denial", size: 28000, fault: "denial"},
				{name: "early_close", size: 28000, fault: "peer"},
				{name: "prior_cancel", size: 28000, fault: "cancel"},
				{name: "proof_expiry", size: 28000, fault: "proof expiry"},
				{name: "flush_expiry", size: 28000, fault: "flush expiry"},
				{name: "prefix_error", size: 28000, fault: "prefix"},
				{name: "suffix_short", size: 28000, fault: "suffix"},
				{name: "flush_error", size: 28000, fault: "flush"},
			} {
				t.Run(test.name, func(t *testing.T) {
					const address, revision, scope = "implementer0", 4, "member-scope"
					receipt := SnajpagentReceiptScope{Slug: "fixture"}
					grant := &snajpagentHistoryGrant{audience: snajpagentHistoryAudience{receipt: receipt}}
					runtime := &snajpagentHistoryRuntime{grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{receipt: grant}}
					server := &Server{snajpagentHistory: runtime}
					owner := ownerlaunch.Owner{SessionID: "member"}
					state := sessionview.State{Sequence: 4, End: 10, SHA256: "cut", Active: true, ActiveTurnID: "turn"}
					snapshot := backend.ActivitySnapshot{CurrentState: "working", CurrentTurnID: "turn", ObservedAtMS: 200}
					sample := snajpagentHistoryTiming{
						owner: owner, bound: snajpagentTeamStateCut(state), activeTurn: state.ActiveTurnID,
						observedAt: time.UnixMilli(190), turn: history.TurnTiming{TurnID: "turn", StartedAtMS: 100},
						activity: history.TurnActivity{TurnID: "turn", Messages: 2},
					}
					content := strings.Repeat("x", test.size)
					type fence struct {
						ctx    context.Context
						cancel context.CancelFunc
						prefix bool
					}
					final := make(chan fence, 1)
					proceed := make(chan struct{})
					defer func() {
						select {
						case <-proceed:
						default:
							close(proceed)
						}
					}()
					outcome := make(chan any, 1)
					closeGate := make(chan struct{})
					allowClose := sync.OnceFunc(func() { close(closeGate) })
					defer allowClose()
					client, terminal := startProtectedHistoryPipe(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						defer func() {
							failure := recover()
							outcome <- failure
							if failure != nil {
								panic(failure)
							}
						}()
						ctx, cancel := context.WithCancel(r.Context())
						defer cancel()
						if test.fault == "proof expiry" || test.fault == "flush expiry" {
							var stop context.CancelFunc
							ctx, stop = context.WithTimeout(ctx, 200*time.Millisecond)
							defer stop()
						}
						writer := &timingPublicationWriter{ResponseWriter: w, snajpagentHistoryTerminal: w.(snajpagentHistoryTerminal), fault: test.fault}
						waitForCloseOrExpiry := func() {
							select {
							case <-ctx.Done():
							case <-time.After(5 * time.Second):
								t.Error("connection did not close or expire after the terminal flush")
							}
						}
						if test.closeOnReset {
							writer.beforeReset = func() {
								allowClose()
								waitForCloseOrExpiry()
							}
						} else if test.close || test.fault == "flush expiry" {
							writer.afterFlush = waitForCloseOrExpiry
						}
						checks, finalCheck := 0, 3
						if path == "team" {
							finalCheck = 2
						}
						check := func(ctx context.Context) error {
							checks++
							if checks == finalCheck {
								final <- fence{ctx, cancel, writer.writes == 1 && !writer.finalObject}
								<-proceed
								if test.fault == "denial" {
									return history.ErrSourceLost
								}
							}
							return ctx.Err()
						}
						switch path {
						case "member":
							public := snajpagentPublicHistoryReader{executable: "/public-reader"}
							proof := snajpagentMemberHistoryProof{display: public, files: snajpagentPublicHistoryFiles{configPath: "fixture"}}
							page := backend.TranscriptPage{Transcript: backend.Transcript{ThreadID: scope, Status: "unknown",
								Entries: []backend.TranscriptEntry{{Kind: "toolCall", Text: content}},
							}}
							server.publishSnajpagentMemberPage(ctx, writer, grant, address, page, check, nil, func() {
								grant.memberTiming.remember(revision, scope, snajpagentMemberHistorySample{timing: &sample, proof: proof})
							}, &snajpagentMemberProjection{revision: revision, reader: public})
						case "team":
							seat := snajpagentTeamSeatObservation{owner: owner, state: state, snapshot: snapshot}
							rows := []teamActivity{{Address: address, State: "ready", Error: content}}
							pending := []snajpagentTeamTimingPublication{{
								timing: sample, cache: &grant.teamTiming,
								observe: func() (snajpagentTeamSeatObservation, error) { return seat, nil },
							}}
							runtime.publication.RLock()
							defer runtime.publication.RUnlock()
							server.publishSnajpagentTeamActivity(ctx, writer, scope, revision, rows, check, pending, nil, nil)
						}
					}), nil)
					var connection net.Conn = client
					if test.closeOnReset {
						connection = timingPublicationClient{client, closeGate}
					}
					transport := &http.Transport{DisableKeepAlives: test.close,
						DialContext: func(context.Context, string, string) (net.Conn, error) { return connection, nil }}
					defer transport.CloseIdleConnections()
					complete := make(chan bool, 1)
					go func() {
						req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://fixture/", nil)
						if err != nil {
							complete <- false
							return
						}
						reply, err := transport.RoundTrip(req)
						if err != nil {
							complete <- false
							return
						}
						defer reply.Body.Close()
						body, err := io.ReadAll(reply.Body)
						complete <- err == nil && reply.StatusCode == http.StatusOK && int64(len(body)) == reply.ContentLength &&
							json.Valid(body) && bytes.HasSuffix(body, []byte("}\n")) && bytes.Contains(body, []byte(content))
					}()
					if test.fault != "prefix" {
						select {
						case got := <-final:
							if runtime.publication.TryLock() {
								runtime.publication.Unlock()
								t.Fatal("custody was lost before final proof")
							}
							if !got.prefix {
								t.Fatal("body was complete before final proof")
							}
							if test.size == 64 {
								select {
								case <-terminal.writing:
									t.Fatal("small reply escaped its buffer before final proof")
								default:
								}
							}
							if grant.memberTiming.load(revision, scope).timing != nil || grant.teamTiming.load(revision, address) != nil {
								t.Fatal("timing was remembered before final proof and flush")
							}
							switch test.fault {
							case "peer":
								_ = client.Close()
								awaitProtectedHistorySignal(t, got.ctx.Done())
							case "cancel":
								got.cancel()
							case "proof expiry":
								awaitProtectedHistorySignal(t, got.ctx.Done())
							}
						case <-time.After(5 * time.Second):
							t.Fatal("final publication check was not reached")
						}
					}
					close(proceed)
					select {
					case got := <-outcome:
						wantAbort := test.fault != "" || test.close
						if (got == http.ErrAbortHandler) != wantAbort || got != nil && got != http.ErrAbortHandler {
							t.Fatalf("unexpected publication abort: %v", got)
						}
					case <-time.After(5 * time.Second):
						t.Fatal("terminal publication did not finish")
					}
					select {
					case got := <-complete:
						if want := test.fault == "" || test.fault == "flush expiry"; got != want {
							t.Fatalf("complete exact-length JSON = %t, want %t", got, want)
						}
					case <-time.After(5 * time.Second):
						t.Fatal("HTTP client did not finish")
					}
					var cached *snajpagentHistoryTiming
					if path == "member" {
						selected := grant.memberTiming.load(revision, scope)
						cached = selected.timing
						if cached != nil && (!selected.proof.matchesSelection(selected.display) ||
							cached.apply(&snapshot, owner, state, true) != snajpagentTurnCountsExact || snapshot.StartedAtMS != 100) {
							t.Fatal("flushed sample did not reach selected Activity")
						}
					} else {
						cached = grant.teamTiming.load(revision, address)
						if cached != nil {
							got := snajpagentTeamObservedMetrics(snapshot, owner, state, cached, true)
							if got.StartedAtMS != 100 || got.Sent == nil || *got.Sent != 2 {
								t.Fatal("flushed sample was not reusable for Team")
							}
						}
					}
					if (cached != nil) != (test.fault == "") {
						t.Fatal("unexpected timing cache publication")
					}
				})
			}
		})
	}
}

func testSnajpagentLeadTimingTransportCloseDuringReset(t *testing.T) {
	f := newPrivateProtectedPagingFixture(t, "")
	services := f.server.snajpagentHistory.services.protected
	services.turns = true
	services.openReader = func(ctx context.Context, writer string) (string, error) {
		return writer + "-paired-reader", ctx.Err()
	}
	turn := history.TurnTiming{TurnID: strings.Repeat("c", 32), StartedAtMS: 100, CompletedAtMS: 150}
	open := services.open
	services.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
		pinned, err := open(ctx, pool, req)
		if err != nil {
			return pinned, err
		}
		pinned.observedAt = time.UnixMilli(300)
		source := pinned.source
		pinned.source = protectedHistorySourceFunc(func(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
			page, err := source.ReadHistoryPage(ctx, req)
			if req.Timing {
				page.Timing = turn
			}
			return page, err
		})
		return pinned, nil
	}
	scope := f.mountedLanding(t)
	allowClose := make(chan struct{})
	releaseClient := sync.OnceFunc(func() { close(allowClose) })
	defer releaseClient()
	handler := f.server.Handler()
	client, pipe := startProtectedHistoryPipe(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writer := &timingPublicationWriter{ResponseWriter: w, snajpagentHistoryTerminal: w.(snajpagentHistoryTerminal)}
		writer.beforeReset = func() {
			releaseClient()
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				t.Error("proxy did not close the lead request during deadline reset")
			}
		}
		handler.ServeHTTP(writer, r)
	}), nil)
	transport := &http.Transport{DisableKeepAlives: true,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return timingPublicationClient{client, allowClose}, nil
		}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.config.BaseURL+f.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.URL.Scheme = "http"
	req.Header.Set("Origin", f.config.BaseURL)
	req.Header.Set(snajpagentConversationScopeHeader, scope)
	reply, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reply.Body)
	_ = reply.Body.Close()
	if err != nil || reply.StatusCode != http.StatusOK || int64(len(body)) != reply.ContentLength || !json.Valid(body) {
		t.Fatalf("lead did not send a complete 200 before the close: status %d, read error %v", reply.StatusCode, err)
	}
	awaitProtectedHistorySignal(t, pipe.closed)
	if sample := f.grant.timing.Load(); sample == nil || sample.owner != f.host.owner || sample.turn != turn {
		t.Fatal("normal proxy close during deadline reset discarded the flushed lead timing sample")
	}
	if f.reads.Load() != 1 {
		t.Fatal("lead timing used more than one page read")
	}
}
