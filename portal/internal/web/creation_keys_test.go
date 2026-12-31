package web

import (
	"bytes"
	"testing"
)

func TestRepeatedCreationKeys(t *testing.T) {
	for _, n := range []int{32, 512} {
		data := append([]byte(`{"a":[`), bytes.Repeat([]byte(`{"key":1},`), n)...)
		data = append(data, `{"x":1,"y":2}]}`...)
		if err := rejectDuplicateCreationJSONKeys(data); err != nil {
			t.Fatal(err)
		}
		if a := testing.AllocsPerRun(5, func() {
			if err := rejectDuplicateCreationJSONKeys(data); err != nil {
				t.Fatal(err)
			}
		}); a > 1 {
			t.Errorf("reparsed %d objects on a repeat read (%.0f allocations)", n, a)
		}
		data[bytes.LastIndexByte(data, 'y')] = 'x'
		if rejectDuplicateCreationJSONKeys(data) == nil {
			t.Fatal("accepted duplicate in changed record")
		}
	}
}
