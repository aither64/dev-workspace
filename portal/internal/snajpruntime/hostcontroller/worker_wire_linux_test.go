//go:build linux

package hostcontroller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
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

func TestExchangeMemberStagesAndBindsV2(t *testing.T) {
	for _, name := range []string{"inspect", "lost start", "changed add", "changed incarnation", "unexpected predecessor", "stale peer"} {
		t.Run(name, func(t *testing.T) {
			c, ready, host, socket, uid := observeFixture(t)
			member := supervisor.WorkerRequest{
				ID: "07512aa4-664d-48c8-8ad1-3386a96cb481", Member: "implementer0",
				Action: supervisor.WorkerStart, WorkingDirectory: ready.Descriptor.Workspace, Name: "reserved fixture member",
				AddID: "823f8068-b684-419a-8faa-60f934e7e473", MemberIncarnation: strings.Repeat("a", 64),
			}
			config := []byte("[agent]\nmodel = none\n")
			member.ConfigDigest = fmt.Sprintf("%x", sha256.Sum256(config))
			memberDir := filepath.Join(filepath.Dir(socket), "members", member.Member)
			if err := os.MkdirAll(filepath.Join(memberDir, "requests"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(memberDir, "config.ini"), config, 0o600); err != nil {
				t.Fatal(err)
			}
			wrongClosure := ready
			wrongClosure.Descriptor.AppStorePath += "-different"
			if _, err := c.StageMember(wrongClosure, member); !errors.Is(err, ErrIdentity) {
				t.Fatalf("changed selected closure staged: %v", err)
			}
			badConfig := member
			badConfig.ConfigDigest = strings.Repeat("e", 64)
			if _, err := c.StageMember(ready, badConfig); !errors.Is(err, supervisor.ErrWorkerConflict) {
				t.Fatalf("changed config staged: %v", err)
			}
			stagePath := filepath.Join(memberDir, "requests", member.ID+".json")
			if _, err := os.Stat(stagePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused stage published a request: %v", err)
			}
			ref, err := c.StageMember(ready, member)
			if err != nil || ref.AddID != member.AddID || ref.MemberIncarnation != member.MemberIncarnation {
				t.Fatalf("stage lost exact member identity: %+v, %v", ref, err)
			}
			if _, err := c.ExchangeWorker(t.Context(), host, ready, uid, supervisor.WorkerWireStart, ref); !errors.Is(err, supervisor.ErrIdentity) {
				t.Fatalf("v1 accepted member ref: %v", err)
			}
			if _, err := c.ExchangeMember(t.Context(), host, ready, uid, supervisor.WorkerWireResume, ref); !errors.Is(err, supervisor.ErrIdentity) {
				t.Fatalf("v2 accepted member resume: %v", err)
			}

			op := supervisor.WorkerWireStart
			if name == "inspect" {
				op = supervisor.WorkerWireInspect
			}
			wire := supervisor.WorkerWireRequest{Version: supervisor.MemberWorkerWireVersion,
				Operation: op, Host: ready.WorkerHost(), Worker: ref}
			want, err := wire.Encode()
			if err != nil {
				t.Fatal(err)
			}
			done := observeListener(t, socket, func(conn *net.UnixConn) error {
				raw, err := io.ReadAll(conn)
				if name == "stale peer" {
					want = nil
				}
				if err != nil || !bytes.Equal(raw, want) {
					return fmt.Errorf("wrong member frame: %q, %v", raw, err)
				}
				if name == "lost start" || name == "stale peer" {
					return nil
				}
				reply := supervisor.WorkerWireReply{Request: wire, Outcome: supervisor.WorkerRejected}
				switch name {
				case "inspect":
					reply.Outcome = supervisor.WorkerMissing
				case "changed add":
					reply.Request.Worker.AddID = member.ID
				case "changed incarnation":
					reply.Request.Worker.MemberIncarnation = strings.Repeat("b", 64)
				case "unexpected predecessor":
					reply.Outcome = supervisor.WorkerFound
					reply.Receipt = &supervisor.WorkerReceipt{
						RequestID: ref.RequestID, State: supervisor.WorkerReady,
						Owner: ownerlaunch.Owner{SessionID: strings.Repeat("2", 32), InstanceID: strings.Repeat("3", 32),
							PID: 1, StartTicks: 1, BootID: wire.Host.BootID},
						PreviousOwner: ownerlaunch.Owner{SessionID: strings.Repeat("2", 32), InstanceID: strings.Repeat("4", 32),
							PID: 2, StartTicks: 1, BootID: wire.Host.BootID},
					}
				}
				return json.NewEncoder(conn).Encode(reply)
			})
			if name == "stale peer" {
				ready.PIDStart = "1"
			}
			reply, err := c.ExchangeMember(t.Context(), host, ready, uid, op, ref)
			switch name {
			case "inspect":
				if err != nil || reply.Outcome != supervisor.WorkerMissing || reply.Request != wire {
					t.Fatalf("member inspection returned %+v, %v", reply, err)
				}
			case "stale peer":
				if !errors.Is(err, ErrIdentity) || errors.Is(err, ErrWorkerUnknown) {
					t.Fatalf("pre-send peer mismatch returned %v", err)
				}
			default:
				if !errors.Is(err, ErrWorkerUnknown) {
					t.Fatalf("member effect became authoritative without positive reply: %+v, %v", reply, err)
				}
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
