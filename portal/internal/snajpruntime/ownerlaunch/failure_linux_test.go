package ownerlaunch

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"testing"
)

func TestTerminalResponseFailure(t *testing.T) {
	le := binary.LittleEndian
	journal := make([]byte, 96)
	var entries [][]byte
	record := func(kind, version uint16, ts uint64, payload []byte) {
		seq := uint64(len(entries) + 1)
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
		le.PutUint64(e[8:], uint64(len(journal)))
		le.PutUint32(e[16:], 112)
		le.PutUint16(e[20:], kind)
		copy(e[32:], digest[:])
		entries = append([][]byte{e}, entries...)
		for len(data) > 0 {
			n := min(len(data), 254)
			for _, part := range bytes.Split(data[:n], []byte{0}) {
				journal = append(journal, byte(len(part)+1))
				journal = append(journal, part...)
			}
			data = data[n:]
		}
		journal = append(journal, 0)
	}
	p := make([]byte, 43)
	le.PutUint32(p[32:], 23)
	p[36], p[37] = 2, 1
	reason := "provider HTTP 429"
	le.PutUint32(p[39:], uint32(len(reason)))
	record(160, 2, 1000, append([]byte{0, 0}, p[:36]...))
	record(163, 1, 69944, append(p, reason...))
	if len(responseFailures(bytes.NewReader(journal), entries)) != 0 {
		t.Fatal("unsettled failure")
	}
	record(135, 1, 69945, make([]byte, 16))
	got := responseFailures(bytes.NewReader(journal), entries)
	if len(got) != 1 || got[0] != (ResponseFailure{At: 69944, Reason: "Provider returned HTTP 429", Cycle: 23, Retries: 1, Duration: 68944}) {
		t.Fatalf("failure: %+v", got)
	}
	if len(responseFailures(bytes.NewReader(journal[:len(journal)-1]), entries)) != 0 {
		t.Fatal("past cut")
	}
	entries[1][32] ^= 1
	if len(responseFailures(bytes.NewReader(journal), entries)) != 0 {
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
