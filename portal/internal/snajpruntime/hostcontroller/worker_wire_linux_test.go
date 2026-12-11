//go:build linux

package hostcontroller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestExchangeWorkerAuthenticatesBeforeWriting(t *testing.T) {
	c, ready, host, socket, uid := observeFixture(t)
	ref := supervisor.WorkerRequestRef{Member: "lead", RequestID: ready.Descriptor.RequestID, Digest: strings.Repeat("a", 64)}
	done := observeListener(t, socket, func(conn *net.UnixConn) error {
		data, err := io.ReadAll(conn)
		if err != nil || len(data) != 0 {
			return fmt.Errorf("stale controller received %d bytes: %v", len(data), err)
		}
		return nil
	})
	ready.PIDStart = "1"
	if _, err := c.ExchangeWorker(t.Context(), host, ready, uid, supervisor.WorkerWireStart, ref); !errors.Is(err, ErrIdentity) || errors.Is(err, ErrWorkerUnknown) {
		t.Fatalf("pre-send identity mismatch returned %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestExchangeWorkerBindsReplyAndPreservesUnknown(t *testing.T) {
	for _, name := range []string{"inspect", "lost", "changed digest", "extra frame", "canceled"} {
		t.Run(name, func(t *testing.T) {
			c, ready, host, socket, uid := observeFixture(t)
			ref := supervisor.WorkerRequestRef{Member: "lead", RequestID: ready.Descriptor.RequestID, Digest: strings.Repeat("a", 64)}
			op := supervisor.WorkerWireStart
			if name == "inspect" {
				op = supervisor.WorkerWireInspect
			}
			wire := supervisor.WorkerWireRequest{Version: supervisor.WorkerWireVersion, Operation: op, Host: ready.WorkerHost(), Worker: ref}
			expected, err := wire.Encode()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := observeListener(t, socket, func(conn *net.UnixConn) error {
				data, err := io.ReadAll(conn)
				if err != nil || !bytes.Equal(data, expected) {
					return fmt.Errorf("wrong request bytes: %s (%v)", data, err)
				}
				if name == "canceled" {
					cancel()
					return nil
				}
				if name == "lost" {
					return nil
				}
				reply := supervisor.WorkerWireReply{Request: wire, Outcome: supervisor.WorkerMissing}
				if name != "inspect" {
					reply.Outcome = supervisor.WorkerRejected
				}
				if name == "changed digest" {
					reply.Request.Worker.Digest = strings.Repeat("b", 64)
				}
				if err := json.NewEncoder(conn).Encode(reply); err != nil {
					return err
				}
				if name == "extra frame" {
					_, err := io.WriteString(conn, "{}\n")
					return err
				}
				return nil
			})
			reply, err := c.ExchangeWorker(ctx, host, ready, uid, op, ref)
			if name == "inspect" {
				if err != nil || reply.Outcome != supervisor.WorkerMissing || reply.Request != wire {
					t.Fatalf("passive receipt lookup returned %+v, %v", reply, err)
				}
			} else if !errors.Is(err, ErrWorkerUnknown) {
				t.Fatalf("lost or unmatched response became authoritative: %+v, %v", reply, err)
			}
			if name == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled exchange lost its cause: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
