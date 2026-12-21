package history

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ReadFinalAnswer reads the exact current protected turns cut. No earlier
// page, untagged result, or visible assistant text is a fallback witness.
func (s *ProtectedSource) ReadFinalAnswer(ctx context.Context) (*ProtectedFinalAnswer, Watermark, error) {
	bound := s.source.pagingBound
	page, answer, err := s.ReadFinalPage(ctx, PageRequest{
		Target: s.source.key.ref, Watermark: bound, Before: bound.Sequence + 1,
	})
	if err != nil {
		return nil, Watermark{}, err
	}
	return answer, page.Watermark, nil
}

// ReadFinalPage returns the protected transcript and an optional final-answer
// witness from the same current page exchange.
func (s *ProtectedSource) ReadFinalPage(ctx context.Context, req PageRequest) (NativePage, *ProtectedFinalAnswer, error) {
	page, err := s.source.readProtectedPagingMode(ctx, req, true)
	return page, page.final, err
}

func readProtectedFinalMarker(raw []byte, rows []Row, rawRows []byte) (*ProtectedFinalAnswer, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	fields := readProtectedObject(raw, 4)
	var answer ProtectedFinalAnswer
	if len(fields) != 4 || !fields.read("turn", &answer.TurnID) || !lowerHex(answer.TurnID, 32) ||
		!fields.read("response", &answer.ResponseID) || !lowerHex(answer.ResponseID, 32) ||
		!fields.read("item", &answer.ItemID) || !lowerHex(answer.ItemID, 32) ||
		!fields.read("id", &answer.RowID) || !strings.HasPrefix(answer.RowID, answer.ResponseID+"/") {
		return nil, ErrSourceLost
	}
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		if row.ID == answer.RowID && row.Role == "assistant" && row.TurnID == answer.TurnID &&
			(row.TurnStatus == "" || row.TurnStatus == "completed") && strings.TrimSpace(row.Text) != "" {
			if strings.ContainsRune(row.Text, utf8.RuneError) && !validFinalUnicodeEscapes(rawRows) {
				return nil, ErrSourceLost
			}
			answer.Text = row.Text
			return &answer, nil
		}
	}
	return nil, ErrSourceLost
}

// The rows have already parsed as JSON. Reject a lone surrogate before it
// can become a replacement character in the selected answer's commitment.
func validFinalUnicodeEscapes(raw []byte) bool {
	for len(raw) != 0 {
		i := bytes.IndexByte(raw, '\\')
		if i < 0 {
			return true
		}
		raw = raw[i+1:]
		if len(raw) < 1 {
			return false
		}
		if raw[0] != 'u' {
			raw = raw[1:]
			continue
		}
		if len(raw) < 5 {
			return false
		}
		unit, _ := strconv.ParseUint(string(raw[1:5]), 16, 16)
		raw = raw[5:]
		if unit >= 0xDC00 && unit <= 0xDFFF {
			return false
		}
		if unit >= 0xD800 && unit <= 0xDBFF {
			if len(raw) < 6 || raw[0] != '\\' || raw[1] != 'u' {
				return false
			}
			low, _ := strconv.ParseUint(string(raw[2:6]), 16, 16)
			if low < 0xDC00 || low > 0xDFFF {
				return false
			}
			raw = raw[6:]
		}
	}
	return true
}
