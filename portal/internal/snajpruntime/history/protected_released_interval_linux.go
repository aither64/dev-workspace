//go:build linux

package history

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

// ReleasedIntervalChain carries one verified recovery handback and the
// ordered sealed ends of completed post-boundary owners. The caller retains
// the authority that admitted the historical and current workers.
type ReleasedIntervalChain struct {
	BoundaryOwner ownerlaunch.Owner
	Lock          ownerlaunch.JournalFileID
	Seals         []ownerlaunch.StoppedJournalSnapshot
}

// StoppedProtectedIntervalSource keeps the already admitted two-name OFD
// pin through each page. The caller proves the exact stopped invocation,
// per-instance startup witness and settled EOF on that pin before calling.
func (p *HelperPool) StoppedProtectedIntervalSource(ctx context.Context, admission ProtectedIntervalAdmission,
	pin *ownerlaunch.StoppedJournalPin,
) (*ProtectedIntervalSource, error) {
	if pin == nil || admission.Pin != nil || admission.Chain == nil ||
		admission.Check == nil || admission.Check(ctx) != nil {
		return nil, ErrSourceLost
	}
	stopped, err := pin.RecoverySnapshot(ctx)
	if err != nil {
		return nil, ErrSourceLost
	}
	return p.protectedIntervalSource(admission, stopped.JournalSnapshot, stopped.Lock, pin.Recheck)
}

// Keep progress in the local stopped read. Each exchange consumes the prior
// step under the same caller and OFD pin checks and advances the same page.
func (s *ProtectedIntervalSource) readStoppedHistoryPage(ctx context.Context, page PageRequest) (NativePage, error) {
	scope := s.source.key.protected.intervalDigest
	handle := "1"
	var progress *ReadProgress
	for {
		step, err := s.source.pool.BeginReadStep(ctx, handle, scope)
		if err != nil {
			if progress != nil {
				progress.Discard()
			}
			return NativePage{}, err
		}
		result, err := s.readHistoryPage(step.Context(ctx), page)
		step.Discard()
		if !errors.As(err, &progress) {
			return result, err
		}
		// The child has passed the post-exchange check. Admit its exact
		// next step locally without exposing intermediate rows or a cursor.
		if err := progress.FinishPublication(); err != nil {
			progress.Discard()
			return NativePage{}, err
		}
		handle = progress.Continuation
	}
}

func (req *protectedIntervalRequest) bindReleased(chain *ReleasedIntervalChain,
	snapshot ownerlaunch.JournalSnapshot, stoppedLock ownerlaunch.JournalFileID,
) error {
	if chain == nil {
		return nil
	}
	origin := chain.BoundaryOwner
	if chain.Lock.Inode == 0 || origin.SessionID != snapshot.Owner.SessionID ||
		!lowerHex(origin.InstanceID, 32) || origin.InstanceID == req.Interval.Predecessor ||
		(stoppedLock.Inode != 0 && stoppedLock != chain.Lock) {
		return ErrSourceLost
	}
	if len(chain.Seals) == 0 {
		if origin != snapshot.Owner {
			return ErrSourceLost
		}
		return nil
	}
	if chain.Seals[0].Owner != origin {
		return ErrSourceLost
	}
	continuity, err := NewProtectedContinuity(chain.Seals)
	if err != nil {
		return err
	}
	issuers := make([]protectedIntervalIssuer, len(continuity.seals))
	for i, seal := range continuity.seals {
		if seal.Directory != snapshot.Directory || seal.Journal != snapshot.Journal ||
			seal.Lock != chain.Lock || seal.Dotdir != snapshot.Dotdir || seal.Executable != snapshot.Executable {
			return ErrSourceLost
		}
		issuers[i] = protectedIntervalIssuer{seal.Owner.InstanceID, helperWatermark(snapshotWatermark(seal.JournalSnapshot))}
	}
	req.Interval.Version, req.Interval.Prior = 2, issuers
	req.continuity = continuity
	return req.selectPriorWire()
}

func releasedIntervalDigest(wire [32]byte, chain *ReleasedIntervalChain,
	continuity *ProtectedContinuity, stoppedLock ownerlaunch.JournalFileID,
) ([32]byte, error) {
	var seals [32]byte
	if continuity != nil {
		seals = continuity.digest
	}
	identity, err := json.Marshal(struct {
		Wire          [32]byte
		Seals         [32]byte
		BoundaryOwner ownerlaunch.Owner
		Lock          ownerlaunch.JournalFileID
		StoppedLock   ownerlaunch.JournalFileID
	}{wire, seals, chain.BoundaryOwner, chain.Lock, stoppedLock})
	if err != nil {
		return [32]byte{}, ErrSourceLost
	}
	return sha256.Sum256(identity), nil
}
