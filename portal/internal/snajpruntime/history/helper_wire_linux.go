package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

const (
	helperSetupBytes       = 32 * 1024
	helperRequestBytes     = 512
	sealedRequestBytes     = 640
	forkRequestBytes       = 768
	sealedForkRequestBytes = 896
	helperReadyBytes       = 256
	helperTextBytes        = 16 * 1024
	maxRedactions          = 32
)

func helperSetup(entries []string) ([]byte, error) {
	if entries == nil || len(entries) > maxRedactions {
		return nil, ErrHelperUnavailable
	}
	size := 0
	for _, s := range entries {
		if len(s) == 0 || len(s) > helperTextBytes || len(s) > helperSetupBytes-size ||
			!utf8.ValidString(s) || strings.ContainsRune(s, 0) {
			return nil, ErrHelperUnavailable
		}
		size += len(s)
	}
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(struct {
		Entries []string `json:"redactions"`
	}{entries})
	if err != nil || data.Len() > helperSetupBytes {
		return nil, ErrHelperUnavailable
	}
	return data.Bytes(), nil
}

type helperWatermark struct {
	Sequence uint64 `json:"seq"`
	End      uint64 `json:"end"`
	SHA256   string `json:"sha256"`
}

func (c *historyChild) ready(startup []byte, id string, forward bool) error {
	reply, err := c.roundTrip(startup, helperReadyBytes)
	if err != nil {
		return err
	}
	want := "ready"
	if forward {
		want = "forward_ready"
	}
	var session string
	if reply.kind != want || len(reply.fields) != 2 ||
		!reply.fields.read("session", &session) || session != id {
		return ErrSourceLost
	}
	return nil
}

func (c *historyChild) page(target agentbackend.ConversationRef, request *PageRequest) (NativePage, error) {
	var watermark *helperWatermark
	var before uint64
	if request != nil {
		bound := helperWatermark(request.Watermark)
		watermark = &bound
		if request.Before <= bound.Sequence {
			before = request.Before
		}
	}
	body, err := json.Marshal(struct {
		Watermark *helperWatermark `json:"watermark"`
		Before    uint64           `json:"before"`
	}{watermark, before})
	if err != nil || len(body)+1 > helperRequestBytes {
		return NativePage{}, ErrInvalidPage
	}
	reply, err := c.roundTrip(append(body, '\n'), MaxPageBytes)
	if err != nil {
		if request == nil && errors.Is(err, ErrBoundExpired) {
			return NativePage{}, ErrSourceLost
		}
		return NativePage{}, err
	}
	result := NativePage{Target: target}
	var session string
	if reply.kind != "page" || len(reply.fields) != 6 ||
		!reply.fields.read("session", &session) || session != target.NativeID ||
		!reply.fields.read("next_before", &result.NextBefore) ||
		!reply.fields.read("more", &result.More) ||
		(result.More && result.NextBefore < 2) || (!result.More && result.NextBefore != 0) {
		return NativePage{}, ErrSourceLost
	}
	bound, ok := readHelperWatermark(reply.fields["watermark"])
	if !ok || (request != nil && bound != request.Watermark) {
		return NativePage{}, ErrSourceLost
	}
	cut := before
	if cut == 0 {
		cut = bound.Sequence + 1
	}
	result.Watermark = bound
	result.Rows, err = readHelperRows(reply.fields["rows"], false)
	if err != nil || result.NextBefore >= cut || (cut == 1 && len(result.Rows) != 0) {
		return NativePage{}, ErrSourceLost
	}
	return result, nil
}

type helperReply struct {
	kind   string
	fields helperFields
}

func (c *historyChild) roundTrip(request []byte, maxReply int) (helperReply, error) {
	if n, err := c.input.Write(request); err != nil || n != len(request) {
		return helperReply{}, ErrSourceLost
	}
	line, err := c.output.ReadSlice('\n')
	if err != nil || len(line) > maxReply || !utf8.Valid(line) {
		return helperReply{}, ErrSourceLost
	}
	fields := readHelperObject(line)
	var kind string
	if !fields.read("type", &kind) {
		return helperReply{}, ErrSourceLost
	}
	if kind == "error" {
		return helperReply{}, helperError(fields)
	}
	return helperReply{kind: kind, fields: fields}, nil
}

func helperError(fields helperFields) error {
	var code string
	if len(fields) != 2 || !fields.read("code", &code) {
		return ErrSourceLost
	}
	switch code {
	case "expired":
		return ErrBoundExpired
	case "limit":
		return ErrHelperLimit
	case "unavailable":
		return ErrHelperUnavailable
	default:
		return ErrSourceLost
	}
}

func readHelperWatermark(raw json.RawMessage) (Watermark, bool) {
	fields := readHelperObject(raw)
	var bound Watermark
	ok := len(fields) == 3 && fields.read("seq", &bound.Sequence) &&
		fields.read("end", &bound.End) && fields.read("sha256", &bound.SHA256) && bound.valid()
	return bound, ok
}

func readHelperRows(raw json.RawMessage, timestamps bool) ([]Row, error) {
	return readHelperRowsWithTools(raw, timestamps, false)
}

func readHelperRowsWithTools(raw json.RawMessage, timestamps, tools bool) ([]Row, error) {
	return decodeHelperRows(raw, timestamps, tools, "", false)
}

func decodeHelperRows(raw json.RawMessage, timestamps, tools bool, memberRoom string, nativePlain bool) ([]Row, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('[') {
		return nil, ErrSourceLost
	}
	rows := make([]Row, 0, MaxEntries)
	ids := make(map[string]bool)
	for decoder.More() {
		var rawRow json.RawMessage
		if len(rows) == MaxEntries || decoder.Decode(&rawRow) != nil {
			return nil, ErrSourceLost
		}
		fields := readHelperObject(rawRow)
		var row Row
		count := 3
		if timestamps && fields["timestamp"] != nil {
			count++
			if !fields.read("timestamp", &row.Timestamp) || row.Timestamp == "" {
				return nil, ErrSourceLost
			}
		}
		if tools && fields["tool"] != nil {
			count++
		}
		if memberRoom != "" && fields["irc"] != nil {
			count++
		}
		if nativePlain && fields["source"] != nil {
			var source string
			if !fields.read("source", &source) || source != "native_plain" {
				return nil, ErrSourceLost
			}
			count++
			row.Input.NativePlain = true
		}
		if len(fields) != count || !fields.read("id", &row.ID) || !fields.read("role", &row.Role) ||
			!fields.read("text", &row.Text) || !validRowID(row.ID) || ids[row.ID] ||
			len(row.Text) > helperTextBytes || !plainText(row.Text) {
			return nil, ErrSourceLost
		}
		switch row.Role {
		case "user", "assistant", "tool":
			if fields["irc"] != nil {
				return nil, ErrSourceLost
			}
		case "team":
			if memberRoom == "" || fields["tool"] != nil {
				return nil, ErrSourceLost
			}
			row.irc = decodeMemberIRCDisplay(fields["irc"], memberRoom)
			if row.irc == nil {
				return nil, ErrSourceLost
			}
		default:
			return nil, ErrSourceLost
		}
		if row.Input.NativePlain && (row.Role != "user" || fields["tool"] != nil) {
			return nil, ErrSourceLost
		}
		if fields["tool"] != nil {
			row.tool = decodeToolDisplay(fields["tool"], row)
			if row.tool == nil {
				return nil, ErrSourceLost
			}
		}
		ids[row.ID] = true
		rows = append(rows, row)
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
		return nil, ErrSourceLost
	}
	return rows, nil
}

type helperFields map[string]json.RawMessage

func (f helperFields) read(name string, value any) bool {
	raw := f[name]
	return raw != nil && !bytes.Equal(raw, []byte("null")) && json.Unmarshal(raw, value) == nil
}

// Each V1 object has exact, case-sensitive fields and unique keys.
func readHelperObject(raw []byte) helperFields {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return nil
	}
	fields := make(helperFields)
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		var value json.RawMessage
		if err != nil || !ok || fields[name] != nil || len(fields) == 6 ||
			decoder.Decode(&value) != nil {
			return nil
		}
		fields[name] = value
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil
	}
	return fields
}
