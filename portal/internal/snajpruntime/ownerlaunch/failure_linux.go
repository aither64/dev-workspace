package ownerlaunch

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"math"
	"strconv"

	"golang.org/x/sys/unix"
)

// ResponseFailure is optional presentation data. Never copy a journal string,
// a response ID, or partial model output into a public chat.
type ResponseFailure struct {
	At       uint64 `json:"at"`
	Reason   string `json:"reason"`
	Cycle    uint32 `json:"cycle"`
	Retries  byte   `json:"retries"`
	Duration uint64 `json:"duration,omitempty"`
}

func RecentResponseFailures(pin JournalSnapshot) []ResponseFailure {
	if !nativeID(pin.Owner.SessionID) || pin.End > math.MaxInt64 {
		return nil
	}
	dir, err := openStoppedSessionDir(StoppedJournalSnapshot{JournalSnapshot: pin})
	if err != nil {
		return nil
	}
	defer dir.Close()
	if id, err := privateJournalFD(dir, unix.S_IFDIR); err != nil || id != pin.Directory {
		return nil
	}
	idx, err := openStoppedAt(dir, "history.idx", unix.O_NONBLOCK)
	if err != nil {
		return nil
	}
	defer idx.Close()
	if _, err := privateJournalFD(idx, unix.S_IFREG); err != nil {
		return nil
	}
	journal, err := openStoppedAt(dir, "journal.bin", unix.O_NONBLOCK)
	if err != nil {
		return nil
	}
	defer journal.Close()
	if id, err := privateJournalFD(journal, unix.S_IFREG); err != nil || id != pin.Journal {
		return nil
	}
	entries := activityIndex(idx, pin.Owner.SessionID, pin.Sequence, pin.SHA256, 2048)
	return responseFailures(io.NewSectionReader(journal, 0, int64(pin.End)), entries)
}

// A failed attempt followed by recovery, fallback or another request is
// not a terminal failure. Read at most three adjacent triples per page.
func responseFailures(journal io.ReaderAt, entries [][]byte) []ResponseFailure {
	le := binary.LittleEndian
	var result []ResponseFailure
	probes := 0
	for i := 0; i+1 < len(entries) && probes < 3; i++ {
		end, fail := entries[i], entries[i+1]
		if le.Uint16(end[20:]) != 135 || le.Uint16(fail[20:]) != 163 || !bytes.Equal(end[24:32], fail[24:32]) {
			continue
		}
		probes++
		_, closed := indexedRecord(journal, new([16384]byte), end, 1)
		at, p := indexedRecord(journal, new([16384]byte), fail, 1)
		if len(closed) < 16 || len(p) < 43 || !bytes.Equal(closed[:16], p[:16]) || at == 0 || at > 8640000000000000 {
			continue
		}
		n := le.Uint32(p[39:])
		if n > 8192 || int(n) > len(p)-43 {
			continue
		}
		f := ResponseFailure{At: at, Reason: failureReason(p[36], string(p[43:43+n])), Cycle: le.Uint32(p[32:]), Retries: p[37]}
		if f.Reason == "" {
			continue
		}
		if i+2 < len(entries) && le.Uint16(entries[i+2][20:]) == 160 {
			started, prefix := indexedRecord(journal, new([16384]byte), entries[i+2], 2)
			if len(prefix) >= 38 && bytes.Equal(prefix[2:38], p[:36]) && started > 0 && started < at {
				f.Duration = at - started
			}
		}
		result = append(result, f)
	}
	return result
}

func failureReason(class byte, message string) string {
	switch class {
	case 1:
		return "Context limit reached"
	case 2:
		const prefix = "provider HTTP "
		if len(message) == len(prefix)+3 && message[:len(prefix)] == prefix {
			if status, err := strconv.Atoi(message[len(prefix):]); err == nil && status >= 300 && status <= 599 {
				return "Provider returned HTTP " + strconv.Itoa(status)
			}
		}
		switch message {
		case "provider timeout":
			return "Provider request timed out"
		case "provider DNS failure":
			return "Could not resolve the provider hostname"
		case "provider connection failed":
			return "Could not connect to the provider"
		case "provider incomplete response":
			return "Provider stream ended early"
		case "provider receive error":
			return "Lost the connection to the provider"
		case "provider empty response":
			return "Provider returned an empty response"
		case "provider stream failed":
			return "Provider reported a stream failure"
		}
		return "Provider request failed"
	case 3:
		return "Invalid provider response"
	case 6:
		return "Resource limit reached"
	case 7:
		return "Model output failed"
	case 8:
		return "Internal model error"
	}
	return ""
}

// Native single-record batches use zero-delimited frames, encoded in
// independent blocks of up to 254 bytes. Ignore compressed or future forms.
func indexedRecord(journal io.ReaderAt, buf *[16384]byte, entry []byte, version uint16) (uint64, []byte) {
	le := binary.LittleEndian
	off := le.Uint64(entry[8:])
	if off < 96 || off > math.MaxInt64-16384 || le.Uint32(entry[16:]) != 112 {
		return 0, nil
	}
	n, _ := journal.ReadAt(buf[:], int64(off))
	end := bytes.IndexByte(buf[:n], 0)
	if end < 0 {
		return 0, nil
	}
	data := buf[:0]
	for encoded := buf[:end]; len(encoded) > 0; {
		size := min(len(encoded), 255)
		block := encoded[:size]
		encoded = encoded[size:]
		for len(block) > 0 {
			count := int(block[0])
			if count == 0 || count > len(block) {
				return 0, nil
			}
			data = append(data, block[1:count]...)
			block = block[count:]
			if len(block) > 0 {
				data = append(data, 0)
			}
		}
	}
	if len(data) < 224 || string(data[:8]) != "SNAGBAT\x00" || le.Uint64(data[8:]) != uint64(len(data)) ||
		le.Uint32(data[16:]) != 1 || le.Uint32(data[20:]) != 112 || le.Uint64(data[24:]) != le.Uint64(entry) ||
		le.Uint64(data[72:]) != 0 || string(data[len(data)-80:len(data)-72]) != "SNAGEND\x00" ||
		!bytes.Equal(data[len(data)-32:], entry[32:64]) || sha256.Sum256(data[:len(data)-32]) != [32]byte(entry[32:64]) {
		return 0, nil
	}
	r := data[112 : len(data)-80]
	flags := le.Uint32(r[28:])
	if le.Uint64(r) != uint64(len(r)) || le.Uint64(r[8:]) != le.Uint64(entry) ||
		le.Uint16(r[24:]) != le.Uint16(entry[20:]) || le.Uint16(r[26:]) != version || flags&^2 != 0 {
		return 0, nil
	}
	if flags == 2 {
		if len(r) < 40 {
			return 0, nil
		}
		r = r[:len(r)-8]
	}
	return le.Uint64(r[16:]), r[32:]
}
