//go:build linux

package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

func TestIRCRoomHeldInitialAdmissionStaysOnTheRequest(t *testing.T) {
	for _, mode := range []string{"complete", "wait before prepare", "crossed grant", "loss before latch",
		"disconnect before prepare", "disconnect before latch"} {
		t.Run(mode, func(t *testing.T) {
			team, cancel := context.WithCancel(t.Context())
			defer cancel()
			fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			var ends [2]*net.UnixConn
			for i, fd := range fds {
				file := os.NewFile(uintptr(fd), "Room request")
				conn, err := net.FileConn(file)
				file.Close()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.Close() })
				ends[i] = conn.(*net.UnixConn)
			}
			caller, accepted := ends[0], ends[1]
			if err := caller.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			// servePeer requires EOF after the complete request frame.
			if _, err := accepted.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
				t.Fatalf("normal write-half close: %v", err)
			}
			peer := sameUIDPeer(accepted)
			if peer == nil {
				t.Fatal("expected same-UID Unix request")
			}
			ctx := context.WithValue(team, recoveryRequestPeerKey{}, recoveryRequestPeer{accepted, *peer})
			driver, err := RecoveryRequestDriver(ctx)
			if err != nil || driver.PID != int32(os.Getpid()) {
				t.Fatalf("expected live fixture peer: PID=%d, err=%v", driver.PID, err)
			}
			server := &workerServer{teamContext: team, ircWriters: make(map[string]*ircWriter)}
			server.scope.Host.Descriptor.ReplacesRequestID = "00000000-0000-4000-8000-000000000001"
			grant := IRCRoomGrant{Endpoint: "team/" + strings.Repeat("a", 32), RecoveryEpoch: 1}
			for i := range 9 {
				member := fmt.Sprintf("implementer%d", i-1)
				if i == 0 {
					member = "lead"
				}
				writer, _ := rejoinTestWriter(t, int32(i+1), fmt.Sprintf("%x", i+1))
				server.ircWriters[member] = writer
				ref := WorkerRequestRef{Member: member}
				grant.Owners = append(grant.Owners, IRCRoomOwner{Ref: ref, Owner: writer.owner})
				witness := workerOutcomeWitness{ref: ref, receipt: WorkerReceipt{State: WorkerReady, Owner: writer.owner}}
				if i == 0 {
					server.managedReady.Store(&witness)
				} else {
					server.memberOutcomes.Store(member, witness)
				}
			}
			request := IRCWireRequest{Version: 2, Host: server.scope.Host.WorkerHost(), Operation: IRCRoomAttach,
				Member: "implementer0", Generation: strings.Repeat("b", 32)}
			var borrowed, effects int
			var ordinary atomic.Int32
			lose := false
			authority := IRCRoomAuthority{
				Admit: func(ctx context.Context, _ Observation, req IRCWireRequest, issue func(IRCRoomGrant) error) error {
					current := grant
					if req.Operation == IRCRoomAttach {
						current.HeldInitialAdmit = func(ctx context.Context, issue func(IRCRoomGrant) error) error {
							if current, err := RecoveryRequestDriver(ctx); err != nil || current != driver {
								t.Error("held admission escaped the original request")
								return ErrIdentity
							}
							borrowed++
							if mode == "disconnect before prepare" && borrowed == 1 ||
								mode == "disconnect before latch" && borrowed == len(grant.Owners)+1 {
								if err := caller.Close(); err != nil {
									t.Fatal(err)
								}
								if current, err := RecoveryRequestDriver(ctx); err != nil || current != driver {
									t.Fatalf("disconnect did not leave the authenticated peer alive: %v", err)
								}
							}
							if mode == "wait before prepare" {
								return ErrIRCRoomRecoveryWait
							}
							checked := grant
							if mode == "crossed grant" {
								checked.RecoveryEpoch++
							}
							return issue(checked)
						}
					}
					return issue(current)
				},
				Watch: func(ctx context.Context, _ Observation, _ IRCWireRequest, _ func() bool, arm func(func() error), _ func(error)) error {
					arm(func() error {
						if lose {
							return ErrIdentity
						}
						return nil
					})
					<-ctx.Done()
					return ctx.Err()
				},
				Fence: func(context.Context, Observation, IRCWireRequest) error { return ErrIdentity },
				Recovery: &IRCRoomRecoveryAuthority{
					Fence: func(context.Context, Observation, IRCRoomRecoveryEpoch) error { return ErrIdentity },
					Admit: func(context.Context, Observation, IRCRoomRecoveryEpoch, bool, func(IRCRoomGrant) error) error {
						ordinary.Add(1)
						return ErrIRCRoomRecoveryWait
					},
					Revoke: func(context.Context, Observation, IRCRoomRecoveryEpoch) error { return ErrIdentity },
					Next: func(context.Context, Observation, IRCRoomRecoveryEpoch) (IRCRoomRecoveryEpoch, IRCRoomGrant, error) {
						return IRCRoomRecoveryEpoch{}, IRCRoomGrant{}, ErrIdentity
					},
				},
				recoveryNative: fakeRoomRecoveryControl{j: func(ctx context.Context, room *ircRoom, admit admitIRCEffect, yieldBetweenUnits bool) error {
					if yieldBetweenUnits {
						t.Fatal("held activation enabled cooperative yield")
					}
					// Model an effect for each seat. The real supervisor owns
					// the guard, live watch, and final latch token.
					for range grant.Owners {
						if err := admit(ctx, func() error { effects++; return nil }); err != nil {
							return err
						}
					}
					lose = mode == "loss before latch"
					pair := &ircPair{streams: [2][2]int{{-1, -1}, {-1, -1}}}
					room.retain(request.Member, pair)
					for i := range pair.streams {
						streams, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
						if err != nil {
							return err
						}
						pair.streams[i] = streams
					}
					return nil
				}},
			}
			server.team = &TeamAuthority{RoomIRC: authority}
			prove := func(context.Context, *ircRoom) (sessionview.ManagedAuthDirectory, error) {
				return sessionview.ManagedAuthDirectory{}, nil
			}
			reply := server.handleIRCRoomRequest(ctx, request, prove)
			room := server.ircRoom
			if room == nil || room.grant.HeldInitialAdmit != nil {
				t.Fatal("held callback retained by the Room or Room was not armed")
			}
			defer room.stop()
			defer room.cutStreams()
			if mode != "complete" {
				wantEffects, wantAdmits := 0, 1
				if mode == "loss before latch" || mode == "disconnect before latch" {
					wantEffects, wantAdmits = 9, 10
				}
				if reply.Outcome != "held" || effects != wantEffects || borrowed != wantAdmits ||
					room.running || room.latch.enabled || ordinary.Load() != 0 {
					t.Fatalf("refused activation: outcome=%q effects=%d borrowed=%d ordinary=%d", reply.Outcome, effects, borrowed, ordinary.Load())
				}
				if mode == "wait before prepare" && room.recoveryBlocked {
					t.Fatal("live admission wait became an unexplained cut")
				}
				if strings.HasPrefix(mode, "disconnect") {
					if !room.recoveryBlocked {
						t.Fatal("disconnected activation allowed background recovery")
					}
					status := request
					status.Operation, status.Member = IRCRoomStatus, ""
					if got := server.handleIRCRoomRequest(team, status, prove); got.Outcome != "held" ||
						effects != wantEffects || borrowed != wantAdmits || ordinary.Load() != 0 {
						t.Fatalf("passive Status advanced the disconnected attempt: %q", got.Outcome)
					}
				}
				return
			}
			if reply.Outcome != "attached" || effects != 9 || borrowed != 10 || ordinary.Load() != 0 {
				t.Fatalf("held activation: outcome=%q effects=%d borrowed=%d ordinary=%d", reply.Outcome, effects, borrowed, ordinary.Load())
			}
			var token [1]byte
			if n, _, err := unix.Recvfrom(room.latch.peer, token[:], unix.MSG_DONTWAIT); n != 1 || err != nil || token[0] != 1 {
				t.Fatalf("room latch token: %v, %d", err, n)
			}
			if _, _, err := unix.Recvfrom(room.latch.peer, token[:], unix.MSG_DONTWAIT); !errors.Is(err, unix.EAGAIN) {
				t.Fatalf("second room latch token: %v", err)
			}
			for _, operation := range []string{IRCRoomStatus, IRCRoomRun} {
				request.Operation, request.Member = operation, ""
				if reply := server.handleIRCRoomRequest(ctx, request, prove); reply.Outcome != "running" {
					t.Fatalf("%s after exact activation: %q", operation, reply.Outcome)
				}
			}
			if borrowed != 10 || effects != 9 || ordinary.Load() != 0 {
				t.Fatal("Status or RUN replayed initial effects")
			}
		})
	}
}
