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
