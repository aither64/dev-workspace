package sessionview

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"unicode/utf8"
)

const (
	frameHeaderSize    = 8
	fragmentHeaderSize = 16
	maxFramePayload    = 16 << 10
	maxPromptBytes     = 1 << 20
	maxMessageBytes    = 6*maxPromptBytes + maxFramePayload
)

var frameMagic = [4]byte{'S', 'V', 1, 1}

// readMessage grows with received bytes, not the peer's declared total.
func readMessage(reader io.Reader) (message, error) {
	var frame [frameHeaderSize + maxFramePayload]byte
	var body []byte
	var total uint64
	for {
		if _, err := io.ReadFull(reader, frame[:frameHeaderSize]); err != nil {
			if err == io.EOF && len(body) != 0 {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		size := binary.LittleEndian.Uint32(frame[4:frameHeaderSize])
		if [4]byte(frame[:4]) != frameMagic || size <= fragmentHeaderSize || size > maxFramePayload {
			return nil, ErrProtocol
		}
		payload := frame[frameHeaderSize : frameHeaderSize+int(size)]
		if _, err := io.ReadFull(reader, payload); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		offset := binary.LittleEndian.Uint64(payload[:8])
		declared := binary.LittleEndian.Uint64(payload[8:fragmentHeaderSize])
		fragment := payload[fragmentHeaderSize:]
		if offset != uint64(len(body)) || declared == 0 || declared > maxMessageBytes ||
			(total != 0 && declared != total) || offset > declared || uint64(len(fragment)) > declared-offset {
			return nil, ErrProtocol
		}
		total = declared
		body = append(body, fragment...)
		if uint64(len(body)) == total {
			return decodeObject(body)
		}
	}
}

func writeMessage(writer io.Writer, body []byte) error {
	if len(body) == 0 || len(body) > maxMessageBytes {
		return ErrProtocol
	}
	var frame [frameHeaderSize + maxFramePayload]byte
	copy(frame[:4], frameMagic[:])
	for offset := 0; offset < len(body); {
		fragment := min(len(body)-offset, maxFramePayload-fragmentHeaderSize)
		binary.LittleEndian.PutUint32(frame[4:8], uint32(fragmentHeaderSize+fragment))
		binary.LittleEndian.PutUint64(frame[8:16], uint64(offset))
		binary.LittleEndian.PutUint64(frame[16:24], uint64(len(body)))
		copy(frame[24:], body[offset:offset+fragment])
		out := frame[:24+fragment]
		for len(out) > 0 {
			n, err := writer.Write(out)
			if err != nil {
				return err
			}
			if n == 0 {
				return io.ErrShortWrite
			}
			out = out[n:]
		}
		offset += fragment
	}
	return nil
}

type message map[string]json.RawMessage

// Decode only the envelope or state object projected by this client. Other
// state fields may contain frontend metadata and carry no admission authority.
func decodeObject(data []byte) (message, error) {
	if !utf8.Valid(data) {
		return nil, ErrProtocol
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if first, err := decoder.Token(); err != nil || first != json.Delim('{') {
		return nil, ErrProtocol
	}
	fields := make(message)
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] != nil {
			return nil, ErrProtocol
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, ErrProtocol
		}
		fields[name] = value
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil, ErrProtocol
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, ErrProtocol
	}
	return fields, nil
}

func (m message) read(key string, into any) bool {
	value := m[key]
	return value != nil && !bytes.Equal(value, []byte("null")) && json.Unmarshal(value, into) == nil
}
