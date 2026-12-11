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

type helperMember struct{ workspace, slug, name string }

type helperKey struct {
	ref                             agentbackend.ConversationRef
	executable, dotdir, mode, owner string
	redactionRevision               string
	redactionHash                   [32]byte
}

type helperSlot struct {
	key          helperKey
	ctx          context.Context
	cancel       context.CancelFunc
	lane         chan struct{}
	child        *historyChild // only accessed in the exchange lane
	stoppedBound Watermark     // only accessed in the exchange lane
	waiting      int           // protected by pool.mu, includes the active exchange
	used         uint64
}

type helperSource struct {
	pool    *HelperPool
	member  helperMember
	key     helperKey
	startup []byte
	slot    *helperSlot // protected by pool.mu, pinned once used
}

// Source prepares one source from fresh admission without starting a child.
// The Reader supplies an already-certified watermark. Keep the Source for
// this admission's lifetime.
func (p *HelperPool) Source(admission HelperAdmission) (Source, error) {
	source, err := p.source(admission)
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
	source, err := p.source(admission)
	if err != nil {
		return Watermark{}, nil, err
	}
	page, err := source.read(ctx, nil)
	if err != nil {
		return Watermark{}, nil, err
	}
	return page.Watermark, source, nil
}

func (p *HelperPool) source(admission HelperAdmission) (*helperSource, error) {
	ref := admission.Conversation
	if !validConversation(ref) ||
		!canonicalPath(admission.Executable) || !canonicalPath(admission.Dotdir) ||
		!validScopePart(admission.RedactionRevision) ||
		admission.Stopped == (admission.LiveOwner != "") ||
		(!admission.Stopped && !validScopePart(admission.LiveOwner)) {
		return nil, ErrHelperUnavailable
	}
	startup, err := helperSetup(admission.Redactions)
	if err != nil {
		return nil, err
	}
	mode := "live"
	if admission.Stopped {
		mode = "stopped"
	}
	return &helperSource{
		pool: p, member: helperMember{ref.Session.Workspace, ref.Session.Slug, ref.Member},
		key: helperKey{
			ref: ref, executable: admission.Executable, dotdir: admission.Dotdir,
			mode: mode, owner: admission.LiveOwner, redactionRevision: admission.RedactionRevision,
			redactionHash: sha256.Sum256(startup),
		},
		startup: startup,
	}, nil
}

func (p *HelperPool) lease(source *helperSource, older bool) (*helperSlot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrSourceLost
	}
	slot := p.slots[source.member]
	if source.slot != nil && (slot != source.slot || slot.ctx.Err() != nil) {
		return nil, ErrSourceLost
	}
	if slot != nil && (slot.key != source.key || slot.ctx.Err() != nil) {
		p.retireLocked(source.member, slot)
		slot = nil
	}
	if slot == nil {
		if older {
			// A cursor cannot create a new helper and re-certify an evicted view.
			return nil, ErrSourceLost
		}
		if len(p.slots) == cap(p.running) && !p.evictIdle() {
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
	source.slot = slot
	p.calls.Add(1)
	return slot, nil
}

// evictIdle runs under mu and leaves active exchanges available to their caller.
func (p *HelperPool) evictIdle() bool {
	var victim helperMember
	var oldest *helperSlot
	for member, slot := range p.slots {
		if slot.waiting == 0 && (oldest == nil || slot.used < oldest.used) {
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
	if err := ctx.Err(); err != nil {
		return NativePage{}, err
	}
	p := source.pool
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	older := req != nil && req.Before <= req.Watermark.Sequence
	slot, err := p.lease(source, older)
	if err != nil {
		return NativePage{}, err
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
		return NativePage{}, ctx.Err()
	case <-slot.ctx.Done():
		return NativePage{}, ErrSourceLost
	}
	if err := ctx.Err(); err != nil {
		return NativePage{}, err
	}
	if slot.ctx.Err() != nil || (slot.child == nil && older) {
		return NativePage{}, ErrSourceLost
	}

	// Cancellation while waiting for the lane leaves the current exchange
	// alone. Once an exchange starts, unread bytes make its pipe unusable.
	stop := context.AfterFunc(ctx, slot.cancel)
	page, err := source.exchange(ctx, slot, req)
	stop()
	if ctx.Err() != nil {
		p.retire(source.member, slot)
		return NativePage{}, ctx.Err()
	}
	if slot.ctx.Err() != nil {
		p.retire(source.member, slot)
		return NativePage{}, ErrSourceLost
	}
	if err != nil && !errors.Is(err, ErrBoundExpired) {
		p.retire(source.member, slot)
	}
	return page, err
}

func (source *helperSource) exchange(ctx context.Context, slot *helperSlot, req *PageRequest) (NativePage, error) {
	if req == nil && slot.stoppedBound.SHA256 != "" {
		// A repeated certification revalidates the selected source at the
		// already-proved prefix. Only an unbound stopped child accepts null.
		bound := slot.stoppedBound
		req = &PageRequest{Target: source.key.ref, Watermark: bound, Before: bound.Sequence + 1}
	}
	if req != nil && slot.stoppedBound.SHA256 != "" && req.Watermark != slot.stoppedBound {
		return NativePage{}, ErrSourceLost
	}
	if slot.child == nil {
		child, err := source.pool.startChild(ctx, slot)
		if err != nil {
			return NativePage{}, err
		}
		slot.child = child
		if err := child.ready(source.startup, source.key.ref.NativeID); err != nil {
			if errors.Is(err, ErrBoundExpired) {
				err = ErrSourceLost
			}
			return NativePage{}, err
		}
	}
	page, err := slot.child.page(source.key.ref, req)
	if err == nil && slot.key.mode == "stopped" {
		slot.stoppedBound = page.Watermark
	}
	return page, err
}

type historyChild struct {
	input       *os.File
	output      *bufio.Reader
	done        chan struct{}
	pipesClosed chan struct{}
}

func (p *HelperPool) startChild(ctx context.Context, slot *helperSlot) (*historyChild, error) {
	select {
	case p.running <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-slot.ctx.Done():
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
