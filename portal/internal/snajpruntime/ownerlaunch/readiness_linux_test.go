//go:build linux

package ownerlaunch

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const (
	observeSession  = "0123456789abcdef0123456789abcdef"
	observeInstance = "89abcdef0123456789abcdef01234567"
	observeDigest   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func TestObserveStateExactOwner(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	boot, err := currentBootID()
	if err != nil {
		t.Fatal(err)
	}
	wrongExecutable := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(wrongExecutable, nil, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"exact", "wrong session", "wrong instance", "wrong pid", "wrong birth", "wrong writer", "wrong executable", "malformed state", "canceled state"} {
		t.Run(name, func(t *testing.T) {
			dotdir := t.TempDir()
			sessionDir := filepath.Join(dotdir, "sessions", observeSession)
			expected := Owner{SessionID: observeSession, InstanceID: observeInstance, BootID: boot}
			if name == "wrong session" {
				expected.SessionID = strings.Repeat("d", 32)
				sessionDir = filepath.Join(dotdir, "sessions", expected.SessionID)
			}
			if err := os.MkdirAll(sessionDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if name == "wrong writer" {
				lock, err := os.OpenFile(filepath.Join(sessionDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				writer := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
				if err := unix.FcntlFlock(lock.Fd(), unix.F_SETLK, &writer); err != nil {
					t.Fatal(err)
				}
			}

			childContext, stopChild := context.WithTimeout(t.Context(), 6*time.Second)
			defer stopChild()
			child := exec.CommandContext(childContext, executable, "-test.run=^TestObserveStatePeer$")
			child.Env = []string{"SNAJP_OWNERLAUNCH_OBSERVE_DIR=" + sessionDir, "SNAJP_OWNERLAUNCH_OBSERVE_MODE=" + name}
			child.Stderr = os.Stderr
			release, err := child.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer release.Close()
			status, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if child.ProcessState == nil {
					_ = child.Process.Kill()
					_ = child.Wait()
				}
			}()
			fixtureSignal(t, status)
			expected.PID = int32(child.Process.Pid)
			if _, expected.StartTicks, err = identifyProcess(expected.PID); err != nil {
				t.Fatal(err)
			}
			path := executable
			switch name {
			case "wrong instance":
				expected.InstanceID = strings.Repeat("c", 32)
			case "wrong pid":
				expected.PID = int32(os.Getpid())
			case "wrong birth":
				expected.StartTicks++
			case "wrong executable":
				path = wrongExecutable
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if name == "canceled state" {
				go func() {
					_, _ = io.ReadFull(status, make([]byte, 1))
					cancel()
				}()
			}
			state, err := ObserveState(ctx, dotdir, path, expected)
			if name == "exact" {
				want := sessionview.State{Sequence: 4, End: 128, SHA256: observeDigest, Schema: 4,
					Provider: "fixture", Model: "none", Effort: "low"}
				if err != nil || state != want {
					t.Fatalf("passive state = %+v, %v", state, err)
				}
			} else {
				want := sessionview.ErrIdentity
				switch name {
				case "malformed state":
					want = sessionview.ErrProtocol
				case "canceled state":
					want = context.Canceled
				}
				if !errors.Is(err, want) || state != (sessionview.State{}) {
					t.Fatalf("refusal returned %+v, %v, want %v", state, err, want)
				}
			}
			_ = release.Close()
			diagnostic, _ := io.ReadAll(status)
			if err := child.Wait(); err != nil {
				t.Fatalf("passive peer failed: %v\n%s", err, diagnostic)
			}
		})
	}

	expected := Owner{SessionID: observeSession, InstanceID: observeInstance, PID: int32(os.Getpid()), StartTicks: 1, BootID: "wrong-boot"}
	if state, err := ObserveState(t.Context(), t.TempDir(), executable, expected); state != (sessionview.State{}) ||
		err == nil || !strings.Contains(err.Error(), "boot identity changed") {
		t.Fatalf("boot mismatch returned %+v, %v", state, err)
	}
}

func fixtureSignal(t *testing.T, status io.Reader) {
	t.Helper()
	var one [1]byte
	if _, err := io.ReadFull(status, one[:]); err != nil || one[0] != 'R' {
		diagnostic, _ := io.ReadAll(status)
		t.Fatalf("worker fixture not ready: %q, %v\n%s", one[:], err, diagnostic)
	}
}

// Run the peer and writer in a separate process because F_GETLK reports
// conflicts only with other processes' locks. The fixture has no terminal
// socket and accepts exactly one hello and no subsequent client messages.
func TestObserveStatePeer(t *testing.T) {
	directory := os.Getenv("SNAJP_OWNERLAUNCH_OBSERVE_DIR")
	if directory == "" {
		t.Skip("subprocess fixture")
	}
	mode := os.Getenv("SNAJP_OWNERLAUNCH_OBSERVE_MODE")
	dir, err := os.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	lock, err := os.OpenFile(filepath.Join(directory, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if mode != "wrong writer" {
		writer := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
		if err := unix.FcntlFlock(lock.Fd(), unix.F_SETLK, &writer); err != nil {
			t.Fatal(err)
		}
	}
	address := fmt.Sprintf("/proc/self/fd/%d/view.sock", dir.Fd())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(address, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = listener.SetDeadline(time.Now().Add(4 * time.Second))
	_, _ = os.Stdout.WriteString("R")
	conn, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))

	hello := fixtureStateFrame(`{"type":"hello","version":1}`)
	request := make([]byte, len(hello))
	if _, err := io.ReadFull(conn, request); err != nil || string(request) != string(hello) {
		t.Fatalf("received a request other than passive hello: %q, %v", request, err)
	}
	capabilities := fmt.Sprintf(`{"type":"capabilities","version":1,"session":%q,"instance":%q,"features":["observe","control"]}`,
		observeSession, observeInstance)
	if _, err := conn.Write(fixtureStateFrame(capabilities)); err != nil {
		t.Fatal(err)
	}
	switch mode {
	case "exact", "malformed state":
		state := fmt.Sprintf(`{"type":"state","state":{"seq":4,"end":128,"schema":4,"sha256":%q,"active":false,"provider":"fixture","model":"none","effort":"low","service_tier":""}}`, observeDigest)
		if mode == "malformed state" {
			state = `{"type":"state","state":{"seq":4}}`
		}
		if _, err := conn.Write(fixtureStateFrame(state)); err != nil {
			t.Fatal(err)
		}
	case "canceled state":
		_, _ = os.Stdout.WriteString("R")
	}
	var extra [1]byte
	n, err := conn.Read(extra[:])
	// Linux can reset the stream when cancellation closes it with an unread reply.
	canceledReset := mode == "canceled state" && errors.Is(err, unix.ECONNRESET)
	if n != 0 || (err != io.EOF && !canceledReset) {
		t.Fatalf("expected the observer to close without further requests: read %d bytes, %v", n, err)
	}
	// Preserve the writer until the caller has collected the observation.
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func fixtureStateFrame(body string) []byte {
	frame := make([]byte, 24+len(body))
	copy(frame, "SV\x01\x01")
	binary.LittleEndian.PutUint32(frame[4:8], uint32(16+len(body)))
	binary.LittleEndian.PutUint64(frame[16:24], uint64(len(body)))
	copy(frame[24:], body)
	return frame
}
