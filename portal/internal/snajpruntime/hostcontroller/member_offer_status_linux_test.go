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
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestBeginMemberOfferStatusOwnsAdmittedWire(t *testing.T) {
	for _, outcome := range []string{"canceled", "timed out", "lost reply", "crossed reply", "shutdown"} {
		t.Run(outcome, func(t *testing.T) {
			controller, ready, fresh, socket, uid := observeFixture(t)
			request := supervisor.IRCWireRequest{Version: 2, Operation: supervisor.IRCRoomStatus,
				Host: ready.WorkerHost(), Generation: strings.Repeat("a", 32)}
			want, err := request.Encode()
			if err != nil {
				t.Fatal(err)
			}
			admitted, send := make(chan struct{}), make(chan struct{})
			serving, stop := context.WithCancel(t.Context())
			defer stop()
			done := observeListener(t, socket, func(conn *net.UnixConn) error {
				raw, err := io.ReadAll(conn)
				if err != nil || !bytes.Equal(raw, want) {
					return fmt.Errorf("did not get the one exact Status frame: bytes=%d error=%w", len(raw), err)
				}
				close(admitted)
				select {
				case <-send:
				case <-serving.Done():
					return nil
				}
				if outcome == "lost reply" {
					return nil
				}
				if outcome == "crossed reply" {
					request.Generation = strings.Repeat("b", 32)
				}
				return json.NewEncoder(conn).Encode(supervisor.IRCWireReply{Request: request, Outcome: "running"})
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if outcome == "timed out" {
				var timeout context.CancelFunc
				ctx, timeout = context.WithTimeout(ctx, 600*time.Millisecond)
				defer timeout()
			}
			finish, err := controller.BeginMemberOfferStatus(ctx, serving, fresh, ready, uid, request)
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				reply supervisor.IRCWireReply
				err   error
			}
			resolved := make(chan result, 1)
			go func() {
				reply, err := finish()
				resolved <- result{reply: reply, err: err}
			}()
			select {
			case <-admitted:
			case err := <-done:
				t.Fatalf("Status did not reach admission: %v", err)
			case <-time.After(2 * time.Second):
				t.Fatal("Status admission did not arrive")
			}
			if outcome == "canceled" {
				cancel()
			}
			if outcome == "canceled" || outcome == "timed out" {
				<-ctx.Done()
				select {
				case early := <-resolved:
					t.Fatalf("client cancellation discarded the admitted wire: %v", early.err)
				default:
				}
			}
			if outcome == "shutdown" {
				stop()
			} else {
				close(send)
			}
			select {
			case got := <-resolved:
				switch outcome {
				case "canceled", "timed out":
					if got.err != nil || got.reply.Outcome != "running" {
						t.Fatalf("wire cleanup lost its matched delayed reply: %v", got.err)
					}
				case "shutdown":
					if !errors.Is(got.err, context.Canceled) {
						t.Fatalf("serving shutdown returned %v", got.err)
					}
				default:
					if got.err == nil || got.reply.Outcome != "" {
						t.Fatal("terminal wire loss or crossed reply became a confirmed Status")
					}
				}
			case <-time.After(2 * time.Second):
				t.Fatal("wire cleanup did not finish")
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBeginMemberOfferStatusRejectsBeforeWriting(t *testing.T) {
	for _, outcome := range []string{"caller canceled", "peer mismatch"} {
		t.Run(outcome, func(t *testing.T) {
			controller, ready, fresh, socket, uid := observeFixture(t)
			listener := observeSocket(t, socket, 0o600)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request := supervisor.IRCWireRequest{Version: 2, Operation: supervisor.IRCRoomStatus,
				Host: ready.WorkerHost(), Generation: strings.Repeat("a", 32)}
			if outcome == "caller canceled" {
				cancel()
				where, err := controller.BeginMemberOfferStatus(ctx, t.Context(), fresh, ready, uid, request)
				if where != nil || !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled prewrite produced a continuation: %v", err)
				}
				return
			}
			done := serveObservation(listener, func(conn *net.UnixConn) error {
				data, err := io.ReadAll(conn)
				if err != nil || len(data) != 0 {
					return fmt.Errorf("unverified peer received %d bytes: %w", len(data), err)
				}
				return nil
			})
			ready.PIDStart = "1"
			request.Host = ready.WorkerHost()
			where, err := controller.BeginMemberOfferStatus(ctx, t.Context(), fresh, ready, uid, request)
			if where != nil || !errors.Is(err, ErrIdentity) {
				t.Fatalf("bad peer produced a continuation: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
