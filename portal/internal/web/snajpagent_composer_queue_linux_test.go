package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestProtectedComposerQueueHTTP(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsRead)
	services := f.server.snajpagentHistory.services.protected
	services.turns = true
	installed := f.server.config.SnajpagentNew
	installed.ManagedSessionV1 = true
	var operator atomic.Bool
	operator.Store(true)
	installed.CheckOperator = func(ctx context.Context) error {
		if !operator.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if landing.Code != http.StatusOK || grant == nil {
		t.Fatalf("read-only landing = %d", landing.Code)
	}
	scope := grant.scope
	path := "/codex/conversations/" + f.audience.receipt.Slug + "/queue"
	var contacts, pages int
	var total, changed, oversize, revoke bool
	services.direct.connect = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (*sessionview.Client, func(context.Context) error, error) {
		contacts++
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
				"features": []string{"observe", sessionview.QueueReadCapability},
			}); err != nil {
				return err
			}
			const seq = 120
			hash := planDigest("queue-cut")
			if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
				"seq": seq, "end": 2000, "sha256": hash, "schema": 4, "active": false, "managed_new_off_v1": 1,
				"provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": "",
			}}); err != nil {
				return err
			}
			nativePage := func(after, count int, more bool) error {
				if err := w.expect(initialInputFrame{"type": "queue_read",
					"session": owner.SessionID, "instance": owner.InstanceID, "after": after,
				}); err != nil {
					return err
				}
				pages++
				entries := make([]initialInputFrame, count)
				for i := range entries {
					text := any("literal <button> 星")
					if after != 0 && i == count-1 {
						text = nil
					}
					if oversize {
						text = strings.Repeat("<", 100000)
					}
					id, sequence := after+i+1, after+i+1
					entries[i] = initialInputFrame{"queue_id": fmt.Sprintf("%032x", id), "queue_seq": sequence,
						"text_seq": sequence, "text": text, "editable": text != nil}
				}
				cut := initialInputFrame{"seq": seq, "end": 2000, "sha256": hash}
				if changed && after != 0 {
					cut["seq"], cut["end"], cut["sha256"] = seq+1, 2001, planDigest("new cut")
				}
				if revoke && after != 0 {
					operator.Store(false)
				}
				return w.reply(initialInputFrame{"type": "queue_page", "status": "ok",
					"session": owner.SessionID, "instance": owner.InstanceID, "watermark": cut,
					"armed": false, "entries": entries, "more": more})
			}
			if oversize {
				if err := nativePage(0, 1, false); err != nil {
					return err
				}
			} else {
				if err := nativePage(0, 64, true); err != nil {
					return err
				}
				count := 2
				if total {
					count = 37
				}
				if err := nativePage(64, count, false); err != nil {
					return err
				}
			}
			return w.closed()
		})
		f.done = done
		client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		return client, func(ctx context.Context) error { return ctx.Err() }, err
	}
	sendChecks := f.sendChecks.Load()
	startInspects := f.host.hostInspects.Load()
	f.host.inspect = func(ctx context.Context, n int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
		if n == startInspects+1 {
			return fresh, delayProtectedHostInspect(ctx)
		}
		return fresh, ctx.Err()
	}
	success := f.mountedRequest(t, path, scope, nil)
	awaitInitialInputPeer(t, f.done)
	var rows []backend.QueueEntry
	if err := json.Unmarshal(success.Body.Bytes(), &rows); err != nil || success.Code != http.StatusOK ||
		len(rows) != 66 || rows[0].Text != "literal <button> 星" || rows[65].Text != "" ||
		rows[0].Editable == nil || *rows[0].Editable || !messageDigestPattern.MatchString(rows[0].ID) {
		t.Fatalf("read-only queue = status %d, rows %d, error %v", success.Code, len(rows), err)
	}
	for i, condition := range []*bool{&changed, &total, &oversize, &revoke} {
		*condition = true
		failed := f.mountedRequest(t, path, scope, nil)
		awaitInitialInputPeer(t, f.done)
		*condition = false
		if failed.Code == http.StatusOK || strings.Contains(failed.Body.String(), "literal") {
			t.Fatalf("held queue case %d published rows: status %d", i, failed.Code)
		}
	}
	denied := f.mountedRequest(t, path, scope, nil)
	if denied.Code == http.StatusOK || contacts != 5 || pages != 9 || f.sendChecks.Load() != sendChecks ||
		f.host.hostInspects.Load() != startInspects+5 {
		t.Fatalf("queue read crossed authority or RPC budget: status %d, contacts %d, pages %d, host inspections %d",
			denied.Code, contacts, pages, f.host.hostInspects.Load()-startInspects)
	}

	for _, mode := range []string{"caller deadline", "operator withdrawal", "unit drift", "worker drift", "destination held"} {
		t.Run(mode, func(t *testing.T) {
			operator.Store(true)
			f.host.replaced.Store(mode == "worker drift")
			defer f.host.replaced.Store(false)
			inspects, workers := f.host.hostInspects.Load(), f.host.inspections.Load()
			wantWorkers := workers
			var release func()
			defer func() {
				if release != nil {
					release()
				}
			}()
			f.host.inspect = func(ctx context.Context, _ int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
				switch mode {
				case "caller deadline":
					<-ctx.Done()
				case "operator withdrawal":
					operator.Store(false)
				case "unit drift":
					fresh.MainPID++
				case "worker drift":
					wantWorkers++
				case "destination held":
					probe, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
					defer cancel()
					var err error
					release, err = f.server.lockSnajpagentDeliveryConversation(probe, f.audience.handle.Conversation, true)
					if err != nil {
						t.Errorf("Queue acquired destination before host Inspect: %v", err)
					}
				}
				return fresh, ctx.Err()
			}
			ctx := t.Context()
			if mode == "caller deadline" {
				wait, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
				defer cancel()
				ctx = wait
			}
			status := 0
			func() {
				defer func() {
					if caught := recover(); caught != nil && (caught != http.ErrAbortHandler || mode != "caller deadline") {
						panic(caught)
					}
				}()
				status = f.mountedRequest(t, path, scope, func(req *http.Request) {
					*req = *req.WithContext(ctx)
				}).Code
			}()
			if status == http.StatusOK || contacts != 5 || f.host.hostInspects.Load() != inspects+1 ||
				f.host.inspections.Load() != wantWorkers {
				t.Fatalf("Queue escaped hold: status %d, native contacts %d, host inspections %d, worker exchanges %d",
					status, contacts, f.host.hostInspects.Load()-inspects, f.host.inspections.Load()-workers)
			}
		})
	}
}
