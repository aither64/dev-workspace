package sessionview

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"unicode"
)

const (
	DirectTailCapability = "direct_tail"
	maxDirectTailText    = 16 << 10
)

var (
	ErrDirectTailStale       = errors.New("SV/1 direct tail observation is stale")
	ErrDirectTailInvalid     = errors.New("invalid SV/1 direct tail request")
	ErrDirectTailUnavailable = errors.New("SV/1 direct tail is unavailable")
)

type DirectTailPhase string

const (
	DirectTailPending     DirectTailPhase = "pending"
	DirectTailActive      DirectTailPhase = "active"
	DirectTailInterrupted DirectTailPhase = "interrupted"
	DirectTailFailed      DirectTailPhase = "failed"
)

type DirectTailOrigin string

const (
	DirectTailSubmit   DirectTailOrigin = "submit"
	DirectTailTerminal DirectTailOrigin = "terminal"
)

// DirectTail is one protected live observation at Watermark. Absent IDs and
// end sequence are zero. Neither text row establishes a durable turn close.
type DirectTail struct {
	Owner      Identity
	Watermark  DirectWatermark
	Preceding  *DirectWatermark
	Origin     DirectTailOrigin
	RequestID  string
	InputSeq   uint64
	TurnID     string
	ResponseID string
	Policy     uint8
	Phase      DirectTailPhase
	EndSeq     uint64
	User       *DirectTailUser
	Preview    *DirectTailPreview
}

type DirectTailUser struct {
	ID   string
	Text string
}

type DirectTailPreview struct {
	ID      string
	Text    string
	Clipped bool
}

// ReadDirectTail performs one passive read after NextState. It checks the
// original owner and exact observed cut without waiting for another push.
// A false result with nil error means the owner reported an empty tail.
// The wire is defined in snajpagent's design/session-view.md under
// "Protected live direct text".
func (c *Client) ReadDirectTail(ctx context.Context, owner Identity, watermark DirectWatermark) (DirectTail, bool, error) {
	var zero DirectTail
	if owner != c.identity {
		return zero, false, ErrIdentity
	}
	if !c.Supports(DirectTailCapability) {
		return zero, false, ErrUnsupported
	}
	if watermark.Sequence == 0 || !validJournalBoundary(watermark.Sequence, watermark.End, watermark.SHA256) {
		return zero, false, ErrDirectTailInvalid
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return zero, false, err
	}
	defer done()
	before := c.state.State
	if before.Schema == 0 {
		return zero, false, ErrDirectTailUnavailable
	}
	observed := func(s State) DirectWatermark {
		return DirectWatermark{Sequence: s.Sequence, End: s.End, SHA256: s.SHA256}
	}
	if observed(before) != watermark {
		return zero, false, ErrDirectTailStale
	}
	if err := c.send(ctx, map[string]any{"type": DirectTailCapability,
		"session": owner.SessionID, "instance": owner.InstanceID, "watermark": watermark}); err != nil {
		return zero, false, err
	}
	reply, err := c.expect(ctx, DirectTailCapability, "")
	if err != nil {
		return zero, false, err
	}
	tail, present, err := decodeDirectTail(reply, owner, watermark)
	if errors.Is(err, ErrProtocol) {
		return zero, false, c.fail(ctx, err)
	}
	if canceled := ctx.Err(); canceled != nil {
		return zero, false, c.fail(ctx, canceled)
	}
	if err != nil {
		return zero, false, err
	}
	after := c.state.State
	if observed(after) != watermark || after.Active != before.Active || after.ActiveTurnID != before.ActiveTurnID {
		return zero, false, ErrDirectTailStale
	}
	if present && !tail.matchesTurn(after) {
		return zero, false, c.fail(ctx, protocolField("direct tail turn"))
	}
	return tail, present, nil
}

func (tail DirectTail) matchesTurn(state State) bool {
	switch tail.Phase {
	case DirectTailPending, DirectTailActive:
		return state.Active == (tail.TurnID != "") && state.ActiveTurnID == tail.TurnID
	case DirectTailInterrupted, DirectTailFailed:
		return !state.Active && state.ActiveTurnID == ""
	}
	return false
}

func decodeDirectTail(reply message, owner Identity, watermark DirectWatermark) (DirectTail, bool, error) {
	var zero DirectTail
	var status string
	if !reply.read("status", &status) {
		return zero, false, protocolField("direct tail status")
	}
	if status != "ok" {
		if len(reply) != 2 {
			return zero, false, protocolField("direct tail status")
		}
		switch status {
		case "empty":
			return zero, false, nil
		case "conflict":
			return zero, false, ErrDirectTailStale
		case "invalid":
			return zero, false, ErrDirectTailInvalid
		case "unavailable":
			return zero, false, ErrDirectTailUnavailable
		default:
			return zero, false, protocolField("direct tail status")
		}
	}
	var echoed Identity
	bound, valid := directTailWatermark(reply["watermark"])
	if len(reply) != 6 || !reply.read("session", &echoed.SessionID) || !reply.read("instance", &echoed.InstanceID) ||
		echoed != owner || !valid || bound != watermark {
		return zero, false, protocolField("direct tail scope")
	}
	fields, err := decodeObject(reply["tail"])
	if err != nil {
		return zero, false, protocolField("direct tail body")
	}
	tail := DirectTail{Owner: owner, Watermark: watermark}
	if !fields.read("origin", &tail.Origin) || !fields.read("phase", &tail.Phase) ||
		!fields.read("policy", &tail.Policy) || tail.Policy != 1 ||
		!fields.read("input_seq", &tail.InputSeq) || tail.InputSeq == 0 || tail.InputSeq > watermark.Sequence ||
		!directTailNullableID(fields, "turn_id", &tail.TurnID) || !directTailNullableID(fields, "response_id", &tail.ResponseID) {
		return zero, false, protocolField("direct tail identity")
	}
	switch tail.Origin {
	case DirectTailSubmit:
		if len(fields) != 11 || !fields.read("request", &tail.RequestID) || !lowerHex(tail.RequestID, 32) {
			return zero, false, protocolField("direct tail Submit origin")
		}
	case DirectTailTerminal:
		if len(fields) != 10 || fields["request"] != nil {
			return zero, false, protocolField("direct tail terminal origin")
		}
	default:
		return zero, false, protocolField("direct tail origin")
	}
	if previous := fields["preceding"]; bytes.Equal(previous, []byte("null")) {
		if tail.Origin != DirectTailSubmit {
			return zero, false, protocolField("direct tail preceding cut")
		}
	} else {
		bound, ok := directTailWatermark(previous)
		if !ok || bound.Sequence >= tail.InputSeq || bound.End >= watermark.End {
			return zero, false, protocolField("direct tail preceding cut")
		}
		tail.Preceding = &bound
	}
	endNull := bytes.Equal(fields["end_seq"], []byte("null"))
	switch tail.Phase {
	case DirectTailPending:
		if tail.ResponseID != "" || !endNull {
			return zero, false, protocolField("direct tail pending")
		}
	case DirectTailActive:
		if tail.TurnID == "" || tail.ResponseID == "" || !endNull {
			return zero, false, protocolField("direct tail active")
		}
	case DirectTailInterrupted, DirectTailFailed:
		if tail.TurnID == "" || !fields.read("end_seq", &tail.EndSeq) || tail.EndSeq <= tail.InputSeq || tail.EndSeq > watermark.Sequence {
			return zero, false, protocolField("direct tail end sequence")
		}
	default:
		return zero, false, protocolField("direct tail phase")
	}
	if raw := fields["user"]; !bytes.Equal(raw, []byte("null")) {
		row, err := decodeObject(raw)
		var user DirectTailUser
		var role string
		if tail.ResponseID == "" || err != nil || len(row) != 3 || !row.read("role", &role) || role != "user" ||
			!row.read("id", &user.ID) || user.ID != "event/"+strconv.FormatUint(tail.InputSeq, 10)+"/input_received" ||
			!readDirectTailText(row, &user.Text) {
			return zero, false, protocolField("direct tail user")
		}
		tail.User = &user
	}
	if raw := fields["preview"]; !bytes.Equal(raw, []byte("null")) {
		row, err := decodeObject(raw)
		var preview DirectTailPreview
		if tail.Phase != DirectTailActive || tail.User == nil || err != nil || len(row) != 3 ||
			!row.read("id", &preview.ID) || preview.ID != tail.ResponseID+"/0" || !row.read("clipped", &preview.Clipped) ||
			!readDirectTailText(row, &preview.Text) || preview.Text == "" {
			return zero, false, protocolField("direct tail preview")
		}
		tail.Preview = &preview
	}
	return tail, true, nil
}

func directTailWatermark(raw []byte) (DirectWatermark, bool) {
	fields, err := decodeObject(raw)
	var bound DirectWatermark
	ok := err == nil && len(fields) == 3 && fields.read("seq", &bound.Sequence) && fields.read("end", &bound.End) &&
		fields.read("sha256", &bound.SHA256) && bound.Sequence > 0 && validJournalBoundary(bound.Sequence, bound.End, bound.SHA256)
	return bound, ok
}

func directTailNullableID(fields message, key string, id *string) bool {
	return bytes.Equal(fields[key], []byte("null")) || fields.read(key, id) && lowerHex(*id, 32)
}

// decodeObject has already checked JSON syntax and raw UTF-8. Go's JSON decoder
// substitutes U+FFFD for lone escaped surrogates, so check escape pairing before
// accepting protected text as literal bytes.
func readDirectTailText(row message, text *string) bool {
	raw := row["text"]
	if len(raw) > 6*maxDirectTailText+2 || !row.read("text", text) || len(*text) > maxDirectTailText {
		return false
	}
	if strings.IndexFunc(*text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r'
	}) >= 0 {
		return false
	}
	for len(raw) > 0 {
		escape := bytes.IndexByte(raw, '\\')
		if escape < 0 {
			break
		}
		raw = raw[escape+1:]
		if raw[0] != 'u' {
			raw = raw[1:]
			continue
		}
		unit, _ := strconv.ParseUint(string(raw[1:5]), 16, 16)
		raw = raw[5:]
		switch {
		case unit >= 0xdc00 && unit <= 0xdfff:
			return false
		case unit >= 0xd800 && unit <= 0xdbff:
			if !bytes.HasPrefix(raw, []byte(`\u`)) {
				return false
			}
			next, _ := strconv.ParseUint(string(raw[2:6]), 16, 16)
			if next < 0xdc00 || next > 0xdfff {
				return false
			}
			raw = raw[6:]
		}
	}
	return true
}
