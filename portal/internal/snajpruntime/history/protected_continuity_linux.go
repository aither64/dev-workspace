//go:build linux

package history

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sort"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

// ProtectedContinuity holds the authenticated predecessor seals for one writer,
// oldest first. Callers must establish and retain the exact lifecycle chain.
// A seal is inclusive for its issuer and exclusive for the next writer.
type ProtectedContinuity struct {
	seals  []ownerlaunch.StoppedJournalSnapshot
	digest [32]byte
}

// NewProtectedContinuity copies the seals for one admitted read. An unchanged
// transfer still supplies its own seal, with the same watermark as its input.
func NewProtectedContinuity(seals []ownerlaunch.StoppedJournalSnapshot) (*ProtectedContinuity, error) {
	if len(seals) == 0 {
		return nil, ErrSourceLost
	}
	seals = slices.Clone(seals)
	first := seals[0]
	previous := Watermark{}
	instances := make(map[string]bool, len(seals))
	hash := sha256.New()
	encode := json.NewEncoder(hash)
	for _, seal := range seals {
		bound := snapshotWatermark(seal.JournalSnapshot)
		if !bound.valid() || bound.End <= binaryHeaderBytes || !sameOrLaterBound(bound, previous) ||
			seal.Directory != first.Directory || seal.Journal != first.Journal || seal.Lock != first.Lock ||
			seal.Lock.Inode == 0 || seal.Owner.SessionID != first.Owner.SessionID ||
			!lowerHex(seal.Owner.InstanceID, 32) || instances[seal.Owner.InstanceID] {
			return nil, ErrSourceLost
		}
		if err := encode.Encode(seal); err != nil {
			return nil, ErrSourceLost
		}
		previous, instances[seal.Owner.InstanceID] = bound, true
	}
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	return &ProtectedContinuity{seals: seals, digest: digest}, nil
}

func snapshotWatermark(snapshot ownerlaunch.JournalSnapshot) Watermark {
	return Watermark{Sequence: snapshot.Sequence, End: snapshot.End, SHA256: snapshot.SHA256}
}

func (c *ProtectedContinuity) seal() ownerlaunch.StoppedJournalSnapshot {
	return c.seals[len(c.seals)-1]
}

func (scope *protectedScope) bindContinuity(c *ProtectedContinuity) error {
	if c == nil {
		return nil
	}
	if len(c.seals) == 0 || !scope.paging {
		return ErrSourceLost
	}
	first, seal, source := c.seals[0], c.seal(), scope.source
	sealed := snapshotWatermark(seal.JournalSnapshot)
	if (scope.fork == (protectedFork{}) && first.Sequence <= scope.initial.Sequence) ||
		(scope.fork != (protectedFork{}) && first.Sequence < 2) ||
		seal.Directory != source.Directory || seal.Journal != source.Journal ||
		seal.Owner.SessionID != source.Owner.SessionID || !sameOrLaterBound(scope.watermark(), sealed) ||
		(scope.stoppedLock.Inode != 0 && seal.Lock != scope.stoppedLock) ||
		slices.ContainsFunc(c.seals, func(prior ownerlaunch.StoppedJournalSnapshot) bool {
			return prior.Owner.InstanceID == source.Owner.InstanceID
		}) {
		return ErrSourceLost
	}
	scope.sealed, scope.continuityDigest = sealed, c.digest
	return nil
}

// ProtectedPageCursorKey binds a Fork cursor to the child's seed proof and
// the same writer seals used by the helper. New and Plan preserve their keys.
func ProtectedPageCursorKey(key [32]byte, fork *ForkPageOrigin, continuity *ProtectedContinuity) [32]byte {
	key = continuity.CursorKey(key)
	if fork == nil || key == ([32]byte{}) {
		return key
	}
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte("snajpagent-history-fork-origin-v1\x00"))
	// The origin contains only strings and unsigned integers.
	data, _ := json.Marshal(fork)
	mac.Write(data)
	copy(key[:], mac.Sum(nil))
	return key
}

// CursorKey binds cursors to the same predecessor seals as the helper slot.
// A single-instance page keeps its existing cursor identity.
func (c *ProtectedContinuity) CursorKey(key [32]byte) [32]byte {
	if c == nil || key == ([32]byte{}) {
		return key
	}
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte("snajpagent-history-continuity-v1\x00"))
	mac.Write(c.digest[:])
	copy(key[:], mac.Sum(nil))
	return key
}

type protectedProducer struct {
	instance       string
	below, through Watermark
}

func (req protectedPagingRequest) producer(start uint64) protectedProducer {
	p := protectedProducer{instance: req.Instance}
	if req.continuity == nil {
		return p
	}
	seals := req.continuity.seals
	index := req.continuity.issuerIndex(start)
	if index > 0 {
		p.below = snapshotWatermark(seals[index-1].JournalSnapshot)
	}
	if index < len(seals) {
		p.instance = seals[index].Owner.InstanceID
		p.through = snapshotWatermark(seals[index].JournalSnapshot)
	}
	return p
}

func (c *ProtectedContinuity) issuerIndex(sequence uint64) int {
	return sort.Search(len(c.seals), func(index int) bool { return c.seals[index].Sequence >= sequence })
}

// Issuer finds the owner of an already validated page's sequence. The
// caller keeps the same continuation and current pin through use.
func (c *ProtectedContinuity) Issuer(sequence uint64, current ownerlaunch.Owner) ownerlaunch.Owner {
	if c != nil {
		if index := c.issuerIndex(sequence); index < len(c.seals) {
			return c.seals[index].Owner
		}
	}
	return current
}

func (p protectedProducer) covers(first, receipt Watermark, endSequence uint64) bool {
	return (p.below.Sequence == 0 || first.Sequence > p.below.Sequence && first.End > p.below.End) &&
		(p.through.Sequence == 0 || endSequence <= p.through.Sequence && sameOrLaterBound(p.through, receipt))
}
