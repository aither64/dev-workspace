package sessionview

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func queuePageWireRequest(after uint64) wireObject {
	return wireObject{"type": "queue_read", "session": testSession, "instance": testInstance, "after": after}
}

func queuePageWireReply(cut DirectWatermark, armed, more bool, entries ...wireObject) wireObject {
	if entries == nil {
		entries = []wireObject{}
	}
	return wireObject{
		"type": "queue_page", "status": "ok", "session": testSession, "instance": testInstance,
		"watermark": wireObject{"seq": cut.Sequence, "end": cut.End, "sha256": cut.SHA256},
		"armed":     armed, "entries": entries, "more": more,
	}
}

func queueWireEntry(id string, seq, textSeq uint64, text any, editable bool) wireObject {
	return wireObject{"queue_id": id, "queue_seq": seq, "text_seq": textSeq, "text": text, "editable": editable}
}

func TestQueuePagePassiveCut(t *testing.T) {
	cut := DirectWatermark{Sequence: 81, End: 2918, SHA256: strings.Repeat("a", 64)}
	revision := cut
	revision.Sequence++
	revision.End++
	revision.SHA256 = strings.Repeat("b", 64)
	entries := make([]wireObject, 0, 64)
	for seq := uint64(1); seq <= 64; seq++ {
		entries = append(entries, queueWireEntry(fmt.Sprintf("%032x", seq), seq, seq, "queued", true))
	}
	const last = "masked <script>\n星 �"
	lastEntry := queueWireEntry(testQueue, 68, 79, last, false)
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(QueueReadCapability)
		o.want(queuePageWireRequest(0))
		o.reply(queuePageWireReply(cut, false, true, entries...))
		o.want(queuePageWireRequest(64))
		o.reply(queuePageWireReply(cut, false, false, lastEntry, queueWireEntry(testRequest, 70, 70, nil, false)))
		o.want(queuePageWireRequest(64))
		o.reply(queuePageWireReply(cut, true, false))
		o.want(queuePageWireRequest(64))
		o.reply(queuePageWireReply(revision, false, false))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	first, err := client.ReadQueuePage(t.Context(), testIdentity, nil)
	if err != nil || len(first.Entries) != 64 || first.Next == nil ||
		*first.Next != (QueueCursor{After: 64, Watermark: cut}) {
		t.Fatalf("first page has %d entries, continuation %+v, error %v", len(first.Entries), first.Next, err)
	}
	second, err := client.ReadQueuePage(t.Context(), testIdentity, first.Next)
	if err != nil || len(second.Entries) != 2 || second.Next != nil {
		t.Fatalf("next page has %d entries, continuation %+v, error %v", len(second.Entries), second.Next, err)
	}
	got := second.Entries[0]
	if got.QueueID != testQueue || got.QueueSeq != 68 || got.TextSeq != 79 || got.Editable ||
		got.Text == nil || *got.Text != last || second.Entries[1].Text != nil {
		t.Fatalf("protected page entries = %+v", second.Entries)
	}
	for i := 0; i < 2; i++ {
		if page, err := client.ReadQueuePage(t.Context(), testIdentity, first.Next); !errors.Is(err, ErrQueueChanged) || page.Entries != nil {
			t.Fatalf("cut change published %+v, %v", page, err)
		}
	}
}

func TestQueuePageRejectsMalformedBounds(t *testing.T) {
	cut := DirectWatermark{Sequence: 44, End: 590, SHA256: strings.Repeat("a", 64)}
	tooMany := make([]wireObject, 65)
	for i := range tooMany {
		tooMany[i] = queueWireEntry(fmt.Sprintf("%032x", i+1), uint64(i+1), uint64(i+1), "ordinary", true)
	}
	largeCut := cut
	largeCut.Sequence = 70
	ok := queueWireEntry(testQueue, 31, 33, "ordinary", true)
	for _, tc := range []struct {
		name string
		wire wireObject
	}{
		{"null entries", func() wireObject { r := queuePageWireReply(cut, false, false); r["entries"] = nil; return r }()},
		{"no progress", queuePageWireReply(cut, false, true)},
		{"over page cap", queuePageWireReply(largeCut, false, false, tooMany...)},
		{"editable null", queuePageWireReply(cut, false, false, queueWireEntry(testQueue, 31, 33, nil, true))},
		{"duplicate ID", queuePageWireReply(cut, false, false, ok, queueWireEntry(testQueue, 32, 34, nil, false))},
		{"out of order", queuePageWireReply(cut, false, false, ok, queueWireEntry(testRequest, 30, 34, nil, false))},
		{"revision exceeds cut", queuePageWireReply(cut, false, false, queueWireEntry(testQueue, 32, 45, nil, false))},
		{"over text cap", queuePageWireReply(cut, false, false, queueWireEntry(testQueue, 31, 33, strings.Repeat("x", maxQueueTextBytes+1), false))},
		{"lossy text", queuePageWireReply(cut, false, false, queueWireEntry(testQueue, 31, 33, json.RawMessage(`"\uD800"`), false))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(QueueReadCapability)
				o.want(queuePageWireRequest(0))
				o.reply(tc.wire)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			if page, err := client.ReadQueuePage(t.Context(), testIdentity, nil); !errors.Is(err, ErrProtocol) || page.Entries != nil {
				t.Fatalf("malformed page published %+v, %v", page, err)
			}
		})
	}
}

func queueMutationFixture(t *testing.T, action QueueMutationAction, text string) QueueMutationRequest {
	t.Helper()
	target := QueueTarget{QueueID: testQueue, QueueSeq: 13, TextSeq: 18}
	req, err := NewQueueMutationRequest(testIdentity, testRequest, 7, action, target, text)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func queueMutationWireReceipt(req QueueMutationRequest, status ReceiptStatus, seq int) wireObject {
	wire := result(testRequest, status)
	if status == Committed {
		wire = terminalResult(testRequest, status, seq, req.Action.event())
	}
	expected := wireObject{"session": testSession, "instance": testInstance, "generation": req.Generation,
		"action": req.Action, "queue_id": testQueue, "queue_seq": 13, "text_seq": 18}
	if req.Action == QueueEdit {
		expected["text_sha256"] = req.TextSHA256
	}
	wire["operation"], wire["expected"] = "queue_mutate", expected
	return wire
}

func queueMutationWireRequest(action QueueMutationAction, text string) wireObject {
	wire := wireObject{"type": "queue_mutate", "generation": 7, "id": testRequest,
		"session": testSession, "instance": testInstance, "action": action,
		"queue_id": testQueue, "queue_seq": 13, "text_seq": 18}
	if action == QueueEdit {
		wire["text"] = text
	}
	return wire
}

func TestQueueMutationPendingSurvivesPassivePage(t *testing.T) {
	const text = "edit <b>\n🧪"
	target := queueMutationFixture(t, QueueEdit, text)
	cut := DirectWatermark{Sequence: 38, End: 1170, SHA256: strings.Repeat("a", 64)}
	socket := startOwner(t, func(o ownerFixture) {
		o.hello("control", "receipts", "queue", "detach", QueueReadCapability, QueueMutateCapability)
		o.bind()
		o.want(queueMutationWireRequest(QueueEdit, text))
		o.reply(queueMutationWireReceipt(target, Pending, 0))
		o.want(queuePageWireRequest(0))
		o.reply(queueMutationWireReceipt(target, Committed, 34))
		o.reply(queuePageWireReply(cut, false, false, queueWireEntry(testQueue, 13, 34, text, true)))
		o.want(wireObject{"type": "detach", "generation": 7})
		o.reply(wireObject{"type": "detached"})
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	controller := bindDirectFixture(t, client)
	if got, err := client.MutateQueue(t.Context(), controller, target, text+" changed"); got.Status != "" || !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("changed text entered exchange: %+v, %v", got, err)
	}
	if got, err := client.MutateQueue(t.Context(), controller, target, text); err != nil || got.Status != Pending || !got.ScopedFor(target) {
		t.Fatalf("edit = %+v, %v", got, err)
	}
	if _, err := client.AwaitReceipt(t.Context(), testRequest); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("ordinary await accepted typed result: %v", err)
	}
	if _, err := client.Queue(t.Context(), controller, testQueue, "another"); !errors.Is(err, ErrPendingReceipt) {
		t.Fatalf("ordinary Queue not fenced: %v", err)
	}
	if page, err := client.ReadQueuePage(t.Context(), testIdentity, nil); err != nil || len(page.Entries) != 1 {
		t.Fatalf("interleaved page = %+v, %v", page, err)
	}
	got, err := client.AwaitQueueMutationReceipt(t.Context(), target)
	if err != nil || !got.ScopedFor(target) || got.Sequence != 34 || got.Event != "future_turn_edited" {
		t.Fatalf("buffered terminal = %+v, %v", got, err)
	}
	if err := client.Detach(t.Context(), controller); err != nil {
		t.Fatal(err)
	}
}

func TestQueueMutationLostReplyUsesOriginalPassiveExpectation(t *testing.T) {
	target := queueMutationFixture(t, QueueWithdraw, "")
	socket := startOwner(t, func(o ownerFixture) {
		o.hello("control", "receipts", QueueMutateCapability)
		o.bind()
		o.want(queueMutationWireRequest(QueueWithdraw, ""))
	})
	client := dialTestOwner(t, socket)
	controller := bindDirectFixture(t, client)
	if got, err := client.MutateQueue(t.Context(), controller, target, ""); !errors.Is(err, io.EOF) ||
		got.Status != Unknown || got.Scoped {
		t.Fatalf("lost withdraw = %+v, %v", got, err)
	}
	socket = startOwner(t, func(o ownerFixture) {
		o.hello("receipts", QueueMutateCapability)
		o.want(wireObject{"type": "receipt", "id": testRequest})
		o.reply(result(testRequest, Unknown))
		o.want(wireObject{"type": "receipt", "id": testRequest})
		o.reply(queueMutationWireReceipt(target, Committed, 39))
		o.wantClose()
	})
	client = dialTestOwner(t, socket)
	if got, err := client.LookupQueueMutationReceipt(t.Context(), target); err != nil || got.Status != Unknown || got.Scoped {
		t.Fatalf("bare miss = %+v, %v", got, err)
	}
	if got, err := client.LookupQueueMutationReceipt(t.Context(), target); err != nil || !got.ScopedFor(target) ||
		got.Sequence != 39 || got.Event != "future_turn_cancelled" {
		t.Fatalf("passive settlement = %+v, %v", got, err)
	}
}

func TestQueueMutationRefusesCrossedReceipts(t *testing.T) {
	target := queueMutationFixture(t, QueueEdit, "edit")
	for key, wrong := range map[string]any{
		"queue_seq": 14, "text_seq": 19, "text_sha256": strings.Repeat("f", 64), "generation": 8, "queue_id": testRequest,
	} {
		t.Run(key, func(t *testing.T) {
			reply := queueMutationWireReceipt(target, Committed, 30)
			reply["expected"].(wireObject)[key] = wrong
			socket := startOwner(t, func(o ownerFixture) {
				o.hello("receipts", QueueMutateCapability)
				o.want(wireObject{"type": "receipt", "id": testRequest})
				o.reply(reply)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			if got, err := client.LookupQueueMutationReceipt(t.Context(), target); !errors.Is(err, ErrProtocol) || got.Scoped {
				t.Fatalf("crossed receipt = %+v, %v", got, err)
			}
		})
	}
}
