package history

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

type readFunc func(context.Context, PageRequest) (NativePage, error)

func (fn readFunc) ReadHistoryPage(ctx context.Context, req PageRequest) (NativePage, error) {
	return fn(ctx, req)
}

var testCursorKey = [32]byte{1, 2, 3}

func testView() View {
	return View{
		Identity: backend.Identity{
			BackendID: "snajpagent", ScopeKey: "retained-fixture",
			ConversationID: strings.Repeat("a", 32), Directory: "/fixture/work/example", Generation: "owner-1",
		},
		Conversation: agentbackend.ConversationRef{
			Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "example", Incarnation: strings.Repeat("b", 64)},
			Backend: "snajpagent", Member: "lead", Incarnation: strings.Repeat("c", 64), NativeID: strings.Repeat("a", 32),
		},
		Watermark: Watermark{Sequence: 10, End: 1200, SHA256: strings.Repeat("d", 64)},
		Status:    "idle",
	}
}

func testReader(t *testing.T, view View, source Source) *Reader {
	t.Helper()
	reader, err := NewReader(view, source, testCursorKey)
	if err != nil {
		t.Fatal(err)
	}
	return reader
}

func reply(req PageRequest, next uint64, rows ...Row) NativePage {
	return NativePage{Target: req.Target, Watermark: req.Watermark, NextBefore: next, More: next > 1, Rows: rows}
}

func assertCursorError(t *testing.T, page backend.TranscriptPage, err error, code string) {
	t.Helper()
	var cursorErr *backend.CursorError
	if !errors.As(err, &cursorErr) || cursorErr.Code != code || page.ThreadID != "" || page.Entries != nil || page.HasOlder || page.OlderCursor != nil {
		t.Fatalf("page = %+v, error = %v, want zero page and %s", page, err, code)
	}
}

func TestStoppedHistoryOverlapAndEmptyAdvance(t *testing.T) {
	view := testView()
	ctx := context.Background()
	overlap := Row{ID: "event/7/assistant", Role: "assistant", Text: "earlier answer", Timestamp: "2026-12-11T09:10:11Z", TurnID: "turn-3"}
	var cuts []uint64
	reader := testReader(t, view, readFunc(func(_ context.Context, req PageRequest) (NativePage, error) {
		if req.Target != view.Conversation || req.Watermark != view.Watermark {
			t.Fatalf("unexpected native scope: %+v", req)
		}
		cuts = append(cuts, req.Before)
		switch req.Before {
		case 11:
			return reply(req, 7, overlap, Row{ID: "event/10/tool", Role: "tool", Text: "tool output"}), nil
		case 7:
			return reply(req, 4), nil
		case 4:
			return reply(req, 0, Row{ID: "event/2/user", Role: "user", Text: "question"}, overlap), nil
		default:
			t.Fatalf("unexpected cut %d", req.Before)
			return NativePage{}, nil
		}
	}))
	newest, err := reader.ReadPage(ctx, view.Identity, "")
	if err != nil || newest.ThreadID != view.Identity.ConversationID || newest.Status != "idle" ||
		len(newest.Entries) != 2 || !newest.HasOlder || newest.OlderCursor == nil {
		t.Fatalf("newest = %+v, error = %v", newest, err)
	}
	assistant, tool := newest.Entries[0], newest.Entries[1]
	if assistant.Kind != "agentMessage" || assistant.ItemID != overlap.ID || assistant.TurnID != overlap.TurnID ||
		assistant.Timestamp != overlap.Timestamp || assistant.Text != overlap.Text || tool.Kind != "tool" ||
		tool.Activity == nil || tool.Text != "tool output" || tool.TurnID != "" || tool.Timestamp != "" {
		t.Fatalf("unexpected projection: %+v", newest.Entries)
	}
	empty, err := reader.ReadPage(ctx, view.Identity, *newest.OlderCursor)
	if err != nil || empty.Entries == nil || len(empty.Entries) != 0 ||
		!empty.HasOlder || empty.OlderCursor == nil || *empty.OlderCursor == *newest.OlderCursor {
		t.Fatalf("empty page = %+v, error = %v", empty, err)
	}
	older, err := reader.ReadPage(ctx, view.Identity, *empty.OlderCursor)
	if err != nil || len(older.Entries) != 2 || older.HasOlder || older.OlderCursor != nil ||
		older.Entries[0].Kind != "userMessage" || older.Entries[1].ItemID != assistant.ItemID ||
		older.Entries[1].TurnID != assistant.TurnID || len(cuts) != 3 {
		t.Fatalf("older = %+v, cuts = %v, error = %v", older, cuts, err)
	}
}

func TestCursorKeepsExactOldPrefixAfterAppend(t *testing.T) {
	old := testView()
	view := old
	view.Identity.Generation = "owner-2"
	view.Watermark = Watermark{Sequence: 13, End: 1800, SHA256: strings.Repeat("e", 64)}
	view.Status = "active"
	ctx := context.Background()
	first := testReader(t, old, readFunc(func(_ context.Context, req PageRequest) (NativePage, error) {
		return reply(req, 7), nil
	}))
	newest, err := first.ReadPage(ctx, old.Identity, "")
	if err != nil || newest.OlderCursor == nil {
		t.Fatalf("newest = %+v, error = %v", newest, err)
	}
	calls := 0
	reader := testReader(t, view, readFunc(func(_ context.Context, req PageRequest) (NativePage, error) {
		calls++
		if req.Target != view.Conversation || req.Watermark != old.Watermark || req.Before != 7 {
			t.Fatalf("old bound was replaced: %+v", req)
		}
		return reply(req, 1, Row{ID: "event/4/user", Role: "user", Text: "old prefix"}), nil
	}))
	older, err := reader.ReadPage(ctx, view.Identity, *newest.OlderCursor)
	if err != nil || len(older.Entries) != 1 || older.Status != "active" || older.HasOlder || calls != 1 {
		t.Fatalf("older = %+v, calls = %d, error = %v", older, calls, err)
	}
}

func TestEmptyRetainedHistory(t *testing.T) {
	view := testView()
	for _, bound := range []Watermark{
		{SHA256: strings.Repeat("0", 64)},
		{End: 96, SHA256: strings.Repeat("d", 64)},
	} {
		view.Watermark = bound
		reader := testReader(t, view, readFunc(func(_ context.Context, req PageRequest) (NativePage, error) {
			if req.Before != 1 || req.Watermark != bound || req.Target != view.Conversation {
				t.Fatalf("unexpected empty read: %+v", req)
			}
			return reply(req, 0), nil
		}))
		page, err := reader.ReadPage(context.Background(), view.Identity, "")
		if err != nil || page.Entries == nil || len(page.Entries) != 0 || page.OlderCursor != nil || page.HasOlder {
			t.Fatalf("empty page = %+v, error = %v", page, err)
		}
	}
}

func TestCursorValidationWithoutSourceRead(t *testing.T) {
	view := testView()
	unused := readFunc(func(context.Context, PageRequest) (NativePage, error) {
		t.Fatal("invalid request reached the source")
		return NativePage{}, nil
	})
	reader := testReader(t, view, unused)
	token := reader.encodeCursor(view.Watermark, 7, 0)
	raw, err := base64.RawURLEncoding.DecodeString(string(token))
	if err != nil {
		t.Fatal(err)
	}
	raw[cursorBeforeEnd-1] ^= 1
	tampered := backend.HistoryCursor(base64.RawURLEncoding.EncodeToString(raw))
	changedDigest := view.Watermark
	changedDigest.SHA256 = strings.Repeat("e", 64)
	contradictory := changedDigest
	contradictory.Sequence--
	future := changedDigest
	future.Sequence++
	future.End++
	for _, tt := range []struct {
		name   string
		token  backend.HistoryCursor
		expect string
	}{
		{"path", "../../journal", "transcript_cursor_invalid"},
		{"long", backend.HistoryCursor(strings.Repeat("a", 5463)), "transcript_cursor_invalid"},
		{"tampered", tampered, "transcript_cursor_invalid"},
		{"newline", token[:10] + "\n" + token[11:], "transcript_cursor_invalid"},
		{"cut at tail", reader.encodeCursor(view.Watermark, 11, 0), "transcript_cursor_invalid"},
		{"cut at start", reader.encodeCursor(view.Watermark, 1, 0), "transcript_cursor_invalid"},
		{"replaced bound", reader.encodeCursor(changedDigest, 7, 0), "transcript_reset_required"},
		{"contradictory bound", reader.encodeCursor(contradictory, 7, 0), "transcript_reset_required"},
		{"future bound", reader.encodeCursor(future, 7, 0), "transcript_reset_required"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			page, err := reader.ReadPage(context.Background(), view.Identity, tt.token)
			assertCursorError(t, page, err, tt.expect)
		})
	}
	for name, modify := range map[string]func(*View){
		"workspace":           func(v *View) { v.Conversation.Session.Workspace = "/other" },
		"session":             func(v *View) { v.Conversation.Session.Slug = "replacement" },
		"session incarnation": func(v *View) { v.Conversation.Session.Incarnation = strings.Repeat("e", 64) },
		"member":              func(v *View) { v.Conversation.Member = "implementer1" },
		"member incarnation":  func(v *View) { v.Conversation.Incarnation = strings.Repeat("e", 64) },
		"scope key":           func(v *View) { v.Identity.ScopeKey = "replacement" },
		"native ID": func(v *View) {
			v.Conversation.NativeID = strings.Repeat("f", 32)
			v.Identity.ConversationID = v.Conversation.NativeID
		},
	} {
		t.Run(name, func(t *testing.T) {
			other := view
			modify(&other)
			otherReader := testReader(t, other, unused)
			page, err := otherReader.ReadPage(context.Background(), other.Identity, token)
			assertCursorError(t, page, err, "transcript_reset_required")
		})
	}
	id := view.Identity
	id.Generation = "stale"
	page, err := reader.ReadPage(context.Background(), id, "")
	assertCursorError(t, page, err, "transcript_reset_required")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reader.ReadPage(ctx, view.Identity, token); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read returned %v", err)
	}
}

func TestNativeProofFailureReturnsNoRows(t *testing.T) {
	view := testView()
	for _, tt := range []struct {
		name string
		code string
		edit func(*NativePage) error
	}{
		{"loss", "transcript_reset_required", func(*NativePage) error { return ErrSourceLost }},
		{"expired", "transcript_cursor_expired", func(*NativePage) error { return ErrBoundExpired }},
		{"scope mismatch", "transcript_reset_required", func(p *NativePage) error {
			p.Target.NativeID = strings.Repeat("f", 32)
			return nil
		}},
		{"watermark mismatch", "transcript_reset_required", func(p *NativePage) error {
			p.Watermark.SHA256 = strings.Repeat("f", 64)
			return nil
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reader := testReader(t, view, readFunc(func(_ context.Context, req PageRequest) (NativePage, error) {
				page := reply(req, 3, Row{ID: "other", Role: "user", Text: "must not leak"})
				err := tt.edit(&page)
				return page, err
			}))
			page, err := reader.ReadPage(context.Background(), view.Identity, reader.encodeCursor(view.Watermark, 7, 0))
			assertCursorError(t, page, err, tt.code)
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader := testReader(t, view, readFunc(func(_ context.Context, req PageRequest) (NativePage, error) {
		cancel()
		return reply(req, 3, Row{ID: "canceled", Role: "user", Text: "must not leak"}), nil
	}))
	page, err := reader.ReadPage(ctx, view.Identity, "")
	if !errors.Is(err, context.Canceled) || page.Entries != nil || page.OlderCursor != nil {
		t.Fatalf("canceled result = %+v, error = %v", page, err)
	}
}

func TestPageLimitsAndInvalidProjection(t *testing.T) {
	ctx := context.Background()
	view := testView()
	for name, edit := range map[string]func(*NativePage){
		"counts": func(p *NativePage) { p.Rows = make([]Row, MaxEntries+1) },
		"text":   func(p *NativePage) { p.Rows[0].Text = strings.Repeat("x", MaxPageBytes+1) },
		"serialized escaping": func(p *NativePage) {
			p.Rows[0].Text = strings.Repeat("<", MaxPageBytes/6+1)
		},
		"role":         func(p *NativePage) { p.Rows[0].Role = "system" },
		"missing ID":   func(p *NativePage) { p.Rows[0].ID = "" },
		"long ID":      func(p *NativePage) { p.Rows[0].ID = strings.Repeat("x", maxRowID+1) },
		"duplicate ID": func(p *NativePage) { p.Rows = append(p.Rows, p.Rows[0]) },
		"invalid UTF8": func(p *NativePage) { p.Rows[0].Text = "\xff" },
		"escape":       func(p *NativePage) { p.Rows[0].Text = "\x1b[31mred" },
		"C1 control":   func(p *NativePage) { p.Rows[0].Text = "\u009b31mred" },
		"timestamp":    func(p *NativePage) { p.Rows[0].Timestamp = "Yesterday" },
		"turn ID":      func(p *NativePage) { p.Rows[0].TurnID = "bad\x00turn" },
		"stalled cut":  func(p *NativePage) { p.NextBefore = view.Watermark.Sequence + 1 },
		"false more":   func(p *NativePage) { p.More = false },
		"false end":    func(p *NativePage) { p.NextBefore = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			reader := testReader(t, view, readFunc(func(_ context.Context, req PageRequest) (NativePage, error) {
				page := reply(req, 7, Row{ID: "row", Role: "assistant", Text: "valid"})
				edit(&page)
				return page, nil
			}))
			page, err := reader.ReadPage(ctx, view.Identity, "")
			if !errors.Is(err, ErrInvalidPage) || page.Entries != nil || page.OlderCursor != nil {
				t.Fatalf("invalid result = %+v, error = %v", page, err)
			}
		})
	}
	text := "x"
	reader := testReader(t, view, readFunc(func(_ context.Context, req PageRequest) (NativePage, error) {
		return reply(req, 0, Row{ID: "row", Role: "user", Text: text}), nil
	}))
	small, err := reader.ReadPage(ctx, view.Identity, "")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(small)
	if err != nil {
		t.Fatal(err)
	}
	// One byte for the shared JSON encoder's newline; one byte of text already present.
	text = strings.Repeat("x", MaxPageBytes-len(encoded))
	exact, err := reader.ReadPage(ctx, view.Identity, "")
	if err != nil || len(exact.Entries) != 1 {
		t.Fatalf("exact-limit page has %d entries, error = %v", len(exact.Entries), err)
	}
	text += "x"
	if _, err := reader.ReadPage(ctx, view.Identity, ""); !errors.Is(err, ErrInvalidPage) {
		t.Fatalf("page one byte above the limit returned %v", err)
	}
}
