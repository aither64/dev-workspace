package stop

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSelectedStopRollsOverOnlyProvedLaterWork(t *testing.T) {
	f := newFixture(t, "", 2)
	ctx := t.Context()
	first := Selected{OperationID: strings.Repeat("3", 32), Authorize: func(_ context.Context, prior *Intent, state sessionview.State) error {
		if prior != nil || state.ActiveGoals.ActiveGoalCount != 2 {
			t.Fatal("first selector did not see its original observation or absence")
		}
		return nil
	}}
	if got, err := f.coordinator.StartSelected(ctx, f.target, first); err != nil || got.OperationID != first.OperationID || !got.Result.Complete() {
		t.Fatalf("first explicit Stop: %+v, %v", got, err)
	}
	saved := f.load()
	if got, err := f.coordinator.ReconcileSelected(ctx, f.target, saved.OperationID, false); err != nil || !got.Result.Complete() {
		t.Fatalf("original exact replay: %+v, %v", got, err)
	}
	second := Selected{OperationID: strings.Repeat("4", 32), Authorize: func(_ context.Context, prior *Intent, state sessionview.State) error {
		if prior == nil || *prior != saved || state.Sequence != 30 {
			t.Fatal("selector did not bind the exact predecessor and observation")
		}
		return nil
	}}
	f.setState(30, saved.Pause.Receipt.GoalSetRevision, 0, "")
	if _, err := f.coordinator.ReconcileSelected(ctx, f.target, saved.OperationID, false); !errors.Is(err, ErrHeld) ||
		f.load() != saved || len(f.mutations) != 1 {
		t.Fatalf("settled retry touched later journal: %v", err)
	}
	if _, err := f.coordinator.StartSelected(ctx, f.target, second); !errors.Is(err, ErrHeld) ||
		f.load() != saved || len(f.mutations) != 1 {
		t.Fatalf("bare journal growth gave authority: %v", err)
	}
	f.setState(30, 29, 1, "")
	f.badChain = true
	if _, err := f.coordinator.StartSelected(ctx, f.target, second); err == nil ||
		f.load() != saved || len(f.mutations) != 1 {
		t.Fatalf("unproved chain gave authority: %v", err)
	}
	f.badChain = false
	if got, err := f.coordinator.StartSelected(ctx, f.target, second); err != nil || got.OperationID != second.OperationID ||
		!got.Result.Complete() || len(f.mutations) != 2 {
		t.Fatalf("second explicit Stop: %+v, %v, effects %d", got, err, len(f.mutations))
	}
	store := f.coordinator.Store
	ref := f.target.Execution.Conversation
	for _, alias := range retiredStopNames(saved) {
		if original, err := store.LoadRetiredEntry(ref, alias); err != nil || saved != original {
			t.Fatalf("missing original alias %q: %+v, %v", alias, original, err)
		}
	}
	if err := store.CheckRetiredNativeIDs(f.target, saved.CancelID, saved.PauseID); !errors.Is(err, ErrConflict) {
		t.Fatalf("retired native IDs were reusable: %v", err)
	}
	if _, err := f.coordinator.ReconcileSelected(ctx, f.target, saved.OperationID, true); !errors.Is(err, ErrConflict) ||
		len(f.mutations) != 2 || f.load().OperationID != second.OperationID {
		t.Fatalf("retired selector acquired current work: %v", err)
	}
}

func TestSelectedStopPartialRolloverHoldsBothOperations(t *testing.T) {
	f := newFixture(t, "", 1)
	ctx := t.Context()
	if _, err := f.coordinator.Stop(ctx, f.target); err != nil {
		t.Fatal(err)
	}
	prior := f.load()
	dir, err := f.coordinator.Store.RetiredDirectory(f.target.Execution.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	f.coordinator.Store.syncDir = func(candidate string) error {
		if candidate == dir {
			return ErrHeld
		}
		return nil
	}
	f.setState(30, 29, 1, "")
	next := Selected{OperationID: strings.Repeat("5", 32), Authorize: func(context.Context, *Intent, sessionview.State) error { return nil }}
	if _, err := f.coordinator.StartSelected(ctx, f.target, next); !errors.Is(err, ErrHeld) ||
		f.load() != prior || len(f.mutations) != 1 {
		t.Fatalf("failed rollover changed slot or reached native: %v", err)
	}
	if _, err := f.coordinator.Store.ReadCurrent(f.target); !errors.Is(err, ErrHeld) {
		t.Fatalf("partial retirement was admitted: %v", err)
	}
	for _, operation := range []string{prior.OperationID, next.OperationID} {
		if _, err := f.coordinator.ReconcileSelected(ctx, f.target, operation, false); !errors.Is(err, ErrHeld) {
			t.Fatalf("ambiguous %q operation published: %v", operation, err)
		}
	}
}

func TestSelectedStopKeepsOriginalClaimsAcrossSuccessors(t *testing.T) {
	f := newFixture(t, "", 1)
	ctx := t.Context()
	store := f.coordinator.Store
	if _, err := f.coordinator.Stop(ctx, f.target); err != nil {
		t.Fatal(err)
	}
	first := f.load()
	predecessor := first
	for i, generation := range []string{strings.Repeat("a", 32), strings.Repeat("b", 32)} {
		f.target.Owner.InstanceID = generation
		f.target.Owner.PID++
		f.target.Execution.Generation = generation
		verified := 0
		verify := func(_ context.Context, saved Intent) error {
			if saved != predecessor {
				return ErrConflict
			}
			verified++
			return nil
		}
		if _, err := store.ReadSettled(f.target); !errors.Is(err, ErrHeld) {
			t.Fatalf("strict read accepted previous owner: %v", err)
		}
		wrong := f.target
		wrong.Execution.Conversation.NativeID = strings.Repeat("c", 32)
		wrong.Owner.SessionID = wrong.Execution.Conversation.NativeID
		wrong.OriginalRoot = wrong.Owner.SessionID
		if _, err := store.ReadSettledVerified(ctx, wrong, verify); !errors.Is(err, ErrHeld) || verified != 0 {
			t.Fatalf("foreign native root reached verifier: %v", err)
		}
		barrier, err := store.ReadSettledVerified(ctx, f.target, verify)
		if err != nil || barrier.Issuer != predecessor.Target || barrier.FinalIdle != predecessor.FinalIdle ||
			barrier.PauseID != predecessor.PauseID || barrier.CancelID != predecessor.CancelID || verified != 1 {
			t.Fatalf("inherited Stop was not kept intact: %+v, %v", barrier, err)
		}
		selection := Selected{OperationID: generation, Authorize: func(_ context.Context, before *Intent, _ sessionview.State) error {
			if before == nil || *before != predecessor {
				return ErrConflict
			}
			return nil
		}, VerifyPredecessor: func(ctx context.Context, prior Intent, state sessionview.State) error {
			if state != f.state {
				return ErrConflict
			}
			return verify(ctx, prior)
		}}
		if _, err := f.coordinator.ReconcileSelected(ctx, f.target, predecessor.OperationID, true); !errors.Is(err, ErrHeld) {
			t.Fatalf("successor replayed the predecessor: %v", err)
		}
		f.setState(predecessor.FinalIdle.Sequence, predecessor.FinalIdle.Sequence, 1, "")
		if _, err := f.coordinator.StartSelected(ctx, f.target, selection); !errors.Is(err, ErrHeld) || verified != 1 {
			t.Fatalf("equal cut authorized rollover: %v", err)
		}
		later := predecessor.FinalIdle.Sequence + 3
		f.setState(later, later-1, 1, "")
		refused := selection
		refused.VerifyPredecessor = func(context.Context, Intent, sessionview.State) error { return ErrConflict }
		if _, err := f.coordinator.StartSelected(ctx, f.target, refused); !errors.Is(err, ErrConflict) || f.load() != predecessor {
			t.Fatalf("unverified successor changed slot: %v", err)
		}
		if outcome, err := f.coordinator.StartSelected(ctx, f.target, selection); err != nil || !outcome.Result.Complete() || verified != 2 || len(f.mutations) != i+2 {
			t.Fatalf("verified successor Stop: %+v, %v", outcome, err)
		}
		for _, alias := range retiredStopNames(predecessor) {
			if original, err := store.LoadRetiredEntry(f.target.Execution.Conversation, alias); err != nil || original != predecessor {
				t.Fatalf("predecessor alias changed: %+v, %v", original, err)
			}
		}
		predecessor = f.load()
	}
	if err := store.CheckRetiredNativeIDs(f.target, first.PauseID, first.CancelID); !errors.Is(err, ErrConflict) {
		t.Fatalf("first issuer's claims were reusable: %v", err)
	}
	if retired, err := store.RetiredOperation(f.target, first.OperationID); err != nil || !retired || len(f.lookups) != 0 {
		t.Fatalf("stale first operation: %t, %v, lookups %v", retired, err, f.lookups)
	}
}
