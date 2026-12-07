package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync/atomic"

	"github.com/coder/websocket"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
)

func TestMaintenanceLargeSettledChildInventoryFitsPauseAllowance(t *testing.T) {
	var historicalReads, loadedListings, participantReads, childReads atomic.Int64
	m, o, _ := maintenancePauseFixture(t, true, func(c *websocket.Conn, r map[string]any) bool {
		p, _ := r["params"].(map[string]any)
		thread, _ := p["threadId"].(string)
		if r["method"] == "thread/loaded/list" {
			loadedListings.Add(1)
		}
		if strings.HasPrefix(thread, "historic-") {
			historicalReads.Add(1)
			t.Errorf("unloaded historical child received %v", r["method"])
			threadCommandWriteObject(c, map[string]any{"id": r["id"], "error": map[string]any{"code": -32000, "message": "unloaded historical lookup forbidden"}})
			return false
		}
		if r["method"] == "thread/turns/list" {
			if thread == "thread" {
				participantReads.Add(1)
			}
			if thread == "child" {
				childReads.Add(1)
			}
		}
		return true
	})
	_, err := m.store.Update(context.Background(), o.OperationID, 0, func(saved *maintenance.Operation) error {
		// Exercise the production recovery allowance, including on busy CI
		// workers. An expired prior allowance starts one fresh bounded pass.
		saved.PauseDeadline = time.Now().Add(-time.Minute)
		for i := range 1222 {
			saved.Children = append(saved.Children, maintenance.Child{Workspace: m.workspace, Parent: "thread", Thread: fmt.Sprintf("historic-%d", i)})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	result, err := m.pause(ctx, o.OperationID)
	if err != nil || result.Status != "paused" {
		t.Fatalf("large retained inventory exhausted bounded pause: %+v %v", result, err)
	}
	if historicalReads.Load() != 0 || loadedListings.Load() == 0 || participantReads.Load() == 0 || childReads.Load() == 0 {
		t.Fatal("fresh candidate checks missing", historicalReads.Load(), loadedListings.Load(), participantReads.Load(), childReads.Load())
	}
	saved, err := m.store.Load(o.OperationID)
	if err != nil || len(saved.Children) != 1222 {
		t.Fatal("historical journal erased", len(saved.Children), err)
	}
}

func TestMaintenancePauseChecksObserveCancellationAndInvalidReplacement(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		m, o := maintenanceWorkerFixture(t, false)
		m.pauseState = &maintenancePauseState{}
		ctx := context.Background()
		if err := m.checkPause(ctx, o.OperationID); err != nil {
			t.Fatal(err)
		}
		if invalid {
			path := m.store.Path(o.OperationID)
			if err := os.WriteFile(path+".replacement", []byte(`{"schema":2,"cancelRequested":false}`), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(path+".replacement", path); err != nil {
				t.Fatal(err)
			}
			if err := m.checkPause(ctx, o.OperationID); err == nil {
				t.Fatal("cached permission survived an invalid journal replacement")
			}
		} else {
			_, err := m.store.Update(ctx, o.OperationID, 0, func(saved *maintenance.Operation) error { saved.CancelRequested = true; return nil })
			if err != nil {
				t.Fatal(err)
			}
			if err := m.checkPause(ctx, o.OperationID); !errors.Is(err, errMaintenancePauseCancelled) {
				t.Fatal("cached permission concealed cancellation", err)
			}
		}
	}
}

func TestMaintenanceLoadedChildListingAndQueryFailures(t *testing.T) {
	for _, mode := range []string{"missing-data", "rpc-error", "partial-page", "query-error", "cancel", "expired"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var listCalls, childQueries atomic.Int64
			m, o, _ := maintenancePauseFixture(t, true, func(c *websocket.Conn, r map[string]any) bool {
				p, _ := r["params"].(map[string]any)
				if r["method"] == "thread/loaded/list" {
					n := listCalls.Add(1)
					switch mode {
					case "missing-data":
						threadCommandWriteObject(c, map[string]any{"id": r["id"], "result": map[string]any{}})
						return false
					case "rpc-error":
						threadCommandWriteObject(c, map[string]any{"id": r["id"], "error": map[string]any{"code": -32000, "message": "listing failed"}})
						return false
					case "partial-page":
						if n == 1 {
							threadCommandWriteObject(c, map[string]any{"id": r["id"], "result": map[string]any{"data": []string{"thread", "child"}, "nextCursor": "next"}})
						} else {
							threadCommandWriteObject(c, map[string]any{"id": r["id"], "error": map[string]any{"code": -32000, "message": "second page failed"}})
						}
						return false
					case "cancel":
						cancel()
					}
				}
				if r["method"] == "thread/turns/list" && p["threadId"] == "child" {
					childQueries.Add(1)
					if mode == "query-error" {
						threadCommandWriteObject(c, map[string]any{"id": r["id"], "error": map[string]any{"code": -32000, "message": "child disappeared"}})
						return false
					}
				}
				return true
			})
			if mode == "expired" {
				_, err := m.pausePass(ctx, o.OperationID, o, time.Now().Add(-time.Second))
				if err == nil {
					t.Fatal("expired allowance accepted")
				}
				return
			}
			result, err := m.pause(ctx, o.OperationID)
			if err == nil || result.Status == "paused" {
				t.Fatal("unproved loaded set accepted", result, err)
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if mode != "query-error" && childQueries.Load() != 0 {
				t.Fatal("partial listing authorized history", childQueries.Load())
			}
			if mode == "partial-page" && listCalls.Load() != 2 {
				t.Fatal(listCalls.Load())
			}
		})
	}
}

func TestMaintenanceFreshLoadedLateChildClassification(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(fmt.Sprint(unknown), func(t *testing.T) {
			f := maintenanceBindingFixture(t, true)
			f.childPages = map[string][]string{"origin-root": {"child"}}
			f.capture(t)
			var childQueries atomic.Int64
			f.reply = func(_ *websocket.Conn, request map[string]any) bool {
				p, _ := request["params"].(map[string]any)
				if request["method"] == "thread/turns/list" && p["threadId"] == "child" {
					childQueries.Add(1)
				}
				return true
			}
			ctx := context.Background()
			f.o.PauseDeadline = time.Now().Add(time.Minute)
			if _, err := f.m.store.Update(ctx, f.o.OperationID, 0, func(o *maintenance.Operation) error { *o = f.o; return nil }); err != nil {
				t.Fatal(err)
			}
			if settled, err := f.m.pausePass(ctx, f.o.OperationID, f.o, time.Now().Add(time.Second)); err != nil || settled {
				t.Fatal(settled, err)
			}
			if childQueries.Load() != 0 {
				t.Fatal("unloaded child queried", childQueries.Load())
			}
			f.mu.Lock()
			if unknown {
				f.loaded = append(f.loaded, "unknown")
			} else {
				f.loaded = append(f.loaded, "child")
				f.active["child"] = true
			}
			f.mu.Unlock()
			saved, err := f.m.store.Load(f.o.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			settled, err := f.m.pausePass(ctx, f.o.OperationID, saved, time.Now().Add(time.Second))
			if unknown {
				if err == nil || settled || childQueries.Load() != 0 {
					t.Fatal("late unknown accepted or queried", settled, err, childQueries.Load())
				}
				return
			}
			if err != nil || settled || childQueries.Load() != 1 {
				t.Fatal("late active child missed", settled, err, childQueries.Load())
			}
			if _, err := f.m.store.Update(ctx, f.o.OperationID, 0, func(o *maintenance.Operation) error { o.PauseDeadline = time.Now().Add(-time.Second); return nil }); err != nil {
				t.Fatal(err)
			}
			if result, err := f.m.pause(ctx, f.o.OperationID); err != nil || result.Status != "paused" {
				t.Fatal(result, err)
			}
			if got := strings.Join(f.events, " "); strings.Count(got, "interrupt:child") != 1 || strings.Contains(got, "interrupt:origin-") {
				t.Fatal(f.events)
			}
		})
	}
}

func TestMaintenanceLoadedChildRechecksFrozenOwnerBeforeInterrupt(t *testing.T) {
	f := maintenanceBindingFixture(t, true)
	f.childPages = map[string][]string{"origin-root": {"child"}}
	f.loaded = append(f.loaded, "child")
	f.active["child"] = true
	f.capture(t)
	var drifted atomic.Bool
	f.reply = func(_ *websocket.Conn, request map[string]any) bool {
		p, _ := request["params"].(map[string]any)
		if request["method"] == "thread/turns/list" && p["threadId"] == "child" && drifted.CompareAndSwap(false, true) {
			b := f.state.Bindings["actor"]
			b.Revision++
			f.state.Bindings["actor"] = b
			f.state.BindingRevision++
			f.authority.CodexBindingRevision++
			f.writeBinding(t)
		}
		return true
	}
	if _, err := f.m.store.Update(context.Background(), f.o.OperationID, 0, func(o *maintenance.Operation) error { o.PauseDeadline = time.Now().Add(-time.Second); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.pause(context.Background(), f.o.OperationID); err == nil || !drifted.Load() {
		t.Fatal("frozen owner drift accepted", err, drifted.Load())
	}
	for _, event := range f.events {
		if event == "interrupt:child" {
			t.Fatal("stale child effect", f.events)
		}
	}
}

func TestMaintenancePauseUtilityProjectionKeepsFinalLiveProof(t *testing.T) {
	for _, scenario := range []string{"unresolved", "active", "safe", "unknown", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			nativeScenario := "pause-utility"
			if scenario == "unknown" {
				nativeScenario = "pause-utility-unknown"
			}
			m, o, service, native, op, _ := maintenanceMonitorFixture(t, nativeScenario)
			ctx := context.Background()
			// Preparation's proof can succeed before utility state changes.
			completeMaintenanceMonitorProof(t, service, native, op)
			m.monitorClient = native
			o.PauseDeadline = time.Now().Add(-time.Second)
			o.SourcesStopped = false
			if _, err := m.store.Update(ctx, o.OperationID, 0, func(saved *maintenance.Operation) error { *saved = o; return nil }); err != nil {
				t.Fatal(err)
			}
			request := maintenance.Request{Schema: 1, OperationID: o.OperationID, Action: "pause"}
			paused, err := m.worker(ctx, request)
			if scenario == "unknown" {
				if err == nil || paused.Status == "paused" {
					t.Fatal("unrelated loaded thread accepted", paused, err)
				}
				return
			}
			if err != nil || paused.Status != "paused" {
				t.Fatal("separate utility misclassified", paused, err)
			}
			switch scenario {
			case "unresolved":
				tx, err := service.Store.Lock(ctx, op.ID)
				if err != nil {
					t.Fatal(err)
				}
				tx.Operation.Events[0].Delivery.Status = "submitting"
				options := codex.TurnOptions{}
				tx.Operation.Events[0].Delivery.Options = &options
				err = tx.Save()
				tx.Close()
				if err != nil {
					t.Fatal(err)
				}
			case "active":
				native.idleErr = errors.New("utility became active after preparation")
			}
			before := maintenanceMonitorProofBytes(t, m.store.Root)
			mutations, idleChecks := native.mutations, native.idleChecks
			native.readHook = func(ctx context.Context, stage, _ string) error {
				if stage == "native-idle" {
					saved, err := m.store.Load(o.OperationID)
					if err != nil || saved.CutoverIntent || saved.Phase != "draining-writers" {
						t.Fatal("proof ran after stop admission", saved, err)
					}
					if scenario == "cancel" {
						// This transaction also proves native proof is outside the journal lock.
						_, err = m.store.Update(ctx, o.OperationID, 0, func(current *maintenance.Operation) error { current.CancelRequested = true; return nil })
						if err != nil {
							t.Fatal(err)
						}
					}
				}
				return nil
			}
			request.Action = "stop-intent"
			response, err := m.worker(ctx, request)
			saved, loadErr := m.store.Load(o.OperationID)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if scenario == "safe" {
				if err != nil || response.Status != "stopping-native" || !saved.CutoverIntent || saved.SourcesStopped || saved.ActivationIntent || native.idleChecks != idleChecks+1 {
					t.Fatal("safe production admission failed", response, saved, err, native.idleChecks-idleChecks)
				}
				// Recovered stop admission must not demand a source that may be gone.
				native.idleErr = errors.New("source no longer available")
				if _, err := m.worker(ctx, request); err != nil || native.idleChecks != idleChecks+1 {
					t.Fatal("cutover recovery reproved source", err, native.idleChecks-idleChecks)
				}
				request.Action = "source-current"
				if next, err := m.worker(ctx, request); err != nil || next.Status != "source-current" {
					t.Fatal(next, err)
				}
			} else {
				if scenario == "cancel" {
					if err != nil || response.Status != "cancelled" || native.idleChecks != idleChecks+1 {
						t.Fatal("proof concealed Cancel", response, err)
					}
				} else if err == nil {
					t.Fatal("unsafe production stop admitted", response)
				}
				if saved.CutoverIntent || saved.SourcesStopped || saved.ActivationIntent || saved.Phase != "draining-writers" {
					t.Fatal("refusal advanced native cutover", saved)
				}
				if scenario == "active" && native.idleChecks != idleChecks+1 {
					t.Fatal("active utility was not checked", native.idleChecks-idleChecks)
				}
			}
			if native.mutations != mutations || !reflect.DeepEqual(before, maintenanceMonitorProofBytes(t, m.store.Root)) {
				t.Fatal("classification/proof changed utility effects/receipts")
			}
		})
	}
}

// Scale the operational 90/300-second contrast to millisecond allowances; no live
// latency assertion or multi-minute sleep belongs in this regression.
func TestMaintenanceFiniteLocalScanSharesFixedAllowance(t *testing.T) {
	for _, mode := range []string{"progress", "exhausted", "cancel", "caller"} {
		t.Run(mode, func(t *testing.T) {
			m, o := maintenanceWorkerFixture(t, false)
			m.pauseState = &maintenancePauseState{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			started := time.Now()
			allowance := started.Add(300 * time.Millisecond)
			old := started.Add(9 * time.Millisecond)
			if mode == "exhausted" {
				allowance = old
			}
			var err error
			for unit := 0; unit < 3; unit++ {
				time.Sleep(5 * time.Millisecond)
				if unit == 1 {
					if mode == "cancel" {
						_, err = m.store.Update(ctx, o.OperationID, 0, func(saved *maintenance.Operation) error { saved.CancelRequested = true; return nil })
						if err != nil {
							t.Fatal(err)
						}
					}
					if mode == "caller" {
						cancel()
					}
				}
				err = m.checkPauseProgress(ctx, o.OperationID, allowance)
				if err != nil {
					break
				}
			}
			switch mode {
			case "progress":
				if err != nil || time.Now().Before(old) {
					t.Fatal("finite scan did not use additional headroom", err)
				}
			case "exhausted":
				var proof *maintenance.ProofError
				if !errors.As(err, &proof) || proof.Reason != "pause-interrupt-timeout" {
					t.Fatal("aggregate scan exhaustion admitted", err)
				}
			case "cancel":
				if !errors.Is(err, errMaintenancePauseCancelled) {
					t.Fatal("scan missed Cancel", err)
				}
			case "caller":
				if !errors.Is(err, context.Canceled) {
					t.Fatal("scan missed caller cancellation", err)
				}
			}
		})
	}
}
