//go:build linux

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func TestSnajpagentEarlierHistoryPublication(t *testing.T) {
	const masked = "Earlier message [masked]"
	for _, refuse := range []int{0, 1, 2, 3} {
		t.Run(map[int]string{0: "current", 1: "before first write", 2: "before body", 3: "before completion"}[refuse], func(t *testing.T) {
			response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			cursor := backend.HistoryCursor("strict-token")
			page := backend.TranscriptPage{
				Transcript: backend.Transcript{
					ThreadID: "original-lead", Status: "idle", LatestTurnID: "not-an-offer",
					Entries: []backend.TranscriptEntry{
						{Kind: "userMessage", ItemID: "event/3/input_received", TurnID: strings.Repeat("a", 32), TurnStatus: "completed",
							Text: masked, HTML: "<i>not verified</i>", Attachments: []backend.Attachment{{Name: "unavailable file"}}},
						{Kind: "tool", Text: "unavailable tool"},
					},
				},
				HasOlder: true, OlderCursor: &cursor,
			}
			checks := 0
			handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				transport := newSnajpagentHistoryTransport(w)
				transport.refusal = req.Context()
				defer transport.abortUnfinished()
				transport.single, transport.stageBody, transport.stageJSONEnd = true, true, true
				transport.firstWriteCtx = req.Context()
				transport.checkPublication = func(ctx context.Context) error {
					checks++
					if checks == refuse {
						return sessionlaunch.ErrHeld
					}
					return ctx.Err()
				}
				if !projectSnajpagentEarlierMessages(&page) {
					t.Fatal("proved pair could not be projected")
				}
				transport.Header().Set(snajpagentPublicHistoryHeader, snajpagentEarlierVersion)
				transport.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(transport).Encode(page)
				transport.finish()
			})
			aborted := recordProtectedHistoryAbort(handler, response, req)
			if refuse != 0 {
				if !aborted || response.flushes != 0 || json.Valid(response.Body.Bytes()) {
					t.Fatalf("refused publication completed: aborted=%v flushes=%d", aborted, response.flushes)
				}
				if refuse < 3 && strings.Contains(response.Body.String(), masked) {
					t.Fatal("a response body preceded its live permission checks")
				}
				return
			}
			var received backend.TranscriptPage
			if aborted || checks != 3 || response.flushes != 1 || json.Unmarshal(response.Body.Bytes(), &received) != nil ||
				len(received.Entries) != 1 || received.Entries[0].Text != masked || received.Entries[0].HTML != "" ||
				received.Entries[0].Attachments != nil || received.Status != "unknown" || received.LatestTurnID != "" ||
				received.OlderCursor == nil || *received.OlderCursor != snajpagentEarlierCursorPrefix+"strict-token" {
				t.Fatal("terminal earlier-only page lost its projection contract")
			}
		})
	}
}
