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
	turn := strings.Repeat("c", 32)
	var seq uint64 = 70
	services.direct.connect = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (*sessionview.Client, func(context.Context) error, error) {
		contacts++
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
				"features": []string{"observe", "control", "receipts", sessionview.GoalPauseCapability,
					string(sessionview.TurnCancel), sessionview.DirectSubmitCapability},
			}); err != nil {
				return err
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
	path := "/codex/conversations/" + f.audience.receipt.Slug + "/activity"
	read := func() string {
		t.Helper()
		w := f.mountedRequest(t, path, scope, nil)
		awaitInitialInputPeer(t, f.done)
		if w.Code != http.StatusOK {
			t.Fatalf("activity = %d %s", w.Code, w.Body)
		}
		return w.Header().Get(snajpagentStopFrontierHeader)
	}
	first := read()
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
	allowed = false
	if got := read(); got != "" || contacts != 5 {
		t.Fatalf("withdrawn Stop returned selector after %d passive contacts", contacts)
	}
	services.admitStop = nil
	if got := read(); got != "" || contacts != 6 {
		t.Fatalf("read-only activity offered Stop or skipped its one observation: %q, %d", got, contacts)
	}
}
