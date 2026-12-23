package history

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
)

func TestPublicFailedDirectBindsExactProof(t *testing.T) {
	session := strings.Repeat("a", 32)
	bound := helperWatermark(pagingTestBound(17))
	request := publicFailedDirectRequest{
		publicDisplayRequest: publicDisplayRequest{
			Watermark: bound, Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"},
			Through: 17, InputSHA: strings.Repeat("b", 64),
		},
		FailedDirect: publicFailedDirectSelection{
			Sequence: 11, Predecessor: helperWatermark(pagingTestBound(10)), WireSHA256: strings.Repeat("c", 64),
		},
	}
	for _, name := range []string{"exact", "failure before clean bookkeeping", "wrong predecessor", "wrong inventory",
		"wrong owner", "wrong cut", "early failure", "future failure", "extra field", "unsupported"} {
		t.Run(name, func(t *testing.T) {
			reply := map[string]any{
				"type": "protected_failed_direct", "session": session, "request": request, "page_watermark": bound,
				"turn_id": strings.Repeat("d", 32), "failed_seq": uint64(17),
			}
			switch name {
			case "failure before clean bookkeeping":
				reply["failed_seq"] = uint64(16)
			case "early failure":
				reply["failed_seq"] = request.FailedDirect.Sequence
			case "future failure":
				reply["failed_seq"] = uint64(18)
			case "wrong predecessor":
				other := request
				other.FailedDirect.Predecessor = helperWatermark(pagingTestBound(9))
				reply["request"] = other
			case "wrong inventory":
				other := request
				other.InputSHA = strings.Repeat("e", 64)
				reply["request"] = other
			case "wrong owner":
				reply["session"] = strings.Repeat("e", 32)
			case "wrong cut":
				reply["page_watermark"] = helperWatermark(pagingTestBound(18))
			case "extra field":
				reply["diagnostic"] = "synthetic field outside the private proof"
			case "unsupported":
				reply = map[string]any{"type": "coverage_hold", "reason": "unsupported", "rows": []any{}}
			}
			wire, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			var want error
			switch name {
			case "exact", "failure before clean bookkeeping":
			case "unsupported":
				want = ErrProtectedUnsupported
			default:
				want = ErrSourceLost
			}
			if err := decodePublicFailedDirect(readProtectedObject(wire, 8), session, request); !errors.Is(err, want) {
				t.Fatalf("private failure proof = %v, want %v", err, want)
			}
		})
	}
}

func TestPublicFailedDirectRequestShapes(t *testing.T) {
	id := strings.Repeat("a", 32)
	instance := strings.Repeat("b", 32)
	frontier := Watermark{Sequence: math.MaxInt64 - 3, End: math.MaxInt64 - 10, SHA256: strings.Repeat("c", 64)}
	bound := helperWatermark(Watermark{Sequence: math.MaxInt64, End: math.MaxInt64, SHA256: strings.Repeat("d", 64)})
	maxFile := strconv.FormatUint(math.MaxUint64, 10)
	display := publicDisplayRequest{Watermark: bound, Directory: protectedFileID{maxFile, maxFile},
		Journal: protectedFileID{maxFile, maxFile}, Through: bound.Sequence, InputSHA: strings.Repeat("e", 64)}
	input := PublicFailedDirectInput{Sequence: frontier.Sequence + 1, Predecessor: frontier,
		WireSHA256: strings.Repeat("f", 64), RequestID: id, InstanceID: instance}
	legacy, legacyLimit, err := input.selection(FailedDirectLegacy)
	if err != nil {
		t.Fatal(err)
	}
	boundProof, boundLimit, err := input.selection(FailedDirectBound)
	if err != nil {
		t.Fatal(err)
	}
	oldBody, err := json.Marshal(publicFailedDirectRequest{display, legacy})
	if err != nil {
		t.Fatal(err)
	}
	newBody, err := json.Marshal(publicFailedDirectRequest{display, boundProof})
	if err != nil {
		t.Fatal(err)
	}
	suffix := `,"request_id":"` + id + `","instance":"` + instance + `"}}`
	if len(oldBody)+1 != 678 || len(newBody)+1 != 772 || len(newBody)-len(oldBody) != 94 ||
		legacyLimit != 768 || boundLimit-legacyLimit != 94 || len(newBody)+1 > boundLimit ||
		string(oldBody[:len(oldBody)-2])+suffix != string(newBody) {
		t.Fatalf("private request shapes drifted: legacy %d/%d, bound %d/%d",
			len(oldBody)+1, legacyLimit, len(newBody)+1, boundLimit)
	}
	for _, tc := range []struct {
		name, id, issuer string
		mode             FailedDirectProofMode
	}{
		{"unqualified", id, instance, 0},
		{"missing request", "", instance, FailedDirectBound},
		{"missing instance", id, "", FailedDirectBound},
		{"both missing", "", "", FailedDirectBound},
		{"noncanonical request", strings.ToUpper(id), instance, FailedDirectBound},
		{"noncanonical instance", id, instance[:31], FailedDirectBound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := input
			candidate.RequestID, candidate.InstanceID = tc.id, tc.issuer
			if _, _, err := candidate.selection(tc.mode); !errors.Is(err, ErrSourceLost) {
				t.Fatalf("unproved shape selected: %v", err)
			}
		})
	}
}

func TestPublicFailedDirectBoundExchange(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode FailedDirectProofMode
		want error
	}{
		{"legacy", FailedDirectLegacy, nil},
		{"bound", FailedDirectBound, nil},
		{"crossed-request", FailedDirectBound, ErrSourceLost},
		{"crossed-instance", FailedDirectBound, ErrSourceLost},
		{"stripped-pair", FailedDirectBound, ErrSourceLost},
		{"no-room-for-receipt", FailedDirectBound, ErrSourceLost},
		{"hold", FailedDirectBound, ErrProtectedUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			fixture := fakeAdmission(t, "failed-direct-"+tc.name)
			bound := pagingTestBound(24)
			source, err := preparePublicDisplayScope(pagingTestSource(t, pool, fixture, bound), PublicDisplayAdmission{
				InputSHA256: strings.Repeat("c", 64), ProtectedAdmission: ProtectedAdmission{InitialSequence: 2},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			input := PublicFailedDirectInput{Sequence: 11, Predecessor: pagingTestBound(10), WireSHA256: strings.Repeat("d", 64),
				RequestID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
			sel, limit, err := input.selection(tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			req := publicFailedDirectRequest{publicDisplayRequest: publicDisplayRequest{
				Watermark: helperWatermark(bound), Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"},
				Through: bound.Sequence, InputSHA: source.inputSHA256,
			}, FailedDirect: sel}
			if err := source.verifyFailedDirect(t.Context(), req, limit); !errors.Is(err, tc.want) {
				t.Fatalf("private result = %v, want %v", err, tc.want)
			}
			body, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			if got := traffic(t, fixture); got != "display-messages\n"+string(body)+"\n" {
				t.Fatal("private proof exchanged a different request or retried")
			}
		})
	}
}
