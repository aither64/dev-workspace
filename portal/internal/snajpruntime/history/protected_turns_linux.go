package history

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// Each group consumes exactly its own chronological rows. An empty group
// still moves the cursor across a proved close.
type protectedTurnDecoder struct {
	request        protectedPagingRequest
	bound          Watermark
	rows           []Row
	start          uint64
	end            uint64
	endByte        uint64
	turns          map[string]bool
	inputs         map[string]bool
	replies        map[string]bool
	seed           protectedSeedIDs
	finalTurn      string
	lastTurnFailed bool
	firstPeerInput bool
	nextSeedBefore uint64
}

func decodeProtectedTurnGroups(fields helperFields, bound Watermark, req protectedPagingRequest, activityTurn string, tools []Row) ([]Row, uint64, uint64, *ProtectedFinalAnswer, bool, error) {
	rows, err := readHelperRowsWithTools(fields["rows"], true, req.Final == 0)
	if err != nil {
		return nil, 0, 0, nil, false, err
	}
	d := protectedTurnDecoder{request: req, bound: bound, rows: rows,
		turns: make(map[string]bool), inputs: make(map[string]bool), replies: make(map[string]bool)}
	proofs := json.NewDecoder(bytes.NewReader(fields["proofs"]))
	if start, err := proofs.Token(); err != nil || start != json.Delim('[') {
		return nil, 0, 0, nil, false, ErrSourceLost
	}
	groupLimit := MaxEntries
	for count := 0; proofs.More(); count++ {
		var raw json.RawMessage
		if count == groupLimit || proofs.Decode(&raw) != nil {
			return nil, 0, 0, nil, false, ErrSourceLost
		}
		group := readProtectedObject(raw, 11)
		if !d.group(group) {
			return nil, 0, 0, nil, false, ErrSourceLost
		}
		// Native counts the sequence-2 seed separately from local turn groups.
		if count == 0 && req.forkRole != nil && group["fork"] != nil {
			groupLimit++
		}
	}
	allowEmpty := req.Before == 0 && req.Final == 0 && (req.Startup.Valid() || req.Live == 1 || req.intervalFloor.Sequence != 0)
	if end, err := proofs.Token(); err != nil || end != json.Delim(']') ||
		d.start == 0 && !allowEmpty || len(d.rows) != 0 {
		return nil, 0, 0, nil, false, ErrSourceLost
	}
	var more bool
	if req.intervalFloor.Sequence == 0 && req.Startup.Valid() && d.start != 0 && (!fields.read("more", &more) || !more && !d.firstPeerInput) {
		return nil, 0, 0, nil, false, ErrSourceLost
	}
	var final *ProtectedFinalAnswer
	if req.Final == 1 {
		final, err = readProtectedFinalMarker(fields["final"], rows, fields["rows"])
		if err != nil || final != nil && final.TurnID != d.finalTurn {
			return nil, 0, 0, nil, false, ErrSourceLost
		}
	}
	if len(tools) != 0 {
		firstTool, _, _ := protectedTurnEventID(tools[0].ID)
		if len(rows)+len(tools) > MaxEntries || firstTool <= d.end || firstTool <= req.floor() ||
			firstTool <= req.Startup.Sequence || d.turns[activityTurn] {
			return nil, 0, 0, nil, false, ErrSourceLost
		}
		rows = append(rows, tools...)
	}
	return rows, d.start, d.nextSeedBefore, final, d.lastTurnFailed, nil
}

func (d *protectedTurnDecoder) group(proof helperFields) bool {
	d.finalTurn, d.lastTurnFailed = "", false
	if d.request.intervalFloor.Sequence != 0 {
		return proof["v"] != nil && d.turn(proof)
	}
	switch {
	case proof["fork"] != nil:
		if d.start != 0 || d.request.Fork == (protectedFork{}) {
			return false
		}
		if d.request.Fork.Version == forkRoleVersion {
			return d.roleSeed(proof)
		}
		if len(d.rows) < 2 {
			return false
		}
		seed, ok := bindProtectedSeed(proof, d.request.Fork, d.rows[:2])
		if !ok || !d.advance(2, 2, 0, 0) {
			return false
		}
		d.seed, d.rows = seed, d.rows[2:]
		return true
	case d.request.SeedBefore != 0 || d.request.forkSeedOnly:
		return false
	case proof["v"] != nil:
		return d.turn(proof)
	default:
		return d.request.Fork.Version != forkRoleVersion && d.pair(proof)
	}
}

func (d *protectedTurnDecoder) pair(fields helperFields) bool {
	input, ok := readProtectedInput(fields["input"])
	if !ok || len(fields) != 7 || len(d.rows) < 2 || !d.validOrigin(input.Sequence, input.ID, "direct") {
		return false
	}
	producer := d.request.producer(input.Sequence)
	proof, ok := readProtectedProof(fields, d.bound, producer.instance, input.Sequence)
	if !ok || !producer.covers(proof.terminal, proof.receipt, proof.receipt.Sequence+1) ||
		d.replies[proof.response] || d.inherited(proof.response) ||
		!d.bindTurn(proof.turn, input.ID) || !proof.bindRows(d.rows[:2], input.Sequence) ||
		!d.advance(input.Sequence, proof.receipt.Sequence+1, proof.terminal.End, proof.receipt.End) {
		return false
	}
	d.rows[0].Input = ProtectedTurnInput{Sequence: input.Sequence, Request: input.ID}
	d.finalTurn = proof.turn
	d.rows = d.rows[2:]
	d.replies[proof.response] = true
	return true
}

func (d *protectedTurnDecoder) turn(fields helperFields) bool {
	var version, policy uint64
	var kind, outcome, turn, instance string
	var start uint64
	close, closeOK := readHelperWatermark(fields["close"])
	receipt, receiptOK := readHelperWatermark(fields["receipt"])
	if !fields.read("v", &version) || version != 4 ||
		!fields.read("instance", &instance) ||
		!fields.read("policy", &policy) || policy != protectedPolicy ||
		!fields.read("turn", &turn) || !lowerHex(turn, 32) ||
		!fields.read("kind", &kind) || !fields.read("outcome", &outcome) ||
		!fields.read("start", &start) || start == 0 ||
		!closeOK || !receiptOK || close.Sequence <= start || close.End < binaryHeaderBytes ||
		receipt.Sequence <= close.Sequence || receipt.Sequence-close.Sequence != 1 ||
		receipt.End <= close.End || !sameOrLaterBound(d.bound, receipt) {
		return false
	}
	producer := d.request.producer(start)
	if instance != producer.instance || !producer.covers(close, receipt, receipt.Sequence) ||
		close.End <= d.request.intervalFloor.End {
		return false
	}
	var input protectedInitial
	var privateSHA string
	leading := ""
	switch kind {
	case "direct":
		var ok bool
		input, privateSHA, ok = readProtectedTurnInput(fields["input"])
		if ok {
			leading = "input_received"
		} else {
			input, ok = readProtectedIRCInput(fields["input"])
		}
		if !ok || len(fields) != 11 || input.Sequence != start {
			return false
		}
	case "queued", "goal":
		if len(fields) != 10 || fields["input"] != nil {
			return false
		}
		if kind == "queued" {
			leading = "queue"
		}
	default:
		return false
	}
	memberDirect := false
	peer := d.request.Startup.Valid() || d.request.forkRole != nil && d.request.forkRole.ref.Address != "lead"
	if peer && leading == "input_received" && input.ID != "" {
		if d.request.memberDirect == nil || privateSHA != "" ||
			(*d.request.memberDirect)[start] != (MemberDirectInput{Request: input.ID, Instance: instance}) {
			return false
		}
		memberDirect = true
	}
	if d.start == 0 {
		d.firstPeerInput = kind == "direct" && (leading == "" || memberDirect)
	}
	if !d.validOrigin(start, input.ID, kind) || !d.bindTurn(turn, input.ID) {
		return false
	}
	status := "completed"
	switch outcome {
	case "turn_interrupted":
		status = "interrupted"
	case "turn_failed":
		// The native failure proof only covers later plain lead Submit and
		// shared Room input on an original Full owner.
		if kind != "direct" || privateSHA != "" || d.request.Fork != (protectedFork{}) ||
			(leading != "" && (peer || start <= d.request.Initial.Sequence)) {
			return false
		}
		status = "failed"
	case "turn_completed", "turn_completed_silent":
	default:
		return false
	}
	if !d.bindItems(fields["items"], turn, status, leading, input, privateSHA, start, close.Sequence, outcome == "turn_completed") ||
		!d.advance(start, receipt.Sequence, close.End, receipt.End) {
		return false
	}
	if outcome == "turn_completed" {
		d.finalTurn = turn
	}
	d.lastTurnFailed = outcome == "turn_failed"
	return true
}

func readProtectedTurnInput(raw json.RawMessage) (protectedInitial, string, bool) {
	fields := readHelperObject(raw)
	if fields["private_input_sha256"] == nil {
		input, ok := readProtectedInput(raw)
		return input, "", ok
	}
	var input protectedInitial
	var source, digest string
	ok := len(fields) == 4 && fields.read("seq", &input.Sequence) && input.Sequence > 0 &&
		fields.read("source", &source) && source == "submit" &&
		fields.read("request", &input.ID) && lowerHex(input.ID, 32) &&
		fields.read("private_input_sha256", &digest) && lowerHex(digest, 64)
	return input, digest, ok
}

func readProtectedIRCInput(raw json.RawMessage) (protectedInitial, bool) {
	fields := readHelperObject(raw)
	var seq uint64
	var source string
	ok := len(fields) == 2 && fields.read("seq", &seq) && seq != 0 &&
		fields.read("source", &source) && source == "irc"
	return protectedInitial{Sequence: seq}, ok
}

func (d *protectedTurnDecoder) advance(start, end, firstByte, endByte uint64) bool {
	if (d.request.Before != 0 && end >= d.request.Before) ||
		(d.end != 0 && start <= d.end) || (d.endByte != 0 && firstByte <= d.endByte) {
		return false
	}
	if d.start == 0 {
		d.start = start
	}
	d.end, d.endByte = end, endByte
	return true
}

func (d *protectedTurnDecoder) inherited(id string) bool {
	return id != "" && (id == d.seed.request || id == d.seed.turn || id == d.seed.response || id == d.seed.item)
}

func (d *protectedTurnDecoder) validOrigin(start uint64, input, kind string) bool {
	if floor := d.request.intervalFloor.Sequence; floor != 0 {
		return start > floor && kind != "goal" && (input == "" || input != d.request.Initial.ID)
	}
	if d.request.Startup.Valid() {
		return start > d.request.Startup.Sequence
	}
	if d.request.Fork != (protectedFork{}) {
		return start > 2 && input != d.request.Fork.Operation
	}
	origin := d.request.Initial
	return start == origin.Sequence && kind == "direct" && input != "" && input == origin.ID ||
		start > origin.Sequence && input != origin.ID
}

func (d *protectedTurnDecoder) bindTurn(turn, input string) bool {
	if d.turns[turn] || d.inputs[input] || d.inherited(turn) || d.inherited(input) {
		return false
	}
	d.turns[turn] = true
	if input != "" {
		d.inputs[input] = true
	}
	return true
}

func (d *protectedTurnDecoder) bindItems(raw json.RawMessage, turn, status, leading string,
	input protectedInitial, privateSHA string, start, close uint64, needsFinal bool,
) bool {
	items := json.NewDecoder(bytes.NewReader(raw))
	if token, err := items.Token(); err != nil || token != json.Delim('[') {
		return false
	}
	sequence := start
	used := 0
	var lastResponse string
	var lastResponseSeq, nextOrdinal uint64
	var toolStarts map[uint64]*Row
	for items.More() {
		if used == len(d.rows) {
			return false
		}
		var rawItem json.RawMessage
		if items.Decode(&rawItem) != nil {
			return false
		}
		item := readHelperObject(rawItem)
		row := &d.rows[used]
		var seq uint64
		var id, role string
		if len(item) != 3 || !item.read("seq", &seq) || seq < sequence || seq >= close ||
			!item.read("id", &id) || id != row.ID || !item.read("role", &role) || role != row.Role {
			return false
		}
		// The projected event ID carries the origin for queued input and
		// steering. A fresh consumption position cannot admit an old source.
		if floor := d.request.intervalFloor.Sequence; floor != 0 {
			if source, _, ok := protectedTurnEventID(id); ok && source <= floor {
				return false
			}
		}
		if used == 0 && leading != "" {
			if seq != start || role != "user" || !validLeadingTurnRow(id, start, leading) {
				return false
			}
			if leading == "input_received" {
				row.Input = ProtectedTurnInput{Sequence: input.Sequence, Request: input.ID, PrivateInputSHA256: privateSHA}
			}
		} else {
			if status == "failed" && role != "tool" {
				return false
			}
			switch role {
			case "user":
				source, event, ok := protectedTurnEventID(id)
				if !ok || source >= seq || seq == start || event != "steering_added" {
					return false
				}
			case "assistant":
				response, rawOrdinal, ok := strings.Cut(id, "/")
				ordinal, validOrdinal := canonicalTurnNumber(rawOrdinal)
				if !ok || !lowerHex(response, 32) || !validOrdinal || seq <= start {
					return false
				}
				if response != lastResponse {
					if d.replies[response] || d.inherited(response) {
						return false
					}
					d.replies[response] = true
					lastResponse, lastResponseSeq, nextOrdinal = response, seq, 0
				}
				if lastResponseSeq != seq || ordinal != nextOrdinal {
					return false
				}
				nextOrdinal++
			case "tool":
				source, event, ok := protectedTurnEventID(id)
				if !ok || source != seq || seq == start ||
					!(event == "tool_started" && row.Text == "Tool started" || event == "tool_finished" && row.Text == "Tool finished") {
					return false
				}
				if event == "tool_started" {
					if toolStarts == nil {
						toolStarts = make(map[uint64]*Row)
					}
					toolStarts[source] = row
				} else if row.tool != nil {
					startRow := toolStarts[row.tool.startSequence]
					if startRow == nil || startRow.tool != nil && startRow.tool.name != row.tool.name {
						return false
					}
				}
			default:
				return false
			}
		}
		row.TurnID, row.TurnStatus = turn, status
		sequence, used = seq, used+1
	}
	if token, err := items.Token(); err != nil || token != json.Delim(']') ||
		(leading != "" && used == 0) || (needsFinal && lastResponse == "") {
		return false
	}
	d.rows = d.rows[used:]
	return true
}

func validLeadingTurnRow(id string, start uint64, leading string) bool {
	source, event, ok := protectedTurnEventID(id)
	if !ok {
		return false
	}
	if leading == "queue" {
		return source < start && (event == "future_turn_queued" || event == "future_turn_edited")
	}
	return source == start && event == leading
}

func protectedTurnEventID(value string) (uint64, string, bool) {
	tail, hasEventPrefix := strings.CutPrefix(value, "event/")
	number, event, hasEvent := strings.Cut(tail, "/")
	sequence, ok := canonicalTurnNumber(number)
	return sequence, event, hasEventPrefix && hasEvent && ok && sequence != 0
}

func canonicalTurnNumber(value string) (uint64, bool) {
	number, err := strconv.ParseUint(value, 10, 64)
	return number, err == nil && strconv.FormatUint(number, 10) == value
}
