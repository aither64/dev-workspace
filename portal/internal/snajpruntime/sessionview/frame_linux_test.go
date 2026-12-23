package sessionview

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
)

func nativeFrame(offset, total uint64, body []byte) []byte {
	frame := []byte{'S', 'V', 1, 1}
	frame = binary.LittleEndian.AppendUint32(frame, uint32(16+len(body)))
	frame = binary.LittleEndian.AppendUint64(frame, offset)
	frame = binary.LittleEndian.AppendUint64(frame, total)
	return append(frame, body...)
}

type shortWriter struct{ bytes.Buffer }

func (w *shortWriter) Write(data []byte) (int, error) {
	return w.Buffer.Write(data[:min(len(data), 13)])
}

type shortReader struct{ io.Reader }

func (r shortReader) Read(data []byte) (int, error) {
	return r.Reader.Read(data[:min(len(data), 17)])
}

func TestFrameFragmentation(t *testing.T) {
	const firstFragment = 16368
	text := strings.Repeat("x", firstFragment+71)
	body := []byte(`{"text":"` + text + `"}`)
	var wire shortWriter
	if err := writeMessage(&wire, body); err != nil {
		t.Fatal(err)
	}
	total := uint64(len(body))
	expected := append(nativeFrame(0, total, body[:firstFragment]), nativeFrame(firstFragment, total, body[firstFragment:])...)
	if !bytes.Equal(wire.Bytes(), expected) {
		t.Fatal("unexpected SV/1 framing")
	}
	message, err := readMessage(shortReader{&wire})
	var decoded string
	if err != nil || !message.read("text", &decoded) || decoded != text {
		t.Fatalf("failed to decode fragmented message: %v", err)
	}
}

func TestFrameBoundsAndTruncation(t *testing.T) {
	header := func(length uint32) []byte {
		return binary.LittleEndian.AppendUint32([]byte{'S', 'V', 1, 1}, length)
	}
	wrongVersion := nativeFrame(0, 2, []byte("{}"))
	wrongVersion[2] = 2
	for _, test := range []struct {
		name string
		wire []byte
		want error
	}{
		{"empty", nil, io.EOF},
		{"partial header", header(18)[:7], io.ErrUnexpectedEOF},
		{"missing body", header(18), io.ErrUnexpectedEOF},
		{"partial body", nativeFrame(0, 2, []byte("{}"))[:25], io.ErrUnexpectedEOF},
		{"missing fragment", nativeFrame(0, 2, []byte("{")), io.ErrUnexpectedEOF},
		{"oversized frame", header(16385), ErrProtocol},
		{"empty fragment", nativeFrame(0, 1, nil), ErrProtocol},
		{"oversized declaration", nativeFrame(0, 6*1024*1024+16385, []byte("{")), ErrProtocol},
		{"zero total", nativeFrame(0, 0, []byte("{")), ErrProtocol},
		{"wrong version", wrongVersion, ErrProtocol},
		{"first offset", nativeFrame(1, 2, []byte("}")), ErrProtocol},
		{"overrun", nativeFrame(0, 1, []byte("{}")), ErrProtocol},
		{"changed total", append(nativeFrame(0, 2, []byte("{")), nativeFrame(1, 3, []byte("}"))...), ErrProtocol},
		{"fragment gap", append(nativeFrame(0, 3, []byte("{")), nativeFrame(2, 3, []byte("}"))...), ErrProtocol},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := readMessage(bytes.NewReader(test.wire)); !errors.Is(err, test.want) {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}
	if err := writeMessage(io.Discard, make([]byte, maxMessageBytes+1)); err != ErrProtocol {
		t.Fatalf("oversized write: %v", err)
	}
}

func TestFrameStrictObjects(t *testing.T) {
	for _, body := range []string{`null`, `[{}]`, `{} []`, `{"id":"a","\u0069d":"b"}`, "{\"x\":\"\xff\"}"} {
		wire := nativeFrame(0, uint64(len(body)), []byte(body))
		if _, err := readMessage(bytes.NewReader(wire)); err != ErrProtocol {
			t.Fatalf("accepted invalid object %q: %v", body, err)
		}
	}
}
