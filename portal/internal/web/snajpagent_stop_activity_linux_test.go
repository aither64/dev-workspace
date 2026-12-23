package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

func TestProtectedStopActivityOffersStableScopedSelector(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	services := f.server.snajpagentHistory.services.protected
	services.turns = true
	allowed := true
	services.admitStop = func(ctx context.Context, _ SnajpagentReceiptScope, _ sessionlaunch.LeadCustody, _ snajpagentFrontierSelection) error {
		if !allowed {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	var contacts int
	var stall bool
	turn := strings.Repeat("c", 32)
	var seq uint64 = 70
	services.direct.connect = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (*sessionview.Client, func(context.Context) error, error) {
		contacts++
		if stall {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > time.Second {
				t.Error("native STATE exceeded its one-second budget")
			}
		}
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
				"features": []string{"observe", "control", "receipts", sessionview.GoalPauseCapability,
					string(sessionview.TurnCancel), sessionview.DirectSubmitCapability},
			}); err != nil {
				return err
			}
			if stall {
				return w.closed()
			}
			if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
				"seq": seq, "end": seq * 100, "schema": 4, "sha256": planDigest(fmt.Sprint(seq)), "active": true,
				"provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": "",
				"managed_new_off_v1": 1, "active_turn_id": turn,
				"goal_set_revision": 9, "active_goal_count": 0,
			}}); err != nil {
				return err
			}
			return w.closed()
		})
		f.done = done
		client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		return client, func(ctx context.Context) error { return ctx.Err() }, err
	}
	scope := f.directLanding(t)
	pair := services.checkPair
	authorityChecks := 0
	services.checkPair = func(ctx context.Context) error {
		authorityChecks++
		// Model the observed custody cost after runtime lock acquisition.
		if authorityChecks == 2 {
			select {
			case <-time.After(800 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return pair(ctx)
	}
	path := "/codex/conversations/" + f.audience.receipt.Slug + "/activity"
	startInspects := f.host.hostInspects.Load()
	f.host.inspect = func(ctx context.Context, n int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
		if n != startInspects+1 {
			return fresh, ctx.Err()
		}
		probe, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		release, err := f.server.lockSnajpagentDeliveryConversation(probe, f.audience.handle.Conversation, true)
		cancel()
		if err != nil || contacts != 0 {
			t.Errorf("Activity reached destination exclusion or the native peer before host inspection: lock %v, contacts %d", err, contacts)
		}
		if err == nil {
			release()
		}
		select {
		case <-time.After(2400 * time.Millisecond):
			return fresh, ctx.Err()
		case <-ctx.Done():
			return fresh, errors.Join(hostcontroller.ErrUnavailable, ctx.Err())
		}
	}
	read := func() string {
		t.Helper()
		inspects := f.host.hostInspects.Load()
		w := f.mountedRequest(t, path, scope, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("activity = %d %s, host inspections = %d", w.Code, w.Body, f.host.hostInspects.Load()-inspects)
		}
		awaitInitialInputPeer(t, f.done)
		if f.host.hostInspects.Load() != inspects+1 || w.flushes != 1 {
			t.Fatalf("activity completed with %d host inspections and %d flushes", f.host.hostInspects.Load()-inspects, w.flushes)
		}
		return w.Header().Get(snajpagentStopFrontierHeader)
	}
	started := time.Now()
	first := read()
	t.Logf("slow admitted Activity completed in %v with %d native contacts", time.Since(started), contacts)
	services.checkPair = pair
	if !snajpagentNativeID.MatchString(first) {
		t.Fatal("no current activity selector")
	}
	seq++
	if got := read(); got != first {
		t.Fatal("streaming watermark changed the activity selector")
	}
	turn = strings.Repeat("d", 32)
	if got := read(); got == first || !snajpagentNativeID.MatchString(got) {
		t.Fatal("successor activity retained the old selector")
	}
	post := func(selector string) int {
		t.Helper()
		w := f.mountedRequest(t, "/codex/conversations/"+f.audience.receipt.Slug+"/interrupt", scope, func(req *http.Request) {
			req.Method = http.MethodPost
			req.Body = io.NopCloser(strings.NewReader("{}"))
			req.ContentLength = 2
			req.Header.Set("Origin", f.config.BaseURL)
			if selector != "" {
				req.Header.Set(snajpagentStopFrontierHeader, selector)
			}
		})
		return w.Code
	}
	if got := post(""); got != http.StatusNotFound || contacts != 3 {
		t.Fatalf("missing selector reached custody or control: status=%d contacts=%d", got, contacts)
	}
	if got := post(first); got == http.StatusAccepted || contacts != 4 {
		t.Fatalf("stale selector did not stop at exact observation: status=%d contacts=%d", got, contacts)
	}
	awaitInitialInputPeer(t, f.done)
	target := stop.Target{Execution: f.audience.handle, OriginalRoot: f.host.owner.SessionID, BindingRevision: 3, Owner: f.host.owner}
	if _, err := (stop.Store{Root: f.server.config.UserStateRoot}).ReadCurrent(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale selector published a Stop slot: %v", err)
	}
	release, err := f.server.lockSnajpagentDeliveryConversation(t.Context(), f.audience.handle.Conversation, true)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer release()
		if got := read(); got != "" || contacts != 5 {
			t.Fatalf("Activity under destination contention offered Stop or skipped its passive observation: %q, %d", got, contacts)
		}
	}()
	allowed = false
	if got := read(); got != "" || contacts != 6 {
		t.Fatalf("withdrawn Stop returned selector after %d passive contacts", contacts)
	}
	services.admitStop = nil
	if got := read(); got != "" || contacts != 7 {
		t.Fatalf("read-only activity offered Stop or skipped its one observation: %q, %d", got, contacts)
	}
	stall = true
	failed := f.mountedRequest(t, path, scope, nil)
	awaitInitialInputPeer(t, f.done)
	if failed.Code == http.StatusOK || failed.Header().Get(snajpagentStopFrontierHeader) != "" ||
		contacts != 8 || f.host.hostInspects.Load() != startInspects+8 {
		t.Fatalf("stalled native STATE did not hold Activity: status %d, contacts %d, host inspections %d",
			failed.Code, contacts, f.host.hostInspects.Load()-startInspects)
	}

	t.Run("earlier caller deadline", func(t *testing.T) {
		caller, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		f.host.inspect = func(ctx context.Context, _ int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
			parentDeadline, _ := caller.Deadline()
			got, _ := ctx.Deadline()
			if !got.Equal(parentDeadline) {
				t.Error("Activity replaced an earlier caller deadline")
			}
			<-ctx.Done()
			return fresh, ctx.Err()
		}
		func() {
			defer func() {
				if caught := recover(); caught != nil && caught != http.ErrAbortHandler {
					panic(caught)
				}
			}()
			w := f.mountedRequest(t, path, scope, func(req *http.Request) {
				*req = *req.WithContext(caller)
			})
			if w.Code == http.StatusOK || w.Header().Get(snajpagentStopFrontierHeader) != "" {
				t.Fatalf("expired Activity published a result: status %d", w.Code)
			}
		}()
		if contacts != 8 || f.host.hostInspects.Load() != startInspects+9 {
			t.Fatal("expired Activity retried Inspect or reached the native peer")
		}
	})
}
