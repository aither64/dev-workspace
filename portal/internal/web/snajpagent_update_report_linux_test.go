//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

func TestSnajpagentUpdateReportKeepsExactGraceAndSharedCustody(t *testing.T) {
	f := managedProviderAdmissionFixture(t)
	s, scope := f.server, f.audience.receipt
	ctx := t.Context()
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	runtime, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	updates := s.operationStore.restartUpdateStore()
	starting := restartUpdateFixtureOperation(scope.Slug)
	starting.Options.SessionTargetID = s.restartUpdateSessionTarget(scope.Slug)
	started := time.Now().Add(-time.Minute).UTC()
	starting.StartedAt = started.Format(time.RFC3339Nano)
	save := func(receipt lifecycleOperation) {
		t.Helper()
		if err := updates.saveOperation(scope.Slug, &receipt); err != nil {
			t.Fatal(err)
		}
	}
	save(starting)

	config := s.snajpagentTeamConfig(scope.Slug)
	if op, err := OpenSnajpagentTeamScopeBorrowed(ctx, config, transition, runtime); !errors.Is(err, teamruntime.ErrSnajpagentTeamHeld) {
		if op != nil {
			_ = op.Close(ctx)
		}
		t.Fatalf("ordinary scope during grace: %v", err)
	}
	config.reportDuringUpdateGrace = true
	op, err := OpenSnajpagentTeamScopeBorrowed(ctx, config, transition, runtime)
	if err != nil {
		t.Fatalf("Report scope during grace: %v", err)
	}
	defer op.Close(ctx)
	if op.Custody.Owner.SessionID != f.audience.handle.Conversation.NativeID {
		t.Fatal("Report acquired a different owner")
	}

	exclusive, err := os.Open(filepath.Join(config.AuthorityDir, scope.Slug+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer exclusive.Close()
	if err := unix.Flock(int(exclusive.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("runtime EX crossed Report SH: %v", err)
	}

	priorGrant := started.Add(-time.Second)
	if err := op.reportGrace.checkGrant(starting, priorGrant); err != nil {
		t.Fatalf("prior approval: %v", err)
	}
	for _, grantAt := range []time.Time{{}, started, started.Add(time.Second)} {
		if err := op.reportGrace.checkGrant(starting, grantAt); err == nil {
			t.Fatal("missing or later approval accepted")
		}
	}
	projected := starting
	projected.State = "paused"
	if err := op.reportGrace.checkGrant(projected, priorGrant); err == nil {
		t.Fatal("orphaned running receipt accepted")
	}

	stopping := starting
	stopping.Phase = "stopping"
	stopping.Options.JournalExpected = true
	stopping.Options.JournalEvidence = strings.Repeat("e", 64)
	paused := projected
	warned := starting
	warned.Error = errSnajpagentRestartInterrupted.Error()
	expired := starting
	expired.StartedAt = time.Now().Add(-snajpagentRestartGrace).UTC().Format(time.RFC3339Nano)
	crossed := starting
	crossed.Options.SessionTargetID = strings.Repeat("f", 64)
	replaced := starting
	replaced.Attempt++
	for _, tc := range []struct {
		name    string
		receipt lifecycleOperation
		fresh   bool
	}{
		{"stopping", stopping, true},
		{"paused", paused, true},
		{"warning", warned, true},
		{"expired", expired, true},
		{"foreign target", crossed, true},
		{"replaced attempt", replaced, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			save(tc.receipt)
			if err := op.Check(ctx); !errors.Is(err, teamruntime.ErrSnajpagentTeamHeld) {
				t.Fatalf("in-flight Report escaped receipt fence: %v", err)
			}
			if tc.fresh {
				var grace snajpagentUpdateReportGrace
				if err := grace.check(scope); !errors.Is(err, teamruntime.ErrSnajpagentTeamHeld) {
					t.Fatalf("fresh Report escaped receipt fence: %v", err)
				}
			}
		})
	}
}

func TestSnajpagentUpdateReportRequiresSameActiveTurnAtSave(t *testing.T) {
	active := sessionview.State{Active: true, ActiveTurnID: strings.Repeat("a", 32)}
	deadline := time.Now().Add(time.Second)
	var turn snajpagentReportTurn
	check := func(ctx context.Context, state sessionview.State, err error) error {
		return turn.check(ctx, deadline, func(context.Context) (sessionview.State, error) { return state, err })
	}
	if err := check(t.Context(), active, nil); err != nil {
		t.Fatal(err)
	}
	for _, state := range []sessionview.State{
		{}, {Active: true}, {Active: true, ActiveTurnID: strings.Repeat("b", 32)},
	} {
		if err := check(t.Context(), state, nil); !errors.Is(err, piruntime.ErrScope) {
			t.Fatalf("unproved or replaced turn accepted: %v", err)
		}
	}
	if err := check(t.Context(), active, errors.New("owner proof lost")); !errors.Is(err, piruntime.ErrScope) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := check(ctx, active, nil); !errors.Is(err, piruntime.ErrScope) {
		t.Fatal(err)
	}
	if err := check(t.Context(), active, nil); err != nil {
		t.Fatalf("refusal changed the exact turn: %v", err)
	}
}
