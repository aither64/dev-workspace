package history

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sync"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

// PreviewScope identifies one admitted live observer and its protection.
type PreviewScope struct {
	Conversation       agentbackend.ConversationRef
	OwnerInstance      string
	Executable         string
	Dotdir             string
	ProtectionRevision string
}

// PreviewAdmission supplies a fresh lease through the caller's bounded read
// or publication. This fixture seam gives no production authority.
type PreviewAdmission func(context.Context, PreviewScope) (release func(), err error)

// PreviewFeed owns one fixture observer and its exact forward and newest
// readers. Observe emits authenticated committed watermarks until canceled or
// lost. Returning from Observe ends the feed. Its callbacks must honor context
// cancellation. Close releases this feed's resources after both reads stop.
type PreviewFeed struct {
	Observe     func(context.Context, func(Watermark) error) error
	AdmitRead   PreviewAdmission
	ReadForward func(context.Context, Watermark) (NativePreview, error)
	ReadNewest  func(context.Context, Watermark) (NativePage, error)
	Close       func()
}

type PreviewSnapshot struct {
	Generation string
	Revision   uint64
	Preview    NativePreview
	// Newest keeps its original bound so the eventual pager can preserve
	// the Older cursor across preview-only advances.
	Newest NativePage
}

var ErrPreviewUnavailable = errors.New("no committed preview snapshot")

const maxPreviewRevision = 1<<53 - 1

// PreviewRegistry owns the private fixture producers for one runtime.
// Start with explicit listeners and close it with the runtime.
type PreviewRegistry struct {
	open   func(context.Context, PreviewScope) (PreviewFeed, error)
	mu     sync.Mutex
	groups map[PreviewScope]*previewGroup
	work   sync.WaitGroup
	closed bool
}

type previewGroup struct {
	registry   *PreviewRegistry
	scope      PreviewScope
	generation string
	ctx        context.Context
	cancel     context.CancelFunc
	wake       chan struct{}

	// Mutable fields are protected by registry.mu. The per-group publication
	// gate joins already-admitted callbacks on revocation without blocking
	// other scopes or holding the registry lock during callbacks.
	closed      bool
	listeners   map[*PreviewListener]struct{}
	pending     Watermark
	started     Watermark
	snapshot    *PreviewSnapshot
	publication sync.RWMutex
}

type PreviewListener struct {
	group  *previewGroup
	admit  PreviewAdmission
	ctx    context.Context
	cancel context.CancelFunc
	stop   func() bool
	notice chan struct{}
}

func NewPreviewRegistry(open func(context.Context, PreviewScope) (PreviewFeed, error)) *PreviewRegistry {
	return &PreviewRegistry{open: open, groups: make(map[PreviewScope]*previewGroup)}
}

// Subscribe checks the listener before starting or joining the shared
// observer. The caller cancels ctx or calls Close when no longer listening.
func (r *PreviewRegistry) Subscribe(ctx context.Context, scope PreviewScope, admit PreviewAdmission) (*PreviewListener, error) {
	if r.open == nil || !validConversation(scope.Conversation) || !validScopePart(scope.OwnerInstance) ||
		!canonicalPath(scope.Executable) || !canonicalPath(scope.Dotdir) || !validScopePart(scope.ProtectionRevision) {
		return nil, ErrHelperUnavailable
	}
	release, err := admitPreview(ctx, scope, admit)
	if err != nil {
		return nil, err
	}
	defer release()

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	group := r.groups[scope]
	if r.closed || (group != nil && (group.closed || group.ctx.Err() != nil)) {
		return nil, ErrSourceLost
	}
	if group == nil {
		// Count closing groups until their observer, readers and publications
		// have all exited. Keep the existing runtime scale bound.
		if len(r.groups) >= maxWarmHelpers {
			return nil, ErrHelperUnavailable
		}
		lifetime, cancel := context.WithCancel(context.Background())
		group = &previewGroup{
			registry: r, scope: scope, ctx: lifetime,
			cancel: cancel, wake: make(chan struct{}, 1), listeners: make(map[*PreviewListener]struct{}),
		}
		r.groups[scope] = group
		r.work.Add(1)
		go group.run()
	}
	lifetime, cancel := context.WithCancel(ctx)
	listener := &PreviewListener{group: group, admit: admit, ctx: lifetime, cancel: cancel, notice: make(chan struct{}, 1)}
	listener.stop = context.AfterFunc(lifetime, listener.Close)
	group.listeners[listener] = struct{}{}
	if group.snapshot != nil {
		listener.signal()
	}
	return listener, nil
}

// Invalidations is level-triggered and carries no preview bytes. A late
// subscriber receives a signal if a snapshot already exists. Closure
// invalidates the listener's generation.
func (l *PreviewListener) Invalidations() <-chan struct{} { return l.notice }

func (l *PreviewListener) signal() {
	select {
	case l.notice <- struct{}{}:
	default:
	}
}

func (l *PreviewListener) Close() {
	group := l.group
	r := group.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	group.removeListener(l)
	if len(group.listeners) == 0 {
		group.retire()
	}
}

func (g *previewGroup) removeListener(l *PreviewListener) {
	if _, ok := g.listeners[l]; !ok {
		return
	}
	delete(g.listeners, l)
	l.stop()
	l.cancel()
	close(l.notice)
}

// WithNewest publishes one coherent snapshot under fresh listener admission.
// The bounded callback must honor cancellation and releases no authority of
// its own. It may close its listener. Registry Revoke and Close join active
// callbacks and must be called outside that callback.
func (l *PreviewListener) WithNewest(ctx context.Context, publish func(context.Context, PreviewSnapshot) error) error {
	if publish == nil {
		return ErrPreviewUnavailable
	}
	group := l.group
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(l.ctx, cancel)
	defer stop()
	if l.ctx.Err() != nil {
		return ErrSourceLost
	}
	release, err := admitPreview(ctx, group.scope, l.admit)
	if err != nil {
		if ctx.Err() == nil {
			l.Close()
		}
		return err
	}
	defer release()

	group.publication.RLock()
	defer group.publication.RUnlock()
	r := group.registry
	r.mu.Lock()
	value := group.snapshot
	_, listening := group.listeners[l]
	current := r.groups[group.scope] == group && !group.closed && group.ctx.Err() == nil
	r.mu.Unlock()
	if !current || !listening || l.ctx.Err() != nil {
		return ErrSourceLost
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if value == nil {
		return ErrPreviewUnavailable
	}
	return publish(ctx, clonePreviewSnapshot(*value))
}

func admitPreview(ctx context.Context, scope PreviewScope, admit PreviewAdmission) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if admit == nil {
		return nil, ErrSourceLost
	}
	release, err := admit(ctx, scope)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		if release != nil {
			release()
		}
		return nil, err
	}
	if release == nil {
		return nil, ErrSourceLost
	}
	return release, nil
}

func (r *PreviewRegistry) Revoke(scope PreviewScope) {
	r.mu.Lock()
	group := r.groups[scope]
	if group != nil {
		group.retire()
	}
	r.mu.Unlock()
	if group != nil {
		group.publication.Lock()
		group.publication.Unlock()
	}
}

func (r *PreviewRegistry) Close() {
	r.mu.Lock()
	r.closed = true
	for _, group := range r.groups {
		group.retire()
	}
	r.mu.Unlock()
	r.work.Wait()
}

// retire runs under registry.mu. Keep the closing group indexed until all
// activity exits so same-scope re-admission cannot reuse its retiring helper.
func (g *previewGroup) retire() {
	if g.closed {
		return
	}
	g.closed = true
	g.cancel()
	g.snapshot = nil
	for listener := range g.listeners {
		g.removeListener(listener)
	}
}

func (g *previewGroup) offer(bound Watermark) error {
	r := g.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	if g.closed || g.ctx.Err() != nil {
		return ErrSourceLost
	}
	if !bound.valid() || (g.pending.SHA256 != "" && bound != g.pending &&
		(bound.Sequence <= g.pending.Sequence || bound.End <= g.pending.End || bound.SHA256 == g.pending.SHA256)) {
		g.retire()
		return ErrSourceLost
	}
	if bound != g.pending {
		g.pending = bound
		select {
		case g.wake <- struct{}{}:
		default:
		}
	}
	return nil
}

func (g *previewGroup) run() {
	r := g.registry
	defer r.work.Done()
	var feed PreviewFeed
	var observed chan struct{}
	defer func() {
		r.mu.Lock()
		g.retire()
		r.mu.Unlock()
		if observed != nil {
			<-observed
		}
		g.publication.Lock()
		g.publication.Unlock()
		if feed.Close != nil {
			feed.Close()
		}
		r.mu.Lock()
		delete(r.groups, g.scope)
		r.mu.Unlock()
	}()

	g.generation = rand.Text()
	var err error
	feed, err = r.open(g.ctx, g.scope)
	if err != nil || g.ctx.Err() != nil || feed.Observe == nil || feed.AdmitRead == nil ||
		feed.ReadForward == nil || feed.ReadNewest == nil || feed.Close == nil {
		return
	}
	observed = make(chan struct{})
	go func() {
		defer close(observed)
		_ = feed.Observe(g.ctx, g.offer)
		r.mu.Lock()
		g.retire()
		r.mu.Unlock()
	}()
	for {
		select {
		case <-g.ctx.Done():
			return
		case <-g.wake:
		}
		r.mu.Lock()
		bound, previous := g.pending, g.snapshot
		if g.closed || g.ctx.Err() != nil {
			r.mu.Unlock()
			return
		}
		if bound == g.started {
			r.mu.Unlock()
			continue
		}
		g.started = bound
		r.mu.Unlock()
		if err := g.refresh(feed, bound, previous); err != nil {
			return
		}
	}
}

func (g *previewGroup) refresh(feed PreviewFeed, bound Watermark, previous *PreviewSnapshot) error {
	release, err := admitPreview(g.ctx, g.scope, feed.AdmitRead)
	if err != nil {
		return err
	}
	defer release()
	preview, err := feed.ReadForward(g.ctx, bound)
	if err != nil {
		return err
	}
	if g.ctx.Err() != nil || !validPreviewResult(g.scope.Conversation, bound, preview, previous) {
		return ErrSourceLost
	}

	next := PreviewSnapshot{Generation: g.generation, Revision: 1, Preview: preview}
	next.Preview.Rows = slices.Clone(preview.Rows)
	if previous != nil {
		next.Revision = previous.Revision + 1
		next.Newest = previous.Newest
	}
	if next.Revision > maxPreviewRevision {
		return ErrSourceLost
	}
	if previous == nil || preview.DurableSequence != previous.Preview.DurableSequence {
		page, err := feed.ReadNewest(g.ctx, bound)
		if err != nil {
			return err
		}
		if page.Target != g.scope.Conversation || page.Watermark != bound ||
			page.NextBefore > bound.Sequence || page.More != (page.NextBefore > 1) ||
			!boundedNewestRows(page.Rows) {
			return ErrSourceLost
		}
		next.Newest = page
		next.Newest.Rows = slices.Clone(page.Rows)
	}

	r := g.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	if g.closed || g.ctx.Err() != nil || r.groups[g.scope] != g {
		return ErrSourceLost
	}
	g.snapshot = &next
	for listener := range g.listeners {
		listener.signal()
	}
	return nil
}

func validPreviewResult(target agentbackend.ConversationRef, bound Watermark, value NativePreview, previous *PreviewSnapshot) bool {
	if value.Target != target || value.Watermark != bound || value.DurableSequence > bound.Sequence ||
		(previous == nil && value.DurableSequence != bound.Sequence) ||
		(previous != nil && value.DurableSequence < previous.Preview.DurableSequence) || len(value.Rows) > MaxEntries {
		return false
	}
	switch value.Status {
	case PreviewOK:
	case PreviewGap, PreviewLimit:
		return len(value.Rows) == 0 && value.DurableSequence == bound.Sequence
	default:
		return false
	}
	total := 0
	for _, row := range value.Rows {
		if len(row.Text) > helperTextBytes || len(row.ID) > maxRowID || row.Role != "assistant" {
			return false
		}
		total += len(row.Text) + len(row.ID)
	}
	return total <= MaxPageBytes
}

func boundedNewestRows(rows []Row) bool {
	if len(rows) > MaxEntries {
		return false
	}
	total := 0
	for _, row := range rows {
		if len(row.Text) > helperTextBytes || len(row.ID) > maxRowID || len(row.TurnID) > maxRowID || len(row.Timestamp) > 64 {
			return false
		}
		switch row.Role {
		case "assistant", "tool", "user":
		default:
			return false
		}
		total += len(row.Text) + len(row.ID) + len(row.TurnID) + len(row.Timestamp)
	}
	return total <= MaxPageBytes
}

func clonePreviewSnapshot(value PreviewSnapshot) PreviewSnapshot {
	value.Preview.Rows = slices.Clone(value.Preview.Rows)
	value.Newest.Rows = slices.Clone(value.Newest.Rows)
	return value
}
