package web

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestReadDiagnosticsReportsFirstMemberOfferStage(t *testing.T) {
	s := newTestServer(t)
	var logs bytes.Buffer
	s.config.Logger = log.New(&logs, "", 0)
	handler := s.observeReads(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readMemberOfferFailure(r.Context(), "private-canary")
		readMemberOfferFailure(r.Context(), "enrollment")
		readMemberOfferFailure(r.Context(), "budget")
		w.WriteHeader(http.StatusOK)
	}))
	for range 3 {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/private-canary/team-stats?member=private-canary", nil))
		if response.Code != http.StatusOK || strings.Contains(response.Header().Get("Server-Timing"), "enrollment") {
			t.Fatal("offer diagnostics altered the response")
		}
	}
	if text := logs.String(); strings.Count(text, "member_offer_stage=enrollment") != 1 ||
		strings.Contains(text, "private-canary") || strings.Contains(text, "member_offer_stage=budget") {
		t.Fatal("offer diagnosis did not keep one bounded first stage")
	}
}

func TestReadDiagnosticsMeasureStagesAndBoundPrivateOutput(t *testing.T) {
	s := newTestServer(t)
	var logs bytes.Buffer
	s.config.Logger = log.New(&logs, "", 0)
	handler := s.observeReads(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stage := readStage(r.Context(), "native_verify")
		time.Sleep(2 * time.Millisecond)
		stage()
		readStage(r.Context(), "private-stage-canary")()
		readDependencyError(r.Context(), fmt.Errorf("private-error-canary: %w", context.DeadlineExceeded))
		w.WriteHeader(503)
		_, _ = w.Write([]byte("private-response-canary"))
	}))
	for i := 0; i < 20; i++ {
		response := httptest.NewRecorder()
		request := httptest.NewRequest("GET", "/api/sessions/private-session-canary/details?message=private-query-canary", strings.NewReader("private-body-canary"))
		request.Header.Set("Authorization", "private-auth-canary")
		handler.ServeHTTP(response, request)
		if response.Code != 503 || response.Body.String() != "private-response-canary" {
			t.Fatal("diagnostics changed the response")
		}
		if !regexp.MustCompile(`^r[0-9a-f]{16}$`).MatchString(response.Header().Get("X-Portal-Read")) {
			t.Fatal("missing local correlation token")
		}
		timing := response.Header().Get("Server-Timing")
		match := regexp.MustCompile(`native_verify;dur=([0-9.]+)`).FindStringSubmatch(timing)
		if len(match) != 2 {
			t.Fatalf("missing measured dependency: %s", timing)
		}
		elapsed, err := strconv.ParseFloat(match[1], 64)
		if err != nil || elapsed < 1 {
			t.Fatalf("unmeasured delay: %s", timing)
		}
		if strings.Contains(timing, "canary") {
			t.Fatal("unsafe timing label")
		}
	}
	if strings.Count(logs.String(), "portal_read ") != 1 || logs.Len() > 1024 {
		t.Fatalf("unbounded diagnostics: %s", logs.String())
	}
	for _, expected := range []string{"lane=details", "status=503", "category=deadline", "admission=unmeasured", "native_wait=unmeasured"} {
		if !strings.Contains(logs.String(), expected) {
			t.Fatalf("missing %q: %s", expected, logs.String())
		}
	}
	if strings.Contains(logs.String(), "canary") {
		t.Fatalf("private data leaked: %s", logs.String())
	}
}

func TestReadDiagnosticsDoNotWrapStreamsOrMutations(t *testing.T) {
	for _, item := range []struct{ method, path, lane string }{
		{"GET", "/codex/conversations/private/pending", "pending"},
		{"GET", "/codex/conversations/private/thread/page", "thread"},
		{"GET", "/api/codex-limits?provider=private", "limits"},
		{"GET", "/api/sessions/private/team-stats", "team-stats"},
		{"GET", "/codex/conversations/private/events", ""},
		{"POST", "/api/sessions/private/queue", ""},
		{"GET", "/private", ""},
	} {
		request := httptest.NewRequest(item.method, item.path, nil)
		if got := readDiagnosticLane(request); got != item.lane {
			t.Fatalf("%s %s: %s", item.method, item.path, got)
		}
	}
	s := newTestServer(t)
	s.observeReads(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(readTraceKey{}) != nil {
			t.Fatal("mutation acquired read diagnostics")
		}
		w.WriteHeader(202)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/sessions/private/message", nil))
}

func TestReadDiagnosticsKeepLateProducerFailureSeparateAndSampled(t *testing.T) {
	s := newTestServer(t)
	var logs bytes.Buffer
	s.config.Logger = log.New(&logs, "", 0)
	var departed context.Context
	s.observeReads(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		departed = r.Context()
		s.serviceReadFailure(r.Context(), "cache_wait", "unavailable", time.Millisecond, -1, 0, 0)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/sessions/private-canary/details", nil))
	// The shared producer can finish after its creating HTTP waiter departed.
	s.serviceReadFailure(departed, "helper", "deadline", 5*time.Second, -1, 11, 4097)
	s.serviceReadFailure(context.Background(), "helper", "exit", time.Millisecond, 75, 0, 1)
	s.serviceReadFailure(departed, "private-canary", "exit", 0, 0, 0, 0)
	s.serviceReadFailure(departed, "helper", "private-canary", 0, 0, 0, 0)
	text := logs.String()
	if strings.Count(text, "portal_read ") != 1 || strings.Count(text, "portal_service_read ") != 1 || len(text) > 1536 {
		t.Fatal("producer/coarse log budgets changed", text)
	}
	for _, value := range []string{"service_stage=cache_wait service_outcome=unavailable", "portal_service_read correlation=r0000000000000001 stage=helper outcome=deadline elapsed_ms=5000.00 exit_code=-1 stdout_bytes=11 stderr_bytes=4097"} {
		if !strings.Contains(text, value) {
			t.Fatal("coarse read sampling suppressed producer facts", text)
		}
	}
	trace := departed.Value(readTraceKey{}).(*readTrace)
	s.serviceReadFailure(departed, "cache_wait", "unavailable", time.Second, -1, 0, 0)
	if trace.category != "deadline" || trace.serviceStage != "helper" || trace.serviceOutcome != "deadline" || strings.Contains(logs.String(), "canary") {
		t.Fatal("coarse conversion lost context fact or admitted private labels", logs.String())
	}
}

func TestDetailsReadDiagnosticsKeepAuthorityAndMeasureNativeVerification(t *testing.T) {
	s := newTestServer(t)
	prepareInteractiveConversation(t, s, "example")
	verify := s.config.VerifyThread
	s.config.VerifyThread = func(ctx context.Context, thread, cwd string) error {
		time.Sleep(time.Millisecond)
		return verify(ctx, thread, cwd)
	}
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/api/sessions/example/details", nil))
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"interactive":true`) {
		t.Fatalf("authority changed: %d %s", response.Code, response.Body.String())
	}
	for _, stage := range []string{"lookup;dur=", "native_verify;dur=", "runtime_verify;dur=", "repo_status;dur="} {
		if !strings.Contains(response.Header().Get("Server-Timing"), stage) {
			t.Fatalf("missing %s: %s", stage, response.Header().Get("Server-Timing"))
		}
	}
}
