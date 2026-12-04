package userstate

import (
	"bytes"
	"sync"
	"testing"
)

func TestWireValidationOwnershipAndBound(t *testing.T) {
	v := NewWireValidation(4)
	if v.Matches(nil) || v.Matches([]byte("one")) {
		t.Fatal("an unpublished input matched")
	}
	input := []byte("one")
	v.Publish(input)
	input[0] = 'd'
	if !v.Matches([]byte("one")) || v.Matches(input) || v.Matches([]byte("ones")) {
		t.Fatal("publication aliased input or matched different bytes")
	}
	v.Publish([]byte("two"))
	if v.Matches([]byte("one")) || !v.Matches([]byte("two")) {
		t.Fatal("the slot did not replace its sole entry")
	}
	v.Publish([]byte("oversized"))
	if !v.Matches([]byte("two")) || v.Matches([]byte("oversized")) || len(v.input) > 4 {
		t.Fatal("retention budget was exceeded or evicted the last success")
	}
	v.Publish(nil)
	if !v.Matches([]byte{}) {
		t.Fatal("an explicitly published empty input lost exact equality")
	}
	other := NewWireValidation(4)
	if other.Matches(nil) {
		t.Fatal("separate owners shared a slot")
	}
}

func TestWireValidationConcurrentReplacement(t *testing.T) {
	v := NewWireValidation(64)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(value byte) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				input := bytes.Repeat([]byte{value}, 64)
				v.Publish(input)
				_ = v.Matches(input) // Another owner may already have replaced it.
				input[0] = 0
				if v.Matches(input) || v.Matches(make([]byte, 65)) {
					t.Error("caller mutation or oversized data matched")
				}
			}
		}(byte(i + 1))
	}
	wg.Wait()
	if len(v.input) != 64 || !v.valid {
		t.Fatal("concurrent publication changed the single-entry bound")
	}
}
