//go:build linux

package supervisor

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"time"
)

// ErrIRCRoomRecoveryWait means contention, a positive no-effect refusal, or
// an exact outstanding reply that the same control can still drain. A caller
// must not wrap command or identity uncertainty as a retryable result.
var ErrIRCRoomRecoveryWait = errors.New("Room recovery awaiting checked progress")
var errIRCRoomRecoveryCut = errors.New("Room recovery watch cut the current epoch")

// A pass may visit every seat. Native receipts retain their shorter deadline.
const ircRoomRecoveryPass = 30 * time.Second

type IRCRoomRecoveryEpoch struct {
	Generation string
	Epoch      uint64
}

// IRCRoomRecoveryAuthority is supplied only by a qualified launching pair.
// Each operation checks the exact durable phase under the Team operation lock.
// Fence preserves desire and never reverses withdrawal. Revoke records an
// already proved joint Release. Next proves fresh Full authority and commits
// the same-cohort successor before returning, without touching descriptors.
// Admit revalidates the cohort and phase and holds the guard through issue.
type IRCRoomRecoveryAuthority struct {
	Fence  func(context.Context, Observation, IRCRoomRecoveryEpoch) error
	Admit  func(context.Context, Observation, IRCRoomRecoveryEpoch, bool, func(IRCRoomGrant) error) error
	Revoke func(context.Context, Observation, IRCRoomRecoveryEpoch) error
	Next   func(context.Context, Observation, IRCRoomRecoveryEpoch) (IRCRoomRecoveryEpoch, IRCRoomGrant, error)
	Wake   <-chan struct{}
}

// Native control owns exact issued-command state. Hold drains outstanding
// ordinary replies before holding the cohort. Release proves scoped joint
// retirement, lead last.
// Rejoin keeps the cohort held through a fresh two-role join, current RUN,
// full Status and signed route proof. It must retain partial state for this
// epoch, and call admit at each effect boundary.
type ircRoomRecoveryNative interface {
	hold(context.Context, *ircRoom, admitIRCEffect) error
	release(context.Context, *ircRoom, admitIRCEffect) error
	rejoin(context.Context, *ircRoom, admitIRCEffect, bool) error
}

func (a IRCRoomAuthority) canRecover() bool {
	return a.Recovery != nil && a.Recovery.Fence != nil && a.Recovery.Admit != nil &&
		a.Recovery.Revoke != nil && a.Recovery.Next != nil && a.recoveryNative != nil
}

func (s *workerServer) recoverCutIRCRoom(room *ircRoom, request IRCWireRequest, authority IRCRoomAuthority) {
	if !room.recoveryStarted.CompareAndSwap(false, true) {
		return
	}
	ctx := s.teamContext
	var next *ircRoom
	fenced, held, released, revoked := false, false, false, false
	report := room.claimLossReport(IRCRoomLoss{Kind: IRCRoomWatchUnknown})
	logResult := func() {
		if report {
			room.logLoss(fenced, released)
			report = false
		}
	}
	defer logResult()
	// A loss while arming can recur before the first descriptor. Fence it
	// immediately, but bound how quickly successive epochs can be consumed.
	room.streamMu.Lock()
	wasRunning := room.running
	room.streamMu.Unlock()
	nextAllowed := time.Now().Add(100 * time.Millisecond)
	retryIRCRoomRecovery(ctx, authority.Recovery.Wake, func() error {
		return s.withIRCRoomRecoverySlot(func() error {
			step, cancel := context.WithTimeout(ctx, ircRoomRecoveryPass)
			defer cancel()
			if next != nil {
				if s.ircRoom != next || !next.live() {
					return ErrIdentity
				}
				return s.restoreIRCRoomEpoch(step, next, authority, true)
			}
			if s.ircRoom != room || room.live() {
				return ErrIdentity
			}
			key := room.recoveryEpoch()
			host := s.scope.Host
			if !fenced {
				if err := authority.Recovery.Fence(step, host, key); err != nil {
					return err
				}
				fenced = true
			}
			if room.recoveryBlocked || !s.roomRecoveryWritersLive(room.grant) {
				return ErrIdentity
			}
			retiredThisPass := !revoked
			admit := s.admitIRCRoomRecovery(room, authority, true)
			if !held {
				if err := authority.recoveryNative.hold(step, room, admit); err != nil {
					return err
				}
				held = true
			}
			if !released {
				if err := authority.recoveryNative.release(step, room, admit); err != nil {
					return err
				}
				released = true
				logResult()
			}
			if !revoked {
				if err := authority.Recovery.Revoke(step, host, key); err != nil {
					return err
				}
				revoked = true
			}
			if key.Epoch == math.MaxUint64 {
				return ErrIdentity
			}
			// A pass that already completed retirement can step aside.
			// Its successor must be allowed to advance in a fresh pass.
			if step.Err() != nil || retiredThisPass && !roomRecoveryHasTime(step, ircControlWait) ||
				!wasRunning && time.Now().Before(nextAllowed) {
				return ErrIRCRoomRecoveryWait
			}
			if !s.roomRecoveryWritersLive(room.grant) {
				return ErrIdentity
			}
			epoch, grant, err := authority.Recovery.Next(step, host, key)
			if err != nil {
				return err
			}
			if epoch.Epoch != key.Epoch+1 || !invocationPattern.MatchString(epoch.Generation) ||
				epoch.Generation == key.Generation || !room.matches(grant) || epoch.Epoch != grant.RecoveryEpoch {
				return ErrIdentity
			}
			request.Generation = epoch.Generation
			next = s.newIRCRoom(request, grant)
			s.ircRoom = next
			if !s.watchIRCRoom(step, next, request, authority) {
				// This epoch was allocated even if its watch never armed.
				// Recover that exact epoch; the retired one cannot be reused.
				go s.recoverCutIRCRoom(next, request, authority)
				return ErrIdentity
			}
			if !roomRecoveryHasTime(step, ircControlWait) {
				// Publication itself used the tail of this pass. Keep the
				// armed successor and begin its first unit on the next pass.
				return ErrIRCRoomRecoveryWait
			}
			return s.restoreIRCRoomEpoch(step, next, authority, true)
		})
	})
}

func retryIRCRoomRecovery(ctx context.Context, wake <-chan struct{}, step func() error) {
	for delay := 100 * time.Millisecond; ctx.Err() == nil; delay = min(delay*2, 2*time.Second) {
		err := step()
		if !onlyRoomRecoveryError(err, ErrIRCRoomRecoveryWait) {
			return
		}
		timer := time.NewTimer(min(delay+time.Duration(rand.Int64N(int64(delay/4))), 2*time.Second))
		select {
		case <-ctx.Done():
		case <-timer.C:
		case _, ok := <-wake:
			if !ok {
				wake = nil
			}
		}
		timer.Stop()
	}
}

func (s *workerServer) activateInitialIRCRoomEpoch(ctx context.Context, request IRCWireRequest, grant IRCRoomGrant,
	authority IRCRoomAuthority, heldInitial func(context.Context, func(IRCRoomGrant) error) error,
) (*ircRoom, error) {
	room := s.newIRCRoom(request, grant)
	s.ircRoom = room
	if !s.watchIRCRoom(ctx, room, request, authority) {
		go s.recoverCutIRCRoom(room, request, authority)
		return room, ErrIdentity
	}
	if heldInitial != nil {
		// The held callback has the current request peer and cannot be
		// used by the watch, a later epoch, or the ordinary retry task.
		guard := s.guardIRCRoomRecovery(room, false, heldInitial)
		admit := func(ctx context.Context, issue func() error) error {
			return guard(ctx, func() error {
				if err := checkRecoveryRequestConnection(ctx); err != nil {
					return err
				}
				return issue()
			})
		}
		return room, s.restoreIRCRoomEpochAdmitted(ctx, room, authority, admit, false)
	}
	// A replacement can still borrow the synchronous caller's authority.
	// Do not introduce cooperative yields in that first activation.
	yieldBetweenUnits := s.scope.Host.Descriptor.ReplacesRequestID == ""
	err := s.restoreIRCRoomEpoch(ctx, room, authority, yieldBetweenUnits)
	if onlyRoomRecoveryError(err, ErrIRCRoomRecoveryWait) {
		go retryIRCRoomRecovery(s.teamContext, authority.Recovery.Wake, func() error {
			return s.withIRCRoomRecoverySlot(func() error {
				if s.ircRoom != room || !room.live() {
					return ErrIdentity
				}
				step, cancel := context.WithTimeout(s.teamContext, ircRoomRecoveryPass)
				defer cancel()
				return s.restoreIRCRoomEpoch(step, room, authority, yieldBetweenUnits)
			})
		})
	}
	return room, err
}

func onlyRoomRecoveryError(err, want error) bool {
	if err == want {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		causes := joined.Unwrap()
		if len(causes) == 0 {
			return false
		}
		for _, cause := range causes {
			if !onlyRoomRecoveryError(cause, want) {
				return false
			}
		}
		return true
	}
	return false
}

func (s *workerServer) withIRCRoomRecoverySlot(run func() error) error {
	generation := s.mutation.Load()
	if generation%2 != 0 || !s.mutation.CompareAndSwap(generation, generation+1) {
		return ErrIRCRoomRecoveryWait
	}
	defer s.mutation.Add(1)
	return run()
}

func (r *ircRoom) recoveryEpoch() IRCRoomRecoveryEpoch {
	return IRCRoomRecoveryEpoch{Generation: r.generation, Epoch: r.grant.RecoveryEpoch}
}

func (s *workerServer) admitIRCRoomRecovery(room *ircRoom, authority IRCRoomAuthority, closing bool) admitIRCEffect {
	return s.guardIRCRoomRecovery(room, closing, func(ctx context.Context, issue func(IRCRoomGrant) error) error {
		return authority.Recovery.Admit(ctx, s.scope.Host, room.recoveryEpoch(), closing, issue)
	})
}

func (s *workerServer) guardIRCRoomRecovery(room *ircRoom, closing bool,
	admit func(context.Context, func(IRCRoomGrant) error) error,
) admitIRCEffect {
	return func(ctx context.Context, issue func() error) error {
		return admit(ctx, func(current IRCRoomGrant) error {
			if s.ircRoom != room || !room.matches(current) || current.RecoveryEpoch != room.grant.RecoveryEpoch ||
				!s.roomRecoveryWritersLive(current) || closing && room.live() {
				return ErrIdentity
			}
			if !closing && (!room.live() || room.drain == nil || room.drain() != nil) {
				return errIRCRoomRecoveryCut
			}
			return issue()
		})
	}
}

func (s *workerServer) roomRecoveryWritersLive(grant IRCRoomGrant) bool {
	return s.roomWritersLiveExcept(grant, nil)
}

func (s *workerServer) roomWritersLiveExcept(grant IRCRoomGrant, lost *ircWriter) bool {
	if !s.matchesIRCRoom(grant) {
		return false
	}
	for _, owner := range grant.Owners {
		if w := s.ircWriters[owner.Ref.Member]; w != lost && !writerChannelOpen(w.channel) {
			return false
		}
	}
	return true
}

func (s *workerServer) restoreIRCRoomEpoch(ctx context.Context, room *ircRoom, authority IRCRoomAuthority, yieldBetweenUnits bool) error {
	return s.restoreIRCRoomEpochAdmitted(ctx, room, authority, s.admitIRCRoomRecovery(room, authority, false), yieldBetweenUnits)
}

func (s *workerServer) restoreIRCRoomEpochAdmitted(ctx context.Context, room *ircRoom, authority IRCRoomAuthority,
	admit admitIRCEffect, yieldBetweenUnits bool,
) error {
	err := authority.recoveryNative.rejoin(ctx, room, admit, yieldBetweenUnits)
	if err == nil {
		err = issueIRCEffect(ctx, admit, func() error {
			room.streamMu.Lock()
			defer room.streamMu.Unlock()
			if room.cut || room.watch.Err() != nil {
				return errIRCRoomRecoveryCut
			}
			if err := room.latch.enable(); err != nil {
				return err
			}
			room.running = true
			return nil
		})
	}
	if onlyRoomRecoveryError(err, errIRCRoomRecoveryCut) {
		// The watch normally owns this cut. A drain can observe it first.
		room.cutStreams()
		room.stop()
		go s.recoverCutIRCRoom(room, room.recoveryRequest(s.scope.Host), authority)
	} else if err != nil && !onlyRoomRecoveryError(err, ErrIRCRoomRecoveryWait) {
		// An unexplained control or admission failure must not turn into a
		// fresh epoch. Retain the exact failed attempt and fence it.
		room.recoveryBlocked = true
		room.cutStreams()
		room.stop()
		go s.recoverCutIRCRoom(room, room.recoveryRequest(s.scope.Host), authority)
	}
	return err
}

func (r *ircRoom) recoveryRequest(host Observation) IRCWireRequest {
	return IRCWireRequest{Version: 2, Host: host.WorkerHost(), Operation: IRCRoomStatus, Generation: r.generation}
}
