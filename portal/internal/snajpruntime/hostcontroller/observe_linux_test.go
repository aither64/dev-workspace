package hostcontroller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

const observeFixtureRequest = "{\"version\":1,\"operation\":\"observe\"}\n"

func observeFixture(t *testing.T) (*Controller, supervisor.Observation, HostObservation, string, uint32) {
	t.Helper()
	c, d, _ := testLayout(t)
	uid := uint32(os.Geteuid())
	if uid == 0 {
		t.Skip("supervisor protocol requires a non-root workspace UID")
	}
	ref := testPrepare(t, c, d)
	pid := os.Getpid()
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		t.Fatal(err)
	}
	end := strings.LastIndex(string(data), ") ")
	if end < 0 {
		t.Fatal("invalid fixture process stat")
	}
	start := strings.Fields(string(data[end+2:]))[19]
	host := HostObservation{InvocationRef: invocation(ref), Outcome: Running, MainPID: pid}
	reply := supervisor.Observation{Version: 1, Descriptor: d, Digest: ref.Digest,
		BootID: host.BootID, InvocationID: host.InvocationID, ControlGroup: host.ControlGroup, PID: pid, PIDStart: start}
	return c, reply, host, filepath.Join(c.stateRoot, "instances", instance, "control.sock"), uid
}

func observeListener(t *testing.T, path string, serve func(*net.UnixConn) error) <-chan error {
	t.Helper()
	// Use a short socket address even when the fixture path exceeds sun_path.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	address := fmt.Sprintf("/proc/self/fd/%d/control.sock", dir.Fd())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		conn, err := listener.AcceptUnix()
		if err == nil {
			defer conn.Close()
			err = conn.SetDeadline(time.Now().Add(5 * time.Second))
			if err == nil {
				err = serve(conn)
			}
		}
		done <- err
	}()
	return done
}

func writeObservation(conn *net.UnixConn, data []byte) error {
	return withObserveRequest(conn, func() error {
		_, err := conn.Write(data)
		return err
	})
}

func withObserveRequest(conn *net.UnixConn, then func() error) error {
	var input [len(observeFixtureRequest)]byte
	if _, err := io.ReadFull(conn, input[:]); err != nil {
		return err
	}
	if string(input[:]) != observeFixtureRequest {
		return fmt.Errorf("unexpected request %q", input)
	}
	return then()
}

func observationBytes(t *testing.T, reply supervisor.Observation) []byte {
	t.Helper()
	data, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	return append(data, '\n')
}

func TestObserveReadyVerifiesConnectedSupervisor(t *testing.T) {
	c, reply, host, socket, uid := observeFixture(t)
	data := observationBytes(t, reply)
	done := observeListener(t, socket, func(conn *net.UnixConn) error { return writeObservation(conn, data) })
	got, err := c.ObserveReady(t.Context(), reply.Descriptor, host, socket, uid)
	if err != nil || got != reply {
		t.Fatalf("readiness = %+v, %v", got, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestObserveReadyAuthenticatesBeforeSending(t *testing.T) {
	c, reply, host, socket, uid := observeFixture(t)
	done := observeListener(t, socket, func(conn *net.UnixConn) error {
		var input [1]byte
		if n, err := conn.Read(input[:]); n != 0 || err != io.EOF {
			return fmt.Errorf("unverified peer received input: %q, %v", input[:n], err)
		}
		return nil
	})
	host.MainPID++
	if _, err := c.ObserveReady(t.Context(), reply.Descriptor, host, socket, uid); !errors.Is(err, ErrIdentity) {
		t.Fatalf("stale main PID: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestObserveReadyRefusesInexactSocket(t *testing.T) {
	c, reply, host, socket, uid := observeFixture(t)
	if _, err := c.ObserveReady(t.Context(), reply.Descriptor, host, socket+"-other", uid); !errors.Is(err, ErrIdentity) {
		t.Fatalf("inexact path: %v", err)
	}
	if _, err := c.ObserveReady(t.Context(), reply.Descriptor, host, socket, uid); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent socket: %v", err)
	}
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("readiness created or repaired socket: %v", err)
	}
	target := filepath.Join(t.TempDir(), "peer.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: target, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, socket); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ObserveReady(t.Context(), reply.Descriptor, host, socket, uid); !errors.Is(err, ErrIdentity) {
		t.Fatalf("symlink accepted: %v", err)
	}
}

func TestObserveReadyRejectsMalformedAndStaleReplies(t *testing.T) {
	for _, name := range []string{
		"stale birth", "stale invocation", "duplicate descriptor", "wrong key case",
		"incomplete reply", "second frame", "no newline", "oversize",
	} {
		t.Run(name, func(t *testing.T) {
			c, reply, host, socket, uid := observeFixture(t)
			data := observationBytes(t, reply)
			switch name {
			case "stale birth":
				reply.PIDStart = "1"
				data = observationBytes(t, reply)
			case "stale invocation":
				reply.InvocationID = strings.Repeat("2", 32)
				data = observationBytes(t, reply)
			case "duplicate descriptor":
				data = bytes.Replace(data, []byte(`"schema":1`), []byte(`"schema":1,"schema":1`), 1)
			case "wrong key case":
				data = bytes.Replace(data, []byte(`"boot_id"`), []byte(`"Boot_ID"`), 1)
			case "incomplete reply":
				data = []byte("{\"version\":1}\n")
			case "second frame":
				data = append(data, []byte("{}\n")...)
			case "no newline":
				data = data[:len(data)-1]
			case "oversize":
				data = bytes.Repeat([]byte{' '}, supervisorObserveLimit+1)
			}
			done := observeListener(t, socket, func(conn *net.UnixConn) error { return writeObservation(conn, data) })
			got, err := c.ObserveReady(t.Context(), reply.Descriptor, host, socket, uid)
			if !errors.Is(err, ErrIdentity) || got != (supervisor.Observation{}) {
				t.Fatalf("bad observation reported ready: %+v, %v", got, err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestObserveReadyCancelsWhileWaitingForReplyEOF(t *testing.T) {
	c, reply, host, socket, uid := observeFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	data := observationBytes(t, reply)
	done := observeListener(t, socket, func(conn *net.UnixConn) error {
		if err := writeObservation(conn, data); err != nil {
			return err
		}
		cancel()
		var input [1]byte
		// Linux can reset the stream if the client closes with unread reply data.
		if n, err := conn.Read(input[:]); n != 0 || (err != io.EOF && !errors.Is(err, syscall.ECONNRESET)) {
			return fmt.Errorf("expected client to close on cancellation: read %d bytes, %v", n, err)
		}
		return nil
	})
	if got, err := c.ObserveReady(ctx, reply.Descriptor, host, socket, uid); !errors.Is(err, context.Canceled) || got != (supervisor.Observation{}) {
		t.Fatalf("reply without EOF after cancellation: %+v, %v", got, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
