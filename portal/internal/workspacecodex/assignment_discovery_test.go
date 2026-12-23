package workspacecodex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
)

func TestAssignmentDiscoveryWarmsExactTargetsBeforeDispatch(t *testing.T) {
	for _, scenario := range []string{"bound cold", "unbound cold", "bound", "unbound", "ancestor append", "changed lineage", "source replacement", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			testAssignmentDiscovery(t, scenario)
		})
	}
}

func testAssignmentDiscovery(t *testing.T, scenario string) {
	t.Helper()
	const action = "team:example:implementer0:lead"
	ctx := t.Context()
	cold := strings.HasSuffix(scenario, " cold")
	unbound := strings.HasPrefix(scenario, "unbound")
	r := &boundSendWire{history: make(map[string][]any)}
	for _, thread := range []string{boundCurrent, boundAncestor} {
		for i := range 12 {
			r.history[thread] = append(r.history[thread], map[string]any{
				"turnId": "manual", "item": map[string]any{"id": fmt.Sprintf("%s-history-%d", thread, i), "type": "agentMessage", "text": "fixture history"},
			})
		}
	}
	var pages atomic.Int32
	var budget atomic.Int32
	dispatch, stop := context.WithCancel(ctx)
	defer stop()
	preflight, cancelPreflight := context.WithCancel(ctx)
	defer cancelPreflight()
	w := newRetrySettingsWireWithServer(t, false, "default", r.serve, func(event codex.DeliveryEvent) {
		if event.Stage != "rpc:thread/items/list" || event.Failed {
			return
		}
		read := pages.Add(1)
		if limit := budget.Load(); limit != 0 && read == limit {
			if scenario == "canceled" {
				cancelPreflight()
			} else {
				stop()
			}
		}
	})
	thread := w.thread
	options := codex.TurnOptions{}
	var expected *codexproviders.ResolvedBinding
	var changeLineage func()
	if !unbound {
		path, state, _ := bindSendFixture(t, w)
		thread = boundCurrent
		lineage, err := w.client.bindingReceiptTargets(thread)
		if err != nil || lineage == nil {
			t.Fatal("fixture lineage:", err)
		}
		expected = &lineage.Current
		changeLineage = func() {
			binding := state.Bindings["example"]
			binding.Revision++
			state.BindingRevision++
			state.Bindings["example"] = binding
			writeBoundSendJSON(t, path, state)
		}
	}
	w.mu.Lock()
	r.inputs = 0
	w.mu.Unlock()
	pages.Store(0)
	if scenario == "canceled" {
		budget.Store(4)
	}
	before, beforeErr := w.client.RetryStore().Load(w.scope)
	if beforeErr != nil && !errors.Is(beforeErr, os.ErrNotExist) {
		t.Fatal(beforeErr)
	}
	assertUnchanged := func() { checkAssignmentDiscoveryNoEffect(t, w, r, before, beforeErr) }
	if !cold {
		apply, err := w.client.PreflightAssignment(preflight, thread, boundSendText, boundSendID, action, expected)
		if scenario == "canceled" {
			if apply != nil || !errors.Is(err, context.Canceled) {
				t.Fatal("partial walk supplied a handoff", err)
			}
			assertUnchanged()
			return
		}
		if err != nil || apply == nil {
			t.Fatal("prepare same-client discovery:", err)
		}
		assertUnchanged()
		wantPages := int32(26)
		if unbound {
			wantPages = 13
		}
		if read := pages.Load(); read != wantPages {
			t.Fatalf("preflight pages=%d, want %d", read, wantPages)
		}
		switch scenario {
		case "changed lineage":
			changeLineage()
		case "source replacement":
			data, err := os.ReadFile(w.rollout)
			if err == nil {
				err = os.WriteFile(w.rollout+".next", data, 0600)
			}
			if err == nil {
				err = os.Rename(w.rollout+".next", w.rollout)
			}
			if err != nil {
				t.Fatal(err)
			}
		case "ancestor append":
			w.mu.Lock()
			r.history[boundAncestor] = append(retrySettingsInput(w.turn, boundSendID, boundSendText), r.history[boundAncestor]...)
			file, err := os.OpenFile(w.historicalRollout, os.O_APPEND|os.O_WRONLY, 0600)
			if err == nil {
				_, err = file.WriteString("{}\n")
				err = errors.Join(err, file.Close())
			}
			w.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
		}
		dispatch, err = apply(dispatch)
		if scenario == "changed lineage" {
			if err == nil || !strings.Contains(err.Error(), "lineage changed") {
				t.Fatal("changed lineage was admitted", err)
			}
			assertUnchanged()
			return
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	pages.Store(0)
	budget.Store(8)
	receipt, err := w.client.SendWithOptions(dispatch, thread, boundSendText, boundSendID, action, options)
	switch scenario {
	case "bound cold", "unbound cold", "source replacement":
		if !errors.Is(err, context.Canceled) {
			t.Fatal("cold walk unexpectedly passed the dispatch page budget", err)
		}
		assertUnchanged()
		return
	case "ancestor append":
		var unknown *codex.UnknownSendOutcomeError
		if !errors.As(err, &unknown) {
			t.Fatal("a fresh ancestor match did not fence the send", err)
		}
		assertUnchanged()
		return
	}
	if err != nil || receipt.ClientUserMessageID != boundSendID || !receipt.Steered || receipt.TurnID != w.turn {
		t.Fatal("warm assignment did not settle the original input", receipt, err)
	}
	if repeat, err := w.client.SendWithOptions(ctx, thread, boundSendText, boundSendID, action, options); err != nil || repeat != receipt {
		t.Fatal("same-ID receipt changed", repeat, err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.inputs != 1 {
		t.Fatal("same-ID assignment performed more than one native input", r.inputs)
	}
}

func checkAssignmentDiscoveryNoEffect(t *testing.T, w *retrySettingsWire, r *boundSendWire, before turnretry.State, beforeErr error) {
	t.Helper()
	after, err := w.client.RetryStore().Load(w.scope)
	w.mu.Lock()
	defer w.mu.Unlock()
	if (err == nil) != (beforeErr == nil) || err != nil && !errors.Is(err, os.ErrNotExist) ||
		!reflect.DeepEqual(before, after) || r.inputs != 0 || len(w.queue) != 0 {
		t.Fatal("read-only discovery changed retained admission or sent input", err, r.inputs, len(w.queue))
	}
}
