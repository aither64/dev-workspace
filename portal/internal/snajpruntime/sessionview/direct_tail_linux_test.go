package sessionview

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

var (
	tailCut   = DirectWatermark{Sequence: 18, End: 2400, SHA256: strings.Repeat("d", 64)}
	tailPrior = DirectWatermark{Sequence: 11, End: 1500, SHA256: strings.Repeat("a", 64)}
)

const (
	tailTurn     = "986543210abcdef0986543210abcdef0"
	tailResponse = "876543210abcdef0876543210abcdef0"
	tailUserID   = "event/13/input_received" // Input follows a checkpoint after the prior cut.
	tailUserText = "Question <redacted:secret>\nwith Unicode 日本語."
	tailPreview  = "answer <redacted:secret> "
)

func tailState(cut DirectWatermark, turn string) wireObject {
	state := nativeState(int(cut.Sequence), int(cut.End), cut.SHA256, turn != "")
	state["state"].(wireObject)["active_turn_id"] = nil
	if turn != "" {
		state["state"].(wireObject)["active_turn_id"] = turn
	}
	return state
}

func tailWireRequest(cut DirectWatermark) wireObject {
	return wireObject{"type": "direct_tail", "session": testSession, "instance": testInstance, "watermark": cut}
}

func tailWireStatus(status string) wireObject {
	return wireObject{"type": "direct_tail", "status": status}
}

func tailWireOK(cut DirectWatermark) (wireObject, wireObject) {
	reply := tailWireRequest(cut)
	reply["status"] = "ok"
	body := wireObject{
		"preceding": tailPrior, "input_seq": 13, "origin": "submit", "request": testRequest,
		"turn_id": tailTurn, "response_id": tailResponse, "policy": 1,
		"phase": "active", "end_seq": nil,
		"user":    wireObject{"id": tailUserID, "role": "user", "text": tailUserText},
		"preview": wireObject{"id": tailResponse + "/0", "text": tailPreview, "clipped": false},
	}
	reply["tail"] = body
	return reply, body
}

func observeTailState(t *testing.T, client *Client, cut DirectWatermark, turn string) {
	t.Helper()
	state, err := client.NextState(t.Context())
	if err != nil || state.Sequence != cut.Sequence || state.End != cut.End || state.SHA256 != cut.SHA256 || state.ActiveTurnID != turn {
		t.Fatalf("initial observation = %+v, %v", state, err)
	}
}

func assertNoDirectTail(t *testing.T, tail DirectTail, present bool, err, want error) {
	t.Helper()
	if tail != (DirectTail{}) || present || !errors.Is(err, want) {
		t.Fatalf("result leaked data or changed disposition: present %v, error %v (want %v)", present, err, want)
	}
}

func TestDirectTailExactPhases(t *testing.T) {
	for _, tc := range []struct {
		name     string
		phase    DirectTailPhase
		turn     string
		response string
		end      uint64
		initial  bool
		terminal bool
		user     bool
		preview  bool
	}{
		{name: "first pending before turn", phase: DirectTailPending, initial: true},
		{name: "terminal pending with turn", phase: DirectTailPending, turn: tailTurn, terminal: true},
		{name: "first active preview", phase: DirectTailActive, turn: tailTurn, response: tailResponse, initial: true, user: true, preview: true},
		{name: "later active status only", phase: DirectTailActive, turn: tailTurn, response: tailResponse},
		{name: "terminal active prompt", phase: DirectTailActive, turn: tailTurn, response: tailResponse, terminal: true, user: true},
		{name: "interrupted prompt", phase: DirectTailInterrupted, turn: tailTurn, response: tailResponse, end: 17, user: true},
		{name: "failed before response", phase: DirectTailFailed, turn: tailTurn, end: 18},
		{name: "failed with masked prompt", phase: DirectTailFailed, turn: tailTurn, response: tailResponse, end: 18, user: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply, body := tailWireOK(tailCut)
			body["phase"], body["turn_id"], body["response_id"] = tc.phase, nil, nil
			if tc.turn != "" {
				body["turn_id"] = tc.turn
			}
			if tc.response != "" {
				body["response_id"] = tc.response
			}
			want := DirectTail{Owner: testIdentity, Watermark: tailCut, Preceding: &tailPrior,
				Origin: DirectTailSubmit, RequestID: testRequest, InputSeq: 13, Policy: 1,
				Phase: tc.phase, TurnID: tc.turn, ResponseID: tc.response, EndSeq: tc.end}
			observedTurn := tc.turn
			if tc.end != 0 {
				observedTurn, body["end_seq"] = "", tc.end
			}
			if tc.initial {
				body["preceding"], want.Preceding = nil, nil
			}
			if tc.terminal {
				body["origin"], want.Origin, want.RequestID = "terminal", DirectTailTerminal, ""
				delete(body, "request")
			}
			if tc.user {
				want.User = &DirectTailUser{ID: tailUserID, Text: tailUserText}
			} else {
				body["user"] = nil
			}
			if tc.preview {
				want.Preview = &DirectTailPreview{ID: tailResponse + "/0", Text: tailPreview}
			} else {
				body["preview"] = nil
			}
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(DirectTailCapability)
				o.reply(tailState(tailCut, observedTurn))
				o.want(tailWireRequest(tailCut))
				o.reply(reply)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			observeTailState(t, client, tailCut, observedTurn)
			got, present, err := client.ReadDirectTail(t.Context(), testIdentity, tailCut)
			if err != nil || !present || !reflect.DeepEqual(got, want) {
				t.Fatalf("observation = %+v, present %v, error %v", got, present, err)
			}
		})
	}
}

func TestDirectTailPreflightWritesNothing(t *testing.T) {
	for _, name := range []string{"old owner", "no observation", "session mismatch", "instance mismatch", "zero cut", "bad hash", "large cut", "stale sequence", "stale end", "stale digest"} {
		t.Run(name, func(t *testing.T) {
			features, owner, cut, want := []string{DirectTailCapability}, testIdentity, tailCut, ErrDirectTailStale
			switch name {
			case "old owner":
				features, want = nil, ErrUnsupported
			case "no observation":
				want = ErrDirectTailUnavailable
			case "session mismatch":
				owner.SessionID, want = testInstance, ErrIdentity
			case "instance mismatch":
				owner.InstanceID, want = testSession, ErrIdentity
			case "zero cut":
				cut, want = DirectWatermark{}, ErrDirectTailInvalid
			case "bad hash":
				cut.SHA256, want = strings.ToUpper(cut.SHA256), ErrDirectTailInvalid
			case "large cut":
				cut.End, want = math.MaxInt64+1, ErrDirectTailInvalid
			case "stale sequence":
				cut.Sequence++
			case "stale end":
				cut.End++
			case "stale digest":
				cut.SHA256 = tailPrior.SHA256
			}
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(features...)
				o.reply(tailState(tailCut, tailTurn))
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			if name != "no observation" && name != "old owner" {
				observeTailState(t, client, tailCut, tailTurn)
			}
			got, present, err := client.ReadDirectTail(t.Context(), owner, cut)
			assertNoDirectTail(t, got, present, err, want)
			if name == "old owner" || name == "no observation" {
				observeTailState(t, client, tailCut, tailTurn)
			}
		})
	}
}

func TestDirectTailSameCutRevocationAndStatuses(t *testing.T) {
	reply, _ := tailWireOK(tailCut)
	cases := []struct {
		wire wireObject
		want error
	}{
		{tailWireStatus("unavailable"), ErrDirectTailUnavailable},
		{tailWireStatus("empty"), nil},
		{tailWireStatus("conflict"), ErrDirectTailStale},
		{tailWireStatus("invalid"), ErrDirectTailInvalid},
		{wireObject{"type": "error", "message": "owner refused"}, ErrRefused},
	}
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(DirectTailCapability)
		o.reply(tailState(tailCut, tailTurn))
		o.want(tailWireRequest(tailCut))
		o.reply(reply)
		for _, tc := range cases {
			o.want(tailWireRequest(tailCut))
			o.reply(tc.wire)
		}
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	observeTailState(t, client, tailCut, tailTurn)
	got, present, err := client.ReadDirectTail(t.Context(), testIdentity, tailCut)
	if err != nil || !present || got.User == nil || got.Preview == nil {
		t.Fatalf("positive observation missing: present %v, error %v", present, err)
	}
	// No more state pushes. Revocation at the same W must replace the old result.
	for _, tc := range cases {
		got, present, err = client.ReadDirectTail(t.Context(), testIdentity, tailCut)
		assertNoDirectTail(t, got, present, err, tc.want)
	}
}

func TestDirectTailPreservesStateReceiptAndController(t *testing.T) {
	request := directFixtureRequest(t)
	cut := DirectWatermark{Sequence: request.Watermark.Sequence + 1, End: 1600, SHA256: strings.Repeat("b", 64)}
	advanced := DirectWatermark{Sequence: cut.Sequence + 1, End: 1700, SHA256: strings.Repeat("c", 64)}
	reply, body := tailWireOK(cut)
	body["input_seq"], body["phase"], body["response_id"] = cut.Sequence, "pending", nil
	body["user"], body["preview"] = nil, nil
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(DirectTailCapability, DirectSubmitCapability, "control", "receipts", "cancel", "detach")
		o.bind()
		o.reply(tailState(request.Watermark, ""))
		o.want(directWireRequest(request))
		o.reply(directWireReceipt(request, Pending, 0, ""))
		o.reply(tailState(cut, tailTurn))
		o.want(tailWireRequest(cut))
		o.reply(directWireReceipt(request, Committed, cut.Sequence, "input_received"))
		o.reply(tailState(advanced, tailTurn))
		o.reply(reply)
		o.want(wireObject{"type": "cancel", "generation": request.Generation})
		o.reply(wireObject{"type": "control", "intent": "cancel"})
		o.want(wireObject{"type": "detach", "generation": request.Generation})
		o.reply(wireObject{"type": "detached"})
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	controller := bindDirectFixture(t, client)
	observeTailState(t, client, request.Watermark, "")
	if pending, err := client.SubmitDirect(t.Context(), controller, request, directText); err != nil || pending.Status != Pending {
		t.Fatalf("fixture submit did not go pending: %v", err)
	}
	observeTailState(t, client, cut, tailTurn)
	got, present, err := client.ReadDirectTail(t.Context(), testIdentity, cut)
	assertNoDirectTail(t, got, present, err, ErrDirectTailStale)
	observeTailState(t, client, advanced, tailTurn)
	settled, err := client.AwaitDirectReceipt(t.Context(), request)
	want := DirectReceipt{Request: request, Scoped: true, Status: Committed, Sequence: cut.Sequence, Event: "input_received"}
	if err != nil || settled != want {
		t.Fatalf("interleaved settlement = %+v, %v", settled, err)
	}
	if err := client.RequestCancel(t.Context(), controller); err != nil {
		t.Fatal(err)
	}
	if err := client.Detach(t.Context(), controller); err != nil {
		t.Fatal(err)
	}
}

func TestDirectTailRejectsSameCutTurnRace(t *testing.T) {
	reply, _ := tailWireOK(tailCut)
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(DirectTailCapability)
		o.reply(tailState(tailCut, tailTurn))
		o.want(tailWireRequest(tailCut))
		o.reply(tailState(tailCut, ""))
		o.reply(reply)
		o.want(tailWireRequest(tailCut))
		o.reply(tailWireStatus("empty"))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	observeTailState(t, client, tailCut, tailTurn)
	got, present, err := client.ReadDirectTail(t.Context(), testIdentity, tailCut)
	assertNoDirectTail(t, got, present, err, ErrDirectTailStale)
	observeTailState(t, client, tailCut, "")
	got, present, err = client.ReadDirectTail(t.Context(), testIdentity, tailCut)
	assertNoDirectTail(t, got, present, err, nil)
}

func TestDirectTailRejectsMalformedReplyAndCloses(t *testing.T) {
	for _, name := range []string{
		"missing envelope", "extra envelope", "foreign session", "foreign instance", "crossed watermark",
		"duplicate watermark", "extra watermark", "zero watermark", "overflow watermark", "other status", "negative with text",
		"missing body", "null body", "duplicate body", "extra body", "policy", "input zero", "input future", "input overflow",
		"missing preceding", "preceding sequence", "preceding offset", "preceding hash", "unknown origin", "missing request", "null request",
		"terminal request", "terminal initial", "missing turn", "invalid turn", "wrong observed turn", "missing response", "wrong response",
		"unknown phase", "pending response", "active with end", "end without turn", "end at input", "end beyond cut", "end on active state",
		"missing user", "duplicate user", "wrong role", "wrong user id", "user without response", "user NUL", "user overflow", "user null text",
		"missing preview", "duplicate preview", "preview without user", "preview after end", "wrong preview id", "bad clipped",
		"empty preview", "preview overflow", "lone high escape", "lone low escape", "reversed escapes", "invalid utf8",
	} {
		t.Run(name, func(t *testing.T) {
			reply, body := tailWireOK(tailCut)
			user, preview := body["user"].(wireObject), body["preview"].(wireObject)
			switch name {
			case "missing envelope":
				delete(reply, "session")
			case "extra envelope":
				reply["extra"] = true
			case "foreign session":
				reply["session"] = testInstance
			case "foreign instance":
				reply["instance"] = testSession
			case "crossed watermark":
				reply["watermark"] = tailPrior
			case "duplicate watermark":
				reply["watermark"] = json.RawMessage(`{"seq":18,"seq":18,"end":2400,"sha256":"` + tailCut.SHA256 + `"}`)
			case "extra watermark":
				reply["watermark"] = wireObject{"seq": tailCut.Sequence, "end": tailCut.End, "sha256": tailCut.SHA256, "extra": true}
			case "zero watermark":
				reply["watermark"] = DirectWatermark{}
			case "overflow watermark":
				reply["watermark"] = DirectWatermark{Sequence: math.MaxInt64 + 1, End: tailCut.End, SHA256: tailCut.SHA256}
			case "other status":
				reply = tailWireStatus("pending")
			case "negative with text":
				reply = tailWireStatus("unavailable")
				reply["tail"] = body
			case "missing body":
				delete(reply, "tail")
			case "null body":
				reply["tail"] = nil
			case "duplicate body":
				reply["tail"] = json.RawMessage(`{"phase":"active","phase":"active"}`)
			case "extra body":
				body["extra"] = true
			case "policy":
				body["policy"] = 2
			case "input zero":
				body["input_seq"] = 0
			case "input future":
				body["input_seq"] = tailCut.Sequence + 1
			case "input overflow":
				body["input_seq"] = uint64(math.MaxInt64) + 1
			case "missing preceding":
				delete(body, "preceding")
			case "preceding sequence":
				body["preceding"] = DirectWatermark{Sequence: 13, End: tailPrior.End, SHA256: tailPrior.SHA256}
			case "preceding offset":
				body["preceding"] = DirectWatermark{Sequence: tailPrior.Sequence, End: tailCut.End, SHA256: tailPrior.SHA256}
			case "preceding hash":
				body["preceding"] = DirectWatermark{Sequence: tailPrior.Sequence, End: tailPrior.End, SHA256: "wrong"}
			case "unknown origin":
				body["origin"] = "queue"
			case "missing request":
				delete(body, "request")
			case "null request":
				body["request"] = nil
			case "terminal request":
				body["origin"], body["request"] = "terminal", nil
			case "terminal initial":
				body["origin"], body["preceding"] = "terminal", nil
				delete(body, "request")
			case "missing turn":
				delete(body, "turn_id")
			case "invalid turn":
				body["turn_id"] = strings.ToUpper(tailTurn)
			case "wrong observed turn":
				body["turn_id"] = testRequest
			case "missing response":
				delete(body, "response_id")
			case "wrong response":
				body["response_id"] = nil
			case "unknown phase":
				body["phase"] = "completed"
			case "pending response":
				body["phase"], body["user"], body["preview"] = "pending", nil, nil
			case "active with end":
				body["end_seq"] = 17
			case "end without turn":
				body["phase"], body["end_seq"], body["turn_id"], body["preview"] = "failed", 17, nil, nil
			case "end at input":
				body["phase"], body["end_seq"], body["preview"] = "failed", 13, nil
			case "end beyond cut":
				body["phase"], body["end_seq"], body["preview"] = "failed", 19, nil
			case "end on active state":
				body["phase"], body["end_seq"], body["preview"] = "failed", 17, nil
			case "missing user":
				delete(body, "user")
			case "duplicate user":
				body["user"] = json.RawMessage(`{"id":"` + tailUserID + `","role":"user","text":"x","text":"y"}`)
			case "wrong role":
				user["role"] = "assistant"
			case "wrong user id":
				user["id"] = "event/12/input_received"
			case "user without response":
				body["phase"], body["end_seq"], body["preview"], body["response_id"] = "failed", 17, nil, nil
			case "user NUL":
				user["text"] = "before\x00after"
			case "user overflow":
				user["text"] = strings.Repeat("é", maxDirectTailText/2+1)
			case "user null text":
				user["text"] = nil
			case "missing preview":
				delete(body, "preview")
			case "duplicate preview":
				body["preview"] = json.RawMessage(`{"id":"` + tailResponse + `/0","text":"x","clipped":false,"clipped":false}`)
			case "preview without user":
				body["user"] = nil
			case "preview after end":
				body["phase"], body["end_seq"] = "interrupted", 17
			case "wrong preview id":
				preview["id"] = tailResponse + "/1"
			case "bad clipped":
				preview["clipped"] = "false"
			case "empty preview":
				preview["text"] = ""
			case "preview overflow":
				preview["text"] = strings.Repeat("<", maxDirectTailText+1)
			case "lone high escape":
				preview["text"] = json.RawMessage(`"\ud83d"`)
			case "lone low escape":
				preview["text"] = json.RawMessage(`"\ude00"`)
			case "reversed escapes":
				preview["text"] = json.RawMessage(`"\ude00\ud83d"`)
			case "invalid utf8":
				preview["text"] = json.RawMessage{'"', 0xff, '"'}
			}
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(DirectTailCapability)
				o.reply(tailState(tailCut, tailTurn))
				o.want(tailWireRequest(tailCut))
				o.reply(reply)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			observeTailState(t, client, tailCut, tailTurn)
			got, present, err := client.ReadDirectTail(t.Context(), testIdentity, tailCut)
			assertNoDirectTail(t, got, present, err, ErrProtocol)
			if _, err := client.NextState(t.Context()); !errors.Is(err, net.ErrClosed) {
				t.Fatalf("malformed reply left the client open: %v", err)
			}
		})
	}
}

func TestDirectTailFragmentedMaximumLiteral(t *testing.T) {
	reply, body := tailWireOK(tailCut)
	const clipped = "\n[preview truncated]"
	const userSuffix = "😀\\uＡ�\t\n\r" + clipped
	const previewSuffix = "😀�\t\n\r" + clipped
	user := strings.Repeat("<", maxDirectTailText-len(userSuffix)) + userSuffix
	preview := strings.Repeat("&", maxDirectTailText-len(previewSuffix)) + previewSuffix
	if len(user) != maxDirectTailText || len(preview) != maxDirectTailText {
		t.Fatal("fixture UTF-8 byte limit was miscomputed")
	}
	body["user"].(wireObject)["text"] = user
	body["preview"].(wireObject)["text"] = json.RawMessage(`"` +
		strings.Repeat(`\u0026`, maxDirectTailText-len(previewSuffix)) + `\ud83d\ude00\ufffd\t\n\r\n[preview truncated]"`)
	body["preview"].(wireObject)["clipped"] = true
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(DirectTailCapability)
		o.reply(tailState(tailCut, tailTurn))
		o.want(tailWireRequest(tailCut))
		// The existing framing helper fragments the maximally escaped strings.
		o.reply(reply)
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	observeTailState(t, client, tailCut, tailTurn)
	got, present, err := client.ReadDirectTail(t.Context(), testIdentity, tailCut)
	if err != nil || !present || got.User == nil || got.User.Text != user || got.Preview == nil ||
		got.Preview.Text != preview || !got.Preview.Clipped {
		t.Fatalf("fragmented reply lost literal text: present %v, error %v", present, err)
	}
}

func TestDirectTailRejectsUnconvertedControls(t *testing.T) {
	for _, row := range []string{"user", "preview"} {
		for _, tc := range []struct {
			name string
			text string
		}{
			{"NUL", "\x00"},
			{"C0", "\x1b"},
			{"DEL", "\x7f"},
			{"first C1", "\u0080"},
			{"NEL", "\u0085"},
			{"last C1", "\u009f"},
		} {
			t.Run(row+"/"+tc.name, func(t *testing.T) {
				reply, body := tailWireOK(tailCut)
				body[row].(wireObject)["text"] = "before" + tc.text + "after"
				socket := startOwner(t, func(o ownerFixture) {
					o.hello(DirectTailCapability)
					o.reply(tailState(tailCut, tailTurn))
					o.want(tailWireRequest(tailCut))
					o.reply(reply)
					o.wantClose()
				})
				client := dialTestOwner(t, socket)
				observeTailState(t, client, tailCut, tailTurn)
				got, present, err := client.ReadDirectTail(t.Context(), testIdentity, tailCut)
				assertNoDirectTail(t, got, present, err, ErrProtocol)
				if _, err := client.NextState(t.Context()); !errors.Is(err, net.ErrClosed) {
					t.Fatalf("malformed text left the client open: %v", err)
				}
			})
		}
	}
}

func TestDirectTailTransportLossAndDeadline(t *testing.T) {
	for _, mode := range []string{"close", "partial close", "cancel", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			started := make(chan struct{})
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(DirectTailCapability)
				o.reply(tailState(tailCut, tailTurn))
				o.want(tailWireRequest(tailCut))
				close(started)
				switch mode {
				case "partial close":
					if _, err := o.conn.Write(nativeFrame(0, 100, []byte(`{"type":"direct_tail",`))); err != nil {
						o.abort("write partial reply: %v", err)
					}
				case "cancel", "deadline":
					o.wantClose()
				}
			})
			client := dialTestOwner(t, socket)
			observeTailState(t, client, tailCut, tailTurn)
			switch mode {
			case "cancel":
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				go func() {
					defer close(done)
					got, present, err := client.ReadDirectTail(ctx, testIdentity, tailCut)
					if got != (DirectTail{}) || present || !errors.Is(err, context.Canceled) {
						t.Errorf("canceled read = present %v, error %v", present, err)
					}
				}()
				<-started
				if _, err := client.NextState(t.Context()); !errors.Is(err, ErrInProgress) {
					t.Fatalf("second operation crossed lock: %v", err)
				}
				cancel()
				<-done
			case "deadline":
				ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
				defer cancel()
				got, present, err := client.ReadDirectTail(ctx, testIdentity, tailCut)
				var timeout net.Error
				if got != (DirectTail{}) || present ||
					(!errors.Is(err, context.DeadlineExceeded) && !(errors.As(err, &timeout) && timeout.Timeout())) {
					t.Fatalf("bounded read = present %v, error %v", present, err)
				}
				<-started
			default:
				got, present, err := client.ReadDirectTail(t.Context(), testIdentity, tailCut)
				want := io.EOF
				if mode == "partial close" {
					want = io.ErrUnexpectedEOF
				}
				assertNoDirectTail(t, got, present, err, want)
			}
			if _, err := client.NextState(t.Context()); !errors.Is(err, net.ErrClosed) {
				t.Fatalf("lost transport left the client open: %v", err)
			}
		})
	}
}
