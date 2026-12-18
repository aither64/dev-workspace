//go:build linux

package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func testForkRole(t *testing.T, view View, rows []ownerlaunch.ForkRoleRow) ForkPageOrigin {
	t.Helper()
	seed := ownerlaunch.ForkRoleSeed{
		Address: view.Conversation.Member, Child: view.Conversation.NativeID,
		Source: strings.Repeat("1", 32), Operation: strings.Repeat("2", 32),
		Watermark: ownerlaunch.ForkWatermark(view.Watermark), Rows: rows,
	}
	ref, err := seed.Ref()
	if err != nil {
		t.Fatal(err)
	}
	origin, err := NewForkRolePageOrigin(ref, seed)
	if err != nil {
		t.Fatal(err)
	}
	return origin
}

func forkRoleWire(req protectedPagingRequest, first, last uint64) map[string]any {
	role := req.forkRole
	rows := make([]map[string]string, 0)
	for ordinal := first; ordinal != 0 && ordinal <= last; ordinal++ {
		row := role.rows[ordinal-1]
		rows = append(rows, map[string]string{
			"id":   "fork/" + role.ref.Child + "/" + strconv.FormatUint(ordinal, 10),
			"role": row.Role, "text": row.Text,
		})
	}
	frame := map[string]any{
		"type": "protected_turns_page", "session": role.ref.Child, "request": req,
		"page_watermark": req.Watermark, "rows": rows,
		"proofs":      []map[string]any{{"fork": 3, "seq": 2, "first": first, "total": len(role.rows)}},
		"next_before": 0, "more": false,
	}
	if first > 1 {
		frame["next_before"], frame["next_seed_before"], frame["more"] = 2, first, true
	}
	return frame
}

func forkRoleFields(t *testing.T, wire map[string]any) helperFields {
	t.Helper()
	body, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	return readProtectedObject(body, 11)
}

func TestForkRoleSignedOrdinalAndExactSlices(t *testing.T) {
	view := testView()
	origin := testForkRole(t, view, []ownerlaunch.ForkRoleRow{
		{Role: "user", Text: "initial private text"},
		{Role: "user", Text: "plain steer"},
		{Role: "assistant", Text: "original response"},
	})
	view.ForkRoleSHA256 = origin.RoleRef().SHA256
	scope := &protectedPagingState{}
	calls := 0
	source := readFunc(func(_ context.Context, page PageRequest) (NativePage, error) {
		calls++
		req := protectedPagingRequest{Watermark: helperWatermark(page.Watermark),
			Fork: origin.protectedFork(), Instance: strings.Repeat("4", 32),
			forkRole: origin.role, Through: page.Watermark.Sequence, Turns: 1}
		var wire map[string]any
		switch calls {
		case 1:
			if page.Before != view.Watermark.Sequence+1 || page.SeedBefore != 0 {
				t.Fatalf("newest requested the wrong cut: %+v", page)
			}
			wire = forkRoleWire(req, 3, 3)
		case 2:
			if page.Before != 2 || page.SeedBefore != 3 {
				t.Fatalf("older requested the wrong cut: %+v", page)
			}
			req.Before, req.SeedBefore = page.Before, page.SeedBefore
			wire = forkRoleWire(req, 2, 2)
		case 3:
			if page.Before != 2 || page.SeedBefore != 2 {
				t.Fatalf("oldest requested the wrong cut: %+v", page)
			}
			req.Before, req.SeedBefore = page.Before, page.SeedBefore
			wire = forkRoleWire(req, 1, 1)
		default:
			t.Fatal("an invalid cursor contacted the native source")
		}
		parsed, err := scope.accept(forkRoleFields(t, wire), page.Target, req, page.Watermark)
		return parsed.page, err
	})
	reader := testReader(t, view, source)
	page, err := reader.ReadPage(t.Context(), view.Identity, "")
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Text != "original response" || page.OlderCursor == nil {
		t.Fatalf("newest = %+v, %v", page, err)
	}
	newest := *page.OlderCursor
	// A later request re-admits the new writer bound and keeps the frozen cursor cut.
	advanced := view
	advanced.Watermark.Sequence++
	advanced.Watermark.End++
	advanced.Watermark.SHA256 = strings.Repeat("3", 64)
	advancedReader := testReader(t, advanced, source)
	page, err = advancedReader.ReadPage(t.Context(), advanced.Identity, newest)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Text != "plain steer" || page.OlderCursor == nil ||
		*page.OlderCursor == newest {
		t.Fatalf("older = %+v, %v", page, err)
	}
	page, err = advancedReader.ReadPage(t.Context(), advanced.Identity, *page.OlderCursor)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Text != "initial private text" || page.OlderCursor != nil {
		t.Fatalf("oldest = %+v, %v", page, err)
	}
	changed := view
	changed.ForkRoleSHA256 = strings.Repeat("5", 64)
	page, err = testReader(t, changed, source).ReadPage(t.Context(), changed.Identity, newest)
	assertCursorError(t, page, err, "transcript_reset_required")
	ordinary := view
	ordinary.ForkRoleSHA256 = ""
	page, err = testReader(t, ordinary, source).ReadPage(t.Context(), ordinary.Identity, newest)
	assertCursorError(t, page, err, "transcript_cursor_invalid")
	if calls != 3 {
		t.Fatalf("expected one exchange per protected page, got %d", calls)
	}
}

func TestForkRoleEmptyAndInvalidProofs(t *testing.T) {
	view := testView()
	view.Conversation.Member = "implementer0"
	empty := testForkRole(t, view, []ownerlaunch.ForkRoleRow{})
	startup := sessionview.StartupAnchor{
		Sequence: 1, End: 150, SHA256: strings.Repeat("6", 64), ContextSHA256: strings.Repeat("7", 64),
	}
	if !empty.matchesRole(view.Conversation, startup) || empty.matchesRole(view.Conversation, sessionview.StartupAnchor{}) {
		t.Fatal("empty role did not require the exact peer Startup lane")
	}
	req := protectedPagingRequest{Watermark: helperWatermark(view.Watermark),
		Fork: empty.protectedFork(), Instance: strings.Repeat("4", 32),
		forkRole: empty.role, Through: view.Watermark.Sequence, Turns: 1}
	var state protectedPagingState
	p, err := state.accept(forkRoleFields(t, forkRoleWire(req, 0, 0)), view.Conversation, req, view.Watermark)
	if err != nil || p.page.More || len(p.page.Rows) != 0 {
		t.Fatalf("empty role = %+v, %v", p, err)
	}

	whole := testForkRole(t, view, []ownerlaunch.ForkRoleRow{{Role: "user", Text: "first"}, {Role: "assistant", Text: "second"}})
	req.Fork, req.forkRole = whole.protectedFork(), whole.role
	for name, replace := range map[string]func(map[string]any){
		"changed text": func(wire map[string]any) {
			wire["rows"].([]map[string]string)[0]["text"] = "secret from another seat"
		},
		"changed role": func(wire map[string]any) {
			wire["rows"].([]map[string]string)[0]["role"] = "user"
		},
		"changed ID": func(wire map[string]any) {
			wire["rows"].([]map[string]string)[0]["id"] = "fork/" + strings.Repeat("6", 32) + "/2"
		},
		"skipped ordinal": func(wire map[string]any) { wire["next_seed_before"] = 3 },
		"wrong total": func(wire map[string]any) {
			wire["proofs"].([]map[string]any)[0]["total"] = 3
		},
		"swapped digest echo": func(wire map[string]any) {
			echo := req
			echo.Fork.SeedSHA256 = strings.Repeat("8", 64)
			wire["request"] = echo
		},
	} {
		t.Run(name, func(t *testing.T) {
			wire := forkRoleWire(req, 2, 2)
			replace(wire)
			_, err := (&protectedPagingState{}).accept(forkRoleFields(t, wire), view.Conversation, req, view.Watermark)
			if !errors.Is(err, ErrSourceLost) {
				t.Fatalf("changed proof accepted: %v", err)
			}
		})
	}

	req.forkSeedOnly = true
	wire := forkRoleWire(req, 2, 2)
	wire["proofs"] = append(wire["proofs"].([]map[string]any), map[string]any{"v": 4})
	if _, err := (&protectedPagingState{}).accept(forkRoleFields(t, wire), view.Conversation, req, view.Watermark); !errors.Is(err, ErrSourceLost) {
		t.Fatal("a local turn entered the pre-Ready import proof", err)
	}
}

func TestForkRoleEmptySeedWithFullLocalGroupPage(t *testing.T) {
	view := testView()
	view.Conversation.Member = "implementer0"
	view.Watermark.Sequence = 2 + 3*MaxEntries
	view.Watermark.End = 1000 + view.Watermark.Sequence
	origin := testForkRole(t, view, []ownerlaunch.ForkRoleRow{})
	req := protectedPagingRequest{Watermark: helperWatermark(view.Watermark),
		Fork: origin.protectedFork(), Instance: strings.Repeat("4", 32),
		forkRole: origin.role, Through: view.Watermark.Sequence, Turns: 1}
	wire := forkRoleWire(req, 0, 0)
	proofs := wire["proofs"].([]map[string]any)
	watermark := func(seq uint64) helperWatermark {
		return helperWatermark{Sequence: seq, End: 1000 + seq, SHA256: view.Watermark.SHA256}
	}
	for i := uint64(0); i < MaxEntries; i++ {
		start := 3 + 3*i
		proofs = append(proofs, map[string]any{
			"v": 4, "instance": req.Instance, "policy": 1, "turn": fmt.Sprintf("%032x", i+1),
			"start": start, "kind": "goal", "outcome": "turn_completed_silent",
			"close": watermark(start + 1), "receipt": watermark(start + 2), "items": []any{},
		})
	}
	wire["proofs"] = proofs
	result, err := (&protectedPagingState{}).accept(forkRoleFields(t, wire), view.Conversation, req, view.Watermark)
	if err != nil || len(result.page.Rows) != 0 || result.page.More {
		t.Fatalf("seed and full page of local groups were not covered: %+v, %v", result, err)
	}
}
