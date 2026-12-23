package stop

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestReadSettledVerifiesAbsence(t *testing.T) {
	f := newFixture(t, "", 0)
	store := f.coordinator.Store
	if got, err := store.ReadSettled(f.target); err != nil || got != (Settled{}) {
		t.Fatalf("absent Stop: %+v, %v", got, err)
	}
	if got, err := store.ObserveIntakeBarrier(f.target); err != nil || got != "" {
		t.Fatalf("absent intake Stop: %s, %v", got, err)
	}
	directory := filepath.Join(store.Root, "snajpagent-stop")
	if err := os.Symlink(t.TempDir(), directory); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ReadSettled(f.target); !errors.Is(err, ErrHeld) || got != (Settled{}) {
		t.Fatalf("foreign namespace proved absence: %+v, %v", got, err)
	}
}

func TestReadSettledConfirmsOriginalStop(t *testing.T) {
	for _, outcome := range []string{"initial idle", "natural before cancel", "natural after cancel", "interrupted"} {
		t.Run(outcome, func(t *testing.T) {
			active := turn
			if outcome == "initial idle" {
				active = ""
			}
			f := newFixture(t, active, 0)
			endNaturally := func() {
				f.setTerminal(TurnCompleted, 25, "", "")
				f.setState(26, 17, 0, "")
			}
			if outcome == "natural before cancel" {
				pause := f.pauseEffect
				f.pauseEffect = func(req sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
					result, err := pause(req)
					endNaturally()
					return result, err
				}
			}
			if outcome == "natural after cancel" {
				f.cancelEffect = func(req sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
					endNaturally()
					return cancelReceipt(req, sessionview.Committed, 21), nil
				}
			}
			if _, err := f.coordinator.Stop(t.Context(), f.target); err != nil {
				t.Fatal(err)
			}
			initial := f.load()
			store := f.coordinator.Store
			path, err := store.path(f.target.Execution.Conversation)
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			syncs := 0
			store.syncDir = func(dir string) error {
				syncs++
				if dir != filepath.Dir(path) {
					t.Fatalf("wrong Stop directory")
				}
				return nil
			}
			want := Settled{OperationID: initial.OperationID, PauseID: initial.PauseID, CancelID: initial.CancelID, FinalIdle: initial.FinalIdle,
				GoalSetRevision: initial.Pause.Receipt.GoalSetRevision}
			if got, err := store.ObserveIntakeBarrier(f.target); err != nil || got != initial.OperationID || syncs != 0 {
				t.Fatalf("intake Stop: %q, %v, syncs=%d", got, err, syncs)
			}
			if got, err := store.ReadSettled(f.target); err != nil || got != want || syncs != 1 {
				t.Fatalf("settled Stop: %+v, %v, syncs=%d", got, err, syncs)
			}
			after, err := os.Stat(path)
			if err != nil || !os.SameFile(info, after) || info.ModTime() != after.ModTime() || f.load() != initial {
				t.Fatal("settled read changed the original Stop")
			}
		})
	}
}

func TestReadSettledHoldsUncertainEvidence(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Intent, *Target, *Store)
		extra  bool
	}{
		{name: "lost sync", mutate: func(_ *Intent, _ *Target, s *Store) {
			s.syncDir = func(string) error { return ErrHeld }
		}},
		{name: "wrong native", mutate: func(_ *Intent, target *Target, _ *Store) {
			id := strings.Repeat("3", 32)
			target.Owner.SessionID = id
			target.Execution.Conversation.NativeID = id
		}},
		{name: "ambiguous directory", extra: true},
		{name: "reused operation ID", mutate: func(i *Intent, _ *Target, _ *Store) { i.OperationID = i.PauseID }},
		{name: "unresolved cancel with saved idle", mutate: func(i *Intent, _ *Target, _ *Store) {
			i.Cancel.Stage, i.Cancel.Problem, i.Cancel.Receipt = Issued, ReceiptUnknown, sessionview.TurnReceipt{}
		}},
		{name: "committed cancel after natural end", mutate: func(i *Intent, _ *Target, _ *Store) {
			i.Terminal.Kind, i.Terminal.Origin, i.Terminal.Reason = TurnCompleted, "", ""
			i.Terminal.Sequence = i.Cancel.Receipt.Sequence
		}},
		{name: "reconcile uncertainty", mutate: func(i *Intent, _ *Target, _ *Store) { i.Reconcile = StorageUnproved }},
		{name: "retained conflict", mutate: func(i *Intent, _ *Target, _ *Store) {
			i.Conflict, i.Reconcile = GoalStateChanged, GoalStateChanged
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, turn, 0)
			if _, err := f.coordinator.Stop(t.Context(), f.target); err != nil {
				t.Fatal(err)
			}
			intent, target, store := f.load(), f.target, f.coordinator.Store
			path, err := store.path(target.Execution.Conversation)
			if err != nil {
				t.Fatal(err)
			}
			if test.mutate != nil {
				test.mutate(&intent, &target, &store)
			}
			data, err := json.Marshal(intent)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if test.extra {
				if err := os.WriteFile(filepath.Join(filepath.Dir(path), ".stop-incomplete"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := store.ReadSettled(target); !errors.Is(err, ErrHeld) || got != (Settled{}) {
				t.Fatalf("uncertain Stop exposed result: %+v, %v", got, err)
			}
			if test.name != "lost sync" {
				if got, err := store.ObserveIntakeBarrier(target); !errors.Is(err, ErrHeld) || got != "" {
					t.Fatalf("uncertain Stop exposed intake barrier: %q, %v", got, err)
				}
			}
		})
	}
}
