//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestSnajpagentManagedResumeDeadline(t *testing.T) {
	type testCase struct {
		name      string
		preflight bool
		binding   session.BackendBinding
		elapsed   time.Duration
		lateProof time.Duration
		cancel    bool
		want      time.Duration
	}
	ready := snajpagentReadyLifecycleBinding(10)
	notReady := ready
	notReady.State = "creating"
	solo := snajpagentReadyLifecycleBinding(1)
	wrongBackend := solo
	wrongBackend.Backend = "pi"
	wrongRevision := solo
	wrongRevision.Revision--
	wrongLead := snajpagentReadyLifecycleBinding(1)
	wrongLead.Conversations[0].Address = "implementer0"
	waitingLead := snajpagentReadyLifecycleBinding(1)
	waitingLead.Conversations[0].State = "creating"
	creatingSolo := solo
	creatingSolo.State = "creating"
	cases := []testCase{
		{name: "Solo continuation", binding: solo, elapsed: 29 * time.Second, want: 60 * time.Second},
		{name: "Solo preflight", preflight: true, binding: solo, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "expired Solo opening", binding: solo, elapsed: 31 * time.Second, want: 30 * time.Second},
		{name: "canceled Solo opening", binding: solo, elapsed: time.Second, cancel: true, want: 30 * time.Second},
		{name: "Solo wrong backend", binding: wrongBackend, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "Solo wrong revision", binding: wrongRevision, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "Solo wrong lead", binding: wrongLead, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "Solo unready lead", binding: waitingLead, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "creating Solo binding", binding: creatingSolo, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "two writers", binding: snajpagentReadyLifecycleBinding(2), elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "five writers", binding: snajpagentReadyLifecycleBinding(5), elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "eleven writers", binding: snajpagentReadyLifecycleBinding(11), elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "incomplete binding", binding: notReady, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "expired opening", binding: ready, elapsed: 31 * time.Second, want: 30 * time.Second},
		{name: "canceled opening", binding: ready, elapsed: time.Second, cancel: true, want: 30 * time.Second},
	}
	for writers := 6; writers <= 10; writers++ {
		binding := snajpagentReadyLifecycleBinding(writers)
		// The stopped preflight can spend eight seconds per seat plus
		// two stopped observations. Continuation also joins the new Room.
		preflightProof := time.Duration(8*writers+5) * time.Second
		cases = append(cases,
			testCase{name: fmt.Sprintf("%d writers preflight", writers), preflight: true,
				binding: binding, elapsed: 28 * time.Second, lateProof: preflightProof, want: time.Duration(10*writers) * time.Second},
			testCase{name: fmt.Sprintf("%d writers continuation", writers),
				binding: binding, elapsed: 28 * time.Second, lateProof: 200 * time.Second, want: time.Duration(180+18*writers) * time.Second},
		)
	}
	for _, tc := range cases {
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
				time.Sleep(tc.elapsed)
				if tc.cancel {
					cancel()
				}
				scope.extendReviveDeadline(tc.binding, tc.preflight)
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
					child, stopChild := context.WithTimeout(scope.ctx, 8*time.Second)
					defer stopChild()
					<-child.Done()
					if !errors.Is(child.Err(), context.DeadlineExceeded) || scope.ctx.Err() != nil {
						t.Fatalf("shorter child deadline was lost: child %v, parent %v", child.Err(), scope.ctx.Err())
					}
					lateProof := tc.lateProof
					if lateProof == 0 {
						lateProof = 37 * time.Second
					}
					time.Sleep(time.Until(started.Add(lateProof)))
					if scope.ctx.Err() != nil {
						t.Fatalf("managed Revive proof lost its allowance after the opening deadline: %v", scope.ctx.Err())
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
