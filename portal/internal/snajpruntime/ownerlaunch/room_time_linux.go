package ownerlaunch

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"io"
	"math"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// SetRoomTimestamps decorates an already admitted room page. Both native
// readers omit the IRC time. A stale or missing index only costs the label.
func (pin *ExactHistoryJournalPin) SetRoomTimestamps(ctx context.Context, rows []sessionview.IRCRow) {
	selected := pin.Idle
	if pin.Active != nil {
		selected = &pin.Active.pin
	}
	selected.mu.Lock()
	defer selected.mu.Unlock()
	if len(rows) == 0 || selected.journalSource == nil || selected.snapshot.End > math.MaxInt64 {
		return
	}
	idx, err := openStoppedAt(selected.directory, "history.idx", unix.O_NONBLOCK)
	if err != nil {
		return
	}
	defer idx.Close()
	if _, err := privateJournalFD(idx, unix.S_IFREG); err != nil {
		return
	}
	roomTimestamps(ctx, idx, io.NewSectionReader(selected.journal, 0, int64(selected.snapshot.End)), selected.snapshot, rows)
}

func roomTimestamps(ctx context.Context, idx, journal io.ReaderAt, pin JournalSnapshot, rows []sessionview.IRCRow) {
	salt := activityIndexSalt(idx, pin.Owner.SessionID)
	if salt == nil {
		return
	}
	// The page can span arbitrarily many unrelated events. Seek directly
	// to each displayed sequence, even for an older page.
	var entry [96]byte
	var buf [16384]byte
	le := binary.LittleEndian
	for i := range rows {
		if ctx.Err() != nil {
			return
		}
		row := &rows[i]
		if row.Stream == "" || row.Seq == 0 || row.Seq > pin.Sequence || row.Seq > math.MaxInt64/128 ||
			(row.Kind != "message" && row.Kind != "notice") {
			continue
		}
		if _, err := idx.ReadAt(entry[:], activityOffset(row.Seq)); err != nil || !validActivityEntry(salt, entry[:], row.Seq) {
			continue
		}
		// irc_event and irc_event_v2 share a version 1 prefix. Use the
		// original event time, not the time a replay entered the journal.
		kind := le.Uint16(entry[20:])
		if kind != 208 && kind != 215 {
			continue
		}
		_, event := indexedRecord(journal, &buf, entry[:], 1)
		if len(event) < 35 || le.Uint16(event[1:])&16 == 0 ||
			!(event[0] == 7 && row.Kind == "message" || event[0] == 8 && row.Kind == "notice") ||
			hex.EncodeToString(event[11:27]) != row.Stream || le.Uint64(event[27:]) != row.Sequence {
			continue
		}
		if ms := le.Uint64(event[3:]); ms > 0 && ms < 253402300800000 {
			row.Timestamp = time.UnixMilli(int64(ms)).UTC().Format(time.RFC3339Nano)
		}
	}
}
