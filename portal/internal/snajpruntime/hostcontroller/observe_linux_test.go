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
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

const observeFixtureRequest = "{\"version\":1,\"operation\":\"observe\"}\n"

func observeFixture(t *testing.T) (*Controller, supervisor.Observation, HostObservation, string, uint32) {
	t.Helper()
	return observeFixtureReplacing(t, "")
}

func observeFixtureReplacing(t *testing.T, replaces string) (*Controller, supervisor.Observation, HostObservation, string, uint32) {
	t.Helper()
	c, d, _ := testLayout(t)
	d.ReplacesRequestID = replaces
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

func observeSocket(t *testing.T, path string, mode os.FileMode) *net.UnixListener {
	t.Helper()
	// Use a short socket address even when the fixture path exceeds sun_path.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	// Publish the requested mode as soon as the observer can see control.sock.
	address := fmt.Sprintf("/proc/self/fd/%d/.control.sock", dir.Fd())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := os.Chmod(address, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(address, path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return listener
}

func observeListener(t *testing.T, path string, serve func(*net.UnixConn) error) <-chan error {
	t.Helper()
	return serveObservation(observeSocket(t, path, 0o600), serve)
}

func serveObservation(listener *net.UnixListener, serve func(*net.UnixConn) error) <-chan error {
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
	testObserveAuthenticatesBeforeSending(t, (*Controller).ObserveReady)
}

func TestObserveNewReadyAuthenticatesBeforeSending(t *testing.T) {
	testObserveAuthenticatesBeforeSending(t, (*Controller).ObserveNewReady)
}

func testObserveAuthenticatesBeforeSending(t *testing.T, observe func(*Controller, context.Context, supervisor.Descriptor, HostObservation, string, uint32) (supervisor.Observation, error)) {
	c, reply, host, socket, uid := observeFixture(t)
	done := observeListener(t, socket, func(conn *net.UnixConn) error {
		var input [1]byte
		if n, err := conn.Read(input[:]); n != 0 || err != io.EOF {
			return fmt.Errorf("unverified peer received input: %q, %v", input[:n], err)
		}
		return nil
	})
	host.MainPID++
	if _, err := observe(c, t.Context(), reply.Descriptor, host, socket, uid); !errors.Is(err, ErrIdentity) {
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

func TestObserveInitialReadyWaitsForPublication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, reply, host, socket, uid := observeFixture(t)
		if _, err := c.ObserveReady(t.Context(), reply.Descriptor, host, socket, uid); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("immediate observation of missing socket: %v", err)
		}

		result := make(chan error, 1)
		go func() {
			got, err := c.ObserveInitialReady(t.Context(), reply.Descriptor, host, socket, uid)
			if err == nil && got != reply {
				err = fmt.Errorf("observation changed: %+v", got)
			}
			result <- err
		}()
		pending := func(phase string) {
			t.Helper()
			synctest.Wait()
			select {
			case err := <-result:
				t.Fatalf("initial observation returned during %s: %v", phase, err)
			default:
			}
		}
		pending("missing socket")

		listener := observeSocket(t, socket, 0o700)
		if _, err := c.ObserveReady(t.Context(), reply.Descriptor, host, socket, uid); !errors.Is(err, ErrIdentity) {
			t.Fatalf("immediate observation of unpublished mode: %v", err)
		}
		time.Sleep(supervisorPublicationInterval)
		pending("0700 socket")
		if err := os.Chmod(socket, 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(supervisorPublicationInterval)
		data := observationBytes(t, reply)
		done := serveObservation(listener, func(conn *net.UnixConn) error {
			if err := writeObservation(conn, data); err != nil {
				return err
			}
			if err := conn.CloseWrite(); err != nil {
				return err
			}
			var extra [1]byte
			if n, err := conn.Read(extra[:]); n != 0 || err != io.EOF {
				return fmt.Errorf("observe sent more than one request: %d bytes, %v", n, err)
			}
			return nil
		})
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		assertNoObservationConnection(t, listener)
	})
}

func TestObserveNewReadyWaitsForLatePublication(t *testing.T) {
	for _, tc := range []struct {
		name, replaces string
		delay          time.Duration
		bindEarly      bool
	}{
		{"late", "", 1200 * time.Millisecond, false},
		{"early bind", "", 1200 * time.Millisecond, true},
		{"replacement", previous, 4 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, reply, host, socket, uid := observeFixtureReplacing(t, tc.replaces)
				var listener *net.UnixListener
				if tc.bindEarly {
					listener = observeSocket(t, socket, 0o700)
				}
				result := make(chan error, 1)
				go func() {
					observe := c.ObserveNewReady
					if tc.replaces != "" {
						observe = c.ObserveUpdateReady
					}
					got, err := observe(t.Context(), reply.Descriptor, host, socket, uid)
					if err == nil && got != reply {
						err = fmt.Errorf("observation changed: %+v", got)
					}
					result <- err
				}()
				time.Sleep(tc.delay)
				synctest.Wait()
				select {
				case err := <-result:
					t.Fatalf("observed an unpublished socket: %v", err)
				default:
				}
				if tc.bindEarly {
					assertNoObservationConnection(t, listener)
					if err := os.Chmod(socket, 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					listener = observeSocket(t, socket, 0o600)
				}
				time.Sleep(supervisorPublicationInterval)
				data := observationBytes(t, reply)
				done := serveObservation(listener, func(conn *net.UnixConn) error { return writeObservation(conn, data) })
				if err := <-result; err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				assertNoObservationConnection(t, listener)
			})
		})
	}
}

func assertNoObservationConnection(t *testing.T, listener *net.UnixListener) {
	t.Helper()
	raw, err := listener.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var acceptErr error
	if err := raw.Control(func(fd uintptr) {
		conn, _, err := unix.Accept4(int(fd), unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK)
		acceptErr = err
		if err == nil {
			_ = unix.Close(conn)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(acceptErr, unix.EAGAIN) {
		t.Fatalf("unexpected additional connection: %v", acceptErr)
	}
}

func TestObserveInitialReadyRefusesPublicationChange(t *testing.T) {
	testObserveRefusesPublicationChange(t, (*Controller).ObserveInitialReady)
}

func TestObserveNewReadyRefusesPublicationChange(t *testing.T) {
	testObserveRefusesPublicationChange(t, (*Controller).ObserveNewReady)
}

func testObserveRefusesPublicationChange(t *testing.T, observe func(*Controller, context.Context, supervisor.Descriptor, HostObservation, string, uint32) (supervisor.Observation, error)) {
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement=%t", replace), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, reply, host, socket, uid := observeFixture(t)
				listener := observeSocket(t, socket, 0o700)
				result := make(chan error, 1)
				go func() {
					_, err := observe(c, t.Context(), reply.Descriptor, host, socket, uid)
					result <- err
				}()
				synctest.Wait()

				want := os.ErrNotExist
				if replace {
					want = ErrIdentity
					replacement := filepath.Join(t.TempDir(), "control.sock")
					other := observeSocket(t, replacement, 0o600)
					if err := os.Rename(replacement, socket); err != nil {
						t.Fatal(err)
					}
					defer assertNoObservationConnection(t, other)
				} else if err := os.Remove(socket); err != nil {
					t.Fatal(err)
				}
				if err := <-result; !errors.Is(err, want) {
					t.Fatalf("changed socket: got %v, want %v", err, want)
				}
				assertNoObservationConnection(t, listener)
			})
		})
	}
}

func TestObserveInitialReadyBoundsPublication(t *testing.T) {
	for _, cancelEarly := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelEarly), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, reply, host, socket, uid := observeFixture(t)
				start := time.Now()
				budget := 3 * supervisorPublicationInterval
				ctx, cancel := context.WithTimeout(t.Context(), budget)
				defer cancel()
				if cancelEarly {
					timer := time.AfterFunc(supervisorPublicationInterval, cancel)
					defer timer.Stop()
					budget = supervisorPublicationInterval
				}
				_, err := c.ObserveInitialReady(ctx, reply.Descriptor, host, socket, uid)
				want := context.DeadlineExceeded
				if cancelEarly {
					want = context.Canceled
				}
				if !errors.Is(err, want) || time.Since(start) != budget {
					t.Fatalf("publication ran for %v, err=%v, want %v and %v", time.Since(start), err, budget, want)
				}
			})
		})
	}
}

func TestObserveNewReadyBoundsPublication(t *testing.T) {
	for _, tc := range []struct {
		name        string
		initial     bool
		stopAfter   time.Duration
		wantElapsed time.Duration
		wantErr     error
	}{
		{name: "exhausted", wantElapsed: 2 * time.Second, wantErr: context.DeadlineExceeded},
		{name: "shorter parent", stopAfter: 1400 * time.Millisecond, wantElapsed: 1400 * time.Millisecond, wantErr: context.DeadlineExceeded},
		{name: "canceled", stopAfter: 1200 * time.Millisecond, wantElapsed: 1200 * time.Millisecond, wantErr: context.Canceled},
		{name: "initial observer control", initial: true, wantElapsed: time.Second, wantErr: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Archive also supplies a replacement ID but uses the New deadline.
				c, reply, host, socket, uid := observeFixtureReplacing(t, previous)
				ctx := t.Context()
				start := time.Now()
				switch tc.wantErr {
				case context.Canceled:
					child, cancel := context.WithCancel(ctx)
					defer cancel()
					defer time.AfterFunc(tc.stopAfter, cancel).Stop()
					ctx = child
				case context.DeadlineExceeded:
					if tc.stopAfter > 0 {
						child, cancel := context.WithTimeout(ctx, tc.stopAfter)
						defer cancel()
						ctx = child
					}
				}
				observe := c.ObserveNewReady
				if tc.initial {
					observe = c.ObserveInitialReady
				}
				got, err := observe(ctx, reply.Descriptor, host, socket, uid)
				if got != (supervisor.Observation{}) || !errors.Is(err, tc.wantErr) || time.Since(start) != tc.wantElapsed {
					t.Fatalf("publication ran for %v, got %+v and %v, want %v and %v", time.Since(start), got, err, tc.wantElapsed, tc.wantErr)
				}
			})
		})
	}
}

func TestObserveNewReadyBoundsReplyEOF(t *testing.T) {
	// Use a real clock for the Unix connection. Socket I/O cannot advance
	// the synctest clock while it waits for an external event.
	for _, tc := range []struct {
		name         string
		publishAfter time.Duration
		parent       time.Duration
		wantDeadline time.Duration
	}{
		{name: "early publication", wantDeadline: time.Second},
		{name: "late publication", publishAfter: 1500 * time.Millisecond, wantDeadline: 2 * time.Second},
		{name: "shorter parent", parent: 300 * time.Millisecond, wantDeadline: 300 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, reply, host, socket, uid := observeFixture(t)
			data := observationBytes(t, reply)
			var listener *net.UnixListener
			if tc.publishAfter == 0 {
				listener = observeSocket(t, socket, 0o600)
			}
			started := make(chan struct{})
			result := make(chan time.Duration, 1)
			go func() {
				start := time.Now()
				ctx := t.Context()
				if tc.parent != 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.parent)
					defer cancel()
				}
				close(started)
				got, err := c.ObserveNewReady(ctx, reply.Descriptor, host, socket, uid)
				elapsed := time.Since(start)
				if got != (supervisor.Observation{}) || (!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, os.ErrDeadlineExceeded)) {
					t.Errorf("reply without EOF: %+v, %v", got, err)
				}
				result <- elapsed
			}()
			<-started
			if tc.publishAfter != 0 {
				time.Sleep(tc.publishAfter)
				listener = observeSocket(t, socket, 0o600)
			}
			done := serveObservation(listener, func(conn *net.UnixConn) error {
				if err := writeObservation(conn, data); err != nil {
					return err
				}
				var extra [1]byte
				if n, err := conn.Read(extra[:]); n != 0 || !errors.Is(err, io.EOF) {
					return fmt.Errorf("expected connection to close without another request: %d bytes, %v", n, err)
				}
				return nil
			})
			if elapsed := <-result; elapsed < tc.wantDeadline || elapsed > tc.wantDeadline+350*time.Millisecond {
				t.Errorf("deadline after %v, expected %v", elapsed, tc.wantDeadline)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			assertNoObservationConnection(t, listener)
		})
	}
}

func TestObserveInitialReadyRefusesWrongModeAndFailedTransport(t *testing.T) {
	c, reply, host, socket, uid := observeFixture(t)
	listener := observeSocket(t, socket, 0o640)
	if _, err := c.ObserveInitialReady(t.Context(), reply.Descriptor, host, socket, uid); !errors.Is(err, ErrIdentity) {
		t.Fatalf("wrong socket mode: %v", err)
	}
	assertNoObservationConnection(t, listener)

	if err := os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	done := serveObservation(listener, func(conn *net.UnixConn) error {
		return writeObservation(conn, []byte("invalid reply\n"))
	})
	if _, err := c.ObserveInitialReady(t.Context(), reply.Descriptor, host, socket, uid); !errors.Is(err, ErrIdentity) {
		t.Fatalf("invalid reply: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	assertNoObservationConnection(t, listener)
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ObserveInitialReady(t.Context(), reply.Descriptor, host, socket, uid); !errors.Is(err, unix.ECONNREFUSED) {
		t.Fatalf("closed listener: %v", err)
	}
}

func TestObserveInitialReadyHonorsCallerDeadlineThroughReply(t *testing.T) {
	c, reply, host, socket, uid := observeFixture(t)
	data := observationBytes(t, reply)
	done := observeListener(t, socket, func(conn *net.UnixConn) error {
		if err := writeObservation(conn, data); err != nil {
			return err
		}
		// Withhold EOF until the observation closes the connection.
		var input [1]byte
		if n, err := conn.Read(input[:]); n != 0 || (err != io.EOF && !errors.Is(err, syscall.ECONNRESET)) {
			return fmt.Errorf("expected client to close at the caller deadline: read %d bytes, %v", n, err)
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), supervisorObserveWait/2)
	defer cancel()
	got, err := c.ObserveInitialReady(ctx, reply.Descriptor, host, socket, uid)
	if (!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, os.ErrDeadlineExceeded)) || got != (supervisor.Observation{}) {
		t.Fatalf("reply without EOF at caller deadline: %+v, %v", got, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
