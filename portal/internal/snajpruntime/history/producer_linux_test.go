package history

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fixtureBound struct {
	value Watermark
	reply chan error
}

type fixtureRead[T any] struct {
	bound Watermark
	reply chan T
}

type previewFixture struct {
	bounds             chan fixtureBound
	forward            chan fixtureRead[NativePreview]
	newest             chan fixtureRead[NativePage]
	closed             chan struct{}
	observers, reads   atomic.Int32
	forwards, reverses atomic.Int32
	held               atomic.Int32
}

func newPreviewFixture() *previewFixture {
	return &previewFixture{
		bounds: make(chan fixtureBound), forward: make(chan fixtureRead[NativePreview], 4),
		newest: make(chan fixtureRead[NativePage], 4), closed: make(chan struct{}),
	}
}

func (f *previewFixture) feed(expected PreviewScope, ignoreLateNewest bool) func(context.Context, PreviewScope) (PreviewFeed, error) {
	return func(_ context.Context, scope PreviewScope) (PreviewFeed, error) {
		if scope != expected {
			return PreviewFeed{}, ErrSourceLost
		}
		return PreviewFeed{
			Observe: func(ctx context.Context, offer func(Watermark) error) error {
				f.observers.Add(1)
				for {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case offerRequest := <-f.bounds:
						err := offer(offerRequest.value)
						offerRequest.reply <- err
						if err != nil {
							return err
						}
					}
				}
			},
			AdmitRead: func(_ context.Context, actual PreviewScope) (func(), error) {
				if actual != expected {
					return nil, ErrSourceLost
				}
				f.reads.Add(1)
				f.held.Add(1)
				return func() { f.held.Add(-1) }, nil
			},
			ReadForward: func(ctx context.Context, bound Watermark) (NativePreview, error) {
				if f.held.Load() != 1 {
					return NativePreview{}, ErrSourceLost
				}
				f.forwards.Add(1)
				return waitFixtureRead(ctx, bound, f.forward, false)
			},
			ReadNewest: func(ctx context.Context, bound Watermark) (NativePage, error) {
				if f.held.Load() != 1 {
					return NativePage{}, ErrSourceLost
				}
				f.reverses.Add(1)
				return waitFixtureRead(ctx, bound, f.newest, ignoreLateNewest && bound.Sequence == 11)
			},
			Close: func() { close(f.closed) },
		}, nil
	}
}

func waitFixtureRead[T any](ctx context.Context, bound Watermark, requests chan<- fixtureRead[T], ignoreLate bool) (T, error) {
	request := fixtureRead[T]{bound, make(chan T, 1)}
	select {
	case requests <- request:
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
	if ignoreLate {
		select {
		case value := <-request.reply:
			return value, nil
		case <-time.After(5 * time.Second):
			var zero T
			return zero, context.DeadlineExceeded
		}
	}
	select {
	case value := <-request.reply:
		return value, nil
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

func fixtureReceive[T any](t *testing.T, events <-chan T) T {
	t.Helper()
	select {
	case event, open := <-events:
		if !open {
			t.Fatal("fixture channel closed unexpectedly")
		}
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("fixture barrier did not complete")
		var zero T
		return zero
	}
}

func (f *previewFixture) emit(t *testing.T, bound Watermark) error {
	t.Helper()
	request := fixtureBound{bound, make(chan error, 1)}
	select {
	case f.bounds <- request:
	case <-time.After(5 * time.Second):
		t.Fatal("fixture observer did not accept a watermark")
	}
	return fixtureReceive(t, request.reply)
}

func fixtureScope() PreviewScope {
	return PreviewScope{
		Conversation: testView().Conversation, OwnerInstance: "owner-one",
		Executable: "/fixture/bin/snajpagent", Dotdir: "/fixture/state",
		ProtectionRevision: "redactions-one",
	}
}

func fixtureWatermark(seq uint64) Watermark {
	return Watermark{Sequence: seq, End: seq * 100, SHA256: fmt.Sprintf("%064x", seq)}
}

func fixtureAdmission(scope PreviewScope) PreviewAdmission {
	return func(_ context.Context, actual PreviewScope) (func(), error) {
		if actual != scope {
			return nil, ErrSourceLost
		}
		return func() {}, nil
	}
}

func fixtureSubscribe(t *testing.T, r *PreviewRegistry, scope PreviewScope, admit PreviewAdmission) *PreviewListener {
	t.Helper()
	listener, err := r.Subscribe(t.Context(), scope, admit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(listener.Close)
	return listener
}

func fixturePreview(scope PreviewScope, bound Watermark, durable uint64, text string) NativePreview {
	result := NativePreview{Target: scope.Conversation, Watermark: bound, DurableSequence: durable, Status: PreviewOK, Rows: []PreviewRow{}}
	if text != "" {
		result.Rows = append(result.Rows, PreviewRow{ID: strings.Repeat("a", 32) + "/0", Role: "assistant", Text: text})
	}
	return result
}

func fixtureNewest(t *testing.T, listener *PreviewListener) PreviewSnapshot {
	t.Helper()
	var snapshot PreviewSnapshot
	if err := listener.WithNewest(t.Context(), func(_ context.Context, value PreviewSnapshot) error {
		snapshot = value
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func requireInvalidated(t *testing.T, listener *PreviewListener) {
	t.Helper()
	fixtureReceive(t, listener.Invalidations())
}

func requireRetired(t *testing.T, listener *PreviewListener) {
	t.Helper()
	select {
	case _, ok := <-listener.Invalidations():
		if ok {
			// A buffered invalidation can precede closure.
			requireRetired(t, listener)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("revoked listener did not close")
	}
}

func TestPreviewProducerWorkSharedAcrossListeners(t *testing.T) {
	type counts struct{ observe, admit, forward, reverse int32 }
	run := func(t *testing.T, number int) counts {
		t.Helper()
		f := newPreviewFixture()
		scope := fixtureScope()
		registry := NewPreviewRegistry(f.feed(scope, false))
		t.Cleanup(registry.Close)
		listeners := make([]*PreviewListener, number)
		for i := range listeners {
			listeners[i] = fixtureSubscribe(t, registry, scope, fixtureAdmission(scope))
		}
		first, skipped, split, terminal := fixtureWatermark(10), fixtureWatermark(11), fixtureWatermark(12), fixtureWatermark(13)
		if err := f.emit(t, first); err != nil {
			t.Fatal(err)
		}
		start := fixtureReceive(t, f.forward)
		if start.bound != first {
			t.Fatalf("first forward bound = %+v", start.bound)
		}
		// All these notifications arrive while the first pass is in flight.
		for _, bound := range []Watermark{first, skipped, skipped, split, split} {
			if err := f.emit(t, bound); err != nil {
				t.Fatal(err)
			}
		}
		start.reply <- fixturePreview(scope, first, 10, "answer <redacted:secret>")
		initialPage := fixtureReceive(t, f.newest)
		if initialPage.bound != first {
			t.Fatalf("initial newest bound = %+v", initialPage.bound)
		}
		initialPage.reply <- NativePage{
			Target: scope.Conversation, Watermark: first, NextBefore: 7, More: true,
			Rows: []Row{{ID: "older", Role: "user", Text: "initial input"}},
		}
		fragment := fixtureReceive(t, f.forward)
		if fragment.bound != split {
			t.Fatalf("coalesced forward bound = %+v", fragment.bound)
		}
		var initial PreviewSnapshot
		for i, listener := range listeners {
			requireInvalidated(t, listener)
			got := fixtureNewest(t, listener)
			if i == 0 {
				initial = got
			}
			if !reflect.DeepEqual(got, initial) || initial.Revision != 1 || initial.Generation == "" || len(initial.Preview.Rows) != 1 {
				t.Fatalf("initial snapshot differs: %+v", got)
			}
		}

		fragment.reply <- fixturePreview(scope, split, 10, "answer <redacted:secret> ✓")
		for _, listener := range listeners {
			requireInvalidated(t, listener)
			got := fixtureNewest(t, listener)
			if got.Generation != initial.Generation || got.Revision != 2 || got.Preview.Watermark != split ||
				!reflect.DeepEqual(got.Newest, initial.Newest) || len(got.Preview.Rows) != 1 ||
				got.Preview.Rows[0].ID != initial.Preview.Rows[0].ID ||
				got.Preview.Rows[0].Text != "answer <redacted:secret> ✓" || f.reverses.Load() != 1 {
				t.Fatalf("fragment advanced durable history: %+v", got)
			}
			got.Newest.Rows[0].Text = "caller mutation"
			got.Preview.Rows[0].Text = "caller mutation"
		}

		for _, bound := range []Watermark{split, split, terminal} {
			if err := f.emit(t, bound); err != nil {
				t.Fatal(err)
			}
		}
		last := fixtureReceive(t, f.forward)
		if last.bound != terminal {
			t.Fatalf("equal-bound work was replayed: %+v", last.bound)
		}
		last.reply <- fixturePreview(scope, terminal, 13, "")
		newest := fixtureReceive(t, f.newest)
		if newest.bound != terminal {
			t.Fatalf("terminal refreshed the wrong bound: %+v", newest.bound)
		}
		// Before terminal newest finishes, readers still get the coherent
		// preview and durable page from revision 2.
		if during := fixtureNewest(t, listeners[0]); during.Revision != 2 ||
			len(during.Preview.Rows) != 1 || !reflect.DeepEqual(during.Newest, initial.Newest) {
			t.Fatalf("partial terminal became visible: %+v", during)
		}
		lastRow := Row{ID: initial.Preview.Rows[0].ID, Role: "assistant", Text: "terminal answer"}
		newest.reply <- NativePage{Target: scope.Conversation, Watermark: terminal, Rows: []Row{lastRow}}
		for _, listener := range listeners {
			requireInvalidated(t, listener)
			got := fixtureNewest(t, listener)
			if got.Generation != initial.Generation || got.Revision != 3 || got.Preview.DurableSequence != 13 ||
				got.Preview.Rows == nil || len(got.Preview.Rows) != 0 || got.Newest.Watermark != terminal ||
				!reflect.DeepEqual(got.Newest.Rows, []Row{lastRow}) {
				t.Fatalf("terminal projection overlaps its former preview: %+v", got)
			}
		}
		result := counts{f.observers.Load(), f.reads.Load(), f.forwards.Load(), f.reverses.Load()}
		t.Logf("%d listeners: %d observers, %d admitted reads, %d forward passes, %d reverse newest reads", number, result.observe, result.admit, result.forward, result.reverse)
		return result
	}
	for _, size := range []int{1, 16} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			if got, want := run(t, size), (counts{1, 3, 3, 2}); got != want {
				t.Fatalf("work counts = %+v, want %+v", got, want)
			}
		})
	}
}

func seedFixtureSnapshot(t *testing.T, f *previewFixture, scope PreviewScope, listener *PreviewListener, seq uint64) PreviewSnapshot {
	t.Helper()
	bound := fixtureWatermark(seq)
	if err := f.emit(t, bound); err != nil {
		t.Fatal(err)
	}
	fixtureReceive(t, f.forward).reply <- fixturePreview(scope, bound, seq, "visible")
	fixtureReceive(t, f.newest).reply <- NativePage{Target: scope.Conversation, Watermark: bound}
	requireInvalidated(t, listener)
	return fixtureNewest(t, listener)
}

func TestPreviewProducerRechecksListenerAndCoalescesInvalidations(t *testing.T) {
	f := newPreviewFixture()
	scope := fixtureScope()
	registry := NewPreviewRegistry(f.feed(scope, false))
	t.Cleanup(registry.Close)
	primary := fixtureSubscribe(t, registry, scope, fixtureAdmission(scope))
	initial := seedFixtureSnapshot(t, f, scope, primary, 10)
	var permitted atomic.Bool
	var held atomic.Int32
	permitted.Store(true)
	watcher := fixtureSubscribe(t, registry, scope, func(_ context.Context, _ PreviewScope) (func(), error) {
		if !permitted.Load() {
			return nil, ErrSourceLost
		}
		held.Add(1)
		return func() { held.Add(-1) }, nil
	})
	// Leave the late-join signal unread while newer revisions replace it.
	for _, seq := range []uint64{11, 12} {
		bound := fixtureWatermark(seq)
		if err := f.emit(t, bound); err != nil {
			t.Fatal(err)
		}
		fixtureReceive(t, f.forward).reply <- fixturePreview(scope, bound, 10, "later")
		requireInvalidated(t, primary)
	}
	requireInvalidated(t, watcher)
	select {
	case <-watcher.Invalidations():
		t.Fatal("unread invalidations accumulated")
	default:
	}
	if err := watcher.WithNewest(t.Context(), func(_ context.Context, got PreviewSnapshot) error {
		if held.Load() != 1 || got.Revision != initial.Revision+2 || got.Preview.Watermark.Sequence != 12 {
			t.Fatalf("late listener lost latest snapshot or publication lease: %+v", got)
		}
		return nil
	}); err != nil || held.Load() != 0 {
		t.Fatalf("publication lease not released: %v", err)
	}
	permitted.Store(false)
	err := watcher.WithNewest(t.Context(), func(context.Context, PreviewSnapshot) error {
		t.Fatal("revoked subscriber published cached preview")
		return nil
	})
	if !errors.Is(err, ErrSourceLost) {
		t.Fatalf("revoked subscriber = %v", err)
	}
	requireRetired(t, watcher)
	if got := fixtureNewest(t, primary); got.Revision != 3 || f.observers.Load() != 1 || f.reverses.Load() != 1 {
		t.Fatalf("one subscriber's refusal disturbed the producer: %+v", got)
	}
}

func TestPreviewProducerDropsLateResultAfterRevocation(t *testing.T) {
	scope := fixtureScope()
	first, successor := newPreviewFixture(), newPreviewFixture()
	var opens atomic.Int32
	registry := NewPreviewRegistry(func(ctx context.Context, admitted PreviewScope) (PreviewFeed, error) {
		if opens.Add(1) == 1 {
			return first.feed(scope, true)(ctx, admitted)
		}
		return successor.feed(scope, false)(ctx, admitted)
	})
	t.Cleanup(registry.Close)
	listener := fixtureSubscribe(t, registry, scope, fixtureAdmission(scope))
	old := seedFixtureSnapshot(t, first, scope, listener, 10)
	bound := fixtureWatermark(11)
	if err := first.emit(t, bound); err != nil {
		t.Fatal(err)
	}
	fixtureReceive(t, first.forward).reply <- fixturePreview(scope, bound, 11, "")
	late := fixtureReceive(t, first.newest)
	// Model a read already in flight when this scope loses admission. The
	// fixture completes after cancellation rather than observing it.
	registry.Revoke(scope)
	requireRetired(t, listener)
	if _, err := registry.Subscribe(t.Context(), scope, fixtureAdmission(scope)); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("new same-scope listener reused a retiring source: %v", err)
	}
	late.reply <- NativePage{Target: scope.Conversation, Watermark: bound, Rows: []Row{{ID: "late", Role: "assistant"}}}
	select {
	case <-first.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("revoked feed did not close")
	}
	if err := listener.WithNewest(t.Context(), func(context.Context, PreviewSnapshot) error {
		t.Fatal("late old-generation result became visible")
		return nil
	}); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("retired listener = %v", err)
	}

	// Registry cleanup removes the closing scope only after feed.Close.
	var next *PreviewListener
	deadline := time.After(5 * time.Second)
	for next == nil {
		var err error
		next, err = registry.Subscribe(t.Context(), scope, fixtureAdmission(scope))
		if err != nil && !errors.Is(err, ErrSourceLost) {
			t.Fatal(err)
		}
		select {
		case <-deadline:
			t.Fatal("retired scope was not released")
		case <-time.After(time.Millisecond):
		}
	}
	t.Cleanup(next.Close)
	got := seedFixtureSnapshot(t, successor, scope, next, 11)
	if got.Generation == old.Generation || got.Revision != 1 || len(got.Newest.Rows) != 0 || opens.Load() != 2 {
		t.Fatalf("same-scope reset did not create an independent generation: %+v", got)
	}
	next.Close()
	select {
	case <-successor.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("idle source did not close with its last listener")
	}
}

func TestPreviewProducerPublicationRevocationIsScopeLocal(t *testing.T) {
	one, two := newPreviewFixture(), newPreviewFixture()
	oldScope := fixtureScope()
	otherScope := oldScope
	otherScope.ProtectionRevision = "rotated-protection"
	registry := NewPreviewRegistry(func(ctx context.Context, scope PreviewScope) (PreviewFeed, error) {
		if scope == oldScope {
			return one.feed(oldScope, false)(ctx, scope)
		}
		return two.feed(otherScope, false)(ctx, scope)
	})
	t.Cleanup(registry.Close)
	old := fixtureSubscribe(t, registry, oldScope, fixtureAdmission(oldScope))
	next := fixtureSubscribe(t, registry, otherScope, fixtureAdmission(otherScope))
	initial := seedFixtureSnapshot(t, one, oldScope, old, 10)
	other := seedFixtureSnapshot(t, two, otherScope, next, 10)
	if initial.Generation == other.Generation || one.observers.Load() != 1 || two.observers.Load() != 1 {
		t.Fatal("distinct protection scopes shared a generation or observer")
	}

	entered, canceled, releaseCallback := make(chan struct{}), make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	defer close(releaseCallback)
	go func() {
		done <- old.WithNewest(t.Context(), func(ctx context.Context, _ PreviewSnapshot) error {
			close(entered)
			<-ctx.Done()
			close(canceled)
			<-releaseCallback
			return ctx.Err()
		})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("publication did not enter the callback")
	}
	revoked := make(chan struct{})
	go func() {
		registry.Revoke(oldScope)
		close(revoked)
	}()
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("revocation did not cancel the publication context")
	}
	select {
	case <-revoked:
		t.Fatal("revocation returned before its publication callback had exited")
	default:
	}
	if got := fixtureNewest(t, next); !reflect.DeepEqual(got, other) {
		t.Fatalf("revocation blocked or changed successor data: %+v", got)
	}
	// Defer keeps the callback bounded even if an earlier assertion fails.
	releaseCallback <- struct{}{}
	if err := fixtureReceive(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled publication = %v", err)
	}
	select {
	case <-revoked:
	case <-time.After(5 * time.Second):
		t.Fatal("revocation did not join the publication")
	}
	requireRetired(t, old)
}
