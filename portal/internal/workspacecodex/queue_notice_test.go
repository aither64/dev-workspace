package workspacecodex

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestQueueNoticeExactTurnAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		name string
		goal codex.GoalStatus
		flag string
		want bool
	}{
		{name: "solo", want: true}, {name: "active", goal: codex.GoalActive, want: true},
		{name: "lost receipt", want: true}, {name: "paused", goal: codex.GoalPaused},
		{name: "limited", goal: codex.GoalBudgetLimited}, {name: "blocked", goal: codex.GoalBlocked},
		{name: "usage", goal: codex.GoalUsageLimited}, {name: "approval", flag: "waitingOnApproval"},
		{name: "question", flag: "waitingOnUserInput"}, {name: "unverified flags"},
		{name: "stop"}, {name: "deleted"}, {name: "replaced"}, {name: "completed"},
		{name: "different turn"}, {name: "provider changed"}, {name: "unknown origin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRetrySettingsWire(t, false, "default")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, id := range []string{"first", "second"} {
				if _, err := w.client.Queue(ctx, w.thread, "private user message "+id, id); err != nil {
					t.Fatal(err)
				}
			}
			wait, err := w.client.ObserveQueue(ctx, w.thread)
			if err != nil || wait.Head != "queue-0" || wait.Turn != "manual" {
				t.Fatal(wait, err)
			}
			w.mu.Lock()
			w.noticeFlags = []string{}
			if tc.flag != "" {
				w.noticeFlags = []string{tc.flag}
			}
			if tc.goal != "" {
				w.noticeGoal = &codex.Goal{ThreadID: w.thread, Objective: "ongoing", Status: tc.goal}
			}
			switch tc.name {
			case "lost receipt":
				w.loseNotice = true
			case "deleted":
				w.queue = nil
			case "replaced":
				w.queue = w.queue[1:]
			case "different turn":
				w.turn = "later"
			case "completed":
				w.status, w.loaded = "completed", "idle"
			case "provider changed":
				w.provider = "different"
			case "unverified flags":
				w.noticeFlags = nil
			case "unknown origin":
				w.queue[0].ClientUserMessageID = "unowned"
			}
			before := append([]codex.QueueEntry(nil), w.queue...)
			resumes := w.resumes
			w.mu.Unlock()
			if tc.name == "stop" {
				store := session.RecoveryStore{Root: w.client.RecoveryRoot, Workspace: w.scope.Workspace}
				if err := store.Set(ctx, w.scope.Slug, w.thread, w.scope.Socket, false, false); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				// Every call reopens durable submission storage, as after restart.
				delivered, err := w.client.RemindQueue(ctx, w.thread, w.cwd, wait)
				if err != nil || delivered != tc.want {
					t.Fatalf("delivered=%v want=%v err=%v", delivered, tc.want, err)
				}
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			expected := 0
			if tc.want {
				expected = 1
			}
			if w.noticeSteers != expected || w.starts != 0 || w.resumes != resumes || !reflect.DeepEqual(before, w.queue) {
				t.Fatalf("steers=%d starts=%d resumes=%d queue=%v", w.noticeSteers, w.starts, w.resumes, w.queue)
			}
			if tc.want {
				state, err := w.client.RetryStore().Load(w.scope)
				if err != nil {
					t.Fatal(err)
				}
				item := w.items[0].(map[string]any)["item"].(map[string]any)
				if err := state.CompactManagedInput(wait.Turn, "native-input", item["clientId"].(string), textHash(queueNoticeText)); err != nil {
					t.Fatalf("notice lost managed turn proof: %v", err)
				}
			}
		})
	}
}

func TestQueueNoticeCanceledHistoryReleasesAdmission(t *testing.T) {
	w := newRetrySettingsWire(t, false, "default")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := w.client.Queue(ctx, w.thread, "queued task", "first"); err != nil {
		t.Fatal(err)
	}
	wait, err := w.client.ObserveQueue(ctx, w.thread)
	if err != nil {
		t.Fatal(err)
	}
	attempt, stop := context.WithCancel(ctx)
	defer stop()
	w.mu.Lock()
	w.loseNotice, w.cancelNotice, w.noticeFlags = true, stop, []string{}
	w.mu.Unlock()
	if sent, err := w.client.RemindQueue(attempt, w.thread, w.cwd, wait); sent || err == nil || attempt.Err() == nil {
		t.Fatal("expected interrupted lookup", sent, err)
	}
	w.mu.Lock()
	pages := w.noticePages
	w.cancelNotice = nil
	w.mu.Unlock()
	if pages != 11 {
		t.Fatalf("read %d pages", pages)
	}
	// Admission must be free for real work despite the unknown receipt.
	if _, err := w.client.Queue(ctx, w.thread, "other task", "second"); err != nil {
		t.Fatal(err)
	}
	if sent, err := w.client.RemindQueue(ctx, w.thread, w.cwd, wait); !sent || err != nil {
		t.Fatal("exact receipt not reconciled", sent, err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.noticeSteers != 1 || len(w.queue) != 2 {
		t.Fatal("duplicate reminder or lost queue entry")
	}
}
