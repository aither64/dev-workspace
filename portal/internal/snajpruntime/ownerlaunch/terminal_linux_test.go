//go:build linux

package ownerlaunch

import (
	"context"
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

func TestConnectTerminalAttestsTheConnectedPeer(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	boot, err := currentBootID()
	if err != nil {
		t.Fatal(err)
	}
	group, err := workerCgroup(int32(os.Getpid()))
	if err != nil || group == "/" {
		t.Skipf("requires an existing non-root cgroup v2: %q, %v", group, err)
	}

	for _, mode := range []string{"exact", "replacement", "wrong cgroup", "wrong writer", "wrong instance", "wrong start", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			dotdir := t.TempDir()
			sessionDir := filepath.Join(dotdir, "sessions", observeSession)
			if err := os.MkdirAll(sessionDir, 0o700); err != nil {
				t.Fatal(err)
			}
			childCtx, stopChild := context.WithTimeout(t.Context(), 6*time.Second)
			defer stopChild()
			child := exec.CommandContext(childCtx, executable, "-test.run=^TestTerminalAttestationPeer$")
			child.Env = []string{"SNAJP_TERMINAL_FIXTURE_DIR=" + sessionDir, "SNAJP_TERMINAL_FIXTURE_MODE=" + mode}
			child.Stderr = os.Stderr
			gate, err := child.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Close()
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

			pid := int32(child.Process.Pid)
			_, start, err := identifyProcess(pid)
			if err != nil {
				t.Fatal(err)
			}
			expected := Owner{SessionID: observeSession, InstanceID: observeInstance, BootID: boot, PID: pid, StartTicks: start}
			wantGroup := group
			switch mode {
			case "wrong cgroup":
				wantGroup = filepath.Dir(group)
				if wantGroup == "/" {
					wantGroup = "/other-" + filepath.Base(group)
				}
			case "wrong instance":
				expected.InstanceID = strings.Repeat("c", 32)
			case "wrong start":
				expected.StartTicks++
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "exact" {
				sample, endSample := context.WithTimeout(ctx, time.Second)
				for _, want := range []bool{true, false} {
					attached, err := ReadControllerAttached(sample, dotdir, executable, expected, wantGroup)
					if err != nil || attached != want {
						endSample()
						t.Fatalf("standalone controller sample = %t, %v, want %t", attached, err, want)
					}
				}
				endSample()
			}
			type outcome struct {
				conn *net.UnixConn
				err  error
			}
			done := make(chan outcome, 1)
			go func() {
				conn, err := ConnectTerminal(ctx, dotdir, executable, expected, wantGroup)
				done <- outcome{conn, err}
			}()

			var replacement *net.UnixListener
			switch mode {
			case "replacement":
				fixtureSignal(t, status) // The view peer received hello and has not replied.
				if err := os.Rename(filepath.Join(sessionDir, "terminal.sock"), filepath.Join(sessionDir, "old.sock")); err != nil {
					t.Fatal(err)
				}
				replacement = listenAttestationFixture(t, sessionDir, "terminal.sock")
				if _, err := gate.Write([]byte("R")); err != nil {
					t.Fatal(err)
				}
			case "canceled":
				fixtureSignal(t, status)
				cancel()
				if _, err := gate.Write([]byte("R")); err != nil {
					t.Fatal(err)
				}
			}

			result := <-done
			if result.conn != nil {
				defer result.conn.Close()
			}
			if mode == "exact" {
				if result.err != nil || result.conn == nil {
					t.Fatalf("exact peer returned %v, %v", result.conn, result.err)
				}
				cancel() // Attestation cancellation must not close the handed-off stream.
				if err := os.Remove(filepath.Join(sessionDir, "terminal.sock")); err != nil {
					t.Fatal(err)
				}
				checkHandedOffStream(t, result.conn)
			} else {
				want := sessionview.ErrIdentity
				if mode == "canceled" {
					want = context.Canceled
				}
				if result.conn != nil || !errors.Is(result.err, want) {
					t.Fatalf("refusal returned %v, %v, want %v", result.conn, result.err, want)
				}
			}
			if replacement != nil {
				foreign := acceptAttestationFixture(t, replacement)
				defer foreign.Close()
				requireAttestationEOF(t, foreign)
			}
			if err := child.Wait(); err != nil {
				t.Fatalf("attestation peer failed: %v", err)
			}
		})
	}
}

func checkHandedOffStream(t *testing.T, conn *net.UnixConn) {
	t.Helper()
	file, err := conn.File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := unix.Shutdown(int(file.Fd()), unix.SHUT_WR); err != nil {
		t.Fatal(err)
	}
	var marker [1]byte
	if _, err := io.ReadFull(file, marker[:]); err != nil || marker[0] != 'T' {
		t.Fatalf("handed-off stream got %q, %v", marker, err)
	}
}

// Separate process so the socket credentials and F_GETLK identify the writer.
func TestTerminalAttestationPeer(t *testing.T) {
	directory := os.Getenv("SNAJP_TERMINAL_FIXTURE_DIR")
	if directory == "" {
		t.Skip("subprocess fixture")
	}
	mode := os.Getenv("SNAJP_TERMINAL_FIXTURE_MODE")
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
	view := listenAttestationFixture(t, directory, "view.sock")
	terminal := listenAttestationFixture(t, directory, "terminal.sock")
	_, _ = os.Stdout.WriteString("R")

	if mode == "exact" {
		for _, attached := range []string{"\x01", "\x00"} {
			status := acceptAttestationFixture(t, terminal)
			var request [8]byte
			if _, err := io.ReadFull(status, request[:]); err != nil || string(request[:]) != "SA\x05\x13\x00\x00\x00\x00" {
				_ = status.Close()
				t.Fatalf("expected a standalone SA/5 status request, got %q, %v", request, err)
			}
			if _, err := io.WriteString(status, "SA\x05\x13\x01\x00\x00\x00"+attached); err != nil {
				_ = status.Close()
				t.Fatal(err)
			}
			requireAttestationEOF(t, status)
			_ = status.Close()
		}
	}
	conn := acceptAttestationFixture(t, view)
	defer conn.Close()
	hello := fixtureStateFrame(`{"type":"hello","version":1}`)
	received := make([]byte, len(hello))
	if _, err := io.ReadFull(conn, received); err != nil || string(received) != string(hello) {
		t.Fatalf("expected passive SV/1 hello, got %q, %v", received, err)
	}
	if mode == "replacement" || mode == "canceled" {
		_, _ = os.Stdout.WriteString("R")
		var release [1]byte
		if _, err := io.ReadFull(os.Stdin, release[:]); err != nil {
			t.Fatal(err)
		}
	}
	if mode != "canceled" {
		capabilities := fmt.Sprintf(`{"type":"capabilities","version":1,"session":%q,"instance":%q,"features":["observe","control"]}`,
			observeSession, observeInstance)
		if _, err := conn.Write(fixtureStateFrame(capabilities)); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "view" {
		state := `{"type":"state","state":{"seq":0,"end":0,"sha256":"` + strings.Repeat("0", 64) +
			`","schema":4,"active":false,"provider":"original","model":"fixture","effort":"low","service_tier":""}}`
		if _, err := conn.Write(fixtureStateFrame(state)); err != nil {
			t.Fatal(err)
		}
	}
	requireAttestationEOF(t, conn)
	switch mode {
	case "replacement", "wrong instance", "canceled", "view":
		return
	}
	term := acceptAttestationFixture(t, terminal)
	defer term.Close()
	requireAttestationEOF(t, term)
	if mode == "exact" {
		if _, err := term.Write([]byte("T")); err != nil {
			t.Fatal(err)
		}
	}
}

func listenAttestationFixture(t *testing.T, directory, name string) *net.UnixListener {
	t.Helper()
	dir, err := os.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	address := fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), name)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := os.Chmod(address, 0o600); err != nil {
		t.Fatal(err)
	}
	return listener
}

func acceptAttestationFixture(t *testing.T, listener *net.UnixListener) *net.UnixConn {
	t.Helper()
	if err := listener.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	return conn
}

func requireAttestationEOF(t *testing.T, conn *net.UnixConn) {
	t.Helper()
	var received [1]byte
	if n, err := conn.Read(received[:]); n != 0 || err != io.EOF {
		t.Fatalf("expected zero subsequent bytes and EOF, read %d bytes, %v", n, err)
	}
}
