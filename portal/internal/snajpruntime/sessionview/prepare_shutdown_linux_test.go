package sessionview

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func shutdownFixtureRequest() PrepareShutdownRequest {
	return PrepareShutdownRequest{
		Owner: testIdentity, RequestID: testRequest, Generation: 7,
		Watermark: DirectWatermark{Sequence: 11, End: 1500, SHA256: strings.Repeat("a", 64)},
	}
}

func shutdownWireRequest(request PrepareShutdownRequest) wireObject {
	return wireObject{
		"type": PrepareShutdownCapability, "generation": request.Generation, "id": request.RequestID,
		"session": request.Owner.SessionID, "instance": request.Owner.InstanceID, "watermark": request.Watermark,
	}
}

func shutdownWireReceipt(request PrepareShutdownRequest, status ReceiptStatus) wireObject {
	reply := result(request.RequestID, status)
	reply["operation"] = PrepareShutdownCapability
	reply["expected"] = wireObject{
		"session": request.Owner.SessionID, "instance": request.Owner.InstanceID, "generation": request.Generation,
		"watermark": directWireWatermark(DirectRequest{Watermark: request.Watermark}),
	}
	if status != Pending {
		reply["draft_cleared"] = 0
	}
	return reply
}

func shutdownPrepared(request PrepareShutdownRequest, auth string) wireObject {
	reply := shutdownWireReceipt(request, Prepared)
	reply["watermark"] = directWireWatermark(DirectRequest{Watermark: request.Watermark})
	reply["direct_covered"] = true
	reply["initial_seq"] = uint64(1)
	reply["initial_request_id"] = strings.Repeat("4", 32)
	if auth != "" {
		reply["auth_revision"] = auth
	}
	return reply
}

func shutdownState(request PrepareShutdownRequest) wireObject {
	return nativeState(int(request.Watermark.Sequence), int(request.Watermark.End), request.Watermark.SHA256, false)
}

func TestPrepareShutdownRetainsExactBufferedProof(t *testing.T) {
	request := shutdownFixtureRequest()
	auth := strings.Repeat("b", 32) + ".1.2.3.4"
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(PrepareShutdownCapability, "control", "receipts")
		o.reply(shutdownState(request))
		o.bind()
		o.want(shutdownWireRequest(request))
		o.reply(shutdownWireReceipt(request, Pending))
		o.reply(shutdownPrepared(request, auth))
		o.reply(shutdownState(request))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	if state, err := client.NextState(t.Context()); err != nil || state.Sequence != request.Watermark.Sequence {
		t.Fatalf("initial idle state = %+v, %v", state, err)
	}
	controller := bindDirectFixture(t, client)
	got, err := client.PrepareShutdown(t.Context(), controller, request)
	if err != nil || got != (PrepareShutdownReceipt{Request: request, Scoped: true, Status: Pending}) {
		t.Fatalf("pending = %+v, %v", got, err)
	}
	if _, err := client.AwaitReceipt(t.Context(), request.RequestID); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("ordinary wait consumed shutdown preparation: %v", err)
	}
	if state, err := client.NextState(t.Context()); err != nil || state.Sequence != request.Watermark.Sequence {
		t.Fatalf("state after buffered preparation = %+v, %v", state, err)
	}
	want := PrepareShutdownReceipt{Request: request, Scoped: true, Status: Prepared, Proof: PrepareShutdownProof{
		Watermark: request.Watermark, DirectCovered: true, InitialSequence: 1,
		InitialRequestID: strings.Repeat("4", 32), AuthRevision: auth,
	}}
	if got, err = client.AwaitPrepareShutdownReceipt(t.Context(), request); err != nil || got != want {
		t.Fatalf("prepared = %+v, %v", got, err)
	}
}

func TestLookupPrepareShutdownReceiptIsPassiveAndExact(t *testing.T) {
	request := shutdownFixtureRequest()
	startup := StartupAnchor{Sequence: 1, End: 200, SHA256: strings.Repeat("a", 64), ContextSHA256: strings.Repeat("b", 64)}
	for _, mode := range []string{"pending", "prepared", "cold peer", "rejected", "missing"} {
		t.Run(mode, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(PrepareShutdownCapability, "receipts")
				o.want(wireObject{"type": "receipt", "id": request.RequestID})
				switch mode {
				case "pending":
					o.reply(shutdownWireReceipt(request, Pending))
				case "prepared":
					o.reply(shutdownPrepared(request, ""))
				case "cold peer":
					reply := shutdownPrepared(request, "")
					delete(reply, "initial_seq")
					delete(reply, "initial_request_id")
					reply["startup"] = startup
					reply["direct_covered"] = false
					o.reply(reply)
				case "rejected":
					reply := shutdownWireReceipt(request, Rejected)
					reply["seq"], reply["event"] = 0, "owner is not at the prepared frontier"
					o.reply(reply)
				default:
					o.reply(result(request.RequestID, Unknown))
				}
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			got, err := client.LookupPrepareShutdownReceipt(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "pending":
				if got != (PrepareShutdownReceipt{Request: request, Status: Pending, Scoped: true}) || !got.ScopedFor(request) {
					t.Fatalf("pending lookup = %+v", got)
				}
			case "prepared":
				if got.Status != Prepared || !got.Scoped || !got.Proof.DirectCovered || got.Proof.InitialRequestID == "" {
					t.Fatalf("prepared lookup = %+v", got)
				}
			case "cold peer":
				want := PrepareShutdownReceipt{Request: request, Scoped: true, Status: Prepared,
					Proof: PrepareShutdownProof{Watermark: request.Watermark, Startup: startup}}
				if got != want || !got.ScopedFor(request) {
					t.Fatalf("cold peer lookup = %+v, want %+v", got, want)
				}
			case "rejected":
				if got.Status != Rejected || !got.Scoped || got.Detail == "" {
					t.Fatalf("rejected lookup = %+v", got)
				}
			default:
				if got != (PrepareShutdownReceipt{Request: request, Status: Unknown}) {
					t.Fatalf("bare lookup miss = %+v", got)
				}
			}
		})
	}
}

func TestPrepareShutdownReceiptRejectsWrongShape(t *testing.T) {
	request := shutdownFixtureRequest()
	for _, test := range []struct {
		name   string
		status ReceiptStatus
		lookup bool
		mutate func(wireObject)
	}{
		{"pending with terminal draft field", Pending, false, func(reply wireObject) { reply["draft_cleared"] = 0 }},
		{"pending unexpected proof", Pending, true, func(reply wireObject) { reply["direct_covered"] = true }},
		{"pending wrong operation", Pending, true, func(reply wireObject) { reply["operation"] = "submit_direct" }},
		{"pending wrong id", Pending, false, func(reply wireObject) { reply["id"] = strings.Repeat("4", 32) }},
		{"pending wrong generation", Pending, false, func(reply wireObject) {
			reply["expected"].(wireObject)["generation"] = request.Generation + 1
		}},
		{"pending wrong boundary", Pending, true, func(reply wireObject) {
			reply["expected"].(wireObject)["watermark"].(wireObject)["end"] = request.Watermark.End + 1
		}},
		{"prepared missing draft field", Prepared, false, func(reply wireObject) { delete(reply, "draft_cleared") }},
		{"rejected nonzero draft field", Rejected, true, func(reply wireObject) { reply["draft_cleared"] = 1 }},
		{"bare live miss", Unknown, false, func(reply wireObject) {
			delete(reply, "operation")
			delete(reply, "expected")
			delete(reply, "draft_cleared")
		}},
		{"scoped passive miss", Unknown, true, func(wireObject) {}},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := shutdownWireReceipt(request, test.status)
			switch test.status {
			case Prepared:
				reply = shutdownPrepared(request, "")
			case Rejected:
				reply["seq"], reply["event"] = 0, "owner is not at the prepared frontier"
			}
			test.mutate(reply)
			data, err := jsonMarshalWire(reply)
			if err != nil {
				t.Fatal(err)
			}
			message, err := decodeObject(data)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := decodePrepareShutdownReceipt(message, request, test.lookup); !errors.Is(err, ErrProtocol) ||
				got != (PrepareShutdownReceipt{}) {
				t.Fatalf("invalid receipt accepted: %+v, %v", got, err)
			}
		})
	}
}

func TestPrepareShutdownRequiresSameIdleObservation(t *testing.T) {
	request := shutdownFixtureRequest()
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(PrepareShutdownCapability, "control", "receipts")
		o.reply(nativeState(int(request.Watermark.Sequence+1), int(request.Watermark.End+1), strings.Repeat("c", 64), false))
		o.bind()
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	if _, err := client.NextState(t.Context()); err != nil {
		t.Fatal(err)
	}
	controller := bindDirectFixture(t, client)
	if got, err := client.PrepareShutdown(t.Context(), controller, request); !errors.Is(err, ErrRefused) || got != (PrepareShutdownReceipt{}) {
		t.Fatalf("changed idle frontier = %+v, %v", got, err)
	}
}

func TestPrepareShutdownProofValidation(t *testing.T) {
	request := shutdownFixtureRequest()
	valid := shutdownPrepared(request, "")
	for _, mutate := range []func(wireObject){
		func(reply wireObject) { reply["direct_covered"] = "yes" },
		func(reply wireObject) { reply["initial_seq"] = request.Watermark.Sequence + 1 },
		func(reply wireObject) { reply["initial_request_id"] = strings.Repeat("A", 32) },
		func(reply wireObject) { reply["auth_revision"] = strings.Repeat("b", 32) + ".01.2.3.4" },
		func(reply wireObject) {
			reply["watermark"] = wireObject{"seq": 10, "end": 1500, "sha256": strings.Repeat("a", 64)}
		},
	} {
		reply := wireObject{}
		for key, value := range valid {
			reply[key] = value
		}
		mutate(reply)
		data, err := jsonMarshalWire(reply)
		if err != nil {
			t.Fatal(err)
		}
		message, err := decodeObject(data)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := decodePrepareShutdownReceipt(message, request, false); err == nil || got != (PrepareShutdownReceipt{}) {
			t.Fatalf("invalid proof accepted: %+v, %v", got, err)
		}
	}
}

func jsonMarshalWire(value wireObject) ([]byte, error) {
	return json.Marshal(value)
}

func TestPrepareShutdownPeerUsesTypedStartup(t *testing.T) {
	request := shutdownFixtureRequest()
	want := StartupAnchor{Sequence: 1, End: 200, SHA256: strings.Repeat("a", 64), ContextSHA256: strings.Repeat("b", 64)}
	fields := shutdownPrepared(request, "")
	delete(fields, "initial_seq")
	delete(fields, "initial_request_id")
	fields["direct_covered"] = true
	fields["startup"] = want
	decode := func() (PrepareShutdownReceipt, error) {
		raw, err := jsonMarshalWire(fields)
		if err != nil {
			t.Fatal(err)
		}
		message, err := decodeObject(raw)
		if err != nil {
			t.Fatal(err)
		}
		return decodePrepareShutdownReceipt(message, request, false)
	}
	got, err := decode()
	if err != nil || got.Proof.Startup != want || got.Proof.InitialSequence != 0 || got.Proof.InitialRequestID != "" {
		t.Fatalf("typed peer shutdown = %+v, %v", got, err)
	}
	auth := strings.Repeat("d", 32) + ".1.2.3.4"
	fields["auth_revision"] = auth
	got, err = decode()
	if err != nil || got.Proof.Startup != want || got.Proof.AuthRevision != auth {
		t.Fatalf("mixed peer shutdown = %+v, %v", got, err)
	}
	fields["auth_revision"] = ""
	if _, err := decode(); err == nil {
		t.Fatal("empty peer auth revision accepted")
	}
	fields["auth_revision"] = strings.Repeat("d", 32) + ".01.2.3.4"
	if _, err := decode(); err == nil {
		t.Fatal("malformed peer auth revision accepted")
	}
	fields["auth_revision"] = auth
	fields["initial_seq"] = 0
	if _, err := decode(); err == nil {
		t.Fatal("mixed startup and legacy initial fields accepted")
	}
	delete(fields, "initial_seq")
	fields["direct_covered"] = false
	if _, err := decode(); err == nil {
		t.Fatal("uncovered startup accepted with an auth revision")
	}
	delete(fields, "auth_revision")
	if got, err := decode(); err != nil || got.Proof.Startup != want || got.Proof.DirectCovered || got.Proof.AuthRevision != "" {
		t.Fatalf("cold peer shutdown = %+v, %v", got, err)
	}
}
