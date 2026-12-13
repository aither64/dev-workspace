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
	reply["draft_cleared"] = 0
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
	for _, mode := range []string{"prepared", "rejected", "missing"} {
		t.Run(mode, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(PrepareShutdownCapability, "receipts")
				o.want(wireObject{"type": "receipt", "id": request.RequestID})
				switch mode {
				case "prepared":
					o.reply(shutdownPrepared(request, ""))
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
			case "prepared":
				if got.Status != Prepared || !got.Scoped || !got.Proof.DirectCovered || got.Proof.InitialRequestID == "" {
					t.Fatalf("prepared lookup = %+v", got)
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
