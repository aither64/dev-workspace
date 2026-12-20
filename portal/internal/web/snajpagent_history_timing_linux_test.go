//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestSnajpagentHistoryTimingPublishesAfterFlush(t *testing.T) {
	for _, step := range []struct {
		name                  string
		pair, activity, flush bool
	}{
		{name: "paired", pair: true, activity: true, flush: true},
		{name: "legacy paired reader", pair: true, flush: true},
		{name: "write failure", pair: true, activity: true},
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
			services.activityReader = func(path string) bool { return step.activity && strings.HasSuffix(path, "-paired-reader") }
			timing := history.TurnTiming{TurnID: strings.Repeat("c", 32), StartedAtMS: 100, CompletedAtMS: 150}
			measuredAt := time.UnixMilli(300)
			var activity history.TurnActivity
			if step.activity {
				activity = history.TurnActivity{TurnID: timing.TurnID, Messages: 1, ToolCalls: 2}
			}
			open := services.open
			services.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
				pinned, err := open(ctx, pool, req)
				if err != nil {
					return pinned, err
				}
				pinned.observedAt = measuredAt
				source := pinned.source
				pinned.source = protectedHistorySourceFunc(func(ctx context.Context, pageReq history.PageRequest) (history.NativePage, error) {
					if pageReq.Timing != step.pair || pageReq.Activity != step.activity {
						t.Error("timing or Activity request differed from the selected reader")
					}
					page, err := source.ReadHistoryPage(ctx, pageReq)
					if pageReq.Timing {
						page.Timing = timing
					}
					if pageReq.Activity {
						page.Activity = activity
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
				if status != http.StatusOK || strings.Contains(string(body), "started_at_ms") || strings.Contains(string(body), "assistant_messages") {
					t.Fatalf("unexpected timing response status %d or private field", status)
				}
			} else if err := client.Close(); err != nil {
				t.Fatal(err)
			}
			awaitProtectedHistorySignal(t, pipe.closed)
			sample := f.grant.timing.Load()
			if step.pair && step.flush {
				if sample == nil || sample.owner != f.host.owner || sample.turn != timing || sample.activity != activity || sample.observedAt != measuredAt {
					t.Fatal("flushed paired page did not publish its timing and Activity")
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
			tc.sample.apply(&snapshot, tc.owner, state, true)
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

func TestSnajpagentWorkingInitialPrompt(t *testing.T) {
	operation := strings.Repeat("a", 32)
	turn := strings.Repeat("b", 32)
	bound := history.Watermark{Sequence: 6, End: 256, SHA256: strings.Repeat("c", 64)}
	text := "Synthetic accepted request"
	lead := snajpagentHistoryLead{
		receipt: snajpagentCreationReceipt{Request: snajpagentNewRequest{
			Kind: "new", Sensitive: true, AutomaticGoal: true, Team: &snajpagentNewTeam{},
			InitialInput: snajpagentInitialInput{OperationID: operation, Text: text, WireSHA256: planDigest(text)},
		}},
		custody: sessionlaunch.LeadCustody{
			Phase: sessionlaunch.InputProved, Owner: ownerlaunch.Owner{PID: 1},
			Spec: sessionlaunch.Spec{InitialOperationID: operation, Worker: supervisor.WorkerRequest{
				Action: supervisor.WorkerStart, ManagedNewV1: strings.Repeat("d", 64),
			}},
			Input: sessionview.Receipt{RequestID: operation, Status: sessionview.Committed, Sequence: 3, Event: "input_received"},
		},
	}
	active := backend.TranscriptPage{Transcript: backend.Transcript{Status: "active"}}
	timing := snajpagentHistoryTiming{owner: lead.custody.Owner, bound: bound,
		turn: history.TurnTiming{TurnID: turn, StartedAtMS: 100}}
	row := snajpagentWorkingInitialPrompt(&lead, &active, &timing, bound)
	if row.ItemID != "event/3/input_received" || row.Kind != "userMessage" || row.Text != text ||
		row.TurnID != "" || row.TurnStatus != "" || len(row.Attachments) != 0 {
		t.Fatalf("initial active page did not select exactly one provisional user row: %+v", row)
	}
	for _, tc := range []struct {
		name   string
		change func(*snajpagentHistoryLead, *backend.TranscriptPage, *snajpagentHistoryTiming)
	}{
		{"idle", func(_ *snajpagentHistoryLead, p *backend.TranscriptPage, _ *snajpagentHistoryTiming) {
			p.Status = "idle"
		}},
		{"older", func(_ *snajpagentHistoryLead, p *backend.TranscriptPage, _ *snajpagentHistoryTiming) {
			p.HasOlder = true
		}},
		{"existing row", func(_ *snajpagentHistoryLead, p *backend.TranscriptPage, _ *snajpagentHistoryTiming) {
			p.Entries = []backend.TranscriptEntry{row}
		}},
		{"successor", func(l *snajpagentHistoryLead, _ *backend.TranscriptPage, _ *snajpagentHistoryTiming) {
			l.custody.Spec.Worker.Action = supervisor.WorkerResume
		}},
		{"owner", func(_ *snajpagentHistoryLead, _ *backend.TranscriptPage, t *snajpagentHistoryTiming) { t.owner.PID++ }},
		{"cut", func(_ *snajpagentHistoryLead, _ *backend.TranscriptPage, t *snajpagentHistoryTiming) {
			t.bound.Sequence++
		}},
		{"no start", func(_ *snajpagentHistoryLead, _ *backend.TranscriptPage, t *snajpagentHistoryTiming) {
			t.turn.StartedAtMS = 0
		}},
		{"closed turn", func(_ *snajpagentHistoryLead, _ *backend.TranscriptPage, t *snajpagentHistoryTiming) {
			t.turn.CompletedAtMS = 101
		}},
		{"different receipt", func(l *snajpagentHistoryLead, _ *backend.TranscriptPage, _ *snajpagentHistoryTiming) {
			l.custody.Input.RequestID = turn
		}},
		{"unmatched wire", func(l *snajpagentHistoryLead, _ *backend.TranscriptPage, _ *snajpagentHistoryTiming) {
			l.receipt.Request.InitialInput.Text += " changed"
		}},
		{"attachment", func(l *snajpagentHistoryLead, _ *backend.TranscriptPage, _ *snajpagentHistoryTiming) {
			l.receipt.Request.InitialInput.AttachmentIDs = []string{"private fixture"}
		}},
		{"private input", func(l *snajpagentHistoryLead, _ *backend.TranscriptPage, _ *snajpagentHistoryTiming) {
			l.receipt.Request.InitialInput.PrivateInputSHA256 = strings.Repeat("d", 64)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, p, sample := lead, active, timing
			tc.change(&l, &p, &sample)
			if result := snajpagentWorkingInitialPrompt(&l, &p, &sample, bound); result.ItemID != "" {
				t.Fatal("an ineligible observation selected the initial prompt")
			}
		})
	}
	if result := snajpagentWorkingInitialPrompt(&lead, &active, nil, bound); result.ItemID != "" {
		t.Fatal("missing active timing selected the initial prompt")
	}
}

func TestSnajpagentTurnCountsRequireCurrentTurn(t *testing.T) {
	owner := ownerlaunch.Owner{PID: 1}
	turn := strings.Repeat("a", 32)
	bound := history.Watermark{Sequence: 8, End: 128, SHA256: strings.Repeat("b", 64)}
	for _, name := range []string{"exact", "zero", "unmeasured", "sampled", "sampled zero", "expired", "future",
		"missing clock", "unselected reader", "ahead of STATE", "unrelated pin", "same-size conflict", "same-bound conflict", "other member", "other turn", "idle"} {
		t.Run(name, func(t *testing.T) {
			sample := snajpagentHistoryTiming{owner: owner, bound: bound,
				activity:   history.TurnActivity{TurnID: turn, Messages: 1, ToolCalls: 2},
				activeTurn: turn, observedAt: time.UnixMilli(1000)}
			state := sessionview.State{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256,
				Active: true, ActiveTurnID: turn}
			snapshot := backend.ActivitySnapshot{CurrentState: "working", CurrentTurnID: turn, ObservedAtMS: 2000}
			observed := owner
			allowSampled := name != "unselected reader"
			want := ""
			switch name {
			case "exact":
				want = snajpagentTurnCountsExact
			case "zero":
				want = snajpagentTurnCountsExact
				sample.activity = history.TurnActivity{TurnID: turn}
			case "unmeasured":
				sample.activity = history.TurnActivity{}
				state.Sequence, state.End = bound.Sequence+1, bound.End+1
			case "sampled", "sampled zero", "expired", "future", "missing clock", "unrelated pin", "unselected reader":
				state.Sequence, state.End, state.SHA256 = bound.Sequence+1, bound.End+1, strings.Repeat("c", 64)
				switch name {
				case "sampled":
					want = snajpagentTurnCountsSampled
				case "sampled zero":
					want = snajpagentTurnCountsSampled
					sample.activity = history.TurnActivity{TurnID: turn}
				case "expired":
					snapshot.ObservedAtMS = 16001
				case "future":
					snapshot.ObservedAtMS = 999
				case "missing clock":
					sample.observedAt = time.Time{}
				case "unrelated pin":
					sample.activeTurn = strings.Repeat("d", 32)
				}
			case "ahead of STATE":
				state.Sequence, state.End = bound.Sequence-1, bound.End-1
			case "same-size conflict":
				state.Sequence++
			case "same-bound conflict":
				state.SHA256 = strings.Repeat("c", 64)
			case "other member":
				observed.PID++
			case "other turn":
				state.ActiveTurnID = strings.Repeat("d", 32)
			case "idle":
				snapshot.CurrentState = "idle"
				state.Active = false
			}
			available := sample.apply(&snapshot, observed, state, allowSampled)
			if available != want || snapshot.CountsComplete || snapshot.TotalToolCalls != 0 {
				t.Fatalf("unexpected Activity coverage: %+v, available %v", snapshot, available)
			}
			if want != "" && (snapshot.Messages != sample.activity.Messages || snapshot.ToolCalls != sample.activity.ToolCalls) ||
				want == "" && (snapshot.Messages != 0 || snapshot.ToolCalls != 0) {
				t.Fatalf("unexpected current-turn counts: %+v", snapshot)
			}
		})
	}
}

func TestSnajpagentMemberPublicTimingPromotesExactCut(t *testing.T) {
	const revision, scope = 4, "member-scope"
	var samples snajpagentMemberHistoryTiming
	owner := ownerlaunch.Owner{PID: 1}
	bound := history.Watermark{Sequence: 4, End: 640, SHA256: planDigest("member journal")}
	empty := snajpagentHistoryTiming{owner: owner, bound: bound, activity: history.TurnActivity{Messages: 2}}
	samples.remember(revision, scope, snajpagentMemberHistorySample{timing: &empty})

	display := snajpagentPublicHistoryReader{executable: "/paired-reader"}
	if !samples.selectDisplay(revision, scope, display) {
		t.Fatal("fixture could not select the member's display reader")
	}
	proof := snajpagentMemberHistoryProof{display: display, files: snajpagentPublicHistoryFiles{loginName: "fixture"}}
	completed := empty
	completed.turn = history.TurnTiming{TurnID: strings.Repeat("a", 32), StartedAtMS: 100, CompletedAtMS: 150}
	completed.activity = history.TurnActivity{Messages: 9}
	samples.remember(revision, scope, snajpagentMemberHistorySample{timing: &completed, proof: proof})
	current := samples.load(revision, scope)
	state := sessionview.State{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256}
	snapshot := backend.ActivitySnapshot{CurrentState: "idle", ObservedAtMS: 200}
	counted := current.timing.apply(&snapshot, owner, state, true)
	if current.proof != proof || snapshot.StateSinceMS != 150 || counted != "" ||
		current.timing.activity != empty.activity || empty.turn.CompletedAtMS != 0 {
		t.Fatal("published public completion at the same cut did not reach Idle Activity")
	}

	// Late or incomplete observations cannot replace the verified completion.
	samples.remember(revision, scope, snajpagentMemberHistorySample{timing: &empty, proof: proof})
	other := completed
	other.bound.SHA256 = planDigest("different journal")
	samples.remember(revision, scope, snajpagentMemberHistorySample{timing: &other, proof: proof})
	wrongOwner := completed
	wrongOwner.owner.PID++
	samples.remember(revision, scope, snajpagentMemberHistorySample{timing: &wrongOwner, proof: proof})
	samples.remember(revision, scope, snajpagentMemberHistorySample{timing: &other})
	if samples.load(revision, scope).timing != current.timing {
		t.Fatal("missing or mismatched timing displaced the published terminal")
	}
	state.Sequence++
	state.End++
	snapshot.StateSinceMS = 0
	samples.load(revision, scope).timing.apply(&snapshot, owner, state, true)
	if snapshot.StateSinceMS != 0 {
		t.Fatal("idle elapsed accepted an advancing cut")
	}
	for _, test := range []struct {
		name  string
		prior *history.TurnTiming
		since int64
	}{
		{"no previous sample", nil, 150},
		{"matching start", &history.TurnTiming{TurnID: completed.turn.TurnID, StartedAtMS: 100}, 150},
		{"different start", &history.TurnTiming{TurnID: completed.turn.TurnID, StartedAtMS: 101}, 0},
		{"different turn", &history.TurnTiming{TurnID: strings.Repeat("b", 32), StartedAtMS: 100}, 0},
		{"prior terminal", &history.TurnTiming{TurnID: completed.turn.TurnID, StartedAtMS: 100, CompletedAtMS: 140}, 140},
	} {
		t.Run(test.name, func(t *testing.T) {
			var samples snajpagentMemberHistoryTiming
			if test.prior != nil {
				prior := empty
				prior.turn = *test.prior
				samples.remember(revision, scope, snajpagentMemberHistorySample{timing: &prior})
			}
			if !samples.selectDisplay(revision, scope, display) {
				t.Fatal("fixture could not select the member's display reader")
			}
			samples.remember(revision, scope, snajpagentMemberHistorySample{timing: &completed, proof: proof})
			state := sessionview.State{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256}
			snapshot := backend.ActivitySnapshot{CurrentState: "idle", ObservedAtMS: 200}
			current := samples.load(revision, scope)
			current.timing.apply(&snapshot, owner, state, true)
			if current.proof != proof || snapshot.StateSinceMS != test.since {
				t.Fatalf("idle anchor = %d, want %d", snapshot.StateSinceMS, test.since)
			}
		})
	}

}

func TestSnajpagentCountsRefreshSameCut(t *testing.T) {
	turn := strings.Repeat("a", 32)
	bound := history.Watermark{Sequence: 4, End: 640, SHA256: planDigest("member journal")}
	prior := snajpagentHistoryTiming{owner: ownerlaunch.Owner{PID: 1}, bound: bound,
		activeTurn: turn, observedAt: time.UnixMilli(1000), activity: history.TurnActivity{TurnID: turn, Messages: 1}}
	newest := prior
	newest.observedAt = time.UnixMilli(8000)
	var grant snajpagentHistoryGrant
	grant.rememberHistoryTiming(&prior)
	grant.rememberHistoryTiming(&newest)
	invalid := newest
	invalid.observedAt = time.UnixMilli(9000)
	invalid.activity.Messages++
	grant.rememberHistoryTiming(&invalid)
	grant.rememberHistoryTiming(&prior)
	current := grant.timing.Load()
	if current.observedAt != newest.observedAt || current.activity != newest.activity || prior.observedAt.UnixMilli() != 1000 {
		t.Fatal("same-cut renewal lost the last compatible published sample")
	}
}

func TestSnajpagentExactPublicTimingKeepsCompatibleEvidence(t *testing.T) {
	const turn = "turn"
	prior := snajpagentHistoryTiming{
		turn:       history.TurnTiming{TurnID: turn, StartedAtMS: 100},
		activity:   history.TurnActivity{TurnID: turn, Messages: 2},
		activeTurn: turn, observedAt: time.UnixMilli(150),
	}
	for _, step := range []struct {
		name   string
		change func(*snajpagentHistoryTiming)
	}{
		{"partial", func(latest *snajpagentHistoryTiming) {
			latest.turn, latest.activity = history.TurnTiming{}, history.TurnActivity{}
		}},
		{"counts only", func(latest *snajpagentHistoryTiming) { latest.turn = history.TurnTiming{} }},
		{"different turn", func(latest *snajpagentHistoryTiming) { latest.activeTurn = "other" }},
		{"different start", func(latest *snajpagentHistoryTiming) { latest.turn.StartedAtMS++ }},
		{"different pair", func(latest *snajpagentHistoryTiming) { latest.activity.Messages++ }},
	} {
		t.Run(step.name, func(t *testing.T) {
			latest := prior
			latest.observedAt = time.UnixMilli(200)
			step.change(&latest)
			if got := prior.enrichExactPublicTiming(&latest); got != &prior {
				t.Fatal("partial or contradictory reread displaced or renewed proved evidence")
			}
		})
	}
}

func TestSnajpagentLeadWakeRequiresExactIdleProof(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	grant := &snajpagentHistoryGrant{ctx: ctx}
	now := time.Now()
	owner := ownerlaunch.Owner{PID: 1}
	state := sessionview.State{Sequence: 4, End: 128, SHA256: "cut"}
	reader := &snajpagentPublicHistoryReader{executable: "paired reader"}
	due := now.Add(time.Minute).UnixMilli()
	snapshot := backend.ActivitySnapshot{CurrentState: "idle", ObservedAtMS: now.UnixMilli()}
	sample := &snajpagentHistoryTiming{owner: owner, bound: snajpagentTeamStateCut(state), observedAt: now,
		wake: snajpagentHistoryWake{dueMS: due, reader: *reader, observedAt: now}}
	grant.rememberHistoryTiming(sample)
	if grant.leadWake(snapshot, owner, state) != 0 {
		t.Fatal("unpublished reader supplied a deadline")
	}
	grant.publicReader.Store(reader)
	if got := grant.leadWake(snapshot, owner, state); got != due {
		t.Fatalf("matched idle state has deadline %d, want %d", got, due)
	}
	for _, tc := range []struct {
		name  string
		setup func(*backend.ActivitySnapshot, *ownerlaunch.Owner, *sessionview.State)
	}{
		{"wrong owner", func(_ *backend.ActivitySnapshot, owner *ownerlaunch.Owner, _ *sessionview.State) { owner.PID++ }},
		{"later cut", func(_ *backend.ActivitySnapshot, _ *ownerlaunch.Owner, state *sessionview.State) {
			state.Sequence++
			state.End++
		}},
		{"different hash", func(_ *backend.ActivitySnapshot, _ *ownerlaunch.Owner, state *sessionview.State) {
			state.SHA256 = "other"
		}},
		{"work", func(s *backend.ActivitySnapshot, _ *ownerlaunch.Owner, state *sessionview.State) {
			s.CurrentState = "working"
			state.Active = true
		}},
		{"active goal", func(_ *backend.ActivitySnapshot, _ *ownerlaunch.Owner, state *sessionview.State) {
			state.ActiveGoals.ActiveGoalCount = 1
		}},
		{"due", func(s *backend.ActivitySnapshot, _ *ownerlaunch.Owner, _ *sessionview.State) { s.ObservedAtMS = due }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, owner, state := snapshot, owner, state
			tc.setup(&snapshot, &owner, &state)
			if got := grant.leadWake(snapshot, owner, state); got != 0 {
				t.Fatalf("inadmissible deadline %d", got)
			}
		})
	}
	grant.publicReader.Store(snajpagentStrictHistorySelection)
	if grant.leadWake(snapshot, owner, state) != 0 {
		t.Fatal("changed reader kept the deadline")
	}
	grant.publicReader.Store(reader)
	cleared := *sample
	cleared.wake.dueMS, cleared.wake.observedAt = 0, now.Add(time.Second)
	grant.rememberHistoryTiming(&cleared)
	grant.rememberHistoryTiming(sample)
	if grant.leadWake(snapshot, owner, state) != 0 || grant.timing.Load().observedAt != now {
		t.Fatal("newer omission did not clear sleep independently of counters")
	}

	fresh := *sample
	fresh.wake.observedAt = now.Add(2 * time.Second)
	grant.rememberHistoryTiming(&fresh)
	cancel()
	if grant.leadWake(snapshot, owner, state) != 0 {
		t.Fatal("retired grant kept the deadline")
	}
}

func TestSnajpagentMemberWakeReusesOnlyPublishedExactSource(t *testing.T) {
	grant := &snajpagentHistoryGrant{ctx: t.Context()}
	now := time.Now()
	owner := ownerlaunch.Owner{PID: 1}
	state := sessionview.State{Sequence: 4, End: 128, SHA256: "cut"}
	reader := snajpagentPublicHistoryReader{executable: "paired reader"}
	due := now.Add(time.Minute).UnixMilli()
	snapshot := backend.ActivitySnapshot{CurrentState: "idle", ObservedAtMS: now.UnixMilli()}
	sample := snajpagentHistoryTiming{owner: owner, bound: snajpagentTeamStateCut(state), observedAt: now,
		wake: snajpagentHistoryWake{dueMS: due, reader: reader, observedAt: now}}
	const revision, scope, address = 3, "member scope", "worker"
	wake := func(rev uint64) int64 { return grant.memberWake(rev, scope, address, snapshot, owner, state, nil) }
	grant.teamTiming.remember(revision, address, sample)
	if wake(revision) != due || wake(revision+1) != 0 {
		t.Fatal("Team wake did not stay tied to the published roster")
	}
	grant.memberTiming.selectDisplay(revision, scope, reader)
	proof := snajpagentMemberHistoryProof{display: reader, files: snajpagentPublicHistoryFiles{configPath: "fixture config"}}
	cleared := sample
	cleared.wake.dueMS, cleared.wake.observedAt = 0, now.Add(time.Second)
	grant.memberTiming.remember(revision, scope, snajpagentMemberHistorySample{timing: &cleared, proof: proof})
	if wake(revision) != 0 {
		t.Fatal("older Team evidence covered a newer exact omission")
	}
	fresh := sample
	fresh.wake.observedAt = now.Add(2 * time.Second)
	grant.memberTiming.remember(revision, scope, snajpagentMemberHistorySample{timing: &fresh, proof: proof})
	if wake(revision) != due {
		t.Fatal("a newer same-cut proof could not fill absent wake evidence")
	}
	grant.memberTiming.selectStrict(revision, scope, &reader)
	if wake(revision) != 0 {
		t.Fatal("strict selection retained public wake evidence")
	}
}
