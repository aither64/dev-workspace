package web

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func TestSnajpagentReadProgressUsesOnlyAuthorizedStepEnvelope(t *testing.T) {
	for _, loss := range []string{"none", "bind", "write", "flush", "during-flush", "wrong-body"} {
		t.Run(loss, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			w := &readProgressResponse{protectedHistoryResponse: protectedHistoryResponse{ResponseRecorder: recorder}}
			transport := newSnajpagentHistoryTransport(w)
			transport.Header().Set(snajpagentInputEventHeader, "private event")
			transport.Header().Set(snajpagentOrdinarySendHeader, "private offer")
			transport.Header().Set(snajpagentPublicHistoryHeader, "private route")
			transport.Header().Set(snajpagentPlanSameHeader, "private plan")
			transport.Header().Set("X-Workspace-Test-Scope", "private scope")
			token := strings.Repeat("a", 64)
			progress := &history.ReadProgress{Continuation: token}
			allowed := loss != "bind"
			check := func(ctx context.Context) error {
				if !allowed {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			}
			err := transport.bindReadProgress(t.Context(), progress, check)
			if loss == "bind" {
				if !errors.Is(err, sessionlaunch.ErrHeld) || recorder.Body.Len() != 0 {
					t.Fatalf("withheld progress wrote a response: %v, %q", err, recorder.Body.String())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			w.before = func() {
				if loss == "flush" {
					allowed = false
				}
			}
			w.onFlush = func() {
				if loss == "during-flush" {
					allowed = false
				}
			}
			h := http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
				if loss == "write" {
					allowed = false
				}
				if loss == "wrong-body" {
					transport.WriteHeader(http.StatusAccepted)
					_, _ = transport.Write([]byte(`{"continuation":"` + token + `","rows":[]}` + "\n"))
					return
				}
				if err := transport.writeReadProgress(); err != nil {
					t.Fatal(err)
				}
				transport.finish()
			})
			aborted := recordProtectedHistoryAbort(h, w, httptest.NewRequest(http.MethodGet, "/", nil))
			if loss != "none" {
				if !aborted || transport.finished {
					t.Fatal("response continued after authorization or body failed")
				}
				if (loss == "write" || loss == "wrong-body") && recorder.Body.Len() != 0 ||
					loss != "during-flush" && w.flushes != 0 {
					t.Fatalf("refusal wrote an unauthorized envelope: %q, flushes %d", recorder.Body.String(), w.flushes)
				}
				return
			}
			if aborted || recorder.Code != http.StatusAccepted || w.flushes != 1 ||
				recorder.Body.String() != `{"continuation":"`+token+`"}`+"\n" ||
				recorder.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("wrong continuation response: status %d, flushes %d, body %q", recorder.Code, w.flushes, recorder.Body.String())
			}
			for name := range recorder.Result().Header {
				if strings.HasPrefix(name, "X-Workspace-") {
					t.Fatalf("private metadata escaped: %s", name)
				}
			}
		})
	}
}

func TestSnajpagentReadProgressHTTP1Publication(t *testing.T) {
	for _, name := range []string{"accepted", "withdrawn"} {
		t.Run(name, func(t *testing.T) {
			token := strings.Repeat("a", 64)
			want := `{"continuation":"` + token + `"}` + "\n"
			flushed := make(chan context.Context, 1)
			proceed := make(chan struct{})
			release := sync.OnceFunc(func() { close(proceed) })
			defer release()
			finished := make(chan bool, 1)
			client, _ := startProtectedHistoryPipe(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writer := &timingPublicationWriter{ResponseWriter: w, snajpagentHistoryTerminal: w.(snajpagentHistoryTerminal)}
				writer.afterFlush = func() {
					flushed <- r.Context()
					<-proceed
				}
				guard := newSnajpagentHistoryTransport(writer)
				defer func() { finished <- guard.finished }()
				defer guard.abortUnfinished()
				check := func(ctx context.Context) error {
					select {
					case <-proceed:
						if name == "withdrawn" {
							return sessionlaunch.ErrHeld
						}
					default:
					}
					return ctx.Err()
				}
				if err := guard.bindReadProgress(r.Context(), &history.ReadProgress{Continuation: token}, check); err != nil {
					t.Error(err)
					return
				}
				if err := guard.writeReadProgress(); err != nil {
					t.Error(err)
					return
				}
				guard.finish()
			}), nil)
			// Match the portal router's closing upstream HTTP transport.
			upstream := &http.Transport{
				DisableKeepAlives: true,
				DialContext: func(context.Context, string, string) (net.Conn, error) {
					return client, nil
				},
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://origin.test/", nil)
			if err != nil {
				t.Fatal(err)
			}
			reply, err := upstream.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			defer reply.Body.Close()
			body := make([]byte, len(want))
			if _, err := io.ReadFull(reply.Body, body); err != nil || string(body) != want ||
				reply.StatusCode != http.StatusAccepted || reply.Proto != "HTTP/1.1" ||
				reply.Header.Get("Content-Type") != "application/json" || reply.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("wrong progress frame: status %d, protocol %s, read error %v", reply.StatusCode, reply.Proto, err)
			}

			origin := <-flushed
			fixedLength := reply.ContentLength >= 0
			if fixedLength {
				// Consuming the fixed-length body closes the upstream connection.
				// Hold the guard after flush until it observes that cancellation.
				awaitProtectedHistorySignal(t, origin.Done())
			}
			release()
			rest, err := io.ReadAll(reply.Body)
			published := <-finished
			if name == "withdrawn" {
				if published || !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("withdrawn progress completed: published %t, EOF result %v", published, err)
				}
			} else if !published || err != nil {
				t.Fatalf("HTTP/1.1 202 lost publication: content length %d, request error %v, published %t, EOF result %v",
					reply.ContentLength, origin.Err(), published, err)
			}
			if fixedLength || len(rest) != 0 {
				t.Fatalf("unexpected progress framing: content length %d, trailing bytes %d", reply.ContentLength, len(rest))
			}
		})
	}
}

type readProgressResponse struct {
	protectedHistoryResponse
	onFlush func()
}

func (w *readProgressResponse) FlushError() error {
	w.onFlush()
	return w.protectedHistoryResponse.FlushError()
}

func TestSnajpagentReadProgressMountedLeadAdmission(t *testing.T) {
	f := newProtectedHistoryFixture(t, false, false)
	services := f.config.SnajpagentHistory.protected
	services.paging, services.turns = true, true
	const reader = "/measured-reader/bin/snajpagent"
	services.openReader = func(ctx context.Context, _ string) (string, error) { return reader, ctx.Err() }
	services.readStepReader = func(path string) bool { return path == reader }
	check := func(ctx context.Context) error { return ctx.Err() }
	f.openMounted(t, check, check)
	scope := f.mountedLanding(t)
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	if strings.Count(landing.Body.String(), `data-protected-read-steps="1"`) != 2 {
		t.Fatal("qualified mount did not bind both existing consumers")
	}
	token := strings.Repeat("a", 64)
	f.readFailure = &history.ReadProgress{Continuation: token}
	w := f.mountedRequest(t, f.path, scope, func(r *http.Request) {
		r.Header.Set("X-Workspace-Read-Step", "1")
	})
	if w.Code != http.StatusAccepted || w.flushes != 1 || w.Body.String() != `{"continuation":"`+token+`"}`+"\n" ||
		f.reads.Load() != 1 || f.livePins.Load() != 0 {
		t.Fatalf("mounted progress: status %d, flushes %d, reads %d, pins %d", w.Code, w.flushes, f.reads.Load(), f.livePins.Load())
	}
	for _, values := range [][]string{{""}, {"1", "1"}, {"invalid"}, {token}} {
		w := f.mountedRequest(t, f.path, scope, func(r *http.Request) {
			for _, value := range values {
				r.Header.Add("X-Workspace-Read-Step", value)
			}
		})
		if w.Code == http.StatusAccepted || f.reads.Load() != 1 || f.livePins.Load() != 0 {
			t.Fatal("malformed or stale handle reached the read")
		}
	}
	f.readFailure = nil
	if w := f.mountedRequest(t, f.path, scope, nil); w.Code != http.StatusOK || w.flushes != 1 ||
		!strings.Contains(w.Body.String(), "answer [masked]") {
		t.Fatalf("one-shot terminal read changed on a qualified mount: %d", w.Code)
	}
}
