package ownerlaunch

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestIndexActivityPhase(t *testing.T) {
	for _, tc := range []struct {
		name   string
		active bool
		kinds  []uint16
		want   string
	}{
		{"active", true, []uint16{128, 224, 98}, "compacting"},
		{"done", true, []uint16{224, 226}, ""},
		{"interrupted", true, []uint16{224, 225, 160}, ""},
		{"provider error", false, []uint16{128, 160, 163, 135, 210}, "response_failed"},
		{"compact error", false, []uint16{128, 224, 225, 135}, "compaction_failed"},
		{"other error", false, []uint16{128, 135}, "failed"},
		{"new turn", true, []uint16{163, 135, 128}, ""},
		{"later success", false, []uint16{163, 135, 128, 165, 132}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := make([]byte, 112)
			copy(data, "SNAGIDX")
			le := binary.LittleEndian
			le.PutUint16(data[10:], 2)
			le.PutUint32(data[12:], 112)
			le.PutUint32(data[16:], 96)
			le.PutUint32(data[20:], 32)
			digest := sha256.Sum256(data[:80])
			copy(data[80:], digest[:])
			seq := uint64(0)
			for _, kind := range append(make([]uint16, 65), tc.kinds...) {
				seq++
				var entry [96]byte
				le.PutUint64(entry[:], seq)
				le.PutUint16(entry[20:], kind)
				digest = sha256.Sum256(append(data[48:80:80], entry[:64]...))
				copy(entry[64:], digest[:])
				data = append(data, entry[:]...)
				for i := seq; i%2 == 0; i /= 2 {
					data = append(data, make([]byte, 32)...)
				}
			}
			id := strings.Repeat("0", 32)
			state := sessionview.State{Sequence: seq, SHA256: strings.Repeat("0", 64), Active: tc.active}
			if got := indexActivityPhase(bytes.NewReader(data), id, state); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
			state.SHA256 = strings.Repeat("1", 64)
			if indexActivityPhase(bytes.NewReader(data), id, state) != "" {
				t.Fatal("crossed digest")
			}
			state.SHA256 = strings.Repeat("0", 64)
			data[activityOffset(seq)+20] ^= 1
			if indexActivityPhase(bytes.NewReader(data), id, state) != "" {
				t.Fatal("corrupt index")
			}
		})
	}
}
