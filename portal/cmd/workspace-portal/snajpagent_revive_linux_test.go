//go:build linux

package main

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestSnajpagentManagedResumeSixWriterDeadline(t *testing.T) {
	for _, tc := range []struct {
		name      string
		preflight bool
		revision  uint64
		fewer     bool
		elapsed   time.Duration
		cancel    bool
		want      time.Duration
	}{
		{name: "preflight", preflight: true, revision: 13, elapsed: 28 * time.Second, want: 60 * time.Second},
		{name: "continuation", revision: 13, elapsed: 28 * time.Second, want: 180 * time.Second},
		{name: "different cohort size", revision: 13, fewer: true, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "incomplete binding", revision: 12, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "expired opening", revision: 13, elapsed: 31 * time.Second, want: 30 * time.Second},
		{name: "canceled opening", revision: 13, elapsed: time.Second, cancel: true, want: 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				options := snajpagentArchiveOptions{kind: "revive"}
				started := time.Now()
				opening := snajpagentArchiveBudget(options, nil)
				if opening != 30*time.Second {
					t.Fatalf("opening budget = %v", opening)
				}
				ctx, cancel := context.WithDeadline(t.Context(), started.Add(opening))
				scope := snajpagentArchiveCommandScope{ctx: ctx, cancel: cancel, started: started, options: options}
				defer func() { scope.cancel() }()
				binding := session.BackendBinding{Backend: "snajpagent", State: "ready", Revision: tc.revision}
				for _, address := range []string{"lead", "implementer1", "implementer2", "implementer3", "implementer4", "implementer5"} {
					binding.Conversations = append(binding.Conversations, session.BackendConversation{
						Address: address, State: "ready", NativeID: address,
					})
				}
				if tc.fewer {
					binding.Conversations = binding.Conversations[:5]
				}
				time.Sleep(tc.elapsed)
				if tc.cancel {
					cancel()
				}
				scope.extendReviveDeadline(binding, tc.preflight)
				ends, ok := scope.ctx.Deadline()
				if !ok || !ends.Equal(started.Add(tc.want)) {
					t.Fatalf("deadline = %v from command start, want %v", ends.Sub(started), tc.want)
				}
				if tc.cancel {
					if !errors.Is(scope.ctx.Err(), context.Canceled) {
						t.Fatalf("opening cancellation lost: %v", scope.ctx.Err())
					}
					return
				}
				if tc.elapsed < tc.want && scope.ctx.Err() != nil {
					t.Fatalf("live allowance expired early: %v", scope.ctx.Err())
				}
				if tc.want > opening {
					time.Sleep(time.Until(started.Add(37 * time.Second)))
					if scope.ctx.Err() != nil {
						t.Fatalf("six-writer proof lost its allowance after the opening deadline: %v", scope.ctx.Err())
					}
				}
				time.Sleep(time.Until(ends))
				<-scope.ctx.Done()
				if !errors.Is(scope.ctx.Err(), context.DeadlineExceeded) {
					t.Fatalf("command did not expire at its absolute deadline: %v", scope.ctx.Err())
				}
			})
		})
	}
}
