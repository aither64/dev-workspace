package ownerlaunch

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"math"
	"math/bits"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// ActivityPhase is a display hint for an already authenticated SV/1 observation.
// Reading the v2 index avoids replaying the journal or running a history helper
// on every tick. Older, missing and lagging indexes supply no hint. Never use
// this value for delivery, authorization, or control.
func ActivityPhase(dotdir string, owner Owner, state sessionview.State) string {
	if !nativeID(owner.SessionID) {
		return ""
	}
	dir, err := openStoppedSessionDir(StoppedJournalSnapshot{JournalSnapshot: JournalSnapshot{Dotdir: dotdir, Owner: owner}})
	if err != nil {
		return ""
	}
	defer dir.Close()
	if _, err := privateJournalFD(dir, unix.S_IFDIR); err != nil {
		return ""
	}
	idx, err := openStoppedAt(dir, "history.idx", unix.O_NONBLOCK)
	if err != nil {
		return ""
	}
	defer idx.Close()
	if _, err := privateJournalFD(idx, unix.S_IFREG); err != nil {
		return ""
	}
	return indexActivityPhase(idx, owner.SessionID, state)
}

// Each 96-byte entry is followed by a 32-byte hash for every completed
// subtree. The number of hashes before entry n+1 is n-popcount(n).
func activityOffset(seq uint64) int64 {
	n := seq - 1
	return 112 + int64(n)*128 - int64(bits.OnesCount64(n))*32
}

func indexActivityPhase(idx io.ReaderAt, id string, state sessionview.State) string {
	entries := activityIndex(idx, id, state.Sequence, state.SHA256, 32)
	failed := false
	for _, entry := range entries {
		le := binary.LittleEndian
		switch le.Uint16(entry[20:]) {
		case 135: // turn_failed
			if state.Active {
				return ""
			}
			failed = true
		case 163: // response_failed
			if failed {
				return "response_failed"
			}
			return ""
		case 224: // compaction_started
			if state.Active {
				return "compacting"
			}
			return ""
		case 225: // compaction_interrupted
			if failed {
				return "compaction_failed"
			}
			return ""
		case 128, 132, 133, 134, 160, 165, 226: // turn, response, or compaction boundary
			if failed {
				return "failed"
			}
			return ""
		}
	}
	if failed {
		return "failed"
	}
	return ""
}

// Newest first. Check the whole bounded window before exposing any hints.
func activityIndex(idx io.ReaderAt, id string, seq uint64, digest string, limit uint64) [][]byte {
	if seq == 0 || seq > math.MaxInt64/128 || !lowerHex(digest, 64) {
		return nil
	}
	salt := activityIndexSalt(idx, id)
	if salt == nil {
		return nil
	}
	first := max(seq, limit) - limit + 1
	start := activityOffset(first)
	tail := make([]byte, activityOffset(seq)+96-start)
	if _, err := idx.ReadAt(tail, start); err != nil {
		return nil
	}
	entries := make([][]byte, 0, seq-first+1)

	for n := seq; n >= first; n-- {
		entry := tail[activityOffset(n)-start:][:96]
		if !validActivityEntry(salt, entry, n) || n == seq && hex.EncodeToString(entry[32:64]) != digest {
			return nil
		}
		entries = append(entries, entry)
	}
	return entries
}

func activityIndexSalt(idx io.ReaderAt, id string) []byte {
	var header [112]byte
	le := binary.LittleEndian
	if _, err := idx.ReadAt(header[:], 0); err != nil ||
		string(header[:10]) != "SNAGIDX\x00\x00\x00" || le.Uint16(header[10:]) != 2 ||
		le.Uint32(header[12:]) != 112 || le.Uint32(header[16:]) != 96 || le.Uint32(header[20:]) != 32 ||
		hex.EncodeToString(header[24:40]) != id || sha256.Sum256(header[:80]) != [32]byte(header[80:]) {
		return nil
	}
	return header[48:80:80]
}

func validActivityEntry(salt, entry []byte, seq uint64) bool {
	return binary.LittleEndian.Uint64(entry) == seq &&
		sha256.Sum256(append(salt, entry[:64]...)) == [32]byte(entry[64:])
}
