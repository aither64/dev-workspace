package sessionview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"unicode/utf8"
)

const (
	QueueReadCapability   = "queue_read"
	QueueMutateCapability = "queue_mutate"
	maxQueueTextBytes     = 256 << 10
	maxQueuePageEntries   = 64
)

var ErrQueueChanged = errors.New("SV/1 queue changed between pages")

// QueueTarget is the exact current entry revision, independent of the
// ordinal position and of streaming journal changes.
type QueueTarget struct {
	QueueID  string `json:"queue_id"`
	QueueSeq uint64 `json:"queue_seq"`
	TextSeq  uint64 `json:"text_seq"`
}

func (q QueueTarget) valid() bool {
	return lowerHex(q.QueueID, 32) && q.QueueSeq > 0 && q.QueueSeq <= q.TextSeq && q.TextSeq <= math.MaxInt64
}

type QueueEntry struct {
	QueueTarget
	Text     *string
	Editable bool
}

type QueueCursor struct {
	After     uint64
	Watermark DirectWatermark
	Armed     bool
}

type QueuePage struct {
	Watermark DirectWatermark
	Armed     bool
	Entries   []QueueEntry
	Next      *QueueCursor
}

// ReadQueuePage passively reads one bounded FIFO page. A continuation must
// keep the exact watermark and armed state returned on the previous page.
func (c *Client) ReadQueuePage(ctx context.Context, owner Identity, cursor *QueueCursor) (QueuePage, error) {
	if owner != c.identity {
		return QueuePage{}, ErrIdentity
	}
	if !c.Supports(QueueReadCapability) {
		return QueuePage{}, ErrUnsupported
	}
	var after uint64
	if cursor != nil {
		after = cursor.After
		if after == 0 || after > cursor.Watermark.Sequence || !validJournalBoundary(cursor.Watermark.Sequence, cursor.Watermark.End, cursor.Watermark.SHA256) {
			return QueuePage{}, ErrInvalidInput
		}
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return QueuePage{}, err
	}
	defer done()
	if err := c.send(ctx, map[string]any{"type": QueueReadCapability, "session": owner.SessionID, "instance": owner.InstanceID, "after": after}); err != nil {
		return QueuePage{}, err
	}
	reply, err := c.expect(ctx, "queue_page", "")
	if err != nil {
		return QueuePage{}, err
	}
	page, err := decodeQueuePage(reply, owner, after)
	if err != nil {
		return QueuePage{}, c.fail(ctx, err)
	}
	if cursor != nil && (page.Watermark != cursor.Watermark || page.Armed != cursor.Armed) {
		return QueuePage{}, ErrQueueChanged
	}
	return page, nil
}

func decodeQueuePage(reply message, owner Identity, after uint64) (QueuePage, error) {
	var zero, page QueuePage
	var session, instance, status string
	var more bool
	watermark, valid := directTailWatermark(reply["watermark"])
	if len(reply) != 8 || !reply.read("status", &status) || status != "ok" ||
		!reply.read("session", &session) || session != owner.SessionID ||
		!reply.read("instance", &instance) || instance != owner.InstanceID ||
		!valid || !reply.read("armed", &page.Armed) || !reply.read("more", &more) {
		return zero, protocolField("queue page")
	}
	page.Watermark = watermark
	entries := json.NewDecoder(bytes.NewReader(reply["entries"]))
	if token, err := entries.Token(); err != nil || token != json.Delim('[') {
		return zero, protocolField("queue entries")
	}
	page.Entries = make([]QueueEntry, 0)
	ids := make(map[string]bool)
	for entries.More() {
		var raw json.RawMessage
		if len(page.Entries) == maxQueuePageEntries || entries.Decode(&raw) != nil {
			return zero, protocolField("queue entries")
		}
		fields, err := decodeObject(raw)
		target, valid := decodeQueueTarget(fields)
		entry := QueueEntry{QueueTarget: target}
		if err != nil || len(fields) != 5 || !valid || entry.QueueSeq <= after || entry.TextSeq > watermark.Sequence ||
			ids[entry.QueueID] || !fields.read("editable", &entry.Editable) {
			return zero, protocolField("queue entry")
		}
		if !bytes.Equal(fields["text"], []byte("null")) {
			var text string
			if !fields.read("text", &text) || (text != "" || entry.Editable) && !queueTextValid(text) ||
				strings.ContainsRune(text, utf8.RuneError) && !validGoalTextEscapes(fields["text"]) {
				return zero, protocolField("queue entry text")
			}
			entry.Text = &text
		} else if entry.Editable {
			return zero, protocolField("queue editable entry")
		}
		page.Entries = append(page.Entries, entry)
		ids[entry.QueueID], after = true, entry.QueueSeq
	}
	if token, err := entries.Token(); err != nil || token != json.Delim(']') || more && len(page.Entries) == 0 {
		return zero, protocolField("queue entries")
	}
	if more {
		page.Next = &QueueCursor{After: after, Watermark: watermark, Armed: page.Armed}
	}
	return page, nil
}

func decodeQueueTarget(fields message) (QueueTarget, bool) {
	var target QueueTarget
	ok := fields.read("queue_id", &target.QueueID) && fields.read("queue_seq", &target.QueueSeq) &&
		fields.read("text_seq", &target.TextSeq)
	return target, ok && target.valid()
}

func queueTextValid(text string) bool {
	return len(text) > 0 && len(text) <= maxQueueTextBytes && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}
