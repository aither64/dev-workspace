package workspacecodex

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
)

func TestUnboundOrdinarySendAndGuardShareCompletedAbsence(t *testing.T) {
	const text = "fixture input"
	wire := &retryRetentionWire{historyPageSize: 2}
	first, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := newRetrySettingsWireWithServer(t, false, "default", wire.serve, func(event codex.DeliveryEvent) {
		if event.ClientUserMessageID == "first" && event.Stage == "managed:history-discovery" {
			cancel() // After validated absence and before capture or native input.
		}
	})
	w.mu.Lock()
	for i := 0; i < 16; i++ {
		w.items = append(w.items, map[string]any{"turnId": w.turn, "item": map[string]any{
			"id": fmt.Sprintf("existing-%d", i), "type": "agentMessage", "text": "fixture history",
		}})
	}
	w.mu.Unlock()
	check := func(wantPages, wantInputs int) {
		t.Helper()
		wire.mu.Lock()
		defer wire.mu.Unlock()
		if len(wire.historyCursors) != wantPages || wire.sends != wantInputs {
			t.Fatalf("native activity: pages=%v inputs=%d; want %d pages and %d inputs", wire.historyCursors, wire.sends, wantPages, wantInputs)
		}
		wire.historyCursors = nil
	}
	if receipt, err := w.client.Send(first, w.thread, text, "first", ""); err == nil || receipt.TurnID != "" {
		t.Fatalf("canceled first input advanced delivery: %+v %v", receipt, err)
	}
	check(9, 0)

	guarded := w.client.GuardedSendRetry(w.thread)(t.Context())
	var unknown *codex.UnknownSendOutcomeError
	if receipt, err := w.client.Send(guarded, w.thread, text, "first", ""); receipt.TurnID != "" || !errors.As(err, &unknown) {
		t.Fatalf("guarded original without receipt: %+v %v", receipt, err)
	}
	check(1, 0)

	// The public attempt check used by other action paths keeps exact discovery.
	if attempted, err := w.client.SendAttempted(t.Context(), w.thread, text, "public-check", ""); attempted || err != nil {
		t.Fatalf("public attempt check: %v %v", attempted, err)
	}
	check(9, 0)

	if receipt, err := w.client.Send(t.Context(), w.thread, text, "successor", ""); err != nil || receipt.ClientUserMessageID != "successor" || receipt.TurnID == "" {
		t.Fatalf("exact successor receipt: %+v %v", receipt, err)
	}
	check(1, 1)
}

func TestUnboundOrdinarySendHeldByStalledFirstPage(t *testing.T) {
	wire := &retryRetentionWire{}
	w := newRetrySettingsWireWithServer(t, false, "default", wire.serve)
	wire.mu.Lock()
	wire.dropHistory = true
	wire.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	receipt, err := w.client.Send(ctx, w.thread, "fixture input", "stalled", "")
	if receipt.TurnID != "" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stalled discovery advanced delivery: %+v %v", receipt, err)
	}
	state, err := w.client.RetryStore().Load(w.scope)
	if err != nil || len(state.Snapshots) != 0 {
		t.Fatalf("stalled discovery reached capture: snapshots=%d err=%v", len(state.Snapshots), err)
	}
	wire.mu.Lock()
	defer wire.mu.Unlock()
	if wire.historyDrops != 1 || wire.sends != 0 {
		t.Fatalf("stalled discovery: page calls=%d native inputs=%d", wire.historyDrops, wire.sends)
	}
}
