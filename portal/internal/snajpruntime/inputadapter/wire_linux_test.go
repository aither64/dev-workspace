package inputadapter

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

const generation = 7

type wire map[string]any

type peer struct {
	*testing.T
	conn *net.UnixConn
}

func startPeer(t *testing.T, run func(peer)) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "owner")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = directory.Close() })
	socket := fmt.Sprintf("/proc/self/fd/%d/view.sock", directory.Fd())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	if err := os.Chmod(socket, 0o600); err != nil {
		close(done)
		t.Fatal(err)
	}
	go func() {
		defer close(done)
		conn, err := listener.AcceptUnix()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Error(err)
			return
		}
		run(peer{T: t, conn: conn})
	}()
	return filepath.Join(root, "view.sock")
}

func (p peer) hello(instance string) {
	p.helloFeatures(instance, "control", "submit", "queue", "receipts", "cancel", "send")
}

func (p peer) helloFeatures(instance string, features ...string) {
	p.Helper()
	p.want(wire{"type": "hello", "version": 1})
	p.reply(wire{"type": "capabilities", "version": 1, "session": sessionID, "instance": instance,
		"features": append([]string{"observe"}, features...)})
}

func (p peer) bind() {
	p.want(wire{"type": "reserve"})
	p.reply(wire{"type": "reserved", "generation": generation})
	p.want(wire{"type": "commit", "generation": generation})
	p.reply(wire{"type": "bound", "generation": generation, "unrouted_drafts": true})
}

func (p peer) abort(format string, args ...any) {
	p.Helper()
	p.Errorf(format, args...)
	runtime.Goexit()
}

// Test samples fit in one SV/1 fragment. Using the real socket exercises
// sessionview without reproducing its general framing or state decoder.
func (p peer) want(expected wire) {
	p.Helper()
	var header [24]byte
	if _, err := io.ReadFull(p.conn, header[:]); err != nil {
		p.abort("read request: %v", err)
	}
	frameBytes := binary.LittleEndian.Uint32(header[4:8])
	if string(header[:4]) != "SV\x01\x01" || frameBytes <= 16 || frameBytes > 16384 ||
		binary.LittleEndian.Uint64(header[8:16]) != 0 || binary.LittleEndian.Uint64(header[16:]) != uint64(frameBytes-16) {
		p.abort("unexpected SV/1 frame header %x", header)
	}
	data := make([]byte, frameBytes-16)
	if _, err := io.ReadFull(p.conn, data); err != nil {
		p.abort("read request JSON: %v", err)
	}
	var fields wire
	if err := json.Unmarshal(data, &fields); err != nil {
		p.abort("decode request: %v", err)
	}
	got, _ := json.Marshal(fields)
	want, _ := json.Marshal(expected)
	if string(got) != string(want) {
		p.abort("request = %s, want %s", got, want)
	}
}

func (p peer) reply(value wire) {
	p.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		p.abort("encode fixture reply: %v", err)
	}
	frame := make([]byte, 24+len(data))
	copy(frame, "SV\x01\x01")
	binary.LittleEndian.PutUint32(frame[4:8], uint32(16+len(data)))
	binary.LittleEndian.PutUint64(frame[16:24], uint64(len(data)))
	copy(frame[24:], data)
	if _, err := p.conn.Write(frame); err != nil {
		p.abort("write reply: %v", err)
	}
}

func (p peer) wantClose() {
	p.Helper()
	var next [1]byte
	if _, err := p.conn.Read(next[:]); err != io.EOF {
		p.Errorf("expected close without another request, got %v", err)
	}
}

func terminal(status, event string, sequence int) wire {
	return wire{"type": "result", "id": requestID, "status": status, "event": event,
		"seq": sequence, "draft_cleared": 0}
}
