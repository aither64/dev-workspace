//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentHistoryTimingPublishesAfterFlush(t *testing.T) {
	for _, step := range []struct {
		name        string
		pair, flush bool
	}{
		{name: "paired", pair: true, flush: true},
		{name: "write failure", pair: true},
		{name: "original reader", flush: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			f := newPrivateProtectedPagingFixture(t, "")
			services := f.server.snajpagentHistory.services.protected
			services.turns = true
			if step.pair {
				services.openReader = func(ctx context.Context, writer string) (string, error) {
					return writer + "-paired-reader", ctx.Err()
				}
			}
			timing := history.TurnTiming{TurnID: strings.Repeat("c", 32), StartedAtMS: 100, CompletedAtMS: 150}
			open := services.open
			services.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
				pinned, err := open(ctx, pool, req)
				if err != nil {
					return pinned, err
				}
				source := pinned.source
				pinned.source = protectedHistorySourceFunc(func(ctx context.Context, pageReq history.PageRequest) (history.NativePage, error) {
					if pageReq.Timing != step.pair {
						t.Error("timing request differed from the selected reader")
					}
					page, err := source.ReadHistoryPage(ctx, pageReq)
					if pageReq.Timing {
						page.Timing = timing
					}
					return page, err
				})
				return pinned, nil
			}
			f.mountedLanding(t)
			client, pipe := startProtectedHistoryHTTP(t, f.protectedHistoryFixture, 0, nil)
			awaitProtectedHistorySignal(t, pipe.writing)
			if f.grant.timing.Load() != nil {
				t.Fatal("timing was published before flush")
			}
			if step.flush {
				status, body := readProtectedHistoryHTTP(t, client)
				if status != http.StatusOK || strings.Contains(string(body), "started_at_ms") {
					t.Fatalf("unexpected timing response status %d or private field", status)
				}
			} else if err := client.Close(); err != nil {
				t.Fatal(err)
			}
			awaitProtectedHistorySignal(t, pipe.closed)
			sample := f.grant.timing.Load()
			if step.pair && step.flush {
				if sample == nil || sample.owner != f.host.owner || sample.turn != timing {
					t.Fatal("flushed paired page did not publish its timing")
				}
			} else if sample != nil {
				t.Fatal("timing was published without a flushed paired page")
			}
			if f.reads.Load() != 1 {
				t.Fatal("timing used more than one page read")
			}
		})
	}
}

func TestSnajpagentHistoryTimingNewestUsesOneRead(t *testing.T) {
	bound := history.Watermark{Sequence: 4, End: 128, SHA256: strings.Repeat("a", 64)}
	timing := history.TurnTiming{TurnID: strings.Repeat("b", 32), StartedAtMS: 100}
	var sample *snajpagentHistoryTiming
	var calls int
	var fail bool
	source := snajpagentHistoryTimingSource{sample: &sample, Source: protectedHistorySourceFunc(
		func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
			calls++
			if req.Timing != (req.Before == bound.Sequence+1) {
				t.Fatalf("unexpected timing request: %+v", req)
			}
			if fail {
				return history.NativePage{}, errors.New("fixture hold")
			}
			return history.NativePage{Watermark: bound, Timing: timing}, nil
		})}
	req := history.PageRequest{Watermark: bound, Before: 5}
	if _, err := source.ReadHistoryPage(t.Context(), req); err != nil ||
		sample == nil || sample.bound != bound || sample.turn != timing {
		t.Fatalf("newest timing was not captured: %+v, %v", sample, err)
	}
	req.Before--
	if _, err := source.ReadHistoryPage(t.Context(), req); err != nil || sample != nil {
		t.Fatalf("older page retained timing: %+v, %v", sample, err)
	}
	req.Before++
	fail = true
	if _, err := source.ReadHistoryPage(t.Context(), req); err == nil || sample != nil || calls != 3 {
		t.Fatalf("refused page retained timing or read again: %+v, %v, %d", sample, err, calls)
	}
}

func TestSnajpagentHistoryTimingRequiresMatchingActivity(t *testing.T) {
	owner := ownerlaunch.Owner{PID: 1}
	turn := strings.Repeat("a", 32)
	bound := history.Watermark{Sequence: 4, End: 128, SHA256: strings.Repeat("b", 64)}
	open := &snajpagentHistoryTiming{owner: owner, bound: bound,
		turn: history.TurnTiming{TurnID: turn, StartedAtMS: 100}}
	closed := &snajpagentHistoryTiming{owner: owner,
		bound: history.Watermark{Sequence: 5, End: 192, SHA256: strings.Repeat("c", 64)},
		turn:  history.TurnTiming{TurnID: turn, StartedAtMS: 100, CompletedAtMS: 150}}
	for _, tc := range []struct {
		name              string
		bound             history.Watermark
		turnID, status    string
		sample            *snajpagentHistoryTiming
		owner             ownerlaunch.Owner
		now, start, since int64
	}{
		{"working", bound, turn, "working", open, owner, 200, 100, 0},
		{"suffix", closed.bound, turn, "working", open, owner, 200, 100, 0},
		{"different turn", closed.bound, "different", "working", open, owner, 200, 0, 0},
		{"uncoupled sequence", history.Watermark{Sequence: 5, End: 128}, turn, "working", open, owner, 200, 0, 0},
		{"divergence", history.Watermark{Sequence: 4, End: 128, SHA256: "wrong"}, turn, "working", open, owner, 200, 0, 0},
		{"changed owner", bound, turn, "working", open, ownerlaunch.Owner{PID: 2}, 200, 0, 0},
		{"future start", bound, turn, "working", open, owner, 99, 0, 0},
		{"closed", closed.bound, "", "idle", closed, owner, 200, 0, 150},
		{"stale close", bound, "", "idle", closed, owner, 200, 0, 0},
		{"goals active", closed.bound, "", "goals_active", closed, owner, 200, 0, 0},
		{"future close", closed.bound, "", "idle", closed, owner, 149, 0, 0},
		{"unmeasured", bound, "", "idle", nil, owner, 200, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := sessionview.State{Sequence: tc.bound.Sequence, End: tc.bound.End,
				SHA256: tc.bound.SHA256, ActiveTurnID: tc.turnID}
			snapshot := backend.ActivitySnapshot{CurrentState: tc.status, ObservedAtMS: tc.now}
			tc.sample.apply(&snapshot, tc.owner, state)
			if snapshot.StartedAtMS != tc.start || snapshot.StateSinceMS != tc.since ||
				snapshot.CurrentState != tc.status || snapshot.CountsComplete || snapshot.CoverageComplete {
				t.Fatalf("timing changed the wrong activity fields: %+v", snapshot)
			}
		})
	}
	var grant snajpagentHistoryGrant
	grant.rememberHistoryTiming(open)
	grant.rememberHistoryTiming(closed)
	grant.rememberHistoryTiming(open)
	if grant.timing.Load() != closed {
		t.Fatal("late timing replaced the newer sample")
	}
}
