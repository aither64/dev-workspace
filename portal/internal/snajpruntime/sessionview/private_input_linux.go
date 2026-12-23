package sessionview

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"unicode/utf8"
)

// PrivateInput declares which prefix of a managed upload prompt may be
// projected, and which exact literals must remain private. It is composed
// by the upload owner, never taken from public request fields.
type PrivateInput struct {
	VisibleBytes int      `json:"visible_bytes"`
	Literals     []string `json:"literals"`
}

// Digest returns the native annotation commitment after checking the exact
// submitted text. The prefix may be empty for file-only submissions.
func (p PrivateInput) Digest(text string) (string, error) {
	if p.VisibleBytes < 0 || p.VisibleBytes >= len(text) || !utf8.ValidString(text) || !utf8.ValidString(text[:p.VisibleBytes]) ||
		len(p.Literals) == 0 || len(p.Literals) > 100 {
		return "", ErrInvalidInput
	}
	digest := sha256.New()
	digest.Write([]byte(strconv.Itoa(p.VisibleBytes)))
	digest.Write([]byte{0})
	seen := make(map[string]bool, len(p.Literals))
	var total int
	for _, literal := range p.Literals {
		if literal == "" || !utf8.ValidString(literal) || strings.ContainsRune(literal, '\x00') ||
			seen[literal] || len(literal) > 16<<10 || len(literal) > maxPromptBytes-total {
			return "", ErrInvalidInput
		}
		seen[literal] = true
		total += len(literal)
		digest.Write([]byte(literal))
		digest.Write([]byte{0})
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
