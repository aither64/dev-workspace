package sessionview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"syscall"
	"testing"
)

const directText = "Exact direct input <é>\nwith Unicode 日本語."

var directRevision = strings.Repeat("c", 64)

func directFixtureRequest(t *testing.T, revision ...string) DirectRequest {
	t.Helper()
	request, err := NewDirectRequest(testIdentity, testRequest, 7,
		DirectWatermark{Sequence: 11, End: 1500, SHA256: strings.Repeat("a", 64)}, directText, revision...)
	if err != nil {
		t.Fatal(err)
	}
	if request.TextSHA256 != "2c235696bc5e595995d11d7c326a36864e3f1a2cbe3f4ce14617f3cd4baaae0e" {
		t.Fatal("request did not commit the exact UTF-8 input")
	}
	return request
}

func directWireWatermark(request DirectRequest) wireObject {
	return wireObject{"seq": request.Watermark.Sequence, "end": request.Watermark.End, "sha256": request.Watermark.SHA256}
}

func directWireRequest(request DirectRequest) wireObject {
	frame := wireObject{"type": "submit_direct", "generation": request.Generation, "id": request.RequestID,
		"session": request.Owner.SessionID, "instance": request.Owner.InstanceID,
		"watermark": request.Watermark, "text": directText}
	if request.ProtectedDirectRevision != "" {
		frame["protected_direct_revision"] = request.ProtectedDirectRevision
	}
	return frame
}

func directWireReceipt(request DirectRequest, status ReceiptStatus, sequence uint64, event string) wireObject {
	reply := result(request.RequestID, status)
	expected := wireObject{
		"session": request.Owner.SessionID, "instance": request.Owner.InstanceID, "generation": request.Generation,
		"watermark": directWireWatermark(request), "text_sha256": request.TextSHA256,
	}
	if request.ProtectedDirectRevision != "" {
		expected["protected_direct_revision"] = request.ProtectedDirectRevision
	}
	reply["operation"], reply["expected"] = "submit_direct", expected
	if status != Pending {
		reply["seq"], reply["event"], reply["draft_cleared"] = sequence, event, 0
	}
	return reply
}

func directOfferState(revision, offer string) wireObject {
	state := nativeState(11, 1500, strings.Repeat("a", 64), false)
	inner := state["state"].(wireObject)
	inner["settings_revision"], inner["managed_new_select_v1"] = revision, 1
	if offer != "" {
		inner["protected_direct_revision"] = offer
	}
	return state
}

func bindDirectFixture(t *testing.T, client *Client) Controller {
	t.Helper()
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return controller
}

func TestSubmitDirectRetainsExactPushedSettlement(t *testing.T) {
	request := directFixtureRequest(t)
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(DirectSubmitCapability, "control", "receipts", "submit")
		o.bind()
		o.want(directWireRequest(request))
		o.reply(directWireReceipt(request, Pending, 0, ""))
		o.reply(directWireReceipt(request, Committed, 12, "input_received"))
		o.reply(nativeState(12, 1600, strings.Repeat("b", 64), true))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	controller := bindDirectFixture(t, client)
	got, err := client.SubmitDirect(t.Context(), controller, request, directText)
	if err != nil || got != (DirectReceipt{Request: request, Scoped: true, Status: Pending}) {
		t.Fatalf("pending = %+v, %v", got, err)
	}
	if _, err := client.AwaitReceipt(t.Context(), request.RequestID); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("ordinary receipt wait consumed a direct request: %v", err)
	}
	if _, err := client.Submit(t.Context(), controller, testQueue, "ordinary input"); !errors.Is(err, ErrPendingReceipt) {
		t.Fatalf("ordinary submit crossed the pending direct operation: %v", err)
	}
	wrong := request
	wrong.Generation++
	if _, err := client.AwaitDirectReceipt(t.Context(), wrong); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("changed generation awaited this request: %v", err)
	}
	if _, err := client.LookupDirectReceipt(t.Context(), request); !errors.Is(err, ErrPendingReceipt) {
		t.Fatalf("issued a lookup on a connection with a pending result: %v", err)
	}
	if state, err := client.NextState(t.Context()); err != nil || state.Sequence != 12 {
		t.Fatalf("state after buffered direct result = %+v, %v", state, err)
	}
	got, err = client.AwaitDirectReceipt(t.Context(), request)
	if err != nil || got != (DirectReceipt{Request: request, Scoped: true, Status: Committed, Sequence: 12, Event: "input_received"}) {
		t.Fatalf("settled = %+v, %v", got, err)
	}
}

func TestSubmitDirectRetainsExactPushedSettlementWithoutWaiting(t *testing.T) {
	for _, outcome := range []string{"commit", "silence", "split", "state first", "crossed generation",
		"wrong sequence", "wrong event", "refused", "malformed", "canceled"} {
		t.Run(outcome, func(t *testing.T) {
			request := directFixtureRequest(t)
			ready := make(chan struct{})
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(DirectSubmitCapability, "control", "receipts")
				o.bind()
				o.want(directWireRequest(request))
				o.reply(directWireReceipt(request, Pending, 0, ""))
				reply := directWireReceipt(request, Committed, 12, "input_received")
				switch outcome {
				case "silence":
				case "split":
					raw, _ := json.Marshal(reply)
					var frame bytes.Buffer
					if err := writeMessage(&frame, raw); err != nil {
						o.abort("encode split reply: %v", err)
					}
					if _, err := o.conn.Write(frame.Bytes()[:frame.Len()-1]); err != nil {
						o.abort("write partial reply: %v", err)
					}
				case "malformed":
					if err := writeMessage(o.conn, []byte(`{"type":"result","type":"result"}`)); err != nil {
						o.abort("write malformed reply: %v", err)
					}
				default:
					switch outcome {
					case "state first":
						o.reply(nativeState(12, 1600, strings.Repeat("b", 64), true))
					case "crossed generation":
						reply["expected"].(wireObject)["generation"] = request.Generation + 1
					case "wrong sequence":
						reply["seq"] = 13
					case "wrong event":
						reply["event"] = "turn_started"
					case "refused":
						reply = directWireReceipt(request, Rejected, 0, "owner busy")
					}
					o.reply(reply)
				}
				close(ready)
				if outcome == "canceled" {
					var next [1]byte
					if n, err := o.conn.Read(next[:]); n != 0 || !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
						o.abort("canceled probe sent another request: %d, %v", n, err)
					}
				} else {
					o.wantClose()
				}
			})
			client := dialTestOwner(t, socket)
			controller := bindDirectFixture(t, client)
			pending, err := client.SubmitDirect(t.Context(), controller, request, directText)
			if err != nil || pending.Status != Pending || !pending.ScopedFor(request) {
				t.Fatalf("pending = %+v, %v", pending, err)
			}
			<-ready
			ctx := t.Context()
			if outcome == "canceled" {
				var cancel func()
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			wrong := request
			wrong.Generation++
			if client.BufferCommittedDirectReceipt(ctx, wrong) {
				t.Fatal("buffered for the wrong generation")
			}
			hit := client.BufferCommittedDirectReceipt(ctx, request)
			if hit != (outcome == "commit") {
				t.Fatalf("buffered commit = %t", hit)
			}
			if !hit {
				if client.terminalDirect.Status != "" || client.pendingDirect != request {
					t.Fatal("a miss replaced the original pending request")
				}
				return
			}
			// A closed socket proves the normal Await path performs no read.
			_ = client.Close()
			got, err := client.AwaitDirectReceipt(ctx, request)
			if err != nil || got != (DirectReceipt{Request: request, Scoped: true, Status: Committed, Sequence: 12, Event: "input_received"}) {
				t.Fatalf("buffered settlement = %+v, %v", got, err)
			}
		})
	}
}

func TestSubmitDirectKeepsFrozenBoundaryAfterStateAdvances(t *testing.T) {
	request := directFixtureRequest(t)
	const detail = "upkeep advanced the original idle watermark"
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(DirectSubmitCapability, "control", "receipts", "submit")
		o.bind()
		o.reply(nativeState(12, 1600, strings.Repeat("b", 64), false))
		o.want(directWireRequest(request))
		o.reply(directWireReceipt(request, Pending, 0, ""))
		o.reply(directWireReceipt(request, Rejected, 0, detail))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	controller := bindDirectFixture(t, client)
	if state, err := client.NextState(t.Context()); err != nil || state.Sequence != 12 {
		t.Fatalf("newer idle state = %+v, %v", state, err)
	}
	if pending, err := client.SubmitDirect(t.Context(), controller, request, directText); err != nil || pending.Status != Pending {
		t.Fatalf("frozen request pending = %+v, %v", pending, err)
	}
	got, err := client.AwaitDirectReceipt(t.Context(), request)
	if err != nil || got != (DirectReceipt{Request: request, Scoped: true, Status: Rejected, Detail: detail}) {
		t.Fatalf("stale boundary result = %+v, %v", got, err)
	}
}

func TestGuardedSubmitDirectUsesLatestObservedOffer(t *testing.T) {
	request := directFixtureRequest(t, directRevision)
	replacement := strings.Repeat("d", 64)
	for _, mode := range []string{"accepted", "withdrawn during control", "replaced during control", "old owner without offer"} {
		t.Run(mode, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				features := []string{DirectSubmitCapability, "control", "receipts", "submit", SelectPrimaryCapability}
				if mode == "old owner without offer" {
					features = features[:4]
				}
				o.hello(features...)
				if mode == "old owner without offer" {
					o.reply(nativeState(11, 1500, strings.Repeat("a", 64), false))
				} else {
					o.reply(directOfferState(directRevision, directRevision))
				}
				if mode == "withdrawn during control" || mode == "replaced during control" {
					o.want(wireObject{"type": "reserve"})
					if mode == "withdrawn during control" {
						o.reply(directOfferState(directRevision, ""))
					} else {
						o.reply(directOfferState(replacement, replacement))
					}
					o.reply(wireObject{"type": "reserved", "generation": 7})
					o.want(wireObject{"type": "commit", "generation": 7})
					o.reply(wireObject{"type": "bound", "generation": 7, "unrouted_drafts": true})
				} else {
					o.bind()
				}
				if mode == "accepted" {
					o.want(directWireRequest(request))
					o.reply(directWireReceipt(request, Pending, 0, ""))
					o.reply(directWireReceipt(request, Committed, 12, "input_received"))
					state := nativeState(12, 1600, strings.Repeat("b", 64), true)
					inner := state["state"].(wireObject)
					inner["settings_revision"] = strings.Repeat("e", 64)
					inner["managed_new_select_v1"] = 1
					o.reply(state)
				}
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			state, err := client.NextState(t.Context())
			if err != nil || state.Sequence != 11 ||
				(state.ProtectedDirectRevision == directRevision) != (mode != "old owner without offer") {
				t.Fatalf("initial guarded state = %+v, %v", state, err)
			}
			controller := bindDirectFixture(t, client)
			got, err := client.SubmitDirect(t.Context(), controller, request, directText)
			if mode != "accepted" {
				if !errors.Is(err, ErrRefused) || got != (DirectReceipt{}) {
					t.Fatalf("withdrawn guarded submit = %+v, %v", got, err)
				}
				return
			}
			if err != nil || got != (DirectReceipt{Request: request, Scoped: true, Status: Pending}) {
				t.Fatalf("guarded pending = %+v, %v", got, err)
			}
			if state, err := client.NextState(t.Context()); err != nil || state.Sequence != 12 || !state.Active ||
				state.ProtectedDirectRevision != "" {
				t.Fatalf("state after buffered guarded result = %+v, %v", state, err)
			}
			got, err = client.AwaitDirectReceipt(t.Context(), request)
			if err != nil || got != (DirectReceipt{Request: request, Scoped: true, Status: Committed,
				Sequence: 12, Event: "input_received"}) {
				t.Fatalf("guarded settlement = %+v, %v", got, err)
			}
		})
	}
}

func TestNewDirectRequestRequiresStrictOptionalRevision(t *testing.T) {
	watermark := DirectWatermark{Sequence: 11, End: 1500, SHA256: strings.Repeat("a", 64)}
	for _, revisions := range [][]string{{""}, {strings.Repeat("A", 64)}, {strings.Repeat("a", 63)},
		{directRevision, directRevision}} {
		if got, err := NewDirectRequest(testIdentity, testRequest, 7, watermark, directText, revisions...); !errors.Is(err, ErrInvalidInput) || got != (DirectRequest{}) {
			t.Fatalf("invalid revisions %q = %+v, %v", revisions, got, err)
		}
	}
	legacy, err := NewDirectRequest(testIdentity, testRequest, 7, watermark, directText)
	if err != nil || legacy.ProtectedDirectRevision != "" {
		t.Fatalf("legacy request = %+v, %v", legacy, err)
	}
	guarded, err := NewDirectRequest(testIdentity, testRequest, 7, watermark, directText, directRevision)
	if err != nil || guarded.ProtectedDirectRevision != directRevision {
		t.Fatalf("guarded request = %+v, %v", guarded, err)
	}
}

func TestSubmitDirectPreflightAndContention(t *testing.T) {
	request := directFixtureRequest(t)
	for _, mode := range []string{"capability absent", "receipt capability absent", "busy", "foreign controller", "stale generation",
		"oversized generation", "zero boundary", "oversized boundary", "wrong owner", "text changed"} {
		t.Run(mode, func(t *testing.T) {
			features := []string{"control", "submit", "receipts", DirectSubmitCapability}
			if mode == "capability absent" {
				features = features[:3]
			}
			if mode == "receipt capability absent" {
				features = []string{"control", DirectSubmitCapability}
			}
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(features...)
				switch mode {
				case "capability absent", "receipt capability absent":
				case "busy":
					o.want(wireObject{"type": "reserve"})
					o.reply(wireObject{"type": "error", "message": "session already has a controller or reservation"})
				default:
					o.bind()
				}
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			var controller Controller
			switch mode {
			case "capability absent", "receipt capability absent":
			case "busy":
				if _, err := client.AcquireController(t.Context()); !errors.Is(err, ErrControllerBusy) {
					t.Fatalf("contention = %v", err)
				}
			default:
				controller = bindDirectFixture(t, client)
			}
			target, text, want := request, directText, ErrInvalidInput
			switch mode {
			case "capability absent", "receipt capability absent":
				want = ErrUnsupported
			case "busy":
				want = ErrStaleController
			case "foreign controller":
				controller.client, want = &Client{}, ErrStaleController
			case "stale generation":
				target.Generation, want = 8, ErrStaleController
			case "oversized generation":
				target.Generation = math.MaxInt64 + 1
			case "zero boundary":
				target.Watermark = DirectWatermark{}
			case "oversized boundary":
				target.Watermark.End = math.MaxInt64 + 1
			case "wrong owner":
				target.Owner.InstanceID, want = testSession, ErrIdentity
			case "text changed":
				text += " changed"
			}
			if got, err := client.SubmitDirect(t.Context(), controller, target, text); !errors.Is(err, want) || got != (DirectReceipt{}) {
				t.Fatalf("preflight = %+v, %v, want %v", got, err, want)
			}
		})
	}
}

func TestDirectLostReplyAndImmediateErrorHaveNoScopedProof(t *testing.T) {
	request := directFixtureRequest(t)
	for _, mode := range []string{"lost reply", "immediate error"} {
		t.Run(mode, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(DirectSubmitCapability, "control", "receipts")
				o.bind()
				o.want(directWireRequest(request))
				if mode == "immediate error" {
					o.reply(wireObject{"type": "error", "id": request.RequestID, "message": "conflicting request ID"})
					o.wantClose()
				}
			})
			client := dialTestOwner(t, socket)
			controller := bindDirectFixture(t, client)
			want := io.EOF
			if mode == "immediate error" {
				want = ErrRefused
			}
			if got, err := client.SubmitDirect(t.Context(), controller, request, directText); !errors.Is(err, want) ||
				got != (DirectReceipt{Request: request, Status: Unknown}) {
				t.Fatalf("unproved submission = %+v, %v", got, err)
			}
		})
	}
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(DirectSubmitCapability, "receipts")
		o.want(wireObject{"type": "receipt", "id": request.RequestID})
		o.reply(directWireReceipt(request, Committed, 12, "input_received"))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	if got, err := client.LookupDirectReceipt(t.Context(), request); err != nil ||
		got != (DirectReceipt{Request: request, Scoped: true, Status: Committed, Sequence: 12, Event: "input_received"}) {
		t.Fatalf("same owner passive lookup = %+v, %v", got, err)
	}
}

func TestDirectReceiptClosedShapes(t *testing.T) {
	for _, test := range []struct {
		name     string
		status   ReceiptStatus
		seq      uint64
		frontier uint64
		event    string
		lookup   bool
		edit     func(wireObject)
		ok       bool
		scoped   bool
	}{
		{name: "pending", status: Pending, ok: true, scoped: true},
		{name: "committed", status: Committed, seq: 12, event: "input_received", ok: true, scoped: true},
		{name: "refused diagnosis", status: Rejected, event: "not yet eligible", ok: true, scoped: true},
		{name: "scoped uncertainty with empty detail", status: Unknown, ok: true, scoped: true},
		{name: "bare lookup miss", status: Unknown, lookup: true, ok: true, edit: func(m wireObject) {
			for _, name := range []string{"expected", "operation", "seq", "event", "draft_cleared"} {
				delete(m, name)
			}
		}},
		{name: "bare send uncertainty", status: Unknown, edit: func(m wireObject) {
			for _, name := range []string{"expected", "operation", "seq", "event", "draft_cleared"} {
				delete(m, name)
			}
		}},
		{name: "wrong operation", status: Pending, edit: func(m wireObject) { m["operation"] = "submit" }},
		{name: "wrong id", status: Pending, edit: func(m wireObject) { m["id"] = testQueue }},
		{name: "wrong instance", status: Pending, edit: func(m wireObject) { m["expected"].(wireObject)["instance"] = testSession }},
		{name: "wrong generation", status: Pending, edit: func(m wireObject) { m["expected"].(wireObject)["generation"] = 8 }},
		{name: "wrong text digest", status: Pending, edit: func(m wireObject) { m["expected"].(wireObject)["text_sha256"] = strings.Repeat("b", 64) }},
		{name: "wrong boundary", status: Pending, edit: func(m wireObject) { m["expected"].(wireObject)["watermark"].(wireObject)["end"] = 1501 }},
		{name: "extra boundary field", status: Pending, edit: func(m wireObject) { m["expected"].(wireObject)["watermark"].(wireObject)["other"] = 1 }},
		{name: "pending with settled field", status: Pending, edit: func(m wireObject) { m["seq"] = 0 }},
		{name: "zero commit sequence", status: Committed, event: "input_received"},
		{name: "unchanged commit sequence", status: Committed, seq: 11, event: "input_received"},
		{name: "lower commit sequence", status: Committed, seq: 10, event: "input_received"},
		{name: "skipped commit sequence", status: Committed, seq: 13, event: "input_received"},
		{name: "last signed successor", status: Committed, frontier: math.MaxInt64 - 1, seq: math.MaxInt64, event: "input_received", ok: true, scoped: true},
		{name: "unchanged at signed limit", status: Committed, frontier: math.MaxInt64, seq: math.MaxInt64, event: "input_received"},
		{name: "overflow commit sequence", status: Committed, frontier: math.MaxInt64, seq: math.MaxInt64 + 1, event: "input_received"},
		{name: "pending at signed limit", status: Pending, frontier: math.MaxInt64, ok: true, scoped: true},
		{name: "refused at signed limit", status: Rejected, frontier: math.MaxInt64, event: "frontier changed", ok: true, scoped: true},
		{name: "wrong commit event", status: Committed, seq: 12, event: "steering_added"},
		{name: "draft changed", status: Committed, seq: 12, event: "input_received", edit: func(m wireObject) { m["draft_cleared"] = 1 }},
		{name: "extra terminal field", status: Committed, seq: 12, event: "input_received", edit: func(m wireObject) { m["other"] = 1 }},
		{name: "discarded is not direct", status: Discarded},
		{name: "refusal with sequence", status: Rejected, seq: 12, event: "refused"},
		{name: "oversized detail", status: Unknown, event: strings.Repeat("x", 256)},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := directFixtureRequest(t)
			if test.frontier != 0 {
				request.Watermark.Sequence = test.frontier
			}
			reply := directWireReceipt(request, test.status, test.seq, test.event)
			if test.edit != nil {
				test.edit(reply)
			}
			data, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := decodeObject(data)
			if err != nil {
				t.Fatal(err)
			}
			got, err := decodeDirectReceipt(decoded, request, test.lookup)
			if !test.ok {
				if !errors.Is(err, ErrProtocol) || got != (DirectReceipt{}) {
					t.Fatalf("malformed receipt = %+v, %v", got, err)
				}
				return
			}
			if err != nil || got.Status != test.status || got.Scoped != test.scoped ||
				got.ScopedFor(request) != test.scoped {
				t.Fatalf("receipt = %+v, %v", got, err)
			}
		})
	}
}

func TestDirectReceiptRejectsDuplicateNestedFields(t *testing.T) {
	request := directFixtureRequest(t)
	data, err := json.Marshal(directWireReceipt(request, Committed, 12, "input_received"))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"generation":7`, `"seq":11`} {
		duplicate := strings.Replace(string(data), field, field+","+field, 1)
		reply, err := decodeObject([]byte(duplicate))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodeDirectReceipt(reply, request, true); !errors.Is(err, ErrProtocol) {
			t.Fatalf("duplicate %s accepted: %v", field, err)
		}
	}
}

func TestGuardedDirectReceiptRequiresExactExpectationShape(t *testing.T) {
	guarded := directFixtureRequest(t, directRevision)
	legacy := directFixtureRequest(t)
	for _, test := range []struct {
		name   string
		target DirectRequest
		reply  wireObject
		lookup bool
		valid  bool
		scoped bool
	}{
		{name: "pending", target: guarded, reply: directWireReceipt(guarded, Pending, 0, ""), valid: true, scoped: true},
		{name: "scoped unknown", target: guarded, reply: directWireReceipt(guarded, Unknown, 0, "append uncertain"), valid: true, scoped: true},
		{name: "rejected", target: guarded, reply: directWireReceipt(guarded, Rejected, 0, "guard refused"), valid: true, scoped: true},
		{name: "committed", target: guarded, reply: directWireReceipt(guarded, Committed, 12, "input_received"), valid: true, scoped: true},
		{name: "bare lookup miss", target: guarded, lookup: true,
			reply: wireObject{"type": "result", "id": testRequest, "status": Unknown}, valid: true},
		{name: "guard omitted", target: guarded, reply: directWireReceipt(legacy, Pending, 0, "")},
		{name: "guard injected into legacy", target: legacy, reply: directWireReceipt(guarded, Pending, 0, "")},
		{name: "guard crossed", target: guarded, reply: func() wireObject {
			reply := directWireReceipt(guarded, Pending, 0, "")
			reply["expected"].(wireObject)["protected_direct_revision"] = strings.Repeat("d", 64)
			return reply
		}()},
	} {
		t.Run(test.name, func(t *testing.T) {
			data, err := json.Marshal(test.reply)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := decodeObject(data)
			if err != nil {
				t.Fatal(err)
			}
			got, err := decodeDirectReceipt(decoded, test.target, test.lookup)
			if test.valid {
				if err != nil || got.Status == "" || got.Scoped != test.scoped ||
					(got.Scoped && !got.ScopedFor(test.target)) {
					t.Fatalf("guarded receipt = %+v, %v", got, err)
				}
				return
			}
			if !errors.Is(err, ErrProtocol) || got != (DirectReceipt{}) {
				t.Fatalf("malformed guarded receipt = %+v, %v", got, err)
			}
		})
	}

	data, err := json.Marshal(directWireReceipt(guarded, Pending, 0, ""))
	if err != nil {
		t.Fatal(err)
	}
	field := `"protected_direct_revision":"` + directRevision + `"`
	duplicate := strings.Replace(string(data), field, field+","+field, 1)
	reply, err := decodeObject([]byte(duplicate))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeDirectReceipt(reply, guarded, false); !errors.Is(err, ErrProtocol) {
		t.Fatalf("duplicate guarded expectation accepted: %v", err)
	}
}
