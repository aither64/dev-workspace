package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentStagedTextDelivery(t *testing.T) {
	const id = directHTTPBrowserID
	const text = `"clientUserMessageId":"` + id + `","message":"hello"`
	queued := `"clientUserMessageId":"` + id + `","queuedSubmissionId":"` + strings.Repeat("a", 64) + `"`
	for _, sample := range []struct {
		name, body             string
		queue, retry, eligible bool
	}{
		{"fresh text", `{` + text + `}`, false, false, true},
		{"text receipt", `{` + text + `,"retry":true}`, false, true, true},
		{"queue next", `{` + text + `,"delivery":"followUp","attachmentIds":[]}`, false, false, true},
		{"steer", `{` + text + `,"delivery":"steer"}`, false, false, true},
		{"edit", `{` + queued + `,"action":"edit","message":"after"}`, true, false, true},
		{"withdraw receipt", `{` + queued + `,"action":"withdraw","retry":true}`, true, true, true},
		{"withdraw with text", `{` + queued + `,"action":"withdraw","message":""}`, true, false, false},
		{"fresh file", `{` + text + `,"attachmentIds":["` + id + `"]}`, false, false, false},
		{"file receipt", `{` + text + `,"retry":true,"attachmentIds":["` + id + `"]}`, false, true, false},
		{"unknown delivery", `{` + text + `,"delivery":"other"}`, false, false, false},
		{"unexpected field", `{` + text + `,"action":"edit"}`, false, false, false},
		{"duplicate field", `{` + text + `,"message":"again"}`, false, false, false},
		{"duplicate retry", `{` + text + `,"retry":true,"retry":false}`, false, true, false},
		{"malformed", `{` + text, false, true, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			retry, fields := snajpagentStagedDirectFields([]byte(sample.body), sample.queue)
			if eligible := snajpagentStagedTextDelivery(fields, sample.queue); retry != sample.retry || eligible != sample.eligible {
				t.Fatalf("retry=%t eligible=%t", retry, eligible)
			}
		})
	}
}

func pairSendQueueFixture(t *testing.T, f *protectedDirectHTTPFixture) {
	t.Helper()
	installed := f.server.config.SnajpagentNew
	pairedAttachmentFixture(t, f)
	installed.PairedWriter = f.server.config.SnajpagentNew.PairedWriter
	f.server.config.SnajpagentNew = installed
}

// Hold the real mounted Activity handler after destination acquisition until
// the competing operation has crossed the former wait.
func duringMountedActivity(t *testing.T, f *protectedDirectHTTPFixture, scope, turn string,
	request func() *protectedHistoryResponse,
) *protectedHistoryResponse {
	t.Helper()
	services := f.server.snajpagentHistory.services.protected
	original, admitStop := services.direct, services.admitStop
	defer func() { services.direct, services.admitStop = original, admitStop }()
	services.admitStop = func(ctx context.Context, _ SnajpagentReceiptScope, _ sessionlaunch.LeadCustody, _ snajpagentFrontierSelection) error {
		return ctx.Err()
	}
	native := *original
	var started atomic.Bool
	entered, resume := make(chan (<-chan error), 1), make(chan struct{})
	native.connect = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (*sessionview.Client, func(context.Context) error, error) {
		if !started.CompareAndSwap(false, true) {
			return original.connect(ctx, dotdir, executable, owner, group)
		}
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
				"features": []string{"observe"},
			}); err != nil {
				return err
			}
			<-resume
			state := initialInputFrame{
				"seq": 70, "end": 7000, "sha256": planDigest("70"), "schema": 4,
				"active": turn != "", "managed_new_off_v1": 1,
				"provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": "",
			}
			if turn != "" {
				state["active_turn_id"] = turn
			}
			if err := w.reply(initialInputFrame{"type": "state", "state": state}); err != nil {
				return err
			}
			return w.closed()
		})
		client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		entered <- done
		return client, func(ctx context.Context) error { return ctx.Err() }, err
	}
	services.direct = &native
	result := make(chan *protectedHistoryResponse, 1)
	go func() {
		result <- f.mountedRequest(t, "/codex/conversations/"+f.audience.receipt.Slug+"/activity", scope, nil)
	}()
	var done <-chan error
	select {
	case done = <-entered:
	case <-time.After(snajpagentSnapshotTimeout):
		close(resume)
		<-result
		t.Fatal("Activity did not reach the protected native read")
	}
	time.AfterFunc(350*time.Millisecond, func() { close(resume) })
	response := request()
	read := <-result
	awaitInitialInputPeer(t, done)
	want := `"currentState":"idle"`
	if turn != "" {
		want = `"currentState":"working"`
	}
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), want) {
		t.Fatalf("mounted Activity = %d %s", read.Code, read.Body)
	}
	return response
}

func TestProtectedDirectTextDuringActivity(t *testing.T) {
	for _, writer := range []string{"original", "paired"} {
		t.Run(writer, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			if writer == "paired" {
				pairSendQueueFixture(t, f)
			}
			scope := f.directLanding(t)
			frontier := f.newestFrontier(t, scope)
			wire := f.directFixture(directHTTPText)
			phase := func(retry bool) *protectedHistoryResponse {
				return duringMountedActivity(t, f, scope, "", func() *protectedHistoryResponse {
					return f.post(t, scope, frontier, directHTTPBody(retry), nil, nil)
				})
			}
			f.peer = func(w *initialInputWirePeer) error {
				accepted, err := wire.acceptWebSubmit(w)
				if err != nil {
					return err
				}
				wire = accepted
				if err := w.reply(wire.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}
			sent := phase(false)
			if sent.Code != http.StatusAccepted {
				t.Fatalf("ordinary Send under Activity = %d (%d bytes)", sent.Code, sent.Body.Len())
			}
			awaitInitialInputPeer(t, f.done)
			f.send.Store(false)
			f.peer = func(w *initialInputWirePeer) error {
				if err := w.exchange(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID},
					wire.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}
			recovered := phase(true)
			if recovered.Code != http.StatusAccepted || sent.Body.String() != recovered.Body.String() ||
				f.pins.Load() != 1 || f.connects.Load() != 2 {
				t.Fatalf("exact receipt lookup = %d, pins = %d, native contacts = %d", recovered.Code, f.pins.Load(), f.connects.Load())
			}
			awaitInitialInputPeer(t, f.done)
			f.server.snajpagentHistory.retireHistoryGrant(f.grant)
			stale := f.post(t, scope, frontier, directHTTPBody(true), nil, nil)
			if stale.Code != http.StatusNotFound || !strings.Contains(stale.Body.String(), "conversation_scope_retired") ||
				f.pins.Load() != 1 || f.connects.Load() != 2 {
				t.Fatalf("retired scope was not fenced: status=%d", stale.Code)
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				count := 0
				err := store.ReadDirect(t.Context(), wire.claim.Recipient.Session, func(row inputdelivery.ManagedAttempt) bool {
					count++
					return row.Key.ExternalID == directHTTPBrowserID && row.InputIssued &&
						row.Claim != nil && row.Claim.RequestID == wire.claim.RequestID && row.InputProof.State == inputdelivery.ManagedProofAccepted
				})
				if err == nil && count != 1 {
					return errors.New("expected only the original Direct receipt")
				}
				return err
			})
		})
	}
}
