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
	cursorVersion        = 1
	forkCursorVersion    = 2
	cursorScopeEnd       = 1 + sha256.Size
	cursorSeqEnd         = cursorScopeEnd + 8
	cursorOffsetEnd      = cursorSeqEnd + 8
	cursorBeforeEnd      = cursorOffsetEnd + 8
	cursorPayloadLen     = cursorBeforeEnd + 64
	cursorSize           = cursorPayloadLen + sha256.Size
	forkCursorPayloadLen = cursorPayloadLen + 8
	forkCursorSize       = forkCursorPayloadLen + sha256.Size
)

// Scope spans the retained conversation. A fresh request still verifies its
// full backend.Identity, including a replacement owner's generation.
func cursorScope(view View) [32]byte {
	ref := view.Conversation
	scope := strings.Join([]string{
		"snajpagent-history-v1", view.Identity.ScopeKey, ref.Session.Workspace,
		ref.Session.Slug, ref.Session.Incarnation, ref.Member, ref.Incarnation, ref.NativeID,
	}, "\x00")
	if view.ForkRoleSHA256 != "" {
		scope += "\x00fork-rows-v3\x00" + view.ForkRoleSHA256
	}
	return sha256.Sum256([]byte(scope))
}

func (r *Reader) encodeCursor(bound Watermark, before, seedBefore uint64) backend.HistoryCursor {
	var storage [forkCursorSize]byte
	token := storage[:cursorSize]
	payloadLen := cursorPayloadLen
	token[0] = cursorVersion
	if r.view.ForkRoleSHA256 != "" {
		token = storage[:forkCursorSize]
		payloadLen = forkCursorPayloadLen
		token[0] = forkCursorVersion
		binary.BigEndian.PutUint64(token[cursorPayloadLen:payloadLen], seedBefore)
	}
	copy(token[1:cursorScopeEnd], r.scope[:])
	binary.BigEndian.PutUint64(token[cursorScopeEnd:cursorSeqEnd], bound.Sequence)
	binary.BigEndian.PutUint64(token[cursorSeqEnd:cursorOffsetEnd], bound.End)
	binary.BigEndian.PutUint64(token[cursorOffsetEnd:cursorBeforeEnd], before)
	copy(token[cursorBeforeEnd:cursorPayloadLen], bound.SHA256)
	mac := hmac.New(sha256.New, r.key[:])
	mac.Write(token[:payloadLen])
	signed := mac.Sum(token[:payloadLen])
	return backend.HistoryCursor(base64.RawURLEncoding.EncodeToString(signed))
}

func (r *Reader) decodeCursor(cursor backend.HistoryCursor) (Watermark, uint64, uint64, error) {
	invalid := &backend.CursorError{Code: "transcript_cursor_invalid"}
	size, payloadLen, version := cursorSize, cursorPayloadLen, byte(cursorVersion)
	if r.view.ForkRoleSHA256 != "" {
		size, payloadLen, version = forkCursorSize, forkCursorPayloadLen, forkCursorVersion
	}
	if len(cursor) != base64.RawURLEncoding.EncodedLen(size) {
		return Watermark{}, 0, 0, invalid
	}
	var storage [forkCursorSize]byte
	token := storage[:size]
	n, err := base64.RawURLEncoding.Strict().Decode(token, []byte(cursor))
	if err != nil || n != size || token[0] != version {
		return Watermark{}, 0, 0, invalid
	}
	mac := hmac.New(sha256.New, r.key[:])
	mac.Write(token[:payloadLen])
	if !hmac.Equal(mac.Sum(nil), token[payloadLen:]) {
		return Watermark{}, 0, 0, invalid
	}
	bound := Watermark{
		Sequence: binary.BigEndian.Uint64(token[cursorScopeEnd:cursorSeqEnd]),
		End:      binary.BigEndian.Uint64(token[cursorSeqEnd:cursorOffsetEnd]),
		SHA256:   string(token[cursorBeforeEnd:cursorPayloadLen]),
	}
	before := binary.BigEndian.Uint64(token[cursorOffsetEnd:cursorBeforeEnd])
	var seedBefore uint64
	if version == forkCursorVersion {
		seedBefore = binary.BigEndian.Uint64(token[cursorPayloadLen:payloadLen])
		if before == 2 && seedBefore < 2 || before != 2 && seedBefore != 0 {
			return Watermark{}, 0, 0, invalid
		}
	}
	if !bound.valid() || before < 2 || before > bound.Sequence {
		return Watermark{}, 0, 0, invalid
	}
	current := r.view.Watermark
	older := bound.Sequence < current.Sequence && bound.End < current.End
	if !hmac.Equal(token[1:cursorScopeEnd], r.scope[:]) || (bound != current && !older) {
		return Watermark{}, 0, 0, cursorReset()
	}
	return bound, before, seedBefore, nil
}

func cursorReset() error {
	return &backend.CursorError{Code: "transcript_reset_required"}
}
