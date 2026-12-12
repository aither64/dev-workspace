package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

type PreviewStatus string

const (
	PreviewOK    PreviewStatus = "ok"
	PreviewGap   PreviewStatus = "gap"
	PreviewLimit PreviewStatus = "limit"
)

const previewClippedSuffix = "\n[preview truncated]"

// NativePreview replaces the entire previous provisional set for its target.
// Gap and Limit are certified retractions with no rows. DurableSequence is
// the last sequence that could have changed the reverse history projection.
type NativePreview struct {
	Target          agentbackend.ConversationRef
	Watermark       Watermark
	Status          PreviewStatus
	DurableSequence uint64
	Rows            []PreviewRow
}

type PreviewRow struct {
	ID      string
	Role    string // assistant
	Text    string
	Clipped bool
}

// ForwardSource is scoped to an authorized live literal-redaction fixture.
// Keep the exact owner and redaction admission through publication of each
// result. Close on an observer loss, then obtain fresh admission to reopen.
type ForwardSource struct {
	source *helperSource
}

// ForwardFixture prepares a live-only source without starting a child.
// Redactions must explicitly supply the fixture's entire literal set, with
// a non-nil empty slice allowed for a known empty fixture. The setup bytes
// and revision are frozen for this source.
func (p *HelperPool) ForwardFixture(admission HelperAdmission) (*ForwardSource, error) {
	source, err := p.source(admission, true)
	if err != nil {
		return nil, err
	}
	return &ForwardSource{source: source}, nil
}

// Close retires the exact forward lane used by this source. A source from
// old authority cannot close its successor or the reverse reader.
func (f *ForwardSource) Close() {
	source := f.source
	p := source.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	source.closed = true
	if source.slot != nil {
		p.retireLocked(source.member, source.slot)
	}
}

// ReadPreview sends the exact verified live bound. It returns no rows after an
// invalid or interrupted exchange. Only a new admission can recover a lost lane.
func (f *ForwardSource) ReadPreview(ctx context.Context, watermark Watermark) (NativePreview, error) {
	if !watermark.valid() {
		f.Close()
		return NativePreview{}, ErrSourceLost
	}
	return runHelper(ctx, f.source, false, func(slot *helperSlot) (NativePreview, error) {
		current := slot.preview
		if current.watermark.SHA256 != "" && watermark != current.watermark &&
			(watermark.Sequence <= current.watermark.Sequence || watermark.End <= current.watermark.End ||
				watermark.SHA256 == current.watermark.SHA256) {
			return NativePreview{}, ErrSourceLost
		}
		next, bound, err := slot.child.readPreview(f.source.key.ref, watermark)
		if err != nil {
			return NativePreview{}, err
		}
		switch {
		case current.watermark.SHA256 == "":
			if next.DurableSequence != watermark.Sequence {
				return NativePreview{}, ErrSourceLost
			}
		case current.watermark == watermark:
			// The native reader revalidates the file and reuses the same
			// serialized result for equal bounds. Keep only its fingerprint.
			if bound != current {
				return NativePreview{}, ErrSourceLost
			}
		case next.DurableSequence < current.durable:
			return NativePreview{}, ErrSourceLost
		}
		slot.preview = bound
		return next, nil
	})
}

type previewBound struct {
	watermark Watermark
	status    PreviewStatus
	durable   uint64
	rowsHash  [32]byte
}

func (c *historyChild) readPreview(target agentbackend.ConversationRef, watermark Watermark) (NativePreview, previewBound, error) {
	var zero previewBound
	body, err := json.Marshal(struct {
		Watermark helperWatermark `json:"watermark"`
	}{helperWatermark(watermark)})
	if err != nil || len(body)+1 > helperRequestBytes {
		return NativePreview{}, zero, ErrSourceLost
	}
	reply, err := c.roundTrip(append(body, '\n'), MaxPageBytes)
	if err != nil {
		if errors.Is(err, ErrBoundExpired) {
			err = ErrSourceLost
		}
		return NativePreview{}, zero, err
	}
	result := NativePreview{Target: target, Watermark: watermark}
	var session string
	if reply.kind != "preview" || len(reply.fields) != 6 ||
		!reply.fields.read("session", &session) || session != target.NativeID ||
		!reply.fields.read("status", &result.Status) ||
		!reply.fields.read("durable_seq", &result.DurableSequence) || result.DurableSequence > watermark.Sequence {
		return NativePreview{}, zero, ErrSourceLost
	}
	if bound, ok := readHelperWatermark(reply.fields["watermark"]); !ok || bound != watermark {
		return NativePreview{}, zero, ErrSourceLost
	}
	rawRows := reply.fields["rows"]
	result.Rows, err = readPreviewRows(rawRows)
	if err != nil {
		return NativePreview{}, zero, err
	}
	switch result.Status {
	case PreviewOK:
	case PreviewGap, PreviewLimit:
		if len(result.Rows) != 0 || result.DurableSequence != watermark.Sequence {
			return NativePreview{}, zero, ErrSourceLost
		}
	default:
		return NativePreview{}, zero, ErrSourceLost
	}
	bound := previewBound{watermark: watermark, status: result.Status, durable: result.DurableSequence, rowsHash: sha256.Sum256(rawRows)}
	return result, bound, nil
}

func readPreviewRows(raw json.RawMessage) ([]PreviewRow, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('[') {
		return nil, ErrSourceLost
	}
	rows := make([]PreviewRow, 0)
	var response string
	for decoder.More() {
		var rawRow json.RawMessage
		if len(rows) == MaxEntries || decoder.Decode(&rawRow) != nil {
			return nil, ErrSourceLost
		}
		fields := readHelperObject(rawRow)
		var row PreviewRow
		if len(fields) != 4 || !fields.read("id", &row.ID) ||
			!fields.read("role", &row.Role) || row.Role != "assistant" ||
			!fields.read("text", &row.Text) || len(row.Text) > helperTextBytes || !plainText(row.Text) ||
			!fields.read("clipped", &row.Clipped) {
			return nil, ErrSourceLost
		}
		if row.Clipped && (len(row.Text) < helperTextBytes-3 || !strings.HasSuffix(row.Text, previewClippedSuffix)) {
			return nil, ErrSourceLost
		}
		id, ordinal, ok := strings.Cut(row.ID, "/")
		if !ok || !lowerHex(id, 32) || (response != "" && id != response) ||
			ordinal != strconv.Itoa(len(rows)) {
			return nil, ErrSourceLost
		}
		response = id
		rows = append(rows, row)
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
		return nil, ErrSourceLost
	}
	return rows, nil
}
