package userstate

import (
	"bytes"
	"sync"
)

// WireValidation retains one owned input for a fixed owner's strict validator.
// It contains no decoded state or authority. The owner must publish only after
// complete successful validation and still decode and validate current meaning
// on a match. Retained private bytes must never be logged or persisted.
type WireValidation struct {
	mu        sync.Mutex
	byteBound int
	input     []byte
	valid     bool
}

// NewWireValidation fixes a retention budget, not an input acceptance limit.
func NewWireValidation(byteBound int) *WireValidation {
	return &WireValidation{byteBound: byteBound}
}

func (v *WireValidation) Matches(input []byte) bool {
	if len(input) > v.byteBound {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.valid && len(input) == len(v.input) && bytes.Equal(input, v.input)
}

// Publish never aliases the caller's buffer. Decoding and cloning stay outside
// the comparison/publication mutex; concurrent cold validation may be duplicated.
func (v *WireValidation) Publish(input []byte) {
	if len(input) > v.byteBound {
		return
	}
	owned := bytes.Clone(input)
	v.mu.Lock()
	v.input, v.valid = owned, true
	v.mu.Unlock()
}
