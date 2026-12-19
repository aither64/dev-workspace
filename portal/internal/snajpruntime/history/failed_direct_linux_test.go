package history

import (
	"encoding/json"
	"errors"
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
