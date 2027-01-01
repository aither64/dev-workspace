//go:build linux

package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"reflect"
	"testing"
	"time"
)

type fakeRoomRecoveryControl struct {
	h, r func(context.Context, *ircRoom, admitIRCEffect) error
	j    func(context.Context, *ircRoom, admitIRCEffect, bool) error
}

func (c fakeRoomRecoveryControl) hold(ctx context.Context, room *ircRoom, admit admitIRCEffect) error {
	return c.h(ctx, room, admit)
}

func (c fakeRoomRecoveryControl) release(ctx context.Context, room *ircRoom, admit admitIRCEffect) error {
	return c.r(ctx, room, admit)
}

func (c fakeRoomRecoveryControl) rejoin(ctx context.Context, room *ircRoom, admit admitIRCEffect, yieldBetweenUnits bool) error {
	return c.j(ctx, room, admit, yieldBetweenUnits)
}

func TestIRCRoomRecoveryFromWatch(t *testing.T) {
	for _, mode := range []string{"two cuts", "cut during rejoin", "withdrawn", "control lost", "unknown release", "uncertain join", "stale epoch"} {
		t.Run(mode, func(t *testing.T) {
			ctx, end := context.WithTimeout(t.Context(), 5*time.Second)
			defer end()
			lead, _ := rejoinTestWriter(t, 11, "a")
			member, peer := rejoinTestWriter(t, 12, "b")
			server := &workerServer{teamContext: ctx, ircWriters: map[string]*ircWriter{"lead": lead, "implementer0": member}}
			grant := IRCRoomGrant{Endpoint: "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RecoveryEpoch: 1,
				Owners: []IRCRoomOwner{{Ref: WorkerRequestRef{Member: "lead"}, Owner: lead.owner},
					{Ref: WorkerRequestRef{Member: "implementer0"}, Owner: member.owner}}}
			server.managedReady.Store(&workerOutcomeWitness{ref: grant.Owners[0].Ref, receipt: WorkerReceipt{State: WorkerReady, Owner: lead.owner}})
			server.memberOutcomes.Store("implementer0", workerOutcomeWitness{ref: grant.Owners[1].Ref, receipt: WorkerReceipt{State: WorkerReady, Owner: member.owner}})
			type watchEvent struct {
				generation string
				cut        chan struct{}
			}
			watches, events := make(chan watchEvent, 4), make(chan string, 24)
			readEvent := func() string {
				t.Helper()
				select {
				case event := <-events:
					return event
				case <-ctx.Done():
					t.Fatal("no recovery progress", ctx.Err())
					return ""
				}
			}
			want := func(names ...string) {
				t.Helper()
				got := make([]string, len(names))
				for i := range got {
					got[i] = readEvent()
				}
				if !reflect.DeepEqual(got, names) {
					t.Fatalf("recovery order = %v, want %v", got, names)
				}
			}
			watchFor := func(generation string) watchEvent {
				t.Helper()
				select {
				case event := <-watches:
					if event.generation != generation {
						t.Fatalf("armed generation %s, want %s", event.generation, generation)
					}
					return event
				case <-ctx.Done():
					t.Fatal("successor watch not armed")
					return watchEvent{}
				}
			}
			generation := func(n uint64) string { return fmt.Sprintf("%032x", n) }
			key := IRCRoomRecoveryEpoch{Generation: generation(1), Epoch: 1}
			state := "enabled"
			issued := make(map[uint64]bool)
			nextChecks := make(map[uint64]int)
			effect := func(name string, ctx context.Context, admit admitIRCEffect) error {
				return issueIRCEffect(ctx, admit, func() error { events <- name; return nil })
			}
			authority := IRCRoomAuthority{
				Watch: func(ctx context.Context, _ Observation, request IRCWireRequest, _ func() bool, arm func(func() error), _ func(error)) error {
					cut := make(chan struct{})
					arm(func() error { return nil })
					watches <- watchEvent{request.Generation, cut}
					select {
					case <-cut:
						return &IRCRoomLoss{Kind: IRCRoomWatchComponentChanged}
					case <-ctx.Done():
						return ctx.Err()
					}
				},
				Recovery: &IRCRoomRecoveryAuthority{
					Fence: func(_ context.Context, _ Observation, got IRCRoomRecoveryEpoch) error {
						if got != key || state != "enabled" || server.ircRoom.live() {
							t.Error("did not cut the exact Room before closing")
							return ErrIdentity
						}
						state = "closing"
						events <- "closing"
						if mode == "withdrawn" {
							return ErrIdentity
						}
						return nil
					},
					Admit: func(_ context.Context, _ Observation, got IRCRoomRecoveryEpoch, closing bool, issue func(IRCRoomGrant) error) error {
						if got != key || closing && state != "closing" || !closing && state != "enabled" {
							return ErrIdentity
						}
						current := grant
						current.RecoveryEpoch = key.Epoch
						return issue(current)
					},
					Revoke: func(_ context.Context, _ Observation, got IRCRoomRecoveryEpoch) error {
						if got != key || state != "closing" || !issued[key.Epoch] {
							return ErrIdentity
						}
						state = "revoked"
						events <- "revoked"
						return nil
					},
					Next: func(_ context.Context, _ Observation, got IRCRoomRecoveryEpoch) (IRCRoomRecoveryEpoch, IRCRoomGrant, error) {
						if got != key || state != "revoked" {
							return IRCRoomRecoveryEpoch{}, IRCRoomGrant{}, ErrIdentity
						}
						nextChecks[key.Epoch]++
						if nextChecks[key.Epoch] == 1 {
							events <- "busy"
							return IRCRoomRecoveryEpoch{}, IRCRoomGrant{}, ErrIRCRoomRecoveryWait
						}
						result := grant
						if mode == "stale epoch" {
							events <- "stale"
							return key, result, nil
						}
						key = IRCRoomRecoveryEpoch{Generation: generation(key.Epoch + 1), Epoch: key.Epoch + 1}
						result.RecoveryEpoch = key.Epoch
						state = "enabled"
						events <- "persisted"
						return key, result, nil
					},
				},
				recoveryNative: fakeRoomRecoveryControl{
					h: func(ctx context.Context, _ *ircRoom, admit admitIRCEffect) error { return effect("hold", ctx, admit) },
					r: func(ctx context.Context, room *ircRoom, admit admitIRCEffect) error {
						epoch := room.grant.RecoveryEpoch
						if !issued[epoch] {
							if err := effect("release issued", ctx, admit); err != nil {
								return err
							}
							issued[epoch] = true
							if mode == "unknown release" {
								return errors.Join(ErrIRCRoomRecoveryWait, ErrIdentity)
							}
							return errors.Join(ErrIRCRoomRecoveryWait)
						}
						events <- "exact released reply"
						return nil
					},
					j: func(ctx context.Context, room *ircRoom, admit admitIRCEffect, _ bool) error {
						switch {
						case mode == "cut during rejoin" && room.grant.RecoveryEpoch == 2:
							return ErrIRCRoomRecoveryWait
						case mode == "uncertain join":
							events <- "uncertain"
							return ErrIdentity
						}
						return effect("joined and current RUN", ctx, admit)
					},
				},
			}
			request := IRCWireRequest{Version: 2, Generation: generation(1)}
			room := server.startIRCRoom(ctx, request, grant, authority)
			if room == nil {
				t.Fatal("initial watch failed")
			}
			server.ircRoom = room
			room.streamMu.Lock()
			room.running = true
			room.streamMu.Unlock()
			if mode == "control lost" {
				_ = peer.Close()
			}
			if mode == "two cuts" {
				server.mutation.Add(1)
			}
			close(watchFor(generation(1)).cut)
			if mode == "two cuts" {
				select {
				case <-room.watch.Done():
				case <-ctx.Done():
					t.Fatal("watch cut waited on mutation")
				}
				room.streamMu.Lock()
				cut := room.latch.control < 0 && room.cut
				room.streamMu.Unlock()
				if !cut {
					t.Fatal("latch survived the cut while mutation was held")
				}
				server.mutation.Add(1)
			}
			want("closing")
			switch mode {
			case "withdrawn", "control lost":
			case "unknown release":
				want("hold", "release issued")
			default:
				want("hold", "release issued", "exact released reply", "revoked", "busy")
				if mode == "stale epoch" {
					want("stale")
					break
				}
				want("persisted")
				watch := watchFor(generation(2))
				switch mode {
				case "cut during rejoin":
					close(watch.cut)
				case "uncertain join":
					want("uncertain", "closing")
				default:
					want("joined and current RUN")
					close(watch.cut)
				}
				if mode != "uncertain join" {
					want("closing", "hold", "release issued", "exact released reply", "revoked", "busy", "persisted")
					watchFor(generation(3))
					want("joined and current RUN")
				}
			}
			if mode != "two cuts" && mode != "cut during rejoin" {
				select {
				case extra := <-events:
					t.Fatalf("advanced after terminal refusal: %s", extra)
				case <-time.After(250 * time.Millisecond):
				}
			}
		})
	}
}

func TestIRCRoomLifecycleWithdrawalUsesScopedRetirement(t *testing.T) {
	ctx := t.Context()
	lead, _ := rejoinTestWriter(t, 11, "a")
	member, _ := rejoinTestWriter(t, 12, "b")
	server := &workerServer{teamContext: ctx, ircWriters: map[string]*ircWriter{"lead": lead, "implementer0": member}}
	grant := IRCRoomGrant{Endpoint: "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RecoveryEpoch: 1,
		Owners: []IRCRoomOwner{{Ref: WorkerRequestRef{Member: "lead"}, Owner: lead.owner},
			{Ref: WorkerRequestRef{Member: "implementer0"}, Owner: member.owner}}}
	server.managedReady.Store(&workerOutcomeWitness{ref: grant.Owners[0].Ref, receipt: WorkerReceipt{State: WorkerReady, Owner: lead.owner}})
	server.memberOutcomes.Store("implementer0", workerOutcomeWitness{ref: grant.Owners[1].Ref, receipt: WorkerReceipt{State: WorkerReady, Owner: member.owner}})
	request := IRCWireRequest{Version: 2, Operation: IRCRoomRelease, Generation: "00000000000000000000000000000001"}
	room := server.newIRCRoom(request, grant)
	defer room.stop()
	defer room.cutStreams()
	steps := []string{}
	admitted := false
	phase := func(name string) func(context.Context, *ircRoom, admitIRCEffect) error {
		return func(ctx context.Context, current *ircRoom, admit admitIRCEffect) error {
			if current != room || current.live() {
				t.Fatal("lifecycle attempted retirement before cutting the old epoch")
			}
			return issueIRCEffect(ctx, admit, func() error { steps = append(steps, name); return nil })
		}
	}
	authority := IRCRoomAuthority{
		Admit: func(_ context.Context, _ Observation, got IRCWireRequest, use func(IRCRoomGrant) error) error {
			if !admitted || got != request {
				return ErrIdentity
			}
			return use(grant)
		},
		recoveryNative: fakeRoomRecoveryControl{h: phase("hold"), r: phase("scoped release")},
	}
	if err := server.releaseLifecycleIRCRoomEpoch(ctx, room, request, authority); !errors.Is(err, ErrIdentity) || len(steps) != 0 {
		t.Fatalf("lifecycle effects escaped dedicated admission: %v", err)
	}
	admitted = true
	for range 2 {
		if err := server.releaseLifecycleIRCRoomEpoch(ctx, room, request, authority); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(steps, []string{"hold", "scoped release"}) {
		t.Fatalf("lifecycle did not settle once in scope: %v", steps)
	}
}

func TestIRCRoomAppendKeepsExistingLatch(t *testing.T) {
	for _, failure := range []string{"refused", "disconnect", "late disconnect", "final disconnect", "admitted"} {
		t.Run(failure, func(t *testing.T) { checkRoomAppendFailure(t, failure) })
	}
}
func checkRoomAppendFailure(t *testing.T, failure string) {
	ctx := t.Context()
	lead, leadPeer := rejoinTestWriter(t, int32(os.Getpid()), "a")
	peer, _ := rejoinTestWriter(t, 12, "b")
	added, joiningPeer := rejoinTestWriter(t, 13, "c")
	lead.updateResume.OperationID = "prior"
	peer.updateResume.OperationID = lead.updateResume.OperationID
	server := &workerServer{teamContext: ctx, ircWriters: map[string]*ircWriter{"lead": lead, "implementer0": peer, "implementer1": added}}
	grant := IRCRoomGrant{Endpoint: "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RecoveryEpoch: 1,
		Owners: []IRCRoomOwner{{Ref: WorkerRequestRef{Member: "lead"}, Owner: lead.owner},
			{Ref: WorkerRequestRef{Member: "implementer0"}, Owner: peer.owner}}}
	req := IRCWireRequest{Operation: IRCRoomAttach, Member: "implementer1", Generation: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	room := server.newIRCRoom(req, grant)
	defer room.stop()
	defer room.cutStreams()
	room.running = true
	room.controls = map[string]*net.UnixConn{"lead": lead.channel, "implementer0": peer.channel}
	if err := room.latch.enable(); err != nil {
		t.Fatal(err)
	}
	grant.Owners = append(grant.Owners, IRCRoomOwner{Ref: WorkerRequestRef{Member: req.Member}, Owner: added.owner})
	for i, owner := range grant.Owners {
		witness := workerOutcomeWitness{ref: owner.Ref, receipt: WorkerReceipt{State: WorkerReady, Owner: owner.Owner}}
		if i == 0 {
			server.managedReady.Store(&witness)
		} else {
			server.memberOutcomes.Store(owner.Ref.Member, witness)
		}
	}
	if server.matchesIRCRoom(grant) {
		t.Fatal("resumed member without matching update admitted")
	}
	added.startedPeer = true
	if !server.matchesIRCRoom(grant) {
		t.Fatal("new peer rejected after release")
	}
	peer.updateResume.OperationID = "other"
	if server.matchesIRCRoom(grant) {
		t.Fatal("crossed update admitted on append")
	}
	peer.updateResume.OperationID = lead.updateResume.OperationID
	old := grant.Owners[1]
	grant.Owners[1].Ref.Member = "other"
	if server.appendRoomOwner(room, req, grant) {
		t.Fatal("replaced existing owner")
	}
	if room.admits(IRCRoomOperator, grant) {
		t.Fatal("operator accepted a changed prefix")
	}
	grant.Owners[1] = old
	if !room.admits(IRCRoomOperator, grant) || room.admits(IRCRoomStatus, grant) {
		t.Fatal("operator lost the original route before attach or status accepted a pending seat")
	}
	if !server.appendRoomOwner(room, req, grant) || server.appendRoomOwner(room, req, grant) {
		t.Fatal("expected exactly one append")
	}
	latch := room.extraLatches[added]
	if latch == nil || latch.enabled || !room.latch.enabled || !room.matches(grant) || room.controls[req.Member] != nil {
		t.Fatal("missing independent admission or control")
	}
	room.drain = func() error { return nil }
	if failure == "final disconnect" || failure == "admitted" {
		pair := &ircPair{joining: true, writers: [2]*ircWriter{lead, added}, streams: [2][2]int{{-1, -1}, {-1, -1}}}
		room.retain(req.Member, pair)
		if failure == "admitted" {
			if err := room.admitJoiner(ctx, req.Member, added); err != nil || !latch.enabled ||
				room.controls[req.Member] != added.channel || pair.joining || room.joining != "" {
				t.Fatal("latch and watch admission diverged")
			}
			return
		}
		if err := joiningPeer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := room.admitJoiner(ctx, req.Member, added); !errors.Is(err, ErrIdentity) || latch.enabled ||
			room.controls[req.Member] != nil || !room.live() || !room.latch.enabled || !room.admits(IRCRoomOperator, grant) {
			t.Fatal("disconnect at admission opened the latch or interrupted the original room")
		}
	} else {
		calls := 0
		denyClient := func(_ context.Context, issue func() error) error {
			calls++
			if calls == 3 && failure == "refused" {
				return ErrIdentity
			}
			if err := issue(); err != nil {
				return err
			}
			if calls == 3 {
				_, _ = rejoinTestReceiveOffer(t, ctx, joiningPeer)
				if failure == "late disconnect" {
					return context.DeadlineExceeded
				}
				return joiningPeer.Close()
			}
			if calls == 2 {
				_, accepted := rejoinTestReceiveOffer(t, ctx, leadPeer)
				return writeWriterPacket(ctx, leadPeer, accepted[:])
			}
			return nil
		}
		if err := server.attachIRCRoomMember(ctx, room, req.Member, denyClient, nil); err == nil ||
			room.heldPeer != req.Member || !room.live() || !writerChannelOpen(lead.channel) || !writerChannelOpen(peer.channel) {
			t.Fatal("failed transfer interrupted existing room")
		}
		pair := room.pairs[req.Member]
		if !pair.rejoinHeld || !pair.offerAccepted[0] || pair.offerAccepted[1] || !room.admits(IRCRoomOperator, grant) {
			t.Fatal("lost acknowledged host or existing operator route")
		}
		if failure == "late disconnect" {
			if added.pendingRelease != pair || pair.pendingRejoin[1][1] != ircAccepted {
				t.Fatal("missing delayed client receipt")
			}
			if err := joiningPeer.Close(); err != nil {
				t.Fatal(err)
			}
			reply := func(_ context.Context, issue func() error) error {
				if err := issue(); err != nil {
					return err
				}
				frame, _, closed := rejoinTestReceiveFrame(t, ctx, leadPeer)
				expected := pair.offers[0]
				expected[1] = ircRelease
				if closed || frame != expected {
					t.Fatal("wrong host release")
				}
				frame[1] = ircReleased
				return writeWriterPacket(ctx, leadPeer, frame[:])
			}
			if err := pair.releasePairAdmitted(ctx, true, reply); err != nil || !pair.releaseProved[0] ||
				added.pendingRelease != nil || pair.releaseInvalid || !room.live() || !room.latch.enabled {
				t.Fatalf("lost existing room or release after delayed disconnect: %v", err)
			}
		}
	}
	if failure == "late disconnect" || failure == "final disconnect" {
		server.managedReady.Store(&workerOutcomeWitness{ref: grant.Owners[0].Ref, receipt: WorkerReceipt{State: WorkerReady, Owner: lead.owner}})
		for _, owner := range grant.Owners[1:] {
			server.memberOutcomes.Store(owner.Ref.Member, workerOutcomeWitness{ref: owner.Ref, receipt: WorkerReceipt{State: WorkerReady, Owner: owner.Owner}})
		}
		room.epochWriters[req.Member] = &ircRoomEpochWriter{}
		phase := func(ctx context.Context, current *ircRoom, admit admitIRCEffect) error {
			if current.epochWriters[req.Member] != nil {
				t.Fatal("disconnected joiner still requires a reply")
			}
			return issueIRCEffect(ctx, admit, ctx.Err)
		}
		authority := IRCRoomAuthority{
			Admit: func(_ context.Context, _ Observation, _ IRCWireRequest, use func(IRCRoomGrant) error) error {
				return use(grant)
			},
			recoveryNative: fakeRoomRecoveryControl{h: phase, r: phase},
		}
		req.Operation = IRCRoomRelease
		if err := server.releaseLifecycleIRCRoomEpoch(ctx, room, req, authority); err != nil || !room.released {
			t.Fatalf("retire: %v", err)
		}
	}
	if err := added.channel.Close(); err != nil {
		t.Fatal(err)
	}
	for _, ch := range room.controls {
		if !writerChannelOpen(ch) {
			t.Fatal("joining control loss reached the original watch")
		}
	}
	room.cutStreams()
	if latch.control >= 0 || room.latch.control >= 0 {
		t.Fatal("room cut missed a writer")
	}
}
