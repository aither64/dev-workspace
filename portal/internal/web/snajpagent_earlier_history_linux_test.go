//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func TestSnajpagentEarlierHistoryPublication(t *testing.T) {
	masked := strings.Repeat("Earlier message [masked] ", 512)
	for _, refuse := range []int{0, 1, 2} {
		t.Run(map[int]string{0: "current", 1: "before first write", 2: "before body"}[refuse], func(t *testing.T) {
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
				transport.single, transport.stageBody, transport.checkBodyFirst = true, true, true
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
				if payload := response.Body.String(); payload != "" && payload != "{" {
					t.Fatalf("refusal exposed %d response body bytes", len(payload))
				}
				return
			}
			var received backend.TranscriptPage
			if aborted || checks != 2 || response.flushes != 1 || json.Unmarshal(response.Body.Bytes(), &received) != nil ||
				len(received.Entries) != 1 || received.Entries[0].Text != masked || received.Entries[0].HTML != "" ||
				received.Entries[0].Attachments != nil || received.Status != "unknown" || received.LatestTurnID != "" ||
				received.OlderCursor == nil || *received.OlderCursor != snajpagentEarlierCursorPrefix+"strict-token" {
				t.Fatal("terminal earlier-only page lost its projection contract")
			}
		})
	}
}

func TestSnajpagentEarlierDiscoveryStrictRecovery(t *testing.T) {
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "workspace", Incarnation: strings.Repeat("f", 64)},
		Backend: snajpagentNewBackend, Member: "lead", Incarnation: strings.Repeat("e", 64), NativeID: strings.Repeat("a", 32),
	}
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: "scope", ConversationID: ref.NativeID, Directory: "/fixture"}
	bound := history.Watermark{Sequence: 10, End: 6400, SHA256: strings.Repeat("b", 64)}
	ctx := t.Context()
	for _, tc := range []struct {
		name      string
		cursor    backend.HistoryCursor
		discovery error
		strict    error
		public    bool
		wantRead  bool
		want      error
	}{
		{name: "selected strict", discovery: errSnajpagentEarlierDiscoveryUnsupported, wantRead: true},
		{name: "strict still held", discovery: errSnajpagentEarlierDiscoveryUnsupported,
			strict: history.ErrProtectedCoverage, wantRead: true, want: history.ErrProtectedCoverage},
		{name: "selected public", discovery: errSnajpagentEarlierDiscoveryUnsupported,
			public: true, want: errSnajpagentEarlierDiscoveryUnsupported},
		{name: "earlier cursor", cursor: snajpagentEarlierCursorPrefix + "cursor",
			discovery: errSnajpagentEarlierDiscoveryUnsupported, want: errSnajpagentEarlierDiscoveryUnsupported},
		{name: "failure after discovery", discovery: history.ErrProtectedUnsupported, want: history.ErrProtectedUnsupported},
		{name: "lost proof", discovery: history.ErrSourceLost, want: history.ErrSourceLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, publications int
			strict, err := history.NewReader(history.View{Identity: id, Conversation: ref, Status: "idle", Watermark: bound},
				protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
					reads++
					if req.Watermark != bound || req.Before != bound.Sequence+1 || req.Target != ref {
						t.Fatal("strict Newest did not read at the current pin")
					}
					if tc.strict != nil {
						return history.NativePage{}, tc.strict
					}
					return history.NativePage{Target: ref, Watermark: bound, Rows: []history.Row{
						{ID: strings.Repeat("c", 32) + "/0", Role: "assistant", Text: "Verified current message"},
					}}, nil
				}), [32]byte{1})
			if err != nil {
				t.Fatal(err)
			}
			page := &snajpagentProtectedHistoryPage{Reader: strict, ctx: ctx, paging: true, turns: true, preferPublic: tc.public,
				readEarlier: func(cursor backend.HistoryCursor) (backend.TranscriptPage, bool, error) {
					if cursor != tc.cursor {
						t.Fatal("discovery used the wrong cursor")
					}
					return backend.TranscriptPage{}, true, tc.discovery
				}, publish: func(newest bool, _ *backend.TranscriptPage) error {
					if !newest {
						t.Fatal("discovery published an Older request as strict")
					}
					publications++
					return nil
				}}
			result, err := page.ReadPage(ctx, id, tc.cursor)
			if !errors.Is(err, tc.want) || (reads == 1) != tc.wantRead {
				t.Fatalf("read count=%d, error=%v, want read=%v and error=%v", reads, err, tc.wantRead, tc.want)
			}
			if tc.want == nil {
				if publications != 1 || result.Status != "idle" || len(result.Entries) != 1 ||
					result.Entries[0].Text != "Verified current message" {
					t.Fatal("strict Newest did not publish its verified current page")
				}
			} else if publications != 0 || len(result.Entries) != 0 {
				t.Fatal("a refused transition published rows")
			}
		})
	}
}
