package ownerlaunch

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type indexedFixture struct {
	journal []byte
	entries [][]byte
}

func (f *indexedFixture) record(kind, version uint16, ts uint64, payload []byte) {
	le := binary.LittleEndian
	seq := uint64(len(f.entries) + 1)
	data := make([]byte, 224+len(payload))
	copy(data, "SNAGBAT")
	le.PutUint64(data[8:], uint64(len(data)))
	le.PutUint32(data[16:], 1)
	le.PutUint32(data[20:], 112)
	le.PutUint64(data[24:], seq)
	r := data[112:]
	le.PutUint64(r, uint64(32+len(payload)))
	le.PutUint64(r[8:], seq)
	le.PutUint64(r[16:], ts)
	le.PutUint16(r[24:], kind)
	le.PutUint16(r[26:], version)
	copy(r[32:], payload)
	copy(data[len(data)-80:], "SNAGEND")
	digest := sha256.Sum256(data[:len(data)-32])
	copy(data[len(data)-32:], digest[:])
	e := make([]byte, 96)
	le.PutUint64(e, seq)
	le.PutUint64(e[8:], uint64(len(f.journal)))
	le.PutUint32(e[16:], 112)
	le.PutUint16(e[20:], kind)
	copy(e[32:], digest[:])
	f.entries = append([][]byte{e}, f.entries...)
	for len(data) > 0 {
		n := min(len(data), 254)
		for _, part := range bytes.Split(data[:n], []byte{0}) {
			f.journal = append(f.journal, byte(len(part)+1))
			f.journal = append(f.journal, part...)
		}
		data = data[n:]
	}
	f.journal = append(f.journal, 0)
}

func TestTerminalResponseFailure(t *testing.T) {
	le := binary.LittleEndian
	f := indexedFixture{journal: make([]byte, 96)}
	p := make([]byte, 43)
	le.PutUint32(p[32:], 23)
	p[36], p[37] = 2, 1
	reason := "provider HTTP 429"
	le.PutUint32(p[39:], uint32(len(reason)))
	f.record(160, 2, 1000, append([]byte{0, 0}, p[:36]...))
	f.record(163, 1, 69944, append(p, reason...))
	if len(responseFailures(bytes.NewReader(f.journal), f.entries)) != 0 {
		t.Fatal("unsettled failure")
	}
	f.record(135, 1, 69945, make([]byte, 16))
	got := responseFailures(bytes.NewReader(f.journal), f.entries)
	if len(got) != 1 || got[0] != (ResponseFailure{At: 69944, Reason: "Provider returned HTTP 429", Cycle: 23, Retries: 1, Duration: 68944}) {
		t.Fatalf("failure: %+v", got)
	}
	if len(responseFailures(bytes.NewReader(f.journal[:len(f.journal)-1]), f.entries)) != 0 {
		t.Fatal("past cut")
	}
	f.entries[1][32] ^= 1
	if len(responseFailures(bytes.NewReader(f.journal), f.entries)) != 0 {
		t.Fatal("mismatched batch")
	}
	for _, msg := range []string{"provider HTTP 429 private", "private", "provider HTTP 999"} {
		if failureReason(2, msg) != "Provider request failed" {
			t.Fatal("exposed diagnostic")
		}
	}
	if failureReason(2, "provider timeout") != "Provider request timed out" {
		t.Fatal("lost transport cause")
	}
}

func TestRoomTimestamps(t *testing.T) {
	f := indexedFixture{journal: make([]byte, 96)}
	le := binary.LittleEndian
	event := make([]byte, 35)
	event[0], event[1] = 7, 16
	le.PutUint64(event[3:], 12345)
	le.PutUint64(event[27:], 41)
	f.record(215, 1, 99999, event)
	event[0] = 8
	f.record(208, 1, 99999, event)
	idx := make([]byte, 112)
	copy(idx, "SNAGIDX")
	le.PutUint16(idx[10:], 2)
	le.PutUint32(idx[12:], 112)
	le.PutUint32(idx[16:], 96)
	le.PutUint32(idx[20:], 32)
	sum := sha256.Sum256(idx[:80])
	copy(idx[80:], sum[:])
	for i := 1; i >= 0; i-- {
		entry := f.entries[i]
		hash := sha256.Sum256(append(idx[48:80:80], entry[:64]...))
		copy(entry[64:], hash[:])
		idx = append(idx, entry...)
	}
	// Page a long way behind the current cut with only two entries available.
	pin := JournalSnapshot{Owner: Owner{SessionID: strings.Repeat("0", 32)}, Sequence: 1000000000}
	msg := sessionview.IRCRow{Kind: "message", Seq: 1, Stream: strings.Repeat("0", 32), Sequence: 41}
	notice := msg
	notice.Kind, notice.Seq = "notice", 2
	rows := []sessionview.IRCRow{msg, notice, msg, msg, msg}
	rows[2].Sequence++
	rows[3].Stream = strings.Repeat("1", 32)
	rows[4].Kind = "notice"
	roomTimestamps(t.Context(), bytes.NewReader(idx), bytes.NewReader(f.journal), pin, rows)
	for i, row := range rows {
		if (i < 2 && row.Timestamp != "1970-01-01T00:00:12.345Z") || (i >= 2 && row.Timestamp != "") {
			t.Fatalf("row %d timestamp %q", i, row.Timestamp)
		}
	}
	idx[112+32] ^= 1
	f.journal[len(f.journal)-4] ^= 1
	rows = []sessionview.IRCRow{msg, notice}
	roomTimestamps(t.Context(), bytes.NewReader(idx), bytes.NewReader(f.journal), pin, rows)
	if rows[0] != msg || rows[1] != notice {
		t.Fatal("corrupt index or journal changed the page")
	}
}
