//go:build linux

package history

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// ReadStepLane identifies the already selected native route of a continuation.
type ReadStepLane uint8

const (
	ReadStepStrict ReadStepLane = iota + 1
	ReadStepDisplay
	ReadStepRoom
	ReadStepGoal
	ReadStepEarlier
	ReadStepInterval
)

// ErrReadStepDenied is a stale or competing continuation. It must not cause
// the caller to retry a different reader or restart a native scan.
var ErrReadStepDenied = errors.New("protected read continuation denied")

type goalReadIdentity struct {
	proof  [32]byte
	turn   string
	active bool
}

type roomReadObservation struct {
	bound  Watermark
	schema uint64
}

func (current roomReadObservation) follows(prior roomReadObservation, active bool) bool {
	return current.schema >= prior.schema &&
		(current.bound == prior.bound || active && sameOrLaterBound(current.bound, prior.bound))
}

type readStepCursor struct {
	handle      string
	scope       [32]byte
	cut         Watermark
	page        PageRequest
	frame       [32]byte
	live        bool
	result      pagingProgress
	turn        string
	active      bool
	goal        goalReadIdentity
	inputs      displayInputOffsets
	timer       *time.Timer
	roomLive    roomReadObservation
	earlier     earlierReadIdentity
	publication chan struct{}
}

// ReadStep belongs to one admitted HTTP request. The scope is a digest of
// the canonical scoped operation, including its cursor or typed request body.
// The helper pool belongs to the existing grant.
type ReadStep struct {
	pool   *HelperPool
	member helperMember
	slot   *helperSlot
	cursor readStepCursor
}

func (p *HelperPool) BeginReadStep(ctx context.Context, handle string, scope [32]byte) (*ReadStep, error) {
	if scope == ([32]byte{}) || handle != "1" && !lowerHex(handle, 64) {
		return nil, ErrReadStepDenied
	}
	if handle == "1" {
		return &ReadStep{pool: p, cursor: readStepCursor{scope: scope}}, nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		step, err := p.findReadStep(handle, scope)
		if err != nil || step.cursor.publication == nil {
			return step, err
		}
		// The peer may receive the handle while the producing request is
		// still checking publication. Wait for that exact result.
		select {
		case <-step.cursor.publication:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-step.slot.ctx.Done():
			return nil, ErrReadStepDenied
		}
	}
}

func (p *HelperPool) findReadStep(handle string, scope [32]byte) (*ReadStep, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for member, slot := range p.slots {
		if cursor := slot.step; cursor != nil && cursor.handle == handle && cursor.scope == scope && slot.ctx.Err() == nil {
			return &ReadStep{pool: p, member: member, slot: slot, cursor: *cursor}, nil
		}
	}
	return nil, ErrReadStepDenied
}

type readStepContextKey struct{}

func (step *ReadStep) Context(ctx context.Context) context.Context {
	if step.cursor.page != (PageRequest{}) {
		ctx = context.WithValue(ctx, readStepPageContextKey{}, step.cursor.page)
	}
	return context.WithValue(ctx, readStepContextKey{}, step)
}

func activeReadStep(ctx context.Context) *ReadStep {
	step, _ := ctx.Value(readStepContextKey{}).(*ReadStep)
	return step
}

func (step *ReadStep) Lane() ReadStepLane {
	if step.slot == nil {
		return 0
	}
	switch {
	case step.member.interval:
		return ReadStepInterval
	case step.member.earlierPage:
		return ReadStepEarlier
	case step.member.room:
		return ReadStepRoom
	case step.member.objective:
		return ReadStepGoal
	case step.member.display:
		return ReadStepDisplay
	default:
		return ReadStepStrict
	}
}

func (step *ReadStep) Cut() Watermark { return step.cursor.cut }

// PublicFallback starts the existing typed coverage fallback at the same
// requested cut, without transferring the retired strict child or its handle.
func (step *ReadStep) PublicFallback() *ReadStep {
	return &ReadStep{pool: step.pool, cursor: readStepCursor{
		scope: step.cursor.scope, cut: step.cursor.cut, page: step.cursor.page,
	}}
}

// Discard retires the child only while this exact handle is still pending.
func (step *ReadStep) Discard() {
	if step.slot == nil {
		return
	}
	step.pool.discardReadStep(step.member, step.slot, step.cursor.handle)
}

func (p *HelperPool) discardReadStep(member helperMember, slot *helperSlot, handle string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if slot.step != nil && slot.step.handle == handle {
		p.retireLocked(member, slot)
	}
}

// ReadProgress reports independently validated work. Publication must discard
// it if the actual read authority or the response is lost.
type ReadProgress struct {
	Continuation    string
	step            ReadStep
	roomObservation func() (roomReadObservation, error)
}

func (progress *ReadProgress) Error() string { return "protected read advanced" }
func (progress *ReadProgress) Discard()      { progress.step.Discard() }

// FinishPublication admits the exact continuation after the final guarded
// flush check. For Room it also commits the latest verified live observation.
func (progress *ReadProgress) FinishPublication() error {
	step := &progress.step
	if step.slot == nil {
		return nil
	}
	live := step.cursor.roomLive
	if step.member.room {
		if progress.roomObservation == nil {
			return ErrReadStepDenied
		}
		var err error
		live, err = progress.roomObservation()
		if err != nil || !live.follows(step.cursor.roomLive, step.cursor.active) {
			return ErrReadStepDenied
		}
	}
	p := step.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	cursor := step.slot.step
	if cursor == nil || cursor.handle != step.cursor.handle || cursor.publication == nil || step.slot.ctx.Err() != nil {
		return ErrReadStepDenied
	}
	cursor.roomLive = live
	close(cursor.publication)
	cursor.publication = nil
	return nil
}

// applyReadStepCut restores the admitted native request. The fresh source's
// pin remains live. The child will verify the old cut against current bytes.
func applyReadStepCut(step *ReadStep, current Watermark, page PageRequest) (Watermark, PageRequest, error) {
	if step == nil || step.cursor.cut == (Watermark{}) {
		return current, page, nil
	}
	old := step.cursor
	if page.Target != old.page.Target || !sameOrLaterBound(current, old.cut) {
		return Watermark{}, PageRequest{}, ErrReadStepDenied
	}
	return old.cut, old.page, nil
}

func readStepFrame(step *ReadStep, request any) ([32]byte, error) {
	if step == nil {
		return [32]byte{}, nil
	}
	data, err := json.Marshal(request)
	if err != nil {
		return [32]byte{}, ErrInvalidPage
	}
	digest := sha256.Sum256(data)
	if step.slot != nil && step.cursor.frame != digest {
		return [32]byte{}, ErrReadStepDenied
	}
	return digest, nil
}

// nextReadStep runs only in the lane, after the exchange and its fresh pin
// check. A buffered or malformed frame cannot create a handle.
func (s *helperSource) nextReadStep(slot *helperSlot, step *ReadStep, cursor readStepCursor) error {
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return ErrHelperUnavailable
	}
	cursor.handle, cursor.scope = hex.EncodeToString(token[:]), step.cursor.scope
	p := s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.slots[s.member] != slot || slot.step != nil || slot.ctx.Err() != nil {
		return ErrReadStepDenied
	}
	member, handle := s.member, cursor.handle
	cursor.publication = make(chan struct{})
	cursor.timer = time.AfterFunc(p.timeout, func() { p.discardReadStep(member, slot, handle) })
	slot.step = &cursor
	return &ReadProgress{Continuation: cursor.handle, step: ReadStep{
		pool: p, member: s.member, slot: slot, cursor: cursor,
	}}
}

func (p *HelperPool) consumeReadStep(source *helperSource, slot *helperSlot, step *ReadStep) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.checkReadStep(source, slot, step); err != nil {
		return err
	}
	if slot.step != nil {
		slot.step.timer.Stop()
		slot.step = nil
	}
	return nil
}

// Both lease and lane entry check the generation. The lane entry consumes
// the handle before any native I/O. Failed duplicate or crossed attempts
// leave an already advancing scan intact.
func (p *HelperPool) checkReadStep(source *helperSource, slot *helperSlot, step *ReadStep) error {
	if step != nil && step.slot != nil {
		if p != step.pool || source.member != step.member || slot != step.slot ||
			source.key != slot.key || slot.ctx.Err() != nil || slot.step == nil ||
			slot.step.handle != step.cursor.handle || slot.step.publication != nil {
			return ErrReadStepDenied
		}
		return nil
	}
	if step != nil && p != step.pool || slot != nil && slot.step != nil {
		return ErrReadStepDenied
	}
	return nil
}

// StartLeadPage serializes fresh page requests before they acquire any
// runtime locks. Between HTTP requests a pending step reserves the native
// reader, even though its exchange lane has been released. Only the matching
// continuation can advance it. The caller must release after publication.
func (p *HelperPool) StartLeadPage(ctx context.Context, handle string) (func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	continuation := handle != "" && handle != "1"
	if continuation {
		// A strict continuation can change readers. Keep its place from
		// admission through fallback and publication, even if its old slot
		// retires. BeginReadStep still verifies the exact route and scope.
		if !p.hasLeadStep(handle) {
			return nil, ErrReadStepDenied
		}
	} else {
		if p.pageReaders+p.pageActive >= maxReadsPerHelper {
			return nil, ErrHelperUnavailable
		}
		p.pageReaders++
		for !p.closed && ctx.Err() == nil && (p.pageActive != 0 || p.hasLeadStep("")) {
			if p.pageChanged == nil {
				p.pageChanged = make(chan struct{})
			}
			changed := p.pageChanged
			p.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-changed:
			}
			p.mu.Lock()
		}
		p.pageReaders--
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.closed {
		return nil, ErrSourceLost
	}
	p.pageActive++
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.pageActive--
		p.notifyPageReaders()
	}, nil
}

// Called with mu held. Room, goals and members do not use the lead page reader.
func (p *HelperPool) hasLeadStep(handle string) bool {
	for member, slot := range p.slots {
		if member.protected && member.name == "lead" && !member.room && !member.objective && !member.forkTransfer &&
			slot.step != nil && (handle == "" || slot.step.handle == handle) {
			return true
		}
	}
	return false
}

func (p *HelperPool) notifyPageReaders() {
	if p.pageChanged != nil {
		close(p.pageChanged)
		p.pageChanged = nil
	}
}
