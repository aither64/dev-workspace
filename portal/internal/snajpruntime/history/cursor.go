package history

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"strings"

	"github.com/aither64/codex-web/conversation/backend"
)

const (
	cursorVersion    = 1
	cursorScopeEnd   = 1 + sha256.Size
	cursorSeqEnd     = cursorScopeEnd + 8
	cursorOffsetEnd  = cursorSeqEnd + 8
	cursorBeforeEnd  = cursorOffsetEnd + 8
	cursorPayloadLen = cursorBeforeEnd + 64
	cursorSize       = cursorPayloadLen + sha256.Size
)

// Scope spans the retained conversation. A fresh request still verifies its
// full backend.Identity, including a replacement owner's generation.
func cursorScope(view View) [32]byte {
	ref := view.Conversation
	scope := strings.Join([]string{
		"snajpagent-history-v1", view.Identity.ScopeKey, ref.Session.Workspace,
		ref.Session.Slug, ref.Session.Incarnation, ref.Member, ref.Incarnation, ref.NativeID,
	}, "\x00")
	return sha256.Sum256([]byte(scope))
}

func (r *Reader) encodeCursor(bound Watermark, before uint64) backend.HistoryCursor {
	var token [cursorSize]byte
	token[0] = cursorVersion
	copy(token[1:cursorScopeEnd], r.scope[:])
	binary.BigEndian.PutUint64(token[cursorScopeEnd:cursorSeqEnd], bound.Sequence)
	binary.BigEndian.PutUint64(token[cursorSeqEnd:cursorOffsetEnd], bound.End)
	binary.BigEndian.PutUint64(token[cursorOffsetEnd:cursorBeforeEnd], before)
	copy(token[cursorBeforeEnd:cursorPayloadLen], bound.SHA256)
	mac := hmac.New(sha256.New, r.key[:])
	mac.Write(token[:cursorPayloadLen])
	signed := mac.Sum(token[:cursorPayloadLen])
	return backend.HistoryCursor(base64.RawURLEncoding.EncodeToString(signed))
}

func (r *Reader) decodeCursor(cursor backend.HistoryCursor) (Watermark, uint64, error) {
	invalid := &backend.CursorError{Code: "transcript_cursor_invalid"}
	if len(cursor) != base64.RawURLEncoding.EncodedLen(cursorSize) {
		return Watermark{}, 0, invalid
	}
	var token [cursorSize]byte
	n, err := base64.RawURLEncoding.Strict().Decode(token[:], []byte(cursor))
	if err != nil || n != cursorSize || token[0] != cursorVersion {
		return Watermark{}, 0, invalid
	}
	mac := hmac.New(sha256.New, r.key[:])
	mac.Write(token[:cursorPayloadLen])
	if !hmac.Equal(mac.Sum(nil), token[cursorPayloadLen:]) {
		return Watermark{}, 0, invalid
	}
	bound := Watermark{
		Sequence: binary.BigEndian.Uint64(token[cursorScopeEnd:cursorSeqEnd]),
		End:      binary.BigEndian.Uint64(token[cursorSeqEnd:cursorOffsetEnd]),
		SHA256:   string(token[cursorBeforeEnd:cursorPayloadLen]),
	}
	before := binary.BigEndian.Uint64(token[cursorOffsetEnd:cursorBeforeEnd])
	if !bound.valid() || before < 2 || before > bound.Sequence {
		return Watermark{}, 0, invalid
	}
	current := r.view.Watermark
	older := bound.Sequence < current.Sequence && bound.End < current.End
	if !hmac.Equal(token[1:cursorScopeEnd], r.scope[:]) || (bound != current && !older) {
		return Watermark{}, 0, cursorReset()
	}
	return bound, before, nil
}

func cursorReset() error {
	return &backend.CursorError{Code: "transcript_reset_required"}
}
