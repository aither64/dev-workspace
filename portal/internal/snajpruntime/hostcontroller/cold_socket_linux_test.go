package hostcontroller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func coldSocketFixture(t *testing.T) (*Controller, supervisor.Descriptor, RequestRef, ColdObservation, string) {
	t.Helper()
	c, d, _ := testLayout(t)
	d.ReplacesRequestID = previous
	ref := testPrepare(t, c, d)
	old := invocation(RequestRef{instance, previous, strings.Repeat("a", 64)})
	path := filepath.Join(c.stateRoot, "instances", instance, "control.sock")
	return c, d, ref, ColdObservation{Predecessor: old, CurrentBootID: instance}, path
}

func coldSocketProof(t *testing.T, cold ColdObservation) []byte {
	t.Helper()
	old := cold.Predecessor
	data, err := json.Marshal(map[string]any{
		"schema": 1, "outcome": "cold", "instance_id": old.InstanceID, "request_id": old.RequestID,
		"digest": old.Digest, "boot_id": old.BootID, "current_boot_id": cold.CurrentBootID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func abandonControlSocket(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	listener := observeSocket(t, path, mode)
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStartColdReplacesOneAbandonedControlSocket(t *testing.T) {
	c, d, ref, cold, path := coldSocketFixture(t)
	abandonControlSocket(t, path, 0o600)
	old, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	var starts, samples, admitted int
	expected := HostObservation{
		InvocationRef: InvocationRef{ref, instance, strings.Repeat("2", 32), group},
		Outcome:       Running, MainPID: 42,
	}
	c.admitStart = func(context.Context) error { admitted++; return nil }
	c.run = func(_ context.Context, _ string, args []string) ([]byte, int, error) {
		switch args[0] {
		case "inspect-cold":
			samples++
			return coldSocketProof(t, cold), 0, nil
		case "start-cold":
			starts++
			// A real Unix bind on the abandoned name fails on the predecessor.
			observeSocket(t, path, 0o600)
			return wire(t, expected), 0, nil
		case "inspect":
			return wire(t, expected), 0, nil
		default:
			t.Fatalf("unexpected helper call: %v", args)
			return nil, 1, nil
		}
	}
	if _, err := c.InspectCold(t.Context(), cold.Predecessor); err != nil {
		t.Fatal(err)
	}
	if current, err := os.Lstat(path); err != nil || !os.SameFile(current, old) {
		t.Fatalf("passive inspection changed the socket: %v", err)
	}
	if got, err := c.StartCold(t.Context(), d, ref, cold); err != nil || got != expected {
		t.Fatalf("cold start failed: %+v %v", got, err)
	}
	if got, err := c.Inspect(t.Context(), ref); err != nil || got != expected {
		t.Fatalf("passive successor reconciliation: %+v %v", got, err)
	}
	if starts != 1 || samples != 2 || admitted != 2 {
		t.Fatalf("unexpected start/admission sequence: %d starts, %d cold samples, %d admissions", starts, samples, admitted)
	}
}

func TestStartColdPreservesUnprovedControlSocket(t *testing.T) {
	for _, name := range []string{"live", "mode", "regular", "symlink", "links", "changed boot", "denied", "canceled", "replaced"} {
		t.Run(name, func(t *testing.T) {
			c, d, ref, cold, path := coldSocketFixture(t)
			var received <-chan error
			switch name {
			case "live":
				received = observeListener(t, path, func(conn *net.UnixConn) error {
					var one [1]byte
					n, err := conn.Read(one[:])
					if n != 0 || !errors.Is(err, io.EOF) {
						return fmt.Errorf("cold socket check sent data or did not close: %d %w", n, err)
					}
					return nil
				})
			case "regular":
				if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink("elsewhere.sock", path); err != nil {
					t.Fatal(err)
				}
			case "mode":
				abandonControlSocket(t, path, 0o660)
			default:
				abandonControlSocket(t, path, 0o600)
			}
			if name == "links" {
				if err := os.Link(path, path+".alias"); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			samples, checks := 0, 0
			c.run = func(_ context.Context, _ string, args []string) ([]byte, int, error) {
				if args[0] != "inspect-cold" {
					t.Fatalf("unsafe host issue: %v", args)
				}
				samples++
				fresh := cold
				if name == "changed boot" {
					fresh.CurrentBootID = previous
				}
				return coldSocketProof(t, fresh), 0, nil
			}
			c.admitStart = func(context.Context) error {
				checks++
				if checks == 2 {
					switch name {
					case "denied":
						return ErrUnavailable
					case "canceled":
						cancel()
					case "replaced":
						if err := os.Rename(path, path+".old"); err != nil {
							t.Fatal(err)
						}
						abandonControlSocket(t, path, 0o600)
						want, err = os.Lstat(path)
						if err != nil {
							t.Fatal(err)
						}
					}
				}
				return nil
			}
			if got, err := c.StartCold(ctx, d, ref, cold); err == nil || got != (HostObservation{}) {
				t.Fatalf("accepted unsafe socket: %+v %v", got, err)
			}
			if after, err := os.Lstat(path); err != nil || !os.SameFile(want, after) {
				t.Fatalf("unsafe attempt changed the named socket: %v", err)
			}
			if samples > 1 || checks > 2 {
				t.Fatalf("repeated cold preparation: %d samples %d checks", samples, checks)
			}
			if received != nil {
				if err := <-received; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestStartUpdateCleansOnlyExactStoppedSocket(t *testing.T) {
	for _, fixture := range []string{"abandoned", "live", "replaced", "drain-lost"} {
		t.Run(fixture, func(t *testing.T) {
			c, descriptor, ref, cold, path := coldSocketFixture(t)
			c, err := c.WithUpdateHelper(updateHelperPath)
			if err != nil {
				t.Fatal(err)
			}
			if fixture == "live" {
				observeSocket(t, path, 0o600)
			} else {
				abandonControlSocket(t, path, 0o600)
			}
			original, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			samples, issues, checks := 0, 0, 0
			c.admitStart = func(context.Context) error {
				checks++
				if fixture == "replaced" && checks == 2 {
					if err := os.Rename(path, path+".old"); err != nil {
						return err
					}
					abandonControlSocket(t, path, 0o600)
					original, err = os.Lstat(path)
					return err
				}
				return nil
			}
			expected := HostObservation{InvocationRef: InvocationRef{ref, boot, strings.Repeat("2", 32), group},
				Outcome: Running, MainPID: 42}
			c.run = func(_ context.Context, helper string, args []string) ([]byte, int, error) {
				switch args[0] {
				case "inspect-current":
					if helper != c.helper {
						t.Fatal("stop proof used the addon")
					}
					samples++
					prior := HostObservation{InvocationRef: cold.Predecessor, Outcome: Stopped}
					if samples == 2 && fixture == "drain-lost" {
						prior.Outcome, prior.MainPID = Running, 42
					}
					return wire(t, prior), 0, nil
				case "start-update":
					if helper != updateHelperPath {
						t.Fatal("update used the incumbent")
					}
					issues++
					if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("abandoned socket still present before update: %v", err)
					}
					return wire(t, expected), 0, nil
				default:
					t.Fatalf("unexpected helper call: %v", args)
					return nil, 1, nil
				}
			}
			got, err := c.StartUpdate(t.Context(), descriptor, ref, cold.Predecessor)
			if fixture == "abandoned" {
				if err != nil || got != expected || samples != 2 || issues != 1 {
					t.Fatalf("exact stopped update did not start: %v %v (samples %d, issues %d)", got, err, samples, issues)
				}
				return
			}
			if err == nil || issues != 0 {
				t.Fatalf("unproved stopped update: %v %v, %d issues", got, err, issues)
			}
			if after, err := os.Lstat(path); err != nil || !os.SameFile(original, after) {
				t.Fatalf("unproved update replaced the socket: %v", err)
			}
		})
	}
}
