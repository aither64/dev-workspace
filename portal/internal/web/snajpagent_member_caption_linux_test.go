//go:build linux

package web

import (
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentMemberCaptionJoinsCommittedInput(t *testing.T) {
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	identity := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
	turn := strings.Repeat("c", 32)
	bound := history.Watermark{Sequence: 11, End: 640, SHA256: strings.Repeat("d", 64)}
	predecessor := sessionview.DirectWatermark{Sequence: 8, End: 480, SHA256: strings.Repeat("e", 64)}
	request, err := sessionview.NewDirectRequest(identity, strings.Repeat("1", 32), 2, predecessor, "Original synthetic credential")
	if err != nil {
		t.Fatal(err)
	}
	committed := sessionview.DirectReceipt{Request: request, Scoped: true, Status: sessionview.Committed,
		Sequence: 9, Event: "input_received"}
	timing := snajpagentHistoryTiming{owner: owner, bound: bound, turn: history.TurnTiming{TurnID: turn, StartedAtMS: 100}}
	tail := sessionview.DirectTail{Owner: identity, Watermark: sessionview.DirectWatermark(bound), Preceding: &predecessor,
		Origin: sessionview.DirectTailSubmit, RequestID: request.RequestID, InputSeq: 9, TurnID: turn,
		ResponseID: strings.Repeat("2", 32), Policy: 1, Phase: sessionview.DirectTailActive,
		User: &sessionview.DirectTailUser{ID: "event/9/input_received", Text: "Original synthetic <redacted:secret>"}}
	entry := snajpagentMemberCaptionEntry(tail, &timing, owner, bound, committed)
	if entry.Kind != "userMessage" || entry.ItemID != tail.User.ID || entry.Text != tail.User.Text || entry.TurnID != "" {
		t.Fatalf("the active page did not return the native masked provisional row: %+v", entry)
	}
	for _, tc := range []struct {
		name   string
		change func(*sessionview.DirectTail, *snajpagentHistoryTiming, *sessionview.DirectReceipt)
	}{
		{"wrong owner", func(tail *sessionview.DirectTail, _ *snajpagentHistoryTiming, _ *sessionview.DirectReceipt) {
			tail.Owner.InstanceID = strings.Repeat("f", 32)
		}},
		{"other turn", func(tail *sessionview.DirectTail, _ *snajpagentHistoryTiming, _ *sessionview.DirectReceipt) {
			tail.TurnID = strings.Repeat("f", 32)
		}},
		{"moved bound", func(tail *sessionview.DirectTail, _ *snajpagentHistoryTiming, _ *sessionview.DirectReceipt) {
			tail.Watermark.Sequence++
		}},
		{"ended", func(tail *sessionview.DirectTail, _ *snajpagentHistoryTiming, _ *sessionview.DirectReceipt) {
			tail.Phase = sessionview.DirectTailInterrupted
		}},
		{"prior response preview", func(tail *sessionview.DirectTail, _ *snajpagentHistoryTiming, _ *sessionview.DirectReceipt) {
			tail.Preview = &sessionview.DirectTailPreview{Text: "Do not publish"}
		}},
		{"missing predecessor", func(tail *sessionview.DirectTail, _ *snajpagentHistoryTiming, _ *sessionview.DirectReceipt) {
			tail.Preceding = nil
		}},
		{"wrong predecessor", func(value *sessionview.DirectTail, _ *snajpagentHistoryTiming, _ *sessionview.DirectReceipt) {
			prior := predecessor
			prior.SHA256 = strings.Repeat("f", 64)
			value.Preceding = &prior
		}},
		{"pending delivery", func(_ *sessionview.DirectTail, _ *snajpagentHistoryTiming, committed *sessionview.DirectReceipt) {
			committed.Status = sessionview.Pending
		}},
		{"wrong request", func(_ *sessionview.DirectTail, _ *snajpagentHistoryTiming, committed *sessionview.DirectReceipt) {
			committed.Request.RequestID = strings.Repeat("f", 32)
		}},
		{"private input", func(_ *sessionview.DirectTail, _ *snajpagentHistoryTiming, committed *sessionview.DirectReceipt) {
			committed.Request.PrivateInputSHA256 = strings.Repeat("f", 64)
		}},
		{"sealed timing", func(_ *sessionview.DirectTail, timing *snajpagentHistoryTiming, _ *sessionview.DirectReceipt) {
			timing.turn.CompletedAtMS = 200
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tail, timing, committed := tail, timing, committed
			tc.change(&tail, &timing, &committed)
			if got := snajpagentMemberCaptionEntry(tail, &timing, owner, bound, committed); got.ItemID != "" {
				t.Fatal("an unproved caption was projected")
			}
		})
	}
	cursor := backend.HistoryCursor("frozen-cursor")
	page := backend.TranscriptPage{
		Transcript: backend.Transcript{ThreadID: "member scope", Status: "unknown", Entries: []backend.TranscriptEntry{
			{ItemID: "event/5/input_received", Kind: "userMessage", TurnStatus: "completed"},
			{ItemID: "event/10/tool_started", Kind: "tool", TurnID: turn},
		}},
		HasOlder: true, OlderCursor: &cursor,
	}
	if !appendSnajpagentMemberCaption(&page, "implementer0", entry, turn) ||
		len(page.Entries) != 3 || page.Entries[1].ItemID != entry.ItemID || page.Entries[2].Kind != "tool" ||
		!page.HasOlder || page.OlderCursor != &cursor || page.Status != "unknown" {
		t.Fatal("the caption moved the sealed cursor or the open tool order")
	}
	page.Entries[1].TurnStatus = "completed"
	if appendSnajpagentMemberCaption(&page, "implementer0", entry, turn) || len(page.Entries) != 3 {
		t.Fatal("a settled input was duplicated")
	}
	page.Entries = make([]backend.TranscriptEntry, history.MaxEntries)
	if appendSnajpagentMemberCaption(&page, "implementer0", entry, turn) || len(page.Entries) != history.MaxEntries {
		t.Fatal("the optional caption exceeded the page bound")
	}
}
