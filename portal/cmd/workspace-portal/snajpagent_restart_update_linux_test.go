package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSnajpagentRestartUpdateUnix(t *testing.T) {
	const origin = "https://portal.fixture"
	const operation = "/api/sessions/fixture/operation"
	const restart = "/api/sessions/fixture/restart-update"
	target, receipt := strings.Repeat("a", 64), strings.Repeat("b", 64)
	offer := fmt.Sprintf(`{"slug":"fixture","targetId":%q,"sourceVersion":"old","targetVersion":"new"}`, target)
	result := func(state string, attempt int) string {
		return fmt.Sprintf(`{"slug":"fixture","kind":"restart-update","state":%q,"attempt":%d,"receiptId":%q,"options":{"targetId":%q,"journalId":%q}}`, state, attempt, receipt, target, receipt)
	}
	running, paused, complete := result("running", 1), result("paused", 1), result("complete", 2)
	exchanges := []struct {
		method, path, body, prefer string
		code                       int
		response                   string
	}{
		{http.MethodGet, restart, "", "", http.StatusOK, offer},
		{http.MethodPost, restart, fmt.Sprintf(`{"targetId":%q,"allowInterrupt":true}`, target), "", http.StatusAccepted, running},
		{http.MethodGet, operation, "", "", http.StatusOK, paused},
		{http.MethodGet, operation, "", "wait=60", http.StatusOK, paused},
		{http.MethodPost, restart, fmt.Sprintf(`{"targetId":%q,"receiptId":%q}`, target, receipt), "", http.StatusAccepted, complete},
	}
	// Keep the socket path short under Nix's TMPDIR.
	root, err := os.MkdirTemp("", "upd-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	socket := filepath.Join(root, "portal.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	if err := os.Chmod(socket, 0660); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(requests.Add(1)) - 1
		if i >= len(exchanges) {
			t.Errorf("unexpected additional request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		want := exchanges[i]
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Host != "portal.fixture" || r.Header.Get("Origin") != origin ||
			r.Method != want.method || r.URL.RequestURI() != want.path || string(body) != want.body {
			t.Errorf("request %d: %s %s host=%q origin=%q body=%q read=%v", i, r.Method, r.URL.RequestURI(), r.Host, r.Header.Get("Origin"), body, err)
		}
		preferences := r.Header.Values("Prefer")
		if want.prefer == "" && len(preferences) != 0 ||
			want.prefer != "" && (len(preferences) != 1 || preferences[0] != want.prefer) {
			t.Errorf("request %d: Prefer = %q, want %q", i, preferences, want.prefer)
		}
		w.WriteHeader(want.code)
		_, _ = io.WriteString(w, want.response)
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() { server.Close(); <-done })
	client, closeClient, err := privateWorkspacePortalClient(socket, func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeClient()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, call := range []struct {
		input snajpagentRestartUpdateRequest
		want  string
	}{
		{snajpagentRestartUpdateRequest{Slug: "fixture", Action: "offer"}, offer},
		{snajpagentRestartUpdateRequest{Slug: "fixture", Action: "submit", TargetID: target, AllowInterrupt: true}, paused},
		{snajpagentRestartUpdateRequest{Slug: "fixture", Action: "status"}, paused},
		{snajpagentRestartUpdateRequest{Slug: "fixture", Action: "submit", TargetID: target, ReceiptID: receipt}, complete},
	} {
		response, err := requestSnajpagentRestartUpdate(ctx, client, origin, call.input)
		if err != nil || string(response) != call.want {
			t.Fatalf("%s: response=%s error=%v", call.input.Action, response, err)
		}
	}
	if got := int(requests.Load()); got != len(exchanges) {
		t.Fatalf("got %d requests, want %d", got, len(exchanges))
	}
}

func TestSnajpagentRestartUpdateForwardsConsentOnlyForFirstSubmit(t *testing.T) {
	target, receipt := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, input, body string
	}{
		{name: "first confirmed", input: fmt.Sprintf(`"action":"submit","targetId":%q,"allowInterrupt":true`, target),
			body: fmt.Sprintf(`{"targetId":%q,"allowInterrupt":true}`, target)},
		{name: "first confirmed with goal", input: fmt.Sprintf(`"action":"submit","targetId":%q,"allowInterrupt":true,"allowGoalResume":true`, target),
			body: fmt.Sprintf(`{"targetId":%q,"allowInterrupt":true,"allowGoalResume":true}`, target)},
		{name: "goal without interruption rejected", input: fmt.Sprintf(`"action":"submit","targetId":%q,"allowGoalResume":true`, target)},
		{name: "goal on retry rejected", input: fmt.Sprintf(`"action":"submit","targetId":%q,"receiptId":%q,"allowInterrupt":true,"allowGoalResume":true`, target, receipt)},
		{name: "older client", input: fmt.Sprintf(`"action":"submit","targetId":%q`, target),
			body: fmt.Sprintf(`{"targetId":%q}`, target)},
		{name: "retry", input: fmt.Sprintf(`"action":"submit","targetId":%q,"receiptId":%q`, target, receipt),
			body: fmt.Sprintf(`{"targetId":%q,"receiptId":%q}`, target, receipt)},
		{name: "retry consent rejected", input: fmt.Sprintf(`"action":"submit","targetId":%q,"receiptId":%q,"allowInterrupt":true`, target, receipt)},
		{name: "offer consent rejected", input: `"action":"offer","allowInterrupt":true`},
		{name: "status consent rejected", input: `"action":"status","allowInterrupt":true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, err := readSnajpagentRestartUpdate(strings.NewReader(`{"slug":"fixture",` + tc.input + `}`))
			if tc.body == "" {
				if err == nil {
					t.Fatal("invalid interrupt consent was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			portal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != tc.body || r.Method != http.MethodPost ||
					r.URL.Path != "/api/sessions/fixture/restart-update" {
					t.Errorf("unexpected submit %s %s %q, %v", r.Method, r.URL.Path, body, err)
				}
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"error":"fixture"}`)
			}))
			defer portal.Close()
			origin := "https://" + portal.Listener.Addr().String()
			if _, err := requestSnajpagentRestartUpdate(t.Context(), portal.Client(), origin, in); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnajpagentRestartUpdateLostExecutorProjectsOnlyExactAcceptedGoal(t *testing.T) {
	target, receipt := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, accepted, outcome string
		attempt                 int
	}{
		{name: "lost executor", accepted: "pending", attempt: 1, outcome: "unconfirmed"},
		{name: "same target accepted by another client", attempt: 1},
		{name: "different attempt", accepted: "pending", attempt: 2, outcome: "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			portal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				state, outcome, attempt := "complete", "", tc.attempt
				if r.Method == http.MethodPost {
					w.WriteHeader(http.StatusAccepted)
					state, outcome, attempt = "running", tc.accepted, 1
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"slug": "fixture", "kind": "restart-update", "state": state,
					"receiptId": receipt, "attempt": attempt, "goalResumeOutcome": outcome,
					"options": map[string]string{"targetId": target, "journalId": receipt}})
			}))
			defer portal.Close()
			input := snajpagentRestartUpdateRequest{Slug: "fixture", Action: "submit",
				TargetID: target, AllowInterrupt: true, AllowGoalResume: true}
			origin := "https://" + portal.Listener.Addr().String()
			data, err := requestSnajpagentRestartUpdate(t.Context(), portal.Client(), origin, input)
			var result snajpagentRestartUpdateResult
			if err != nil || json.Unmarshal(data, &result) != nil || result.GoalResumeOutcome != tc.outcome {
				t.Fatalf("goal status = %s, %v", data, err)
			}
			if tc.attempt != 1 && result.State != "running" {
				t.Fatal("joined a different operation attempt")
			}
		})
	}
}
