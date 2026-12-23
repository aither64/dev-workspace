package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
			if _, err := requestSnajpagentRestartUpdate(t.Context(), portal.Client(), portal.URL, in); err != nil {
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
			data, err := requestSnajpagentRestartUpdate(t.Context(), portal.Client(), portal.URL, input)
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
