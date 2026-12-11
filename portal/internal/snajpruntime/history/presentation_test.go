package history

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

func TestSharedPageHandler(t *testing.T) {
	view := testView()
	text := "**visible** <script>alert(1)</script> [link](javascript:alert%281%29)"
	calls := 0
	reader := testReader(t, view, readFunc(func(_ context.Context, req PageRequest) (NativePage, error) {
		calls++
		switch req.Before {
		case 11:
			return reply(req, 7, Row{ID: "message", Role: "assistant", Text: text},
				Row{ID: "result", Role: "tool", Text: "<img src=x onerror=alert(1)>"}), nil
		case 7:
			return reply(req, 4), nil
		case 4:
			return NativePage{}, ErrBoundExpired
		default:
			t.Fatalf("unexpected cut %d", req.Before)
			return NativePage{}, nil
		}
	}))
	markdown := goldmark.New(goldmark.WithExtensions(extension.Table))
	sanitizer := bluemonday.UGCPolicy()
	handler, err := conversation.NewBackendHandler(conversation.BackendOptions{
		AllowedOrigins: []string{"https://portal.example"},
		Resolver: conversation.BackendResolverFunc(func(_ context.Context, _ conversation.ResolveRequest) (conversation.BackendTarget, error) {
			return conversation.BackendTarget{
				Identity:     view.Identity,
				Operations:   backend.Operations{Verify: reader, Page: reader},
				Capabilities: conversation.Capabilities{Read: true},
				// Exercise the shared handler's trusted presentation hook with
				// the portal's Markdown and sanitization libraries.
				PresentTranscript: func(transcript *backend.Transcript) {
					for i := range transcript.Entries {
						entry := &transcript.Entries[i]
						if entry.HTML != "" {
							t.Fatal("adapter supplied native HTML")
						}
						if entry.Kind == "agentMessage" {
							var rendered bytes.Buffer
							if err := markdown.Convert([]byte(entry.Text), &rendered); err != nil {
								t.Fatal(err)
							}
							entry.HTML = sanitizer.Sanitize(rendered.String())
						}
					}
				},
			}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	get := func(query string, status int) *httptest.ResponseRecorder {
		t.Helper()
		result := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/codex/conversations/browser-fixture/thread/page"+query, nil)
		handler.ServeHTTP(result, request)
		if result.Code != status {
			t.Fatalf("status = %d, want %d: %s", result.Code, status, result.Body)
		}
		return result
	}
	read := func(query string) backend.TranscriptPage {
		t.Helper()
		result := get(query, http.StatusOK)
		if result.Body.Len() > MaxPageBytes || strings.Contains(result.Body.String(), "<") {
			t.Fatalf("unescaped or oversized response: %s", result.Body)
		}
		var page backend.TranscriptPage
		if err := json.Unmarshal(result.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	newest := read("")
	if newest.ThreadID != view.Identity.ConversationID || newest.OlderCursor == nil || !newest.HasOlder ||
		len(newest.Entries) != 2 {
		t.Fatalf("invalid newest page: %+v", newest)
	}
	assistant, tool := newest.Entries[0], newest.Entries[1]
	if assistant.Text != text || !strings.Contains(assistant.HTML, "<strong>visible</strong>") ||
		strings.Contains(assistant.HTML, "<script") || strings.Contains(assistant.HTML, "href=\"javascript:") ||
		tool.Text != "<img src=x onerror=alert(1)>" || tool.HTML != "" {
		t.Fatalf("unexpected presentation: %+v", newest.Entries)
	}
	empty := read("?cursor=" + string(*newest.OlderCursor))
	if empty.Entries == nil || len(empty.Entries) != 0 || !empty.HasOlder ||
		empty.OlderCursor == nil || *empty.OlderCursor == *newest.OlderCursor {
		t.Fatalf("empty page did not advance: %+v", empty)
	}
	expired := get("?cursor="+string(*empty.OlderCursor), http.StatusConflict)
	if !strings.Contains(expired.Body.String(), "transcript_cursor_expired") || strings.Contains(expired.Body.String(), "entries") {
		t.Fatalf("unexpected expiry response: %s", expired.Body)
	}
	invalid := get("?cursor=..%2Fjournal", http.StatusBadRequest)
	if !strings.Contains(invalid.Body.String(), "transcript_cursor_invalid") || calls != 3 {
		t.Fatalf("unexpected invalid cursor response: %s, calls = %d", invalid.Body, calls)
	}
}
