package history

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

const (
	maxWarmHelpers       = 8
	maxReadsPerHelper    = 8
	defaultHelperTimeout = 8 * time.Second // The native cooperative budget is five seconds.
)

var (
	ErrHelperUnavailable = errors.New("passive history helper unavailable")
	ErrHelperLimit       = errors.New("passive history helper exceeded its work limit")
)

// HelperAdmission is freshly proved by the caller. Exactly one of LiveOwner
// (the authenticated current generation) and Stopped (proved inactivity) is
// required. The executable and dotdir are trusted absolute paths. Redactions
// must be a caller-authorized snapshot, with an explicit empty slice allowed.
// The caller retains its read admission through certification and each read.
type HelperAdmission struct {
	Conversation      agentbackend.ConversationRef
	Executable        string
	Dotdir            string
	LiveOwner         string
	Stopped           bool
	RedactionRevision string
	Redactions        []string
}

// HelperPool is owned and closed by the runtime. Slots and their leases hold
// no authorization. Each child has one serial exchange lane, and a process
// counts toward the limit until Wait finishes, including during eviction.
type HelperPool struct {
	mu       sync.Mutex
	slots    map[helperMember]*helperSlot
	running  chan struct{}
	calls    sync.WaitGroup
	children sync.WaitGroup
	closed   bool
	order    uint64
	timeout  time.Duration

	// Each protected grant owns one pool. Page starts wait outside the
	// session locks. A continuation always goes directly to its own slot.
	pageActive  int
	pageReaders int
	pageChanged chan struct{}
}

func NewHelperPool() *HelperPool {
	return newHelperPool(maxWarmHelpers, defaultHelperTimeout)
}

func newHelperPool(capacity int, timeout time.Duration) *HelperPool {
	return &HelperPool{
		slots:   make(map[helperMember]*helperSlot, capacity),
		running: make(chan struct{}, capacity),
		timeout: timeout,
	}
}

const forwardMode = "forward"

type helperMember struct {
	workspace, slug, name string
	forward, protected    bool
	display, room         bool
	objective             bool
	forkTransfer          bool
	earlier               bool
	earlierPage           bool
	interval              bool
}

type helperKey struct {
	ref                             agentbackend.ConversationRef
	executable, dotdir, mode, owner string
	redactionRevision               string
	redactionHash                   [32]byte
	protected                       protectedScope
}

func (key helperKey) sameAuthority(other helperKey) bool {
	if key.mode == forwardMode {
		key.mode = "live"
	}
	if other.mode == forwardMode {
		other.mode = "live"
	}
	return key == other
}

type helperSlot struct {
	key            helperKey
	ctx            context.Context
	cancel         context.CancelFunc
	lane           chan struct{}
	child          *historyChild        // only accessed in the exchange lane
	stoppedBound   Watermark            // only accessed in the exchange lane
	preview        previewBound         // only accessed in the exchange lane
	paging         protectedPagingState // only accessed in the exchange lane
	step           *readStepCursor      // protected by pool.mu
	waiting        int                  // protected by pool.mu, includes the active exchange
	used           uint64
	admissionOrder uint64
}

type helperSource struct {
	pool           *HelperPool
	member         helperMember
	key            helperKey
	startup        []byte
	pagingBound    Watermark
	continuity     *ProtectedContinuity
	memberDirect   *MemberDirectInputs
	forkRole       *forkRoleProof
	forkSeedOnly   bool
	checkPagingPin func(context.Context) error
	liveNewest     bool
	liveOlder      bool
	timerDue       bool
	readSteps      bool
	goalRead       goalReadIdentity
	earlierRead    earlierReadIdentity
	admissionOrder uint64
	slot           *helperSlot // protected by pool.mu, pinned once used
	closed         bool        // protected by pool.mu
}

// Source prepares one source from fresh admission without starting a child.
// The Reader supplies an already-certified watermark. Keep the Source for
// this admission's lifetime.
func (p *HelperPool) Source(admission HelperAdmission) (Source, error) {
	source, err := p.source(admission, false)
	if err != nil {
		return nil, err
	}
	return source, nil
}

// CertifyStopped reads an admitted stopped source when the caller has no recorded
// watermark. It returns the verified bound and its warm source for NewReader.
// The caller must independently prove exact stopped inactivity and hold that
// proof and the redaction admission through certification and subsequent reads.
// Use Source for an already-known bound or when resuming an older cursor.
func (p *HelperPool) CertifyStopped(ctx context.Context, admission HelperAdmission) (Watermark, Source, error) {
	if !admission.Stopped {
		return Watermark{}, nil, ErrHelperUnavailable
	}
	source, err := p.source(admission, false)
	if err != nil {
		return Watermark{}, nil, err
	}
	page, err := source.read(ctx, nil)
	if err != nil {
		return Watermark{}, nil, err
	}
	return page.Watermark, source, nil
}

func (p *HelperPool) source(admission HelperAdmission, forward bool) (*helperSource, error) {
	ref := admission.Conversation
	if !validConversation(ref) ||
		!canonicalPath(admission.Executable) || !canonicalPath(admission.Dotdir) ||
		!validScopePart(admission.RedactionRevision) ||
		(forward && admission.Stopped) || admission.Stopped == (admission.LiveOwner != "") ||
		(!admission.Stopped && !validScopePart(admission.LiveOwner)) {
		return nil, ErrHelperUnavailable
	}
	startup, err := helperSetup(admission.Redactions)
	if err != nil {
		return nil, err
	}
	mode := "live"
	if forward {
		mode = forwardMode
	} else if admission.Stopped {
		mode = "stopped"
	}
	p.mu.Lock()
	p.order++
	order := p.order
	p.mu.Unlock()
	return &helperSource{
		pool: p, member: helperMember{workspace: ref.Session.Workspace, slug: ref.Session.Slug, name: ref.Member, forward: forward},
		admissionOrder: order,
		key: helperKey{
			ref: ref, executable: admission.Executable, dotdir: admission.Dotdir,
			mode: mode, owner: admission.LiveOwner, redactionRevision: admission.RedactionRevision,
			redactionHash: sha256.Sum256(startup),
		},
		startup: startup,
	}, nil
}

func (p *HelperPool) lease(ctx context.Context, source *helperSource, older bool, step *ReadStep) (*helperSlot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if source.key.protected.stoppedLock.Inode != 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if p.closed || source.closed {
		return nil, ErrSourceLost
	}
	slot := p.slots[source.member]
	if source.slot != nil && (slot != source.slot || slot.ctx.Err() != nil) {
		return nil, ErrSourceLost
	}
	if slot != nil && slot.step != nil && (step == nil || step.slot == nil) &&
		source.goalRead != (goalReadIdentity{}) && slot.step.goal != source.goalRead &&
		source.admissionOrder >= slot.admissionOrder && ctx.Err() == nil {
		// Exact fresh Goal scope after a mutation invalidates the paused
		// prior scope. An old request or a different field cannot evict it.
		p.retireLocked(source.member, slot)
		slot = nil
	}
	if err := p.checkReadStep(source, slot, step); err != nil {
		return nil, err
	}
	members := []helperMember{source.member}
	if !source.member.protected {
		sibling := source.member
		sibling.forward = !sibling.forward
		members = append(members, sibling)
	}
	// A source prepared before a different admitted authority cannot
	// replace it, even when its own lane did not yet have a child.
	for _, member := range members {
		current := p.slots[member]
		if current != nil && !source.key.sameAuthority(current.key) && source.admissionOrder < current.admissionOrder {
			return nil, ErrSourceLost
		}
	}
	for _, member := range members {
		current := p.slots[member]
		if current != nil && !source.key.sameAuthority(current.key) {
			p.retireLocked(member, current)
		}
	}
	slot = p.slots[source.member]
	if slot != nil && slot.ctx.Err() != nil {
		p.retireLocked(source.member, slot)
		slot = nil
	}
	if slot == nil {
		if older {
			// A cursor cannot create a new helper and re-certify an evicted view.
			if source.key.protected.paging {
				return nil, ErrBoundExpired
			}
			return nil, ErrSourceLost
		}
		if len(p.slots) == cap(p.running) && !p.evictIdle(source.member) {
			return nil, ErrHelperUnavailable
		}
		lifetime, cancel := context.WithCancel(context.Background())
		slot = &helperSlot{key: source.key, ctx: lifetime, cancel: cancel, lane: make(chan struct{}, 1)}
		p.slots[source.member] = slot
	}
	if slot.waiting >= maxReadsPerHelper {
		return nil, ErrHelperUnavailable
	}
	p.order++
	slot.used = p.order
	slot.waiting++
	slot.admissionOrder = max(slot.admissionOrder, source.admissionOrder)
	source.slot = slot
	p.calls.Add(1)
	return slot, nil
}

// Existing reverse cursors keep priority. A protected read can only reclaim
// idle protected capacity, while other lanes may reclaim protected slots.
func (m helperMember) priority() int {
	if m.protected {
		return 0
	}
	if m.forward {
		return 1
	}
	return 2
}

// evictIdle runs under mu and evicts the oldest idle slot at the lowest
// eligible priority.
func (p *HelperPool) evictIdle(request helperMember) bool {
	var victim helperMember
	var oldest *helperSlot
	for member, slot := range p.slots {
		if slot.waiting != 0 || member.priority() > request.priority() {
			continue
		}
		if oldest == nil || member.priority() < victim.priority() ||
			(member.priority() == victim.priority() && slot.used < oldest.used) {
			victim, oldest = member, slot
		}
	}
	if oldest == nil {
		return false
	}
	p.retireLocked(victim, oldest)
	return true
}

func (p *HelperPool) retireLocked(member helperMember, slot *helperSlot) {
	if p.slots[member] == slot {
		delete(p.slots, member)
		p.notifyPageReaders()
	}
	if slot.step != nil {
		slot.step.timer.Stop()
		slot.step = nil
	}
	slot.cancel()
}

func (p *HelperPool) retire(member helperMember, slot *helperSlot) {
	p.mu.Lock()
	p.retireLocked(member, slot)
	p.mu.Unlock()
	if slot.child != nil {
		<-slot.child.done
		<-slot.child.pipesClosed
	}
}

// Close cancels admitted exchanges and joins every child. No new leases can
// start after shutdown begins.
func (p *HelperPool) Close() {
	p.mu.Lock()
	p.closed = true
	p.notifyPageReaders()
	for member, slot := range p.slots {
		p.retireLocked(member, slot)
	}
	p.mu.Unlock()
	p.calls.Wait()
	p.children.Wait()
}

func (source *helperSource) ReadHistoryPage(ctx context.Context, req PageRequest) (NativePage, error) {
	if err := ctx.Err(); err != nil {
		return NativePage{}, err
	}
	if req.Target != source.key.ref || !req.Watermark.valid() ||
		req.Before == 0 || req.Before > req.Watermark.Sequence+1 {
		return NativePage{}, ErrSourceLost
	}
	return source.read(ctx, &req)
}

// A nil request is the stopped-only first newest-page certification.
func (source *helperSource) read(ctx context.Context, req *PageRequest) (NativePage, error) {
	older := req != nil && req.Before <= req.Watermark.Sequence
	return runHelper(ctx, source, older, func(slot *helperSlot) (NativePage, error) {
		return source.page(slot, req)
	})
}

func runHelper[T any](ctx context.Context, source *helperSource, older bool, exchange func(*helperSlot) (T, error)) (T, error) {
	return runCheckedHelper(ctx, source, older, nil, exchange, nil)
}

func runCheckedHelper[T any](ctx context.Context, source *helperSource, older bool, step *ReadStep,
	exchange func(*helperSlot) (T, error), complete func(*helperSlot) error,
) (T, error) {
	return runCheckedHelperWithin(ctx, source, older, step, source.pool.timeout, exchange, complete)
}

func runCheckedHelperWithin[T any](ctx context.Context, source *helperSource, older bool, step *ReadStep,
	budget time.Duration, exchange func(*helperSlot) (T, error), complete func(*helperSlot) error,
) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	p := source.pool
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	// A stopped source can replace a live slot or evict another idle slot.
	// Recheck before either effect, outside the pool mutex.
	if source.key.protected.stoppedLock.Inode != 0 && source.checkPagingPin(ctx) != nil {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		source.retireDeniedStoppedAdmission()
		return zero, ErrSourceLost
	}
	slot, err := p.lease(ctx, source, older, step)
	if err != nil {
		return zero, err
	}
	defer func() {
		p.mu.Lock()
		slot.waiting--
		p.mu.Unlock()
		p.calls.Done()
	}()
	select {
	case slot.lane <- struct{}{}:
		defer func() { <-slot.lane }()
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-slot.ctx.Done():
		return zero, ErrSourceLost
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if slot.ctx.Err() != nil || (slot.child == nil && older) {
		return zero, ErrSourceLost
	}
	if err := p.consumeReadStep(source, slot, step); err != nil {
		return zero, err
	}

	// Cancellation while waiting for the lane leaves the current exchange
	// alone. Once an exchange starts, unread bytes make its pipe unusable.
	stop := context.AfterFunc(ctx, slot.cancel)
	if err = source.recheckPagingPin(ctx); err == nil {
		err = source.readyChild(ctx, slot)
	}
	var result T
	if err == nil {
		result, err = exchange(slot)
	}
	if err == nil {
		err = source.recheckPagingPin(ctx)
	}
	stop()
	if ctx.Err() != nil {
		p.retire(source.member, slot)
		return zero, ctx.Err()
	}
	if slot.ctx.Err() != nil {
		p.retire(source.member, slot)
		return zero, ErrSourceLost
	}
	if err != nil {
		if source.member.forward || source.member.protected || !errors.Is(err, ErrBoundExpired) {
			p.retire(source.member, slot)
		}
		return zero, err
	}
	if complete != nil {
		return result, complete(slot)
	}
	return result, nil
}

func (source *helperSource) recheckPagingPin(ctx context.Context) error {
	if source.checkPagingPin == nil {
		return nil
	}
	err := source.checkPagingPin(ctx)
	if errors.Is(err, ownerlaunch.ErrJournalBoundaryChanged) || errors.Is(err, ownerlaunch.ErrRoomBoundaryAdvanced) {
		return errors.Join(ErrSourceLost, err)
	}
	if err != nil {
		return ErrSourceLost
	}
	return nil
}

func (source *helperSource) readyChild(ctx context.Context, slot *helperSlot) error {
	if slot.child != nil {
		return nil
	}
	child, err := source.startChild(ctx, slot)
	if err != nil {
		return err
	}
	slot.child = child
	if source.member.earlier {
		return child.readyEarlier(source.key.ref.NativeID)
	}
	if source.member.display {
		return child.readyPublicDisplay(source.startup, source.key.ref.NativeID, source.timerDue, source.readSteps)
	}
	if source.member.protected {
		return child.readyProtected(source.key.ref.NativeID)
	}
	if err := child.ready(source.startup, source.key.ref.NativeID, source.member.forward); err != nil {
		if errors.Is(err, ErrBoundExpired) {
			return ErrSourceLost
		}
		return err
	}
	return nil
}

func (source *helperSource) page(slot *helperSlot, req *PageRequest) (NativePage, error) {
	if req == nil && slot.stoppedBound.SHA256 != "" {
		// A repeated certification revalidates the selected source at the
		// already-proved prefix. Only an unbound stopped child accepts null.
		bound := slot.stoppedBound
		req = &PageRequest{Target: source.key.ref, Watermark: bound, Before: bound.Sequence + 1}
	}
	if req != nil && slot.stoppedBound.SHA256 != "" && req.Watermark != slot.stoppedBound {
		return NativePage{}, ErrSourceLost
	}
	page, err := slot.child.page(source.key.ref, req)
	if err == nil && slot.key.mode == "stopped" {
		slot.stoppedBound = page.Watermark
	}
	return page, err
}

type historyChild struct {
	input             *os.File
	output            *bufio.Reader
	done              chan struct{}
	pipesClosed       chan struct{}
	timerWakes        bool
	intervalPriorSent bool
}

func (source *helperSource) startChild(ctx context.Context, slot *helperSlot) (*historyChild, error) {
	p := source.pool
	select {
	case p.running <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-slot.ctx.Done():
		return nil, ErrSourceLost
	}
	// Capacity can free up after this stopped call loses its admission.
	if source.key.protected.stoppedLock.Inode != 0 && (source.checkPagingPin(ctx) != nil || ctx.Err() != nil) {
		<-p.running
		return nil, ErrSourceLost
	}
	child, err := p.spawn(slot)
	if err != nil {
		<-p.running
		return nil, err
	}
	return child, nil
}

func (p *HelperPool) spawn(slot *helperSlot) (*historyChild, error) {
	input, writer, err := os.Pipe()
	if err != nil {
		return nil, ErrHelperUnavailable
	}
	defer input.Close()
	reader, output, err := os.Pipe()
	if err != nil {
		writer.Close()
		return nil, ErrHelperUnavailable
	}
	defer output.Close()

	key := slot.key
	cmd := exec.CommandContext(slot.ctx, key.executable,
		"--internal-history-v1", key.dotdir, key.ref.NativeID, key.mode)
	cmd.Dir = "/"
	cmd.Env = []string{}
	cmd.Stdin, cmd.Stdout = input, output
	if err := cmd.Start(); err != nil {
		writer.Close()
		reader.Close()
		return nil, ErrHelperUnavailable
	}

	// Own both parent pipe ends independently of Wait so an error frame can
	// still be read when the helper exits immediately after writing it.
	child := &historyChild{
		input: writer, output: bufio.NewReaderSize(reader, MaxPageBytes),
		done: make(chan struct{}), pipesClosed: make(chan struct{}),
	}
	context.AfterFunc(slot.ctx, func() {
		writer.Close()
		reader.Close()
		close(child.pipesClosed)
	})
	p.children.Add(1)
	go func() {
		defer p.children.Done()
		_ = cmd.Wait()
		<-p.running
		close(child.done)
		<-child.pipesClosed
	}()
	return child, nil
}
