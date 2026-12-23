//go:build linux

package history

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
)

type displayInputCommitment struct {
	Count  int    `json:"count"`
	SHA256 string `json:"sha256"`
}

type displayInputWindows struct {
	managed []uint64
	private []PublicDisplayPrivateInput
}

type displayInputOffsets struct {
	managed, private int
}

func (windows displayInputWindows) empty() bool {
	return len(windows.managed) == 0 && len(windows.private) == 0
}

func (windows displayInputWindows) complete(offsets displayInputOffsets) bool {
	return offsets.managed == len(windows.managed) && offsets.private == len(windows.private)
}

// windowDisplayInputs keeps absent and explicitly empty setup members
// distinct. The Source already checks exact input order and position joins.
func windowDisplayInputs(setup *publicDisplaySetup) (displayInputWindows, error) {
	var windows displayInputWindows
	if setup.ManagedPlain != nil && len(*setup.ManagedPlain) != 0 {
		windows.managed = *setup.ManagedPlain
		digest := sha256.New()
		var line [24]byte
		for _, sequence := range windows.managed {
			_, _ = digest.Write(append(strconv.AppendUint(line[:0], sequence, 10), '\n'))
		}
		setup.ManagedPlainWindow = &displayInputCommitment{Count: len(windows.managed), SHA256: hex.EncodeToString(digest.Sum(nil))}
		setup.ManagedPlain = nil
	}
	if len(setup.PrivateInputs) != 0 {
		windows.private = setup.PrivateInputs
		digest := sha256.New()
		var line [24 + 64]byte
		for _, input := range windows.private {
			if !lowerHex(input.SHA256, 64) {
				return displayInputWindows{}, ErrSourceLost
			}
			body := strconv.AppendUint(line[:0], input.Sequence, 10)
			body = append(append(append(body, ':'), input.SHA256...), '\n')
			_, _ = digest.Write(body)
		}
		setup.PrivateInputsWindow = &displayInputCommitment{Count: len(windows.private), SHA256: hex.EncodeToString(digest.Sum(nil))}
		setup.PrivateInputs = nil
	}
	return windows, nil
}

func (child *historyChild) exchangeDisplayRequest(req any, limit int, session string,
	windows displayInputWindows, offsets *displayInputOffsets,
) (helperFields, error) {
	if windows.empty() {
		return child.exchangeProtectedLimit(req, limit)
	}
	request, err := child.startProtectedExchange(req, limit)
	if err != nil {
		return nil, err
	}
	for {
		fields, err := child.protectedReply(MaxPageBytes)
		if err != nil {
			return nil, err
		}
		var kind string
		if !fields.read("type", &kind) {
			return nil, ErrSourceLost
		}
		switch kind {
		case "display_inputs_needed":
			if err := child.writeDisplayInputWindow(fields, session, request, windows, offsets); err != nil {
				return nil, err
			}
		case "coverage_hold":
			var reason string
			if fields.read("reason", &reason) && reason == "contradiction" {
				return nil, ErrSourceLost
			}
			return fields, nil
		case "protected_progress", "error":
			return fields, nil
		default:
			if !windows.complete(*offsets) {
				return nil, ErrSourceLost
			}
			return fields, nil
		}
	}
}

func (child *historyChild) writeDisplayInputWindow(fields helperFields, session string, request []byte,
	windows displayInputWindows, offsets *displayInputOffsets,
) error {
	var owner, kind string
	var offset int
	if len(fields) != 5 || !fields.read("session", &owner) || owner != session ||
		!bytes.Equal(fields["request"], request) ||
		!fields.read("kind", &kind) || !fields.read("offset", &offset) || offset < 0 ||
		!bytes.Equal(fields["offset"], []byte(strconv.Itoa(offset))) {
		return ErrSourceLost
	}
	var frame []byte
	var next int
	var err error
	switch kind {
	case "managed_plain":
		if offset != offsets.managed {
			return ErrSourceLost
		}
		frame, next, err = encodeDisplayInputWindow(kind, offset, windows.managed)
	case "private_inputs":
		if offset != offsets.private {
			return ErrSourceLost
		}
		frame, next, err = encodeDisplayInputWindow(kind, offset, windows.private)
	default:
		return ErrSourceLost
	}
	if err != nil {
		return err
	}
	if n, err := child.input.Write(frame); err != nil || n != len(frame) {
		return ErrSourceLost
	}
	if kind == "managed_plain" {
		offsets.managed = next
	} else {
		offsets.private = next
	}
	return nil
}

// Encode each complete entry once and fill the frame without exceeding the
// existing setup line limit. The offset counts entries, never bytes.
func encodeDisplayInputWindow[T uint64 | PublicDisplayPrivateInput](kind string, offset int, entries []T) ([]byte, int, error) {
	if offset < 0 || offset >= len(entries) {
		return nil, 0, ErrSourceLost
	}
	frame := []byte(`{"type":"display_inputs","kind":"` + kind + `","offset":`)
	frame = append(strconv.AppendInt(frame, int64(offset), 10), `,"entries":[`...)
	const end = "]}\n"
	next := offset
	for ; next < len(entries); next++ {
		entry, err := json.Marshal(entries[next])
		if err != nil {
			return nil, 0, ErrSourceLost
		}
		comma := 0
		if next != offset {
			comma = 1
		}
		if len(frame)+comma+len(entry)+len(end) > helperSetupBytes {
			break
		}
		if comma != 0 {
			frame = append(frame, ',')
		}
		frame = append(frame, entry...)
	}
	if next == offset {
		return nil, 0, ErrSourceLost
	}
	return append(frame, end...), next, nil
}
