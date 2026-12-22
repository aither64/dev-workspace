//go:build linux

package history

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestProtectedEarlierBound(t *testing.T) {
	session := strings.Repeat("a", 32)
	req := protectedEarlierRequest{
		Watermark: helperWatermark{Sequence: 300, End: 10800, SHA256: strings.Repeat("b", 64)},
		Instance:  strings.Repeat("c", 32), Initial: protectedInitial{Sequence: 5, ID: strings.Repeat("d", 32)},
		Directory: protectedFileID{Device: "1", Inode: "2"}, Journal: protectedFileID{Device: "1", Inode: "3"},
	}
	prefix := Watermark{Sequence: 99, End: 4072, SHA256: strings.Repeat("e", 64)}
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		want   error
	}{
		{name: "verified", change: func(map[string]any) {}},
		{name: "crossed owner", change: func(m map[string]any) { m["session"] = req.Instance }, want: ErrSourceLost},
		{name: "crossed request", change: func(m map[string]any) {
			other := req
			other.Initial.ID = session
			m["request"] = other
		}, want: ErrSourceLost},
		{name: "non-earlier", change: func(m map[string]any) { m["page_watermark"] = req.Watermark }, want: ErrSourceLost},
		{name: "rows", change: func(m map[string]any) { m["rows"] = []Row{} }, want: ErrSourceLost},
		{name: "progress", change: func(m map[string]any) { m["type"] = "protected_progress" }, want: ErrSourceLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := map[string]any{"type": "protected_earlier_bound", "session": session, "request": req,
				"page_watermark": helperWatermark(prefix)}
			tc.change(reply)
			raw, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			got, err := decodeEarlierBound(readProtectedObject(raw, 12), session, req)
			if !errors.Is(err, tc.want) || tc.want == nil && got != prefix || tc.want != nil && got != (Watermark{}) {
				t.Fatalf("bound=%+v err=%v, expected %v", got, err, tc.want)
			}
		})
	}
}

func TestProtectedEarlierReadStepKeepsBothCuts(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	fixture := fakeAdmission(t, "paging-earlier-step")
	prefix, live := pagingTestBound(40), pagingTestBound(80)
	scope := [32]byte{1}
	bind := func() *helperSource {
		source := pagingTestSource(t, pool, fixture, prefix)
		source.member.earlierPage = true
		source.key.protected.earlier = prefix
		source.key.protected.turns = true
		source.earlierRead = earlierReadIdentity{cut: live, delivery: [32]byte{2}}
		return source
	}
	page := PageRequest{Target: fixture.Conversation, Watermark: prefix, Before: prefix.Sequence + 1}
	ctx := t.Context()
	source := bind()
	_, err := source.readProtectedPaging(beginFixtureReadStep(t, pool, "1", scope).Context(ctx), page)
	progress := publishFixtureProgress(t, err)
	step := beginFixtureReadStep(t, pool, progress.Continuation, scope)
	if step.Lane() != ReadStepEarlier || step.Cut() != prefix {
		t.Fatal("earlier continuation entered another reader or watermark")
	}
	crossed := bind()
	crossed.earlierRead.cut = pagingTestBound(81)
	if _, err := crossed.readProtectedPaging(step.Context(ctx), page); !errors.Is(err, ErrReadStepDenied) {
		t.Fatalf("changed live cut crossed the parked prefix: %v", err)
	}
	crossed = bind()
	crossed.earlierRead.delivery[0]++
	if _, err := crossed.readProtectedPaging(step.Context(ctx), page); !errors.Is(err, ErrReadStepDenied) {
		t.Fatalf("changed delivery crossed the parked prefix: %v", err)
	}
	result, err := bind().readProtectedPaging(step.Context(ctx), page)
	if err != nil || len(result.Rows) != 2 || result.Watermark != prefix {
		t.Fatalf("same admitted prefix did not complete: %v", err)
	}
	if strings.Count(traffic(t, fixture), "paging-read") != 2 {
		t.Fatal("crossed continuation entered the strict helper")
	}
}

func TestProtectedEarlierFrontierBound(t *testing.T) {
	session := strings.Repeat("a", 32)
	live := Watermark{Sequence: 300, End: 10800, SHA256: strings.Repeat("b", 64)}
	prefix := Watermark{Sequence: 99, End: 4072, SHA256: strings.Repeat("e", 64)}
	interior := Watermark{Sequence: 140, End: 5072, SHA256: strings.Repeat("f", 64)}
	for _, tc := range []struct {
		name      string
		frontier  Watermark
		change    func(*protectedEarlierRequest)
		refusal   bool
		wantError bool
	}{
		{name: "verified interior", frontier: interior},
		{name: "verified equality", frontier: prefix},
		{name: "crossed echo", frontier: interior, wantError: true, change: func(req *protectedEarlierRequest) {
			changed := *req.Frontier
			changed.End--
			req.Frontier = &changed
		}},
		{name: "missing echo", frontier: interior, wantError: true, change: func(req *protectedEarlierRequest) {
			req.Frontier = nil
		}},
		{name: "inside prefix", frontier: Watermark{Sequence: 98, End: 4060, SHA256: interior.SHA256}, wantError: true},
		{name: "crossed prefix end", frontier: Watermark{Sequence: 100, End: 4050, SHA256: interior.SHA256}, wantError: true},
		{name: "different prefix digest", frontier: Watermark{Sequence: 99, End: 4072, SHA256: interior.SHA256}, wantError: true},
		{name: "at live cut", frontier: live, wantError: true},
		{name: "after live cut", frontier: Watermark{Sequence: 301, End: 11000, SHA256: interior.SHA256}, wantError: true},
		{name: "native refused predecessor", frontier: interior, refusal: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := helperWatermark(tc.frontier)
			req := protectedEarlierRequest{
				Watermark: helperWatermark(live), Frontier: &wire,
				Instance: strings.Repeat("c", 32), Initial: protectedInitial{Sequence: 5, ID: strings.Repeat("d", 32)},
				Directory: protectedFileID{Device: "1", Inode: "2"}, Journal: protectedFileID{Device: "1", Inode: "3"},
			}
			echo := req
			if tc.change != nil {
				tc.change(&echo)
			}
			reply := map[string]any{"type": "protected_earlier_bound", "session": session, "request": echo,
				"page_watermark": helperWatermark(prefix)}
			if tc.refusal {
				reply = map[string]any{"type": "coverage_hold", "reason": "contradiction", "rows": []Row{}}
			}
			raw, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			got, err := decodeEarlierBound(readProtectedObject(raw, 12), session, req)
			if tc.wantError && (err == nil || got != (Watermark{})) || !tc.wantError && (err != nil || got != prefix) {
				t.Fatalf("bound=%+v err=%v, expected refusal %t", got, err, tc.wantError)
			}
		})
	}
}
